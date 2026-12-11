package sender

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sony/gobreaker/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-194 (owner decision D-011): galigo's own transport timeouts are breaker failures; the end of the caller's own
// context (cancel or deadline, with or without a cause) is not counted (gobreaker exclusion). These tests read the
// breaker's own counts and state (an internal test: package testutil imports sender). They use only names that exist
// before B-194, so they build on the baseline. The rows and the mutants each row kills are in the B-194 test plan.

const b194Token = "123456789:b194-fake-token"

const (
	b194SiteDo   = "request failed: "
	b194SiteRead = "failed to read response: "
	b194Wait     = 5 * time.Second
)

var (
	b194X = gobreaker.Counts{Requests: 1, TotalExclusions: 1}
	b194F = gobreaker.Counts{Requests: 1, TotalFailures: 1, ConsecutiveFailures: 1}
	b194S = gobreaker.Counts{Requests: 1, TotalSuccesses: 1, ConsecutiveSuccesses: 1}
)

// b194NeverTrip counts every request and never opens, so one call's counts can be read from the breaker.
func b194NeverTrip() CircuitBreakerSettings {
	return CircuitBreakerSettings{MaxRequests: 1, Timeout: time.Hour,
		ReadyToTrip: func(gobreaker.Counts) bool { return false }}
}

// b194New builds a client with one of the two constructors, a high rate limit and no retries. hc nil keeps the
// constructor's own HTTP client; timeout > 0 sets Config.RequestTimeout (NewFromConfig) or is ignored (New).
func b194New(t *testing.T, ctor, base string, hc *http.Client, cb CircuitBreakerSettings, timeout time.Duration,
	opts ...Option) *Client {
	t.Helper()
	var c *Client
	var err error
	if hc != nil {
		opts = append([]Option{WithHTTPClient(hc)}, opts...)
	}
	opts = append([]Option{WithCircuitBreakerSettings(cb)}, opts...)
	if ctor == "new" {
		opts = append([]Option{WithBaseURL(base), WithRetries(0), WithRateLimit(1000, 100),
			WithPerChatRateLimit(1000, 100)}, opts...)
		c, err = New(b194Token, opts...)
	} else {
		cfg := DefaultConfig()
		cfg.Token = tg.SecretToken(b194Token)
		cfg.BaseURL = base
		cfg.MaxRetries = 0
		cfg.GlobalRPS, cfg.GlobalBurst = 1000, 100
		cfg.PerChatRPS, cfg.PerChatBurst = 1000, 100
		if timeout > 0 {
			cfg.RequestTimeout = timeout
		}
		c, err = NewFromConfig(cfg, opts...)
	}
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// b194Srv is a test server whose handler first reads the whole request body (Go starts its disconnect read only after
// that, net/http/server.go:2144-2151), then runs the row's step.
type b194Srv struct {
	srv     *httptest.Server
	entered chan struct{}
	release chan struct{}
	hits    atomic.Int32
	proto   atomic.Int64
	step    func(w http.ResponseWriter, r *http.Request, s *b194Srv)
}

// newB194Srv starts a plain HTTP server (tlsOn false) or a TLS one (HTTP/2 when h2). release is closed by a cleanup
// that runs before the server's Close, so no handler can block teardown.
func newB194Srv(t *testing.T, tlsOn, h2 bool, step func(w http.ResponseWriter, r *http.Request, s *b194Srv)) *b194Srv {
	t.Helper()
	s := &b194Srv{entered: make(chan struct{}, 16), release: make(chan struct{}), step: step}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		s.hits.Add(1)
		s.proto.Store(int64(r.ProtoMajor))
		s.step(w, r, s)
	}))
	if tlsOn {
		s.srv.EnableHTTP2 = h2
		s.srv.StartTLS()
	} else {
		s.srv.Start()
	}
	t.Cleanup(s.srv.Close)
	t.Cleanup(func() { close(s.release) })
	return s
}

// client returns an HTTP client for a TLS server: its transport is the server's own, cloned, with HTTP/2 allowed as in
// galigo's own transport (sender/client.go:213-217), and the response-header timeout hdr (0: none).
func (s *b194Srv) client(wrap func(http.RoundTripper) http.RoundTripper, hdr time.Duration) *http.Client {
	tr := s.srv.Client().Transport.(*http.Transport).Clone()
	tr.ForceAttemptHTTP2 = true
	tr.ResponseHeaderTimeout = hdr
	var rt http.RoundTripper = tr
	if wrap != nil {
		rt = wrap(tr)
	}
	return &http.Client{Transport: rt}
}

func (s *b194Srv) signal() {
	select {
	case s.entered <- struct{}{}:
	default:
	}
}

// wait blocks until the test ends. It does not end when the client goes away: a TLS client that closes the
// connection first sends close_notify, and a handler that then returned would end its reply cleanly; the client could
// read that clean end before its socket closes and see EOF in place of its own context error.
func (s *b194Srv) wait(*http.Request) {
	<-s.release
}

