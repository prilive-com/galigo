package sender_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/sony/gobreaker/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/sender"
	"github.com/prilive-com/galigo/tg"
)

// B-81: an error made before the request is sent (the payload or the request URL does not build) is excluded from
// the circuit breaker (gobreaker Settings.IsExcluded): it is neither a failure nor a success, and nothing reaches
// the server.

// b81Trips records the counts gobreaker passes to ReadyToTrip. gobreaker v2.4.0 calls ReadyToTrip only after a
// failure, with the counts that include that failure.
type b81Trips struct {
	mu   sync.Mutex
	seen []gobreaker.Counts
}

func (r *b81Trips) get() []gobreaker.Counts {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]gobreaker.Counts(nil), r.seen...)
}

// b81Settings is testutil.CircuitBreakerAggressiveTrip (opens at 2 consecutive failures, Interval 0, so the counts
// are never cleared while it is closed) with a ReadyToTrip that records its counts.
func b81Settings(r *b81Trips) sender.CircuitBreakerSettings {
	s := testutil.CircuitBreakerAggressiveTrip()
	def := s.ReadyToTrip
	s.ReadyToTrip = func(c gobreaker.Counts) bool {
		r.mu.Lock()
		r.seen = append(r.seen, c)
		r.mu.Unlock()
		return def(c)
	}
	return s
}

