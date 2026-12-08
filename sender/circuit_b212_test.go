package sender_test

// B-212: every sender method returns tg.ErrCircuitOpen when galigo's breaker refuses a request (open, or half-open at
// its probe limit), with gobreaker's error in the chain. Any other error is returned as before; SendMessage and
// SendPhoto keep their older rule (B-217).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sony/gobreaker/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/sender"
	"github.com/prilive-com/galigo/tg"
)

// b212Wait bounds every wait in this file, so a wrong implementation fails a leaf instead of hanging the binary.
const b212Wait = 5 * time.Second

type b212Method struct {
	name, path string
	legacy     bool // SendMessage/SendPhoto: their own older rule
	call       func(ctx context.Context, c *sender.Client, markup any) error
	ok         func(w http.ResponseWriter)
}

var b212Methods = []b212Method{
	{"getme", "getMe", false, func(ctx context.Context, c *sender.Client, _ any) error {
		_, err := c.GetMe(ctx)
		return err
	}, testutil.ReplyUser},
	{"getchat", "getChat", false, func(ctx context.Context, c *sender.Client, _ any) error {
		_, err := c.GetChat(ctx, testutil.TestChatID)
		return err
	}, func(w http.ResponseWriter) { testutil.ReplyOK(w, map[string]any{"id": 1, "type": "private"}) }},
	{"senddocument", "sendDocument", false, func(ctx context.Context, c *sender.Client, markup any) error {
		_, err := c.SendDocument(ctx, sender.SendDocumentRequest{ChatID: testutil.TestChatID,
			Document: sender.FromFileID("D"), ReplyMarkup: markup})
		return err
	}, func(w http.ResponseWriter) { testutil.ReplyMessage(w, 7) }},
	{"sendmessage", "sendMessage", true, func(ctx context.Context, c *sender.Client, markup any) error {
		_, err := c.SendMessage(ctx, sender.SendMessageRequest{ChatID: testutil.TestChatID, Text: "b212",
			ReplyMarkup: markup})
		return err
	}, func(w http.ResponseWriter) { testutil.ReplyMessage(w, 7) }},
	{"sendphoto", "sendPhoto", true, func(ctx context.Context, c *sender.Client, markup any) error {
		_, err := c.SendPhoto(ctx, sender.SendPhotoRequest{ChatID: testutil.TestChatID,
			Photo: sender.FromFileID("P"), ReplyMarkup: markup})
		return err
	}, func(w http.ResponseWriter) { testutil.ReplyMessage(w, 7) }},
}

// b212Call runs one call with a bounded context.
func b212Call(m b212Method, c *sender.Client, markup any) error {
	return b212CallFor(m, c, markup, b212Wait)
}

func b212CallFor(m b212Method, c *sender.Client, markup any, d time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return m.call(ctx, c, markup)
}

var b212Sentinels = []error{gobreaker.ErrOpenState, gobreaker.ErrTooManyRequests}

// b212Identity logs how an error is built, for the red/green checker: "bare" (the sentinel itself), "wrapped"
// (exactly tg.ErrCircuitOpen and the sentinel, joined by one fmt.Errorf("%w: %w")) or "other".
func b212Identity(t *testing.T, err, s error) {
	t.Helper()
	id := "other"
	if err == s { //nolint:errorlint // identity
		id = "bare"
	} else if u, ok := err.(interface{ Unwrap() []error }); ok { //nolint:errorlint // the top level only
		if es := u.Unwrap(); len(es) == 2 && es[0] == tg.ErrCircuitOpen && es[1] == s { //nolint:errorlint // identity
			id = "wrapped"
		}
	}
	t.Logf("b212-identity %s", id)
}

// b212Rig is a server for one method m. Unless viaGetMe, the first two arrivals of m get a 502 (they open the
// aggressive breaker). With viaGetMe, getMe always gets a 502 (two GetMe calls open the breaker; GetMe never retries)
// and m's arrivals start at the probe. With hold, m's first arrival after those 502s (the half-open probe) is held
// until release or until its request ends, and every later arrival of m gets the method's success reply. Without
// hold, every arrival of m gets a 502 (a request sent by mistake is counted, not served).
type b212Rig struct {
	server  *testutil.MockTelegramServer
	client  *sender.Client
	entered chan struct{}
	release func()
}