func b194Reply(code int) func(http.ResponseWriter, *http.Request, *b194Srv) {
	return func(w http.ResponseWriter, _ *http.Request, _ *b194Srv) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(b194ReplyBody(code)))
	}
}

func b194ReplyBody(code int) string {
	if code == 200 {
		return `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"b"}}`
	}
	return fmt.Sprintf(`{"ok":false,"error_code":%d,"description":"b194 %d"}`, code, code)
}

func b194Stall(_ http.ResponseWriter, r *http.Request, s *b194Srv) {
	s.signal()
	s.wait(r)
}

func b194HeadersThenStall(w http.ResponseWriter, r *http.Request, s *b194Srv) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("{"))
	w.(http.Flusher).Flush()
	s.signal()
	s.wait(r)
}

// b194RT is a RoundTripper made of a function.
type b194RT func(*http.Request) (*http.Response, error)

func (f b194RT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func b194Resp(r *http.Request, body io.ReadCloser) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: body, Request: r}
}

// b194FirstRead wraps a response body: its first Read calls end, then reads on.
type b194FirstRead struct {
	io.ReadCloser
	once sync.Once
	end  func()
}

func (b *b194FirstRead) Read(p []byte) (int, error) {
	b.once.Do(b.end)
	return b.ReadCloser.Read(p)
}

// b194ReadEnd wraps a transport so that the first Read of the response body calls end (a read-site caller end).
func b194ReadEnd(end func()) func(http.RoundTripper) http.RoundTripper {
	return func(base http.RoundTripper) http.RoundTripper {
		return b194RT(func(r *http.Request) (*http.Response, error) {
			resp, err := base.RoundTrip(r)
			if err == nil {
				resp.Body = &b194FirstRead{ReadCloser: resp.Body, end: end}
			}
			return resp, err
		})
	}
}

// b194OnErr wraps a transport so that hook runs after the real transport returned an error, before it is passed on.
func b194OnErr(hook func(error)) func(http.RoundTripper) http.RoundTripper {
	return func(base http.RoundTripper) http.RoundTripper {
		return b194RT(func(r *http.Request) (*http.Response, error) {
			resp, err := base.RoundTrip(r)
			if err != nil {
				hook(err)
			}
			return resp, err
		})
	}
}

// b194CancelOnEOF returns all of body, then, when the reader reaches io.EOF, calls end and returns io.EOF.
type b194CancelOnEOF struct {
	r   io.Reader
	end func()
}

func (b *b194CancelOnEOF) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if errors.Is(err, io.EOF) {
		b.end()
	}
	return n, err
}

func (b *b194CancelOnEOF) Close() error { return nil }

// b194SizeBody streams n zero bytes and calls end when it returns the last one.
type b194SizeBody struct {
	n   int64
	end func()
}

func (b *b194SizeBody) Read(p []byte) (int, error) {
	if b.n <= 0 {
		return 0, io.EOF
	}
	k := int64(len(p))
	if k > b.n {
		k = b.n
	}
	clear(p[:k])
	b.n -= k
	if b.n == 0 {
		b.end()
	}
	return int(k), nil
}

func (b *b194SizeBody) Close() error { return nil }

// b194ErrBody's Read returns err; its Close calls onClose (if set).
type b194ErrBody struct {
	err     error
	onClose func()
}

func (b *b194ErrBody) Read([]byte) (int, error) { return 0, b.err }
func (b *b194ErrBody) Close() error {
	if b.onClose != nil {
		b.onClose()
	}
	return nil
}

// b194Uncomparable is an error value whose type is comparable but whose value is not (an interface field that holds
// a slice): == between two of them panics.
type b194Uncomparable struct{ v any }

func (b194Uncomparable) Error() string { return "b194 uncomparable cause" }

// b194DialTimeout is a dial timeout shape: Timeout() is true and it matches context.DeadlineExceeded.
type b194DialTimeout struct{}

func (b194DialTimeout) Error() string   { return "i/o timeout" }
func (b194DialTimeout) Timeout() bool   { return true }
func (b194DialTimeout) Temporary() bool { return true }
func (b194DialTimeout) Is(target error) bool {
	return target == context.DeadlineExceeded //nolint:errorlint // the sentinel itself
}

// b194TLSTimeout is a TLS handshake (or HTTP/2 header) timeout shape: Timeout() is true, no context match.
type b194TLSTimeout struct{}

func (b194TLSTimeout) Error() string   { return "net/http: TLS handshake timeout" }
func (b194TLSTimeout) Timeout() bool   { return true }
func (b194TLSTimeout) Temporary() bool { return true }

// b194SelfCause is an I/O error whose Error() cancels the caller with itself as the cause.
type b194SelfCause struct{ cancel context.CancelCauseFunc }

func (e *b194SelfCause) Error() string {
	e.cancel(e)
	return "b194 self-cause error"
}

// b194Call runs GetMe and turns a panic into a test error.
func b194Call(t *testing.T, c *Client, ctx context.Context) (err error) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("GetMe panicked: %v", p)
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	_, err = c.GetMe(ctx)
	return err
}