// b81Client builds the client with one of the two constructors and the breaker settings s; both make the breaker.
// opts are added after the breaker option.
func b81Client(t *testing.T, ctor, baseURL string, s sender.CircuitBreakerSettings, opts ...sender.Option) *sender.Client {
	t.Helper()
	var c *sender.Client
	var err error
	switch ctor {
	case "new":
		c, err = sender.New(testutil.TestToken, append([]sender.Option{sender.WithBaseURL(baseURL), sender.WithRetries(0),
			sender.WithRateLimit(1000, 100), sender.WithPerChatRateLimit(1000, 100),
			sender.WithCircuitBreakerSettings(s)}, opts...)...)
	case "config":
		cfg := sender.DefaultConfig()
		cfg.Token = tg.SecretToken(testutil.TestToken)
		cfg.BaseURL = baseURL
		cfg.MaxRetries = 0
		cfg.GlobalRPS, cfg.GlobalBurst = 1000, 100
		cfg.PerChatRPS, cfg.PerChatBurst = 1000, 100
		c, err = sender.NewFromConfig(cfg, append([]sender.Option{sender.WithCircuitBreakerSettings(s)}, opts...)...)
	default:
		t.Fatalf("unknown constructor %q", ctor)
	}
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// b81CtxMarkup is a reply markup whose JSON encoding fails with a context error (context.Canceled, or
// context.DeadlineExceeded when deadline is set): a build error that holds a context error. The exclusion is decided
// first (gobreaker checks IsExcluded before IsSuccessful); since B-194 a bare context error would be a failure.
type b81CtxMarkup struct{ deadline bool }

func (m b81CtxMarkup) MarshalJSON() ([]byte, error) {
	if m.deadline {
		return nil, context.DeadlineExceeded
	}
	return nil, context.Canceled
}

// b81CtxBuild sends a message whose markup fails with the context error want, and checks the chain still holds it.
func b81CtxBuild(ctx context.Context, want error) func(*sender.Client) error {
	return func(c *sender.Client) error {
		_, err := c.SendMessage(ctx, sender.SendMessageRequest{ChatID: int64(1), Text: "x",
			ReplyMarkup: b81CtxMarkup{deadline: errors.Is(want, context.DeadlineExceeded)}})
		if err != nil && !errors.Is(err, want) {
			return fmt.Errorf("does not hold %s: %w", want.Error(), err)
		}
		return err
	}
}

// b81As returns call with one more check: the error chain still reaches a *T (errors.As), as before B-81.
func b81As[T error](call func(*sender.Client) error) func(*sender.Client) error {
	return func(c *sender.Client) error {
		err := call(c)
		var target T
		if err != nil && !errors.As(err, &target) {
			return fmt.Errorf("does not hold a %T: %w", target, err)
		}
		return err
	}
}

// b81APIMarkup is a reply markup whose JSON encoding fails with a Telegram API error of the given code: a build error
// that holds an *tg.APIError. It is excluded like any build error, whatever the code (4xx was a success and 5xx a
// failure at the baseline).
type b81APIMarkup struct{ code int }

func (m b81APIMarkup) MarshalJSON() ([]byte, error) { return nil, tg.NewAPIError("b81", m.code, "b81") }

// b81APIBuild sends a location whose markup fails with an API error of the given code (SendLocation has no retry
// wrapper: SendMessage would retry a 5xx in the chain), and checks that the error chain still holds that *tg.APIError.
func b81APIBuild(ctx context.Context, code int) func(*sender.Client) error {
	return func(c *sender.Client) error {
		_, err := c.SendLocation(ctx, sender.SendLocationRequest{ChatID: int64(1), Latitude: 1, Longitude: 1,
			ReplyMarkup: b81APIMarkup{code}})
		var apiErr *tg.APIError
		if err != nil && (!errors.As(err, &apiErr) || apiErr.Code != code) {
			return fmt.Errorf("does not hold the *tg.APIError: %w", err)
		}
		return err
	}
}

func TestB81BuildErrorExcluded(t *testing.T) {
	ctx := context.Background()
	rows := []struct {
		kind   string
		badURL bool // the request URL does not parse, so no call reaches any server
		prefix string
		call   func(*sender.Client) error
	}{
		{"field", false, "failed to build request: field reply_markup: ", func(c *sender.Client) error {
			_, err := c.SendMessage(ctx, sender.SendMessageRequest{ChatID: int64(1), Text: "x", ReplyMarkup: make(chan int)})
			return err
		}},
		{"nilreader", false, "failed to build request: ", func(c *sender.Client) error {
			_, err := c.SendPhoto(ctx, sender.SendPhotoRequest{ChatID: int64(1),
				Photo: sender.InputFile{Source: func() io.Reader { return nil }, FileName: "a.jpg"}})
			// One errors.Unwrap gives the builder's own error ("field photo: ..."), as before B-81 (fmt.Errorf %w had one
			// Unwrap step), so a second gives the *tg.ValidationError.
			if _, ok := errors.Unwrap(errors.Unwrap(err)).(*tg.ValidationError); err != nil && !ok { //nolint:errorlint // the Unwrap depth is under test (A-T1-05)
				return fmt.Errorf("two Unwraps are not the *tg.ValidationError: %w", err)
			}
			return err
		}},
		{"ctxbuild", false, "failed to build request: field reply_markup: ", b81CtxBuild(ctx, context.Canceled)},
		{"ctxdeadline", false, "failed to build request: field reply_markup: ", b81CtxBuild(ctx, context.DeadlineExceeded)},
		{"api4xx", false, "failed to build request: field reply_markup: ", b81APIBuild(ctx, 400)},
		{"api5xx", false, "failed to build request: field reply_markup: ", b81APIBuild(ctx, 503)},
		{"marshal", false, "failed to marshal request: ", b81As[*json.UnsupportedValueError](func(c *sender.Client) error {
			_, err := c.SendLocation(ctx, sender.SendLocationRequest{ChatID: int64(1), Latitude: math.NaN(), Longitude: 1})
			return err
		})},
		{"url", true, "failed to create request: ", b81As[*url.Error](func(c *sender.Client) error {
			_, err := c.SendMessage(ctx, sender.SendMessageRequest{ChatID: int64(1), Text: "x"})
			return err
		})},
		{"urlupload", true, "failed to create request: ", b81As[*url.Error](func(c *sender.Client) error {
			_, err := c.SendPhoto(ctx, sender.SendPhotoRequest{ChatID: int64(1), Photo: sender.FromBytes([]byte("x"), "a.jpg")})
			return err
		})},
	}
	for _, row := range rows {
		for _, ctor := range []string{"new", "config"} {
			t.Run(row.kind+"/"+ctor, func(t *testing.T) {
				srv := testutil.NewMockServer(t)
				srv.On("/bot"+testutil.TestToken+"/getMe", func(w http.ResponseWriter, _ *http.Request) {
					testutil.ReplyServerError(w, 502, "Bad Gateway")
				})
				base := srv.BaseURL()
				if row.badURL {
					base = "http://[::1"
				}
				var trips b81Trips
				c := b81Client(t, ctor, base, b81Settings(&trips))

				// Three requests that do not build: this breaker (b81Settings) would open at the second failure.
				for i := 1; i <= 3; i++ {
					err := row.call(c)
					require.Error(t, err, "call %d", i)
					assert.True(t, strings.HasPrefix(err.Error(), row.prefix), "call %d: %v", i, err)
					// The bad URL holds the token: the create sites keep the B-71 scrub (the token and its secret part).
					assert.NotContains(t, err.Error(), testutil.TestToken, "call %d", i)
					assert.NotContains(t, err.Error(), testutil.TestToken[strings.IndexByte(testutil.TestToken, ':')+1:], "call %d", i)
					assert.NotErrorIs(t, err, gobreaker.ErrOpenState, "call %d", i)
					assert.NotErrorIs(t, err, tg.ErrCircuitOpen, "call %d", i)
				}
				assert.Empty(t, trips.get(), "a request that does not build is not a breaker failure")
				assert.Equal(t, 0, srv.CaptureCount(), "nothing reached the server")
				if row.badURL {
					return
				}

				// One request that reaches the server and fails: the counts show the three as exclusions,
				// not as successes or failures.
				_, err := c.GetMe(ctx)
				var apiErr *tg.APIError
				require.ErrorAs(t, err, &apiErr)
				assert.Equal(t, 502, apiErr.Code)
				assert.Equal(t, []gobreaker.Counts{{Requests: 4, TotalFailures: 1, TotalExclusions: 3, ConsecutiveFailures: 1}},
					trips.get())
			})
		}
	}
}

// The default ReadyToTrip (DefaultCircuitBreakerSettings) leaves the requests the breaker excluded out of its ratio:
// at least 3 requests that were sent, and half of them failures.
func TestB81DefaultRatio(t *testing.T) {
	trip := sender.DefaultCircuitBreakerSettings().ReadyToTrip
	rows := []struct {
		name   string
		counts gobreaker.Counts
		want   bool
	}{
		{"excluded-not-in-ratio", gobreaker.Counts{Requests: 7, TotalFailures: 3, TotalExclusions: 4}, true},
		{"excluded-not-in-minimum", gobreaker.Counts{Requests: 3, TotalFailures: 2, TotalExclusions: 1}, false},
		{"three-sent-two-failed", gobreaker.Counts{Requests: 5, TotalSuccesses: 1, TotalFailures: 2, TotalExclusions: 2}, true},
		{"no-exclusions-below-half", gobreaker.Counts{Requests: 5, TotalSuccesses: 3, TotalFailures: 2}, false},
		// Three sent, one failed, three excluded: an exclusion is not a failure in the ratio (1/3).
		{"excluded-sent-below-half", gobreaker.Counts{Requests: 6, TotalSuccesses: 2, TotalFailures: 1, TotalExclusions: 3}, false},
		// Requests counts a request when it starts (gobreaker beforeRequest), the result counts only when it ends: with
		// requests in flight, sent (Requests - TotalExclusions) is larger than TotalSuccesses + TotalFailures.
		{"in-flight-not-failures", gobreaker.Counts{Requests: 8, TotalSuccesses: 1, TotalFailures: 2, TotalExclusions: 2}, false},
		{"in-flight-half", gobreaker.Counts{Requests: 4, TotalFailures: 2}, true},
		// Just below half (9 of 19 sent): the threshold is 0.5.
		{"excluded-just-below-half", gobreaker.Counts{Requests: 20, TotalSuccesses: 10, TotalFailures: 9, TotalExclusions: 1}, false},
		{"no-exclusions-half", gobreaker.Counts{Requests: 4, TotalSuccesses: 2, TotalFailures: 2}, true},
		// Counts no breaker of this client gives: without the clamp, Requests - TotalExclusions wraps and the ratio
		// trips.
		{"more-exclusions-than-requests", gobreaker.Counts{TotalExclusions: 1, TotalFailures: 1 << 31}, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			assert.Equal(t, row.want, trip(row.counts))
		})
	}

	// Through a client with the default breaker (each constructor: NewFromConfig takes the default when the settings
	// have no ReadyToTrip): four requests that do not build, then three 502s open it, and the next call is refused
	// without a request.
	for _, ctor := range []string{"new", "config"} {
		t.Run("client/"+ctor, func(t *testing.T) {
			srv := testutil.NewMockServer(t)
			srv.On("/bot"+testutil.TestToken+"/getMe", func(w http.ResponseWriter, _ *http.Request) {
				testutil.ReplyServerError(w, 502, "Bad Gateway")
			})
			c := b81DefaultClient(t, ctor, srv.BaseURL())
			for i := 1; i <= 4; i++ {
				_, err := c.SendLocation(context.Background(),
					sender.SendLocationRequest{ChatID: int64(1), Latitude: math.NaN(), Longitude: 1})
				require.Error(t, err)
				assert.True(t, strings.HasPrefix(err.Error(), "failed to marshal request: "), "call %d: %v", i, err)
			}
			for i := 1; i <= 3; i++ {
				_, err := c.GetMe(context.Background())
				var apiErr *tg.APIError
				require.ErrorAs(t, err, &apiErr, "502 call %d", i)
			}
			_, err := c.GetMe(context.Background())
			assert.ErrorIs(t, err, gobreaker.ErrOpenState)
			assert.Equal(t, 3, srv.CaptureCount())
		})
	}
}