func b212NewRig(t *testing.T, m b212Method, hold, viaGetMe bool, opts ...sender.Option) *b212Rig {
	t.Helper()
	server := testutil.NewMockServer(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	var n atomic.Int32
	fails := int32(2)
	if viaGetMe {
		fails = 0
		server.On("/bot"+testutil.TestToken+"/getMe", func(w http.ResponseWriter, _ *http.Request) {
			testutil.ReplyServerError(w, http.StatusBadGateway, "Bad Gateway")
		})
	}
	server.On("/bot"+testutil.TestToken+"/"+m.path, func(w http.ResponseWriter, r *http.Request) {
		switch k := n.Add(1); {
		case k <= fails || !hold:
			testutil.ReplyServerError(w, http.StatusBadGateway, "Bad Gateway")
		case k == fails+1:
			entered <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			m.ok(w)
		default:
			m.ok(w)
		}
	})
	opts = append([]sender.Option{sender.WithPerChatRateLimit(1000, 100), b212LongOpenSettings()}, opts...)
	c := testutil.NewBreakerTestClient(t, server.BaseURL(), opts...)
	rel := func() { once.Do(func() { close(release) }) }
	t.Cleanup(rel) // runs before the server's own cleanup, so a held handler never blocks it
	return &b212Rig{server: server, client: c, entered: entered, release: rel}
}

// b212LongOpenSettings: MaxRequests 1, two consecutive failures open it, and it stays open for a minute (a pause
// shorter than a minute cannot move it to half-open).
func b212LongOpenSettings() sender.Option {
	settings := testutil.CircuitBreakerAggressiveTrip()
	settings.Timeout = time.Minute
	return sender.WithCircuitBreakerSettings(settings)
}

// b212HalfOpenOpts: the same breaker, half-open after 50 ms; an HTTP client with no response-header timeout, so only
// the call's own context bounds the held probe.
func b212HalfOpenOpts() []sender.Option {
	settings := testutil.CircuitBreakerAggressiveTrip()
	settings.Timeout = 50 * time.Millisecond
	return []sender.Option{sender.WithCircuitBreakerSettings(settings), sender.WithHTTPClient(&http.Client{})}
}

// b212Refused moves the open breaker to half-open, holds one probe of m in the handler and returns the error of the
// next call of m (refused: the probe limit is reached). The probe must reach the server and succeed after the
// release; its own deadline is longer than every wait of the refused call.
func b212Refused(t *testing.T, rig *b212Rig, m b212Method) error {
	t.Helper()
	time.Sleep(80 * time.Millisecond) // longer than the 50 ms Timeout: open -> half-open
	done := make(chan error, 1)
	go func() { done <- b212CallFor(m, rig.client, nil, 4*b212Wait) }()
	select {
	case <-rig.entered:
	case err := <-done:
		t.Fatalf("the half-open probe returned before it reached the server: %v", err)
	case <-time.After(b212Wait):
		t.Fatal("the half-open probe never reached the server")
	}
	err := b212Call(m, rig.client, nil)
	rig.release()
	select {
	case perr := <-done:
		require.NoError(t, perr, "the held probe succeeds")
	case <-time.After(b212Wait):
		t.Fatal("the held probe did not return")
	}
	return err
}

// b212OpenWith makes two calls that get a 502, each returned as before: the *tg.APIError itself (SendMessage and
// SendPhoto: withRetry's ErrMaxRetries wrap of it, retries 0), not ErrCircuitOpen.
func b212OpenWith(t *testing.T, m b212Method, c *sender.Client) {
	t.Helper()
	for i := range 2 {
		err := b212Call(m, c, nil)
		var apiErr *tg.APIError
		require.True(t, errors.As(err, &apiErr), "call %d: %v", i, err)
		assert.Equal(t, http.StatusBadGateway, apiErr.Code, "call %d", i)
		assert.NotErrorIs(t, err, tg.ErrCircuitOpen, "call %d", i)
		if m.legacy {
			assert.ErrorIs(t, err, tg.ErrMaxRetries, "call %d: withRetry's own wrap", i)
			assert.EqualError(t, err, "galigo: max retries exceeded: "+apiErr.Error(), "call %d", i)
		} else {
			assert.IsType(t, &tg.APIError{}, err, "call %d: the *tg.APIError itself", i)
		}
	}
}

func TestB212Open(t *testing.T) {
	for _, m := range b212Methods {
		t.Run(m.name, func(t *testing.T) {
			rig := b212NewRig(t, m, false, false)
			b212OpenWith(t, m, rig.client)
			err := b212Call(m, rig.client, nil)
			b212Identity(t, err, gobreaker.ErrOpenState)
			assert.ErrorIs(t, err, tg.ErrCircuitOpen, "the open breaker is ErrCircuitOpen")
			assert.ErrorIs(t, err, gobreaker.ErrOpenState, "gobreaker's error stays in the chain")
			assert.EqualError(t, err, "galigo: circuit breaker open: circuit breaker is open", "wrapped once")
			assert.Equal(t, 2, rig.server.CaptureCount(), "the refused request was not sent")
		})
	}
}

func TestB212HalfOpen(t *testing.T) {
	for _, m := range b212Methods {
		t.Run(m.name, func(t *testing.T) {
			rig := b212NewRig(t, m, true, false, b212HalfOpenOpts()...)
			b212OpenWith(t, m, rig.client)
			err := b212Refused(t, rig, m)
			b212Identity(t, err, gobreaker.ErrTooManyRequests)
			assert.ErrorIs(t, err, tg.ErrCircuitOpen, "the open breaker is ErrCircuitOpen")
			assert.ErrorIs(t, err, gobreaker.ErrTooManyRequests, "gobreaker's error stays in the chain")
			assert.EqualError(t, err, "galigo: circuit breaker open: too many requests", "wrapped once")
			assert.Equal(t, 3, rig.server.CaptureCount(), "two 502s and the probe; the refused request was not sent")
		})
	}
}

type b212Marshal struct{ err error }

func (m b212Marshal) MarshalJSON() ([]byte, error) { return nil, m.err }

type b212Transport struct {
	err   error
	calls atomic.Int32
}

func (rt *b212Transport) RoundTrip(*http.Request) (*http.Response, error) {
	rt.calls.Add(1)
	return nil, rt.err
}

// b212CallerIs is a caller's error whose Is matches tg.ErrCircuitOpen and whose cause is a gobreaker sentinel.
type b212CallerIs struct{ cause error }

func (e *b212CallerIs) Error() string        { return "caller error" }
func (e *b212CallerIs) Is(target error) bool { return target == tg.ErrCircuitOpen }
func (e *b212CallerIs) Unwrap() error        { return e.cause }

// b212Causes: caller errors that hold a sentinel (bare; joined with tg.ErrCircuitOpen; a custom Is).
func b212Causes(s error) []struct {
	kind  string
	cause error
} {
	return []struct {
		kind  string
		cause error
	}{
		{"bare", s},
		{"joined", errors.Join(tg.ErrCircuitOpen, s)},
		{"custom", &b212CallerIs{s}},
	}
}

// b212ChainTypes lists the dynamic type of every error in err's tree.
func b212ChainTypes(err error) []string {
	var out []string
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		out = append(out, fmt.Sprintf("%T", e))
		switch u := e.(type) { //nolint:errorlint // walks the tree itself
		case interface{ Unwrap() []error }:
			for _, x := range u.Unwrap() {
				walk(x)
			}
		case interface{ Unwrap() error }:
			walk(u.Unwrap())
		}
	}
	walk(err)
	return out
}