// b194Async runs call in a goroutine; at waits for the server's entered signal (or the call's early return) and then
// runs end. It returns the call's error.
func b194Async(t *testing.T, s *b194Srv, end func(), call func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- call() }()
	if end != nil {
		select {
		case <-s.entered:
			end()
		case err := <-done:
			t.Fatalf("the call returned before the server was entered: %v", err)
		case <-time.After(b194Wait):
			t.Fatal("the server was not entered")
		}
	}
	select {
	case err := <-done:
		return err
	case <-time.After(b194Wait):
		t.Fatal("the call did not return")
		return nil
	}
}

func b194Site(t *testing.T, err error, site string) {
	t.Helper()
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), site), "want site %q, got %v", site, err)
}

func b194Proto(t *testing.T, s *b194Srv, h2 bool) {
	t.Helper()
	want := int64(1)
	if h2 {
		want = 2
	}
	assert.Equal(t, want, s.proto.Load(), "negotiated protocol")
}

// --- Live caller context (L rows) ---

func TestB194LiveRequestTimeout(t *testing.T) {
	// L1, L2: galigo's RequestTimeout (http.Client.Timeout) on a plain HTTP server, at the Do and the read site.
	for _, row := range []struct {
		name string
		step func(http.ResponseWriter, *http.Request, *b194Srv)
		site string
	}{{"do", b194Stall, b194SiteDo}, {"read", b194HeadersThenStall, b194SiteRead}} {
		t.Run(row.name, func(t *testing.T) {
			s := newB194Srv(t, false, false, row.step)
			c := b194New(t, "config", s.srv.URL, nil, b194NeverTrip(), 300*time.Millisecond)
			err := b194Call(t, c, context.Background())
			b194Site(t, err, row.site)
			var ne net.Error
			require.ErrorAs(t, err, &ne)
			assert.True(t, ne.Timeout())
			assert.Contains(t, err.Error(), "Client.Timeout")
			assert.Equal(t, int32(1), s.hits.Load())
			assert.Equal(t, b194F, c.breaker.Counts(), "galigo's own timeout is a failure")
		})
	}
}

func TestB194LiveHeaderTimeout(t *testing.T) {
	// L3: the HTTP/1.1 response-header timeout.
	s := newB194Srv(t, true, false, b194Stall)
	hc := s.client(nil, 300*time.Millisecond)
	c := b194New(t, "new", s.srv.URL, hc, b194NeverTrip(), 0)
	err := b194Call(t, c, context.Background())
	b194Site(t, err, b194SiteDo)
	assert.Contains(t, err.Error(), "timeout awaiting response headers")
	assert.Equal(t, b194F, c.breaker.Counts())
}

func TestB194LiveShapes(t *testing.T) {
	// L4-L9: error shapes from a fake transport while the caller's context is live.
	api403 := &tg.APIError{Code: 403, Description: "Forbidden"}
	rows := []struct {
		name string
		rt   b194RT
		site string
		want gobreaker.Counts
	}{
		{"L4-dial-timeout", func(*http.Request) (*http.Response, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: b194DialTimeout{}}
		}, b194SiteDo, b194F},
		{"L5-context-shaped-body", func(r *http.Request) (*http.Response, error) {
			return b194Resp(r, &b194ErrBody{err: context.Canceled}), nil
		}, b194SiteRead, b194F},
		{"L6-tls-timeout-shape", func(*http.Request) (*http.Response, error) {
			return nil, b194TLSTimeout{}
		}, b194SiteDo, b194F},
		{"L9-io-error-holding-api-403", func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("x: %w", api403)
		}, b194SiteDo, b194S},
	}
	var tlsShape net.Error = b194TLSTimeout{}
	require.True(t, tlsShape.Timeout())
	require.NotErrorIs(t, tlsShape, context.DeadlineExceeded, "L6's shape does not match a context error")
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			c := b194New(t, "new", "http://b194.invalid", &http.Client{Transport: row.rt}, b194NeverTrip(), 0)
			err := b194Call(t, c, context.Background())
			b194Site(t, err, row.site)
			assert.Equal(t, row.want, c.breaker.Counts())
		})
	}
}

func TestB194LiveAPIReply(t *testing.T) {
	// L7, L8: a decoded API reply keeps the 4xx rule.
	for _, row := range []struct {
		code int
		want gobreaker.Counts
	}{{403, b194S}, {502, b194F}} {
		t.Run(fmt.Sprint(row.code), func(t *testing.T) {
			s := newB194Srv(t, false, false, b194Reply(row.code))
			c := b194New(t, "new", s.srv.URL, nil, b194NeverTrip(), 0)
			err := b194Call(t, c, context.Background())
			var apiErr *tg.APIError
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, row.code, apiErr.Code)
			assert.Equal(t, row.want, c.breaker.Counts())
		})
	}
}

// --- Caller's context ended (C rows) ---