// b81DefaultClient builds a client with no breaker option, so each constructor installs its default settings.
func b81DefaultClient(t *testing.T, ctor, baseURL string) *sender.Client {
	t.Helper()
	var c *sender.Client
	var err error
	switch ctor {
	case "new":
		c, err = sender.New(testutil.TestToken, sender.WithBaseURL(baseURL), sender.WithRetries(0),
			sender.WithRateLimit(1000, 100), sender.WithPerChatRateLimit(1000, 100))
	case "config":
		cfg := sender.DefaultConfig()
		cfg.Token = tg.SecretToken(testutil.TestToken)
		cfg.BaseURL = baseURL
		cfg.MaxRetries = 0
		cfg.GlobalRPS, cfg.GlobalBurst = 1000, 100
		cfg.PerChatRPS, cfg.PerChatBurst = 1000, 100
		c, err = sender.NewFromConfig(cfg)
	default:
		t.Fatalf("unknown constructor %q", ctor)
	}
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// b81RT answers every request without a network: a 200 whose body read fails, or a body over the 10 MiB limit.
type b81RT struct{ body func() io.Reader }

func (rt b81RT) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(rt.body()), Request: r}, nil
}

// b81Zero is an endless reader of zero bytes.
type b81Zero struct{}

func (b81Zero) Read(p []byte) (int, error) { clear(p); return len(p), nil }