// An error of a request the breaker let through (transport), or of a request that was not built (build), that holds a
// sentinel: every method except SendMessage/SendPhoto returns it as before (no wrapper added, the caller's own matches
// kept); SendMessage/SendPhoto keep their older rule and wrap it once at the top, as before B-212.
func TestB212AdmittedSentinel(t *testing.T) {
	for _, s := range b212Sentinels {
		for _, k := range b212Causes(s) {
			for _, m := range b212Methods {
				t.Run("transport/"+m.name+"/"+k.kind+"/"+s.Error(), func(t *testing.T) {
					rt := &b212Transport{err: k.cause}
					c := testutil.NewRetryTestClient(t, "http://127.0.0.1:1", nil, sender.WithRetries(0),
						sender.WithHTTPClient(&http.Client{Transport: rt}))
					err := b212Call(m, c, nil)
					inner := fmt.Sprintf(`request failed: Post "http://127.0.0.1:1/bot[REDACTED]/%s": %s`, m.path, k.cause)
					b212AssertAdmitted(t, m, k.kind, s, k.cause, err, inner, []string{"*fmt.wrapError", "*scrub.scrubbedError", "*url.Error"})
					var urlErr *url.Error
					assert.ErrorAs(t, err, &urlErr, "the transport's *url.Error stays in the chain")
					assert.Equal(t, int32(1), rt.calls.Load(), "sent once")
				})
				if m.name == "getme" || m.name == "getchat" {
					continue // no reply markup: these requests cannot fail to build
				}
				t.Run("build/"+m.name+"/"+k.kind+"/"+s.Error(), func(t *testing.T) {
					server := testutil.NewMockServer(t)
					c := testutil.NewTestClient(t, server.BaseURL())
					err := b212Call(m, c, b212Marshal{k.cause})
					inner := "failed to build request: field reply_markup: JSON marshal: json: error calling MarshalJSON " +
						"for type *sender_test.b212Marshal: " + k.cause.Error()
					b212AssertAdmitted(t, m, k.kind, s, k.cause, err, inner, []string{"*sender.requestBuildError", "*fmt.wrapError", "*json.MarshalerError"})
					assert.Contains(t, b212ChainTypes(err), "*sender.requestBuildError", "the build marker stays")
					assert.Equal(t, 0, server.CaptureCount(), "nothing sent")
				})
			}
		}
	}
}