// b194End is one way the caller's context ends: make returns the context, the function that ends it (nil for a
// deadline, which ends by itself), and the cause the HTTP/1.1 error holds.
type b194End struct {
	name     string
	make     func() (context.Context, func(), func())
	wantH1   gobreaker.Counts
	wantH2   gobreaker.Counts
	deadline bool
}

var (
	errB194Custom = errors.New("b194 custom cause")
	b194API403    = &tg.APIError{Code: 403, Description: "Forbidden"}
	b194API502    = &tg.APIError{Code: 502, Description: "Bad Gateway"}
)

func b194CancelCause(cause error) func() (context.Context, func(), func()) {
	return func() (context.Context, func(), func()) {
		ctx, f := context.WithCancelCause(context.Background())
		return ctx, func() { f(cause) }, func() { f(nil) }
	}
}

func b194DeadlineCause(cause error) func() (context.Context, func(), func()) {
	return func() (context.Context, func(), func()) {
		var ctx context.Context
		var f context.CancelFunc
		if cause == nil {
			ctx, f = context.WithDeadline(context.Background(), time.Now().Add(time.Second))
		} else {
			ctx, f = context.WithDeadlineCause(context.Background(), time.Now().Add(time.Second), cause)
		}
		return ctx, nil, f
	}
}

func b194Ends() []b194End {
	return []b194End{
		{name: "C1-cancel", make: func() (context.Context, func(), func()) {
			ctx, f := context.WithCancel(context.Background())
			return ctx, f, f
		}, wantH1: b194X, wantH2: b194X},
		{name: "C2-deadline", make: b194DeadlineCause(nil), wantH1: b194X, wantH2: b194X, deadline: true},
		{name: "C3-cancel-cause", make: b194CancelCause(errB194Custom), wantH1: b194X, wantH2: b194X},
		{name: "C4-deadline-cause", make: b194DeadlineCause(errB194Custom), wantH1: b194X, wantH2: b194X, deadline: true},
		{name: "C5-cancel-cause-api403", make: b194CancelCause(b194API403), wantH1: b194X, wantH2: b194X},
		{name: "C6-cancel-cause-api502", make: b194CancelCause(b194API502), wantH1: b194X, wantH2: b194X},
		{name: "C7-cancel-cause-deadline", make: b194CancelCause(context.DeadlineExceeded), wantH1: b194X, wantH2: b194X},
		{name: "C8-deadline-cause-canceled", make: b194DeadlineCause(context.Canceled), wantH1: b194X, wantH2: b194X,
			deadline: true},
		// C9: on HTTP/1.1 the error holds the cause, which cannot be compared: a stated limit, a failure.
		{name: "C9-cancel-cause-uncomparable", make: b194CancelCause(b194Uncomparable{v: []string{"x"}}),
			wantH1: b194F, wantH2: b194X},
	}
}

// b194RunEnd runs one caller-end row on a TLS server at one site and returns the client and the error.
func b194RunEnd(t *testing.T, ctor string, h2 bool, site string, e b194End,
	call func(c *Client, ctx context.Context) error) (*Client, error) {
	t.Helper()
	step := b194Stall
	if site == b194SiteRead {
		step = b194HeadersThenStall
	}
	s := newB194Srv(t, true, h2, step)
	ctx, end, cleanup := e.make()
	t.Cleanup(cleanup)
	var wrap func(http.RoundTripper) http.RoundTripper
	asyncEnd := end
	if site == b194SiteRead && end != nil {
		wrap = b194ReadEnd(end)
		asyncEnd = nil
	}
	if e.deadline {
		asyncEnd = nil
	}
	hc := s.client(wrap, 0)
	if ctor == "config" {
		// The production shape (c1: A-C1-02): with Client.Timeout set, net/http gives the request its own child
		// context (net/http/client.go:365-374), so the transport's error comes from that child, not from ctx.
		hc.Timeout = 5 * time.Second
	}
	c := b194New(t, ctor, s.srv.URL, hc, b194NeverTrip(), 0)
	if asyncEnd == nil && site == b194SiteDo && !e.deadline {
		t.Fatal("a Do-site row needs an end")
	}
	err := b194Async(t, s, asyncEnd, func() error { return call(c, ctx) })
	b194Site(t, err, site)
	assert.Equal(t, int32(1), s.hits.Load(), "the server was entered")
	b194Proto(t, s, h2)
	require.Error(t, ctx.Err(), "the caller's context ended")
	return c, err
}

func TestB194CallerEnded(t *testing.T) {
	for _, e := range b194Ends() {
		for _, h2 := range []bool{false, true} {
			for _, site := range []string{b194SiteDo, b194SiteRead} {
				name := fmt.Sprintf("%s/h%d/%s", e.name, map[bool]int{false: 1, true: 2}[h2], strings.TrimSuffix(site, ": "))
				t.Run(name, func(t *testing.T) {
					var panicked any
					c, _ := b194RunEnd(t, "new", h2, site, e, func(c *Client, ctx context.Context) (err error) {
						defer func() {
							if p := recover(); p != nil {
								panicked = p
								err = fmt.Errorf("%s panic: %v", site, p)
							}
						}()
						_, err = c.GetMe(ctx)
						return err
					})
					assert.Nil(t, panicked, "no panic")
					want := e.wantH1
					if h2 {
						want = e.wantH2
					}
					assert.Equal(t, want, c.breaker.Counts())
				})
			}
		}
	}
}