var errB81Read = errors.New("b81 read failed")

// b81BodyRT reads the whole request body, as a transport sends it, and answers {"ok":true,"result":{}}; when the body
// fails to read, the read error is the transport's error (no network).
type b81BodyRT struct{}

func (b81BodyRT) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			return nil, err
		}
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{}}`)), Request: r}, nil
}

// b81FuncRT is a RoundTripper made from a function (no network).
type b81FuncRT func(*http.Request) (*http.Response, error)

func (f b81FuncRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// b81BuildErr returns the error of a request that did not build (a NaN latitude), made on another client.
func b81BuildErr(t *testing.T) error {
	t.Helper()
	var trips b81Trips
	c := b81Client(t, "new", testutil.NewMockServer(t).BaseURL(), b81Settings(&trips))
	_, err := c.SendLocation(context.Background(), sender.SendLocationRequest{ChatID: int64(1), Latitude: math.NaN()})
	require.Error(t, err) // its text and chain are checked by the marshal rows of TestB81BuildErrorExcluded
	return err
}

// An error that comes back after the request was handed to the HTTP client is still a breaker failure (B-81 changes
// only errors made before that): a scheme the transport refuses (no byte is sent, but the error comes from Do), a
// response body that cannot be read, a body over the 10 MiB limit, a response that is not JSON (each non-API return of
// doRequest after Do), an upload reader that fails while the multipart body is sent (the encoder's error comes back
// from Do; B-81 does not mark it, PLAN §5), and an error from Do whose chain holds the build error of an earlier request
// (only the error doRequest returns itself is a build error). Two of them open the breaker of b81Settings, and the next
// call is refused. The rows call GetMe, except encode (SendPhoto; FromReader is single use, so each call gets a new
// reader). Every row's context stays live, so B-194's caller-end exclusion does not apply.
func TestB81AfterSendCounts(t *testing.T) {
	ctx := context.Background()
	joined := errors.Join(io.ErrUnexpectedEOF, b81BuildErr(t))
	rows := []struct {
		kind, prefix string
		base         func(srv *testutil.MockTelegramServer) string
		opts         []sender.Option
		call         func(*sender.Client) error // nil: GetMe
	}{
		{"scheme", "request failed: ", func(*testutil.MockTelegramServer) string { return "ftp://b81.invalid" }, nil, nil},
		{"readbody", "failed to read response: ", func(srv *testutil.MockTelegramServer) string { return srv.BaseURL() },
			[]sender.Option{sender.WithHTTPClient(&http.Client{Transport: b81RT{func() io.Reader {
				return io.MultiReader(strings.NewReader(`{"ok":`), iotest.ErrReader(errB81Read))
			}}})}, nil},
		{"toolarge", sender.ErrResponseTooLarge.Error(), func(srv *testutil.MockTelegramServer) string { return srv.BaseURL() },
			[]sender.Option{sender.WithHTTPClient(&http.Client{Transport: b81RT{func() io.Reader {
				return io.LimitReader(b81Zero{}, 10<<20+1)
			}}})}, nil},
		{"badjson", "failed to parse response: ", func(srv *testutil.MockTelegramServer) string { return srv.BaseURL() }, nil, nil},
		{"encode", "request failed: ", func(srv *testutil.MockTelegramServer) string { return srv.BaseURL() },
			[]sender.Option{sender.WithHTTPClient(&http.Client{Transport: b81BodyRT{}})}, func(c *sender.Client) error {
				_, err := c.SendPhoto(ctx, sender.SendPhotoRequest{ChatID: int64(1),
					Photo: sender.FromReader(iotest.ErrReader(errB81Read), "a.jpg")})
				if err != nil && !errors.Is(err, errB81Read) {
					return fmt.Errorf("does not hold the reader error: %w", err)
				}
				return err
			}},
		{"joined", "request failed: ", func(srv *testutil.MockTelegramServer) string { return srv.BaseURL() },
			[]sender.Option{sender.WithHTTPClient(&http.Client{Transport: b81FuncRT(func(*http.Request) (*http.Response, error) {
				return nil, joined
			})})}, nil},
	}
	for _, row := range rows {
		for _, ctor := range []string{"new", "config"} {
			t.Run(row.kind+"/"+ctor, func(t *testing.T) {
				srv := testutil.NewMockServer(t)
				srv.On("/bot"+testutil.TestToken+"/getMe", func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("not json"))
				})
				var trips b81Trips
				c := b81Client(t, ctor, row.base(srv), b81Settings(&trips), row.opts...)
				call := row.call
				if call == nil {
					call = func(c *sender.Client) error { _, err := c.GetMe(ctx); return err }
				}
				for i := 1; i <= 2; i++ {
					err := call(c)
					require.Error(t, err, "call %d", i)
					assert.True(t, strings.HasPrefix(err.Error(), row.prefix), "call %d: %v", i, err)
				}
				assert.Equal(t, []gobreaker.Counts{
					{Requests: 1, TotalFailures: 1, ConsecutiveFailures: 1},
					{Requests: 2, TotalFailures: 2, ConsecutiveFailures: 2},
				}, trips.get(), "each error is a failure")
				_, err := c.GetMe(ctx)
				assert.ErrorIs(t, err, gobreaker.ErrOpenState, "the breaker is open")
			})
		}
	}
}

// A context error that comes back after the request was handed to the HTTP client, while the caller's own context is
// still live, is a breaker failure (B-194, owner decision D-011: only the caller's own end is not counted): a deadline
// from Do and a cancel while the response body is read, here from the transport, not from the caller. gobreaker asks
// IsExcluded first; B-81's build-error rule must not take them. The recorder never trips, so all five calls are
// counted and ReadyToTrip sees each failure.
func TestB81AfterSendContext(t *testing.T) {
	for _, ctor := range []string{"new", "config"} {
		t.Run(ctor, func(t *testing.T) {
			var n atomic.Int32
			rt := b81FuncRT(func(r *http.Request) (*http.Response, error) {
				body := func(err error) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
						Body: io.NopCloser(io.MultiReader(strings.NewReader(`{"ok":`), iotest.ErrReader(err))), Request: r}, nil
				}
				switch n.Add(1) {
				case 1:
					return nil, context.DeadlineExceeded
				case 2:
					return nil, context.Canceled
				case 3:
					return body(context.DeadlineExceeded)
				case 4:
					return body(context.Canceled)
				default:
					return nil, io.ErrUnexpectedEOF
				}
			})
			var trips b81Trips
			s := testutil.CircuitBreakerNeverTrip()
			s.ReadyToTrip = func(c gobreaker.Counts) bool {
				trips.mu.Lock()
				trips.seen = append(trips.seen, c)
				trips.mu.Unlock()
				return false
			}
			c := b81Client(t, ctor, testutil.NewMockServer(t).BaseURL(), s, sender.WithHTTPClient(&http.Client{Transport: rt}))
			for i, prefix := range []string{"request failed: ", "request failed: ", "failed to read response: ",
				"failed to read response: ", "request failed: "} {
				_, err := c.GetMe(context.Background())
				require.Error(t, err, "call %d", i+1)
				assert.True(t, strings.HasPrefix(err.Error(), prefix), "call %d: %v", i+1, err)
			}
			seen := trips.get()
			require.Len(t, seen, 5, "each call is a failure, so ReadyToTrip runs after each")
			assert.Equal(t, gobreaker.Counts{Requests: 5, TotalFailures: 5, ConsecutiveFailures: 5}, seen[4],
				"the four context errors from the transport (the caller's context is live) are failures, not exclusions")
		})
	}
}

// b81PanicMarkup panics in MarshalJSON with a text that starts like a build error.
type b81PanicMarkup struct{}

func (b81PanicMarkup) MarshalJSON() ([]byte, error) { panic("failed to marshal request: b81") }

// A panic while the request is built reaches the caller, and gobreaker counts it as a failure (Execute turns the panic
// into an error with the same text): only the error doRequest returns itself is a build error, not an error whose text
// looks like one.
func TestB81BuildPanic(t *testing.T) {
	for _, ctor := range []string{"new", "config"} {
		t.Run(ctor, func(t *testing.T) {
			var trips b81Trips
			c := b81Client(t, ctor, testutil.NewMockServer(t).BaseURL(), b81Settings(&trips))
			assert.PanicsWithValue(t, "failed to marshal request: b81", func() {
				_, _ = c.SendMessage(context.Background(), sender.SendMessageRequest{ChatID: int64(1), Text: "b81",
					ReplyMarkup: b81PanicMarkup{}})
			})
			assert.Equal(t, []gobreaker.Counts{{Requests: 1, TotalFailures: 1, ConsecutiveFailures: 1}}, trips.get(),
				"the panic is a failure")
		})
	}
}

// b81FlipErr is a cause whose Error panics once flip is set.
type b81FlipErr struct{ flip *atomic.Bool }

func (e b81FlipErr) Error() string {
	if e.flip.Load() {
		panic("b81: the cause's Error was called again")
	}
	return "b81 flip"
}

// b81FlipMarkup is a reply markup whose first JSON encoding (the field check) succeeds and every later one (the JSON
// marshal of the payload) fails with a b81FlipErr: json.MarshalerError reads the cause's text only in its Error.
type b81FlipMarkup struct {
	flip  *atomic.Bool
	calls *atomic.Int32
}

func (m b81FlipMarkup) MarshalJSON() ([]byte, error) {
	if m.calls.Add(1) == 1 {
		return []byte(`{}`), nil
	}
	return nil, b81FlipErr{m.flip}
}

// The text of a build error is made once, when the error is made, as before B-81 (fmt.Errorf): a later change in the
// cause does not change it, and reading it does not call the cause's Error again. Both rows reach the JSON marshal of
// the payload, the one site whose cause (json.UnsupportedValueError, json.MarshalerError) makes its text in Error.
func TestB81BuildErrorText(t *testing.T) {
	c := b81Client(t, "new", testutil.NewMockServer(t).BaseURL(), b81Settings(&b81Trips{}))
	t.Run("changed", func(t *testing.T) {
		_, err := c.SendLocation(context.Background(), sender.SendLocationRequest{ChatID: int64(1), Latitude: math.NaN(), Longitude: 1})
		require.Error(t, err)
		var ue *json.UnsupportedValueError
		require.ErrorAs(t, err, &ue)
		before := err.Error()
		require.True(t, strings.HasPrefix(before, "failed to marshal request: json: unsupported value: "), before)
		ue.Str = "b81 changed"
		assert.Equal(t, before, err.Error(), "the text is the one made with the error")
	})
	t.Run("panics", func(t *testing.T) {
		var flip atomic.Bool
		var calls atomic.Int32
		_, err := c.SendLocation(context.Background(), sender.SendLocationRequest{ChatID: int64(1), Latitude: 1, Longitude: 1,
			ReplyMarkup: b81FlipMarkup{&flip, &calls}})
		require.Error(t, err)
		require.ErrorAs(t, err, new(b81FlipErr))
		before := err.Error()
		require.True(t, strings.HasPrefix(before, "failed to marshal request: json: error calling MarshalJSON"), before)
		flip.Store(true)
		var after string
		assert.NotPanics(t, func() { after = err.Error() }, "reading the text calls the cause's Error again")
		assert.Equal(t, before, after)
	})
}

// In the half-open state a request that does not build neither closes the breaker (it is not a success), nor opens it
// again (not a failure), nor uses up the one probe slot (MaxRequests 1): the next sent request decides. gobreaker
// v2.4.0 admits half-open requests by Requests - TotalExclusions (counter.go validRequests).
func TestB81HalfOpen(t *testing.T) {
	ctx := context.Background()
	for _, ctor := range []string{"new", "config"} {
		t.Run(ctor, func(t *testing.T) {
			codes := []int{502, 502, 502, 200, 502, 502} // the server's answers to getMe, in order
			var mu sync.Mutex
			n := 0
			srv := testutil.NewMockServer(t)
			srv.On("/bot"+testutil.TestToken+"/getMe", func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				code := codes[min(n, len(codes)-1)]
				n++
				mu.Unlock()
				if code == 200 {
					testutil.ReplyOK(w, map[string]any{"id": 1, "is_bot": true, "first_name": "b81"})
					return
				}
				testutil.ReplyServerError(w, code, "Bad Gateway")
			})
			s := testutil.CircuitBreakerAggressiveTrip() // MaxRequests 1, opens at 2 consecutive failures
			// Lower bound: each wait is longer than Timeout. Upper bound: each "still open" check runs right after the
			// call that opened the breaker (no wait, no request between them), so it must come within Timeout.
			s.Timeout = 500 * time.Millisecond
			c := b81Client(t, ctor, srv.BaseURL(), s)
			bad := func(i int) {
				t.Helper()
				_, err := c.SendLocation(ctx, sender.SendLocationRequest{ChatID: int64(1), Latitude: math.NaN(), Longitude: 1})
				require.Error(t, err, "bad call %d", i)
				assert.True(t, strings.HasPrefix(err.Error(), "failed to marshal request: "), "bad call %d: %v", i, err)
			}
			waitHalfOpen := func() { time.Sleep(time.Second) } // 2 x Timeout: open -> half-open
			apiErr := func(step string) {
				t.Helper()
				_, err := c.GetMe(ctx)
				var e *tg.APIError
				require.ErrorAs(t, err, &e, step)
			}

			apiErr("502 #1")
			apiErr("502 #2: opens")
			_, err := c.GetMe(ctx)
			require.ErrorIs(t, err, gobreaker.ErrOpenState, "open")
			waitHalfOpen()
			for i := 1; i <= 3; i++ {
				bad(i) // half-open: each is excluded; not ErrOpenState, not ErrTooManyRequests
			}
			apiErr("502 #3 in half-open: opens again")
			_, err = c.GetMe(ctx)
			require.ErrorIs(t, err, gobreaker.ErrOpenState, "a failure in half-open opens the breaker again")
			waitHalfOpen()
			bad(4)
			_, err = c.GetMe(ctx)
			require.NoError(t, err, "200 in half-open closes the breaker")
			apiErr("502 #4: closed, one failure does not open")
			apiErr("502 #5 reaches the server")
			assert.Equal(t, 6, srv.CaptureCount())
		})
	}
}