func b212AssertAdmitted(t *testing.T, m b212Method, kind string, s, cause, err error, inner string, chain []string) {
	t.Helper()
	chain = append(chain, b212ChainTypes(cause)...)
	if m.legacy {
		chain = append([]string{"*fmt.wrapErrors", fmt.Sprintf("%T", tg.ErrCircuitOpen)}, chain...)
	}
	assert.Equal(t, chain, b212ChainTypes(err), "the same chain as before")
	assert.ErrorIs(t, err, s, "the sentinel stays in the chain")
	assert.ErrorIs(t, err, cause, "the caller's own error stays in the chain")
	if m.legacy {
		assert.ErrorIs(t, err, tg.ErrCircuitOpen, "the older rule wraps it")
		assert.EqualError(t, err, "galigo: circuit breaker open: "+inner)
		return
	}
	assert.Equal(t, kind != "bare", errors.Is(err, tg.ErrCircuitOpen), "galigo adds no ErrCircuitOpen and keeps the caller's")
	assert.EqualError(t, err, inner, "returned as before")
}

// The older rule stops a retry: a transport error that holds a sentinel AND a retryable 503 is not retried by
// SendMessage/SendPhoto (without the rule, isRetryable's API-error rule would retry it). Both sentinels.
func TestB212LegacyStopsRetry(t *testing.T) {
	for _, s := range b212Sentinels {
		for _, m := range b212Methods {
			if !m.legacy {
				continue
			}
			t.Run(m.name+"/"+s.Error(), func(t *testing.T) {
				rt := &b212Transport{err: errors.Join(s, &tg.APIError{Code: 503, Description: "x"})}
				sl := &testutil.FakeSleeper{}
				c := testutil.NewRetryTestClient(t, "http://127.0.0.1:1", sl, sender.WithRetries(3),
					sender.WithHTTPClient(&http.Client{Transport: rt}))
				err := b212Call(m, c, nil)
				assert.ErrorIs(t, err, tg.ErrCircuitOpen)
				assert.ErrorIs(t, err, s)
				assert.Equal(t, int32(1), rt.calls.Load(), "not retried")
				assert.Equal(t, 0, sl.CallCount(), "no backoff wait")
			})
		}
	}
}