// --- Order and site (D rows) ---

func TestB194DecodedReplyThenEnd(t *testing.T) {
	// D1: the whole reply was read; the caller ends at EOF; the decoded API error keeps the 4xx rule.
	for _, row := range []struct {
		code int
		want gobreaker.Counts
	}{{403, b194S}, {502, b194F}} {
		t.Run(fmt.Sprint(row.code), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rt := b194RT(func(r *http.Request) (*http.Response, error) {
				return b194Resp(r, &b194CancelOnEOF{r: strings.NewReader(b194ReplyBody(row.code)), end: cancel}), nil
			})
			c := b194New(t, "new", "http://b194.invalid", &http.Client{Transport: rt}, b194NeverTrip(), 0)
			err := b194Call(t, c, ctx)
			var apiErr *tg.APIError
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, row.code, apiErr.Code)
			require.Error(t, ctx.Err())
			assert.Equal(t, row.want, c.breaker.Counts())
		})
	}
}

func TestB194SizeAndDecodeAfterEnd(t *testing.T) {
	t.Run("D2-size", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		rt := b194RT(func(r *http.Request) (*http.Response, error) {
			return b194Resp(r, &b194SizeBody{n: maxResponseSize + 1, end: func() { cancel(ErrResponseTooLarge) }}), nil
		})
		c := b194New(t, "new", "http://b194.invalid", &http.Client{Transport: rt}, b194NeverTrip(), 0)
		err := b194Call(t, c, ctx)
		require.ErrorIs(t, err, ErrResponseTooLarge)
		require.Error(t, ctx.Err())
		assert.Equal(t, b194F, c.breaker.Counts(), "the size error is a failure, also after the caller ended")
	})
	t.Run("D3-decode", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rt := b194RT(func(r *http.Request) (*http.Response, error) {
			return b194Resp(r, &b194CancelOnEOF{r: strings.NewReader("{x"), end: cancel}), nil
		})
		c := b194New(t, "new", "http://b194.invalid", &http.Client{Transport: rt}, b194NeverTrip(), 0)
		err := b194Call(t, c, ctx)
		b194Site(t, err, "failed to parse response: ")
		require.Error(t, ctx.Err())
		assert.Equal(t, b194F, c.breaker.Counts(), "the decode error is a failure, also after the caller ended")
	})
}

func TestB194LateEnd(t *testing.T) {
	// D4: the body read fails while the caller is live; the caller ends (with that error as the cause) only in
	// Body.Close, after doRequest made its error.
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	eX := errors.New("b194 read error")
	rt := b194RT(func(r *http.Request) (*http.Response, error) {
		return b194Resp(r, &b194ErrBody{err: eX, onClose: func() { cancel(eX) }}), nil
	})
	c := b194New(t, "new", "http://b194.invalid", &http.Client{Transport: rt}, b194NeverTrip(), 0)
	err := b194Call(t, c, ctx)
	b194Site(t, err, b194SiteRead)
	require.Error(t, ctx.Err(), "Close ended the caller")
	assert.Equal(t, b194F, c.breaker.Counts())
}

func TestB194SampleBeforeFormat(t *testing.T) {
	// D5: the I/O error cancels the caller (with itself as the cause) when its text is made; the caller was live when
	// the error was returned. At the Do site and at the read site.
	for _, site := range []string{b194SiteDo, b194SiteRead} {
		t.Run(strings.TrimSuffix(site, ": "), func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			var liveAtReturn atomic.Bool
			eSelf := &b194SelfCause{cancel: cancel}
			rt := b194RT(func(r *http.Request) (*http.Response, error) {
				if site == b194SiteDo {
					liveAtReturn.Store(ctx.Err() == nil)
					return nil, eSelf
				}
				return b194Resp(r, &b194LiveErrBody{err: eSelf, ctx: ctx, live: &liveAtReturn}), nil
			})
			c := b194New(t, "new", "http://b194.invalid", &http.Client{Transport: rt}, b194NeverTrip(), 0)
			err := b194Call(t, c, ctx)
			b194Site(t, err, site)
			assert.True(t, liveAtReturn.Load(), "the caller was live when the error was returned")
			require.Error(t, ctx.Err(), "making the error text ended the caller")
			assert.Equal(t, b194F, c.breaker.Counts())
		})
	}
}

// b194LiveErrBody's Read records whether ctx is live, then returns err.
type b194LiveErrBody struct {
	err  error
	ctx  context.Context
	live *atomic.Bool
}

func (b *b194LiveErrBody) Read([]byte) (int, error) {
	b.live.Store(b.ctx.Err() == nil)
	return 0, b.err
}

func (b *b194LiveErrBody) Close() error { return nil }

func TestB194TimeoutThenEnd(t *testing.T) {
	// D6: galigo's response-header timeout fires first; then the caller cancels with the cause DeadlineExceeded.
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("D6/h%d", map[bool]int{false: 1, true: 2}[h2]), func(t *testing.T) {
			s := newB194Srv(t, true, h2, b194Stall)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			var liveAtTimeout atomic.Bool
			hc := s.client(b194OnErr(func(error) {
				liveAtTimeout.Store(ctx.Err() == nil)
				cancel(context.DeadlineExceeded)
			}), 300*time.Millisecond)
			c := b194New(t, "new", s.srv.URL, hc, b194NeverTrip(), 0)
			err := b194Call(t, c, ctx)
			b194Site(t, err, b194SiteDo)
			assert.Contains(t, err.Error(), "timeout awaiting response headers")
			b194Proto(t, s, h2)
			assert.True(t, liveAtTimeout.Load(), "the caller was live when galigo's timeout fired")
			assert.Equal(t, b194F, c.breaker.Counts())
		})
	}
	t.Run("D7", func(t *testing.T) {
		// galigo's Client.Timeout fires first; the transport sees it while the caller is live, then the caller is
		// cancelled with another cause.
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		var liveAtTimer atomic.Bool
		w := b194RT(func(r *http.Request) (*http.Response, error) {
			// Only r.Cancel: for a RoundTripper that is not *http.Transport the client also puts its deadline on the
			// request context, which can fire just before the client records the timeout (go1.27.5
			// net/http/client.go:378-421); the client closes r.Cancel only after it recorded it.
			select {
			case <-r.Cancel: //nolint:staticcheck // the client's own timer closes it for a non-Transport RoundTripper
			case <-time.After(b194Wait):
				return nil, errors.New("b194: the client timer did not fire")
			}
			liveAtTimer.Store(ctx.Err() == nil)
			cancel(errors.New("b194 other cause"))
			return nil, errors.New("aborted")
		})
		c := b194New(t, "new", "http://b194.invalid", &http.Client{Transport: w, Timeout: 300 * time.Millisecond},
			b194NeverTrip(), 0)
		err := b194Call(t, c, ctx)
		b194Site(t, err, b194SiteDo)
		assert.Contains(t, err.Error(), "Client.Timeout")
		assert.True(t, liveAtTimer.Load(), "the caller was live when galigo's timer fired")
		assert.Equal(t, b194F, c.breaker.Counts())
	})
	t.Run("D8", func(t *testing.T) {
		// Stated limit (c): the caller's cause is Go's own header-timeout error value from an earlier request, so a
		// later galigo header timeout is excluded. The row pins that behaviour.
		s := newB194Srv(t, true, false, b194Stall)
		var first atomic.Pointer[error]
		capture := s.client(b194OnErr(func(err error) { first.Store(&err) }), 300*time.Millisecond)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, s.srv.URL, strings.NewReader("{}"))
		require.NoError(t, err)
		resp, err := capture.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		require.Error(t, err)
		require.NotNil(t, first.Load())
		raw := *first.Load()
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		hc := s.client(b194OnErr(func(error) { cancel(raw) }), 300*time.Millisecond)
		c := b194New(t, "new", s.srv.URL, hc, b194NeverTrip(), 0)
		err = b194Call(t, c, ctx)
		b194Site(t, err, b194SiteDo)
		assert.Equal(t, b194X, c.breaker.Counts(), "limit (c): the caller's cause is the same error value")
	})
}

// --- Breaker behaviour (B rows) ---

func TestB194DefaultTrip(t *testing.T) {
	// B1: with the shipped breaker policy, three of galigo's own timeouts open the breaker: the 4th call is refused.
	s := newB194Srv(t, false, false, b194Stall)
	c := b194New(t, "new", s.srv.URL, &http.Client{Timeout: 300 * time.Millisecond}, DefaultCircuitBreakerSettings(), 0)
	for i := 1; i <= 3; i++ {
		err := b194Call(t, c, context.Background())
		b194Site(t, err, b194SiteDo)
		assert.Contains(t, err.Error(), "Client.Timeout", "call %d", i)
	}
	err := b194Call(t, c, context.Background())
	require.ErrorIs(t, err, tg.ErrCircuitOpen, "the 4th call is refused")
	assert.Equal(t, int32(3), s.hits.Load(), "the 4th call was not sent")
}