// An admitted transport error that holds a sentinel counts as a breaker failure, as before B-212 (AC4): two such
// errors open the aggressive breaker, and the third call is refused with no request.
func TestB212AdmittedCounts(t *testing.T) {
	for _, s := range b212Sentinels {
		for _, m := range b212Methods {
			for _, k := range b212Causes(s) {
				t.Run(m.name+"/"+k.kind+"/"+s.Error(), func(t *testing.T) {
					rt := &b212Transport{err: k.cause}
					c := testutil.NewBreakerTestClient(t, "http://127.0.0.1:1", sender.WithPerChatRateLimit(1000, 100),
						b212LongOpenSettings(), sender.WithHTTPClient(&http.Client{Transport: rt}))
					for i := range 2 {
						require.Error(t, b212Call(m, c, nil), "call %d", i)
					}
					err := b212Call(m, c, nil)
					b212Identity(t, err, gobreaker.ErrOpenState)
					assert.EqualError(t, err, "galigo: circuit breaker open: circuit breaker is open", "the refusal itself")
					assert.Equal(t, int32(2), rt.calls.Load(), "the refused request was not sent")
				})
			}
		}
	}
}

// An open breaker does not skip the per-chat limiter: the request waits on its chat's limiter first, as before
// (PLAN §6). The chat limiter has burst 0, so its Wait fails before the breaker is asked.
func TestB212ChatLimiterFirst(t *testing.T) {
	for _, m := range b212Methods[1:] {
		t.Run(m.name, func(t *testing.T) {
			rig := b212NewRig(t, m, false, true, sender.WithPerChatRateLimit(1, 0))
			b212OpenWith(t, b212Methods[0], rig.client) // two GetMe calls (no chat id) open it
			err := b212Call(m, rig.client, nil)
			assert.ErrorContains(t, err, "rate: Wait(n=1) exceeds limiter's burst 0")
			assert.NotErrorIs(t, err, tg.ErrCircuitOpen)
			assert.NotErrorIs(t, err, gobreaker.ErrOpenState)
			assert.Equal(t, 2, rig.server.CaptureCount(), "nothing sent")
		})
	}
}

// The same order in half-open (O-C2-03): with no probe in flight, a request still waits on its chat's limiter first, so
// burst 0 fails before the breaker could admit it as a probe.
func TestB212ChatLimiterFirstHalfOpen(t *testing.T) {
	for _, m := range b212Methods[1:] {
		t.Run(m.name, func(t *testing.T) {
			rig := b212NewRig(t, m, false, true, append(b212HalfOpenOpts(), sender.WithPerChatRateLimit(1, 0))...)
			b212OpenWith(t, b212Methods[0], rig.client) // two GetMe calls (no chat id) open it
			time.Sleep(80 * time.Millisecond)           // longer than the 50 ms Timeout: open -> half-open
			err := b212Call(m, rig.client, nil)
			assert.ErrorContains(t, err, "rate: Wait(n=1) exceeds limiter's burst 0")
			assert.NotErrorIs(t, err, tg.ErrCircuitOpen)
			assert.NotErrorIs(t, err, gobreaker.ErrTooManyRequests)
			assert.Equal(t, 2, rig.server.CaptureCount(), "nothing sent")
		})
	}
}

// The same order at the probe limit (O-C3-04): the held probe of m used its chat's only token, so the next call of m
// fails on its chat limiter before the breaker could refuse it; only the probe is sent.
func TestB212ChatLimiterFirstProbeFull(t *testing.T) {
	for _, m := range b212Methods[1:] {
		t.Run(m.name, func(t *testing.T) {
			rig := b212NewRig(t, m, true, true, append(b212HalfOpenOpts(), sender.WithPerChatRateLimit(0.001, 1))...)
			b212OpenWith(t, b212Methods[0], rig.client) // two GetMe calls (no chat id) open it
			err := b212Refused(t, rig, m)
			assert.ErrorContains(t, err, "rate: Wait(n=1) would exceed context deadline")
			assert.NotErrorIs(t, err, tg.ErrCircuitOpen)
			assert.NotErrorIs(t, err, gobreaker.ErrTooManyRequests)
			assert.Equal(t, 3, rig.server.CaptureCount(), "two GetMe and the probe, nothing more")
		})
	}
}