func TestB194CallerDeadlineShorter(t *testing.T) {
	// B2 (AC7, a stated limit): the caller's deadline is shorter than galigo's RequestTimeout, so each call ends with
	// the caller's deadline, which is not counted; the breaker stays closed while the server hangs.
	s := newB194Srv(t, false, false, b194Stall)
	c := b194New(t, "config", s.srv.URL, nil, DefaultCircuitBreakerSettings(), 2*time.Second)
	for i := 1; i <= 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		err := b194Call(t, c, ctx)
		cancel()
		b194Site(t, err, b194SiteDo)
		require.ErrorIs(t, err, context.DeadlineExceeded, "call %d", i)
		assert.Equal(t, gobreaker.Counts{Requests: uint32(i), TotalExclusions: uint32(i)}, c.breaker.Counts(), "call %d", i)
	}
	err := b194Call(t, c, context.Background())
	assert.NotErrorIs(t, err, tg.ErrCircuitOpen, "the 4th call is not refused")
	assert.Equal(t, int32(4), s.hits.Load(), "the 4th call was sent")
}

func TestB194HalfOpenProbeEnded(t *testing.T) {
	// B3: a half-open probe whose caller ends is excluded: the breaker stays half-open with that one exclusion; a 502
	// then opens it again.
	var n atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt := b194RT(func(r *http.Request) (*http.Response, error) {
		if n.Add(1) == 2 {
			cancel()
			return nil, ctx.Err()
		}
		return b194Resp(r, io.NopCloser(strings.NewReader(b194ReplyBody(502)))), nil
	})
	cb := CircuitBreakerSettings{MaxRequests: 1, Timeout: 100 * time.Millisecond,
		ReadyToTrip: func(c gobreaker.Counts) bool { return c.ConsecutiveFailures >= 1 }}
	c := b194New(t, "new", "http://b194.invalid", &http.Client{Transport: rt}, cb, 0)
	require.Error(t, b194Call(t, c, context.Background()))
	// The 502 opened the breaker; after its 100 ms Timeout it may already read as half-open (c1: O-C1-03), never closed.
	require.NotEqual(t, gobreaker.StateClosed, c.breaker.State(), "the 502 opened the breaker")
	deadline := time.Now().Add(b194Wait)
	for c.breaker.State() != gobreaker.StateHalfOpen {
		require.True(t, time.Now().Before(deadline), "the breaker did not become half-open")
		time.Sleep(10 * time.Millisecond)
	}
	err := b194Call(t, c, ctx)
	b194Site(t, err, b194SiteDo)
	assert.Equal(t, gobreaker.StateHalfOpen, c.breaker.State(), "the cancelled probe does not close the breaker")
	assert.Equal(t, b194X, c.breaker.Counts(), "the probe is this half-open generation's one exclusion")
	err = b194Call(t, c, context.Background())
	var apiErr *tg.APIError
	require.ErrorAs(t, err, &apiErr, "the 502 reached the transport and was decoded")
	assert.Equal(t, 502, apiErr.Code)
	assert.Equal(t, int32(3), n.Load())
	// A 502 in half-open opens the breaker; after its 100 ms Timeout it can already read as half-open again, but never
	// as closed.
	assert.NotEqual(t, gobreaker.StateClosed, c.breaker.State(), "a 502 in half-open does not close the breaker")
	// c2 (O-C2-06): the 502 reopened the breaker, which starts a new generation with zero counts; a 502 wrongly
	// excluded in half-open would leave {Requests: 2, TotalExclusions: 2}.
	assert.Equal(t, gobreaker.Counts{}, c.breaker.Counts(), "the 502 started a new generation")
}

func TestB194Constructors(t *testing.T) {
	// B4: both constructors exclude the caller's end, at both sites; the config rows use a client with Timeout set
	// (the production shape, see b194RunEnd).
	ends := b194Ends()
	for _, ctor := range []string{"new", "config"} {
		for _, row := range []struct {
			e  b194End
			h2 bool
		}{{ends[0], true}, {ends[2], false}} {
			for _, site := range []string{b194SiteDo, b194SiteRead} {
				t.Run(fmt.Sprintf("%s/%s/h2=%v/%s", ctor, row.e.name, row.h2, strings.TrimSuffix(site, ": ")), func(t *testing.T) {
					c, _ := b194RunEnd(t, ctor, row.h2, site, row.e, func(c *Client, ctx context.Context) error {
						_, err := c.GetMe(ctx)
						return err
					})
					assert.Equal(t, b194X, c.breaker.Counts())
				})
			}
		}
	}
}

func TestB194CycleCause(t *testing.T) {
	// c1 (O-C1-01): on HTTP/1.1 the error holds the caller's cause, which joins a 403 API error and an error whose
	// Unwrap returns itself. The call returns (the walk stops at the cause) and the caller's end is not counted.
	e := b194End{name: "C10-cancel-cause-cycle", make: b194CancelCause(errors.Join(b194API403, &b194Loop{}))}
	c, _ := b194RunEnd(t, "new", false, b194SiteDo, e, func(c *Client, ctx context.Context) error {
		_, err := c.GetMe(ctx)
		return err
	})
	assert.Equal(t, b194X, c.breaker.Counts())
}