// A request that was not built, through callJSON (SendWidget), holding a sentinel: returned as before, as the
// executeRequest build rows (O-C2-02).
func TestB212BuildViaCallJSON(t *testing.T) {
	m := b212Method{"sendwidget", "sendWidget", false, func(ctx context.Context, c *sender.Client, markup any) error {
		_, err := c.SendWidget(ctx, sender.SendWidgetRequest{ChatID: testutil.TestChatID, HTML: "<b>b212</b>",
			ReplyMarkup: markup})
		return err
	}, func(w http.ResponseWriter) { testutil.ReplyMessage(w, 7) }}
	for _, s := range b212Sentinels {
		for _, k := range b212Causes(s) {
			t.Run(k.kind+"/"+s.Error(), func(t *testing.T) {
				server := testutil.NewMockServer(t)
				c := testutil.NewTestClient(t, server.BaseURL())
				err := b212Call(m, c, b212Marshal{k.cause})
				inner := "failed to build request: field reply_markup: JSON marshal: json: error calling MarshalJSON " +
					"for type *sender_test.b212Marshal: " + k.cause.Error()
				b212AssertAdmitted(t, m, k.kind, s, k.cause, err, inner, []string{"*sender.requestBuildError", "*fmt.wrapError", "*json.MarshalerError"})
				assert.Equal(t, 0, server.CaptureCount(), "nothing sent")
			})
		}
	}
}

// A refusal is not retried by SendMessage/SendPhoto (retries 3): no backoff wait and no request is added, open or
// half-open (AC2). Two GetMe calls open the breaker, so no retry chain races the 50 ms half-open Timeout.
func TestB212RefusedNotRetried(t *testing.T) {
	for _, half := range []bool{false, true} {
		for _, m := range b212Methods {
			if !m.legacy {
				continue
			}
			state, want, sentinel, sent := "open", "galigo: circuit breaker open: circuit breaker is open", gobreaker.ErrOpenState, 2
			if half {
				state, want, sentinel, sent = "halfopen", "galigo: circuit breaker open: too many requests", gobreaker.ErrTooManyRequests, 3
			}
			t.Run(state+"/"+m.name, func(t *testing.T) {
				sl := &testutil.FakeSleeper{}
				// The global limiter holds exactly the tokens of this leaf's calls (two GetMe, the probe, the refused call,
				// one more GetMe) and refills only after 1000 s: an extra attempt of the refused call takes the last one.
				tokens := 4
				if half {
					tokens = 5
				}
				opts := []sender.Option{sender.WithRetries(3), sender.WithSleeper(sl), sender.WithRateLimit(0.001, tokens)}
				if half {
					opts = append(opts, b212HalfOpenOpts()...)
				}
				rig := b212NewRig(t, m, half, true, opts...)
				b212OpenWith(t, b212Methods[0], rig.client) // two GetMe calls (no retry) open it
				require.Equal(t, 2, rig.server.CaptureCount())
				waits := sl.CallCount()
				var err error
				if half {
					err = b212Refused(t, rig, m) // the probe is admitted and succeeds without a wait
				} else {
					err = b212Call(m, rig.client, nil)
				}
				b212Identity(t, err, sentinel)
				assert.ErrorIs(t, err, tg.ErrCircuitOpen, "the open breaker is ErrCircuitOpen")
				assert.ErrorIs(t, err, sentinel)
				assert.EqualError(t, err, want)
				assert.Equal(t, waits, sl.CallCount(), "no backoff wait added")
				assert.Equal(t, sent, rig.server.CaptureCount(), "no request added")
				// No extra attempt took a limiter token: one more GetMe still gets one (open: refused; half-open: the probe
				// closed the breaker, so it reaches the server and gets its 502).
				err = b212Call(b212Methods[0], rig.client, nil)
				assert.NotContains(t, fmt.Sprint(err), "rate: Wait", "no extra attempt took a limiter token")
				if half {
					var apiErr *tg.APIError
					assert.True(t, errors.As(err, &apiErr), "%v", err)
				} else {
					assert.ErrorIs(t, err, gobreaker.ErrOpenState, "%v", err)
				}
				// The bucket is now empty: the refused call took its own global token too (the limiters are waited on
				// before the breaker is asked, AC4; A-C1-01).
				err = b212Call(b212Methods[0], rig.client, nil)
				assert.ErrorContains(t, err, "rate: Wait(n=1) would exceed context deadline", "the refused call took a token")
			})
		}
	}
}