func TestB194BadSibling(t *testing.T) {
	// c2 (O-C2-01, O-C2-02): a custom transport cancels the caller and returns a join whose middle branch never ends
	// or panics in Unwrap, and whose last branch wraps the caller's own ctx.Err() (c3: one level below, so it is found
	// only after a sibling is unwrapped). The call returns, does not panic, and the caller's end is not counted.
	for _, row := range []struct {
		name string
		bad  error
	}{{"loop", &b194Loop{}}, {"panic", b194PanicUnwrap{}}} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rt := b194RT(func(*http.Request) (*http.Response, error) {
				cancel()
				return nil, errors.Join(b194API403, row.bad, fmt.Errorf("transport: %w", ctx.Err()))
			})
			c := b194New(t, "new", "http://b194.invalid", &http.Client{Transport: rt}, CircuitBreakerSettings{}, 0)
			assert.True(t, b194RuleCall(t, func() bool {
				_, err := c.GetMe(ctx)
				return err != nil
			}), "the call returns an error")
			assert.Equal(t, b194X, c.breaker.Counts())
		})
	}
}

func TestB194ReadyToTripCounts(t *testing.T) {
	// B5 (AC4): a custom ReadyToTrip sees the caller's end in Requests and TotalExclusions only.
	for _, ctor := range []string{"new", "config"} {
		t.Run(ctor, func(t *testing.T) {
			var mu sync.Mutex
			var seen []gobreaker.Counts
			cb := CircuitBreakerSettings{MaxRequests: 1, Timeout: time.Hour, ReadyToTrip: func(c gobreaker.Counts) bool {
				mu.Lock()
				seen = append(seen, c)
				mu.Unlock()
				return false
			}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var n atomic.Int32
			rt := b194RT(func(r *http.Request) (*http.Response, error) {
				if n.Add(1) == 1 {
					cancel()
					return nil, ctx.Err()
				}
				return b194Resp(r, io.NopCloser(strings.NewReader(b194ReplyBody(502)))), nil
			})
			c := b194New(t, ctor, "http://b194.invalid", &http.Client{Transport: rt}, cb, 0)
			require.Error(t, b194Call(t, c, ctx))
			require.Error(t, b194Call(t, c, context.Background()))
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, []gobreaker.Counts{{Requests: 2, TotalExclusions: 1, TotalFailures: 1, ConsecutiveFailures: 1}},
				seen)
		})
	}
}

// --- The returned error (E rows) ---

func TestB194ErrorUnchanged(t *testing.T) {
	// E1 (AC3): the caller gets doRequest's own error: a *fmt.wrapError with the site prefix and the raw error.
	ends := b194Ends()
	calls := map[string]func(c *Client, ctx context.Context) error{
		"getMe": func(c *Client, ctx context.Context) error { _, err := c.GetMe(ctx); return err },
		"sendMessage": func(c *Client, ctx context.Context) error {
			_, err := c.SendMessage(ctx, SendMessageRequest{ChatID: int64(1), Text: "x"})
			return err
		},
	}
	for _, e := range []b194End{ends[0], ends[2]} {
		for _, h2 := range []bool{false, true} {
			for _, site := range []string{b194SiteDo, b194SiteRead} {
				for name, call := range calls {
					t.Run(fmt.Sprintf("%s/h2=%v/%s/%s", e.name, h2, strings.TrimSuffix(site, ": "), name), func(t *testing.T) {
						_, err := b194RunEnd(t, "new", h2, site, e, call) // the counts are the C rows' check
						assert.Equal(t, "*fmt.wrapError", fmt.Sprintf("%T", err))
						inner := errors.Unwrap(err)
						require.Error(t, inner)
						assert.Equal(t, site+inner.Error(), err.Error())
						if e.name == ends[2].name && !h2 {
							assert.ErrorIs(t, err, errB194Custom)
						} else {
							assert.ErrorIs(t, err, context.Canceled)
						}
					})
				}
			}
		}
	}
}

// b194Spy records every Sleep call and returns nil.
type b194Spy struct{ calls atomic.Int32 }

func (s *b194Spy) Sleep(context.Context, time.Duration) error {
	s.calls.Add(1)
	return nil
}

func TestB194CallerEndNotRetried(t *testing.T) {
	// E2: a caller's end is not retried, also when its error is a net.Error timeout (cause DeadlineExceeded on
	// HTTP/1.1).
	s := newB194Srv(t, true, false, b194Stall)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	spy := &b194Spy{}
	c := b194New(t, "new", s.srv.URL, s.client(nil, 0), b194NeverTrip(), 0, WithRetries(2), WithSleeper(spy))
	err := b194Async(t, s, func() { cancel(context.DeadlineExceeded) }, func() error {
		_, err := c.SendMessage(ctx, SendMessageRequest{ChatID: int64(1), Text: "x"})
		return err
	})
	b194Site(t, err, b194SiteDo)
	var ne net.Error
	require.ErrorAs(t, err, &ne)
	require.True(t, ne.Timeout(), "the error is a net.Error timeout, so only the context check stops a retry")
	assert.Equal(t, int32(0), spy.calls.Load(), "no retry wait")
	assert.Equal(t, int32(1), s.hits.Load(), "one attempt")
}
