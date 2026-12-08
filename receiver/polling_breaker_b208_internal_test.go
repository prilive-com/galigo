package receiver

// B-208 white-box rows (TEST-PLAN.md rev t3): the polling client's default circuit breaker must not count a
// getUpdates that the Start context ended (cancel or deadline) as a failure, and its trip rule counts only the
// requests that were not excluded. Each row drives Start/Stop or fetchUpdates with the in-memory transport b208RT
// and reads only c.breaker.State() and c.breaker.Counts(), which exist on the baseline too. Every row runs in a
// synctest bubble. The public-API restart rows are in polling_breaker_b208_test.go.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sony/gobreaker/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/tg"
)

// b208Bound bounds every wait of the test itself (fake time). The backoff is at most 1.25 s (1 s plus 25% jitter).
const b208Bound = 5 * time.Second

// b208Step is one transport step. Body steps answer at once; their body's first Read sends the entry signal.
type b208Step int

const (
	b208Wait            b208Step = iota + 1 // wait until the request context ends; return its error
	b208WaitPlain                           // wait until the request context ends; return a plain error
	b208NetErr                              // a plain error at once
	b208Updates                             // 200 {"ok":true,"result":[]}
	b208Status409                           // HTTP 409 with a Telegram JSON body
	b208Status502                           // HTTP 502 with a Telegram JSON body
	b208OK400                               // HTTP 200 {"ok":false,"error_code":400}
	b208OK500                               // HTTP 200 {"ok":false,"error_code":500}
	b208Cancel502                           // cancel the row's context, then HTTP 502
	b208Cancel409                           // cancel the row's context, then HTTP 409
	b208DoErrCancels                        // an error whose Error() cancels the row's context
	b208ProxyCanceled                       // fmt.Errorf("proxy: %w", context.Canceled) at once
	b208APIErr409                           // an error that holds b208Injected (a *APIError, code 409)
	b208APIErr409Cancel                     // as b208APIErr409, after it cancels the row's context
	b208HoldErr                             // wait for the gate, then a plain error
	b208WaitBody                            // body: wait until the request context ends; return its error
	b208WaitBodyPlain                       // body: wait until the request context ends; return a plain error
	b208WaitBody502                         // as b208WaitBody, with HTTP 502
	b208BodyErrCancels                      // body: an error whose Error() cancels the row's context
	b208BodyCanceled                        // body: fmt.Errorf("proxy: %w", context.Canceled) at once
	b208BodyPlainErr                        // body: a plain error at once
	b208HoldBodyErr                         // body: wait for the gate, then a plain error
	b208BodyTokenErr                        // body: a read error whose text holds a piece of the token
)

var (
	errB208Plain    = errors.New("b208: plain error after the context ended")
	errB208Net      = errors.New("b208: connection refused")
	errB208Body     = errors.New("b208: body read failed")
	errB208Hold     = errors.New("b208: held request failed")
	errB208Released = errors.New("b208: released by the cleanup")
	errB208Cause    = errors.New("b208: shutdown cause")
	// b208Injected is the *APIError that b208APIErr409 returns inside its transport error.
	b208Injected = &APIError{Code: 409, Description: "Conflict: b208"}
)

// The baseline's error texts (recorded by a run on 46ee3ce, go1.27.4) for I12 and I12b.
const (
	b208I12Text  = `telegram API error 0: request failed: Get "http://b208.invalid/bot[REDACTED]/getUpdates?limit=100&offset=0&timeout=30": context canceled`
	b208I12bText = `telegram API error 0: request failed: read [REDACTED]: unexpected EOF`
)

// b208CancelErr's Error method cancels the row's context, so the context ends during the token scrub.
type b208CancelErr struct{ cancel context.CancelFunc }

func (e *b208CancelErr) Error() string {
	e.cancel()
	return "b208: an error whose text ends the context"
}

// b208RT serves its script, one step per call. A call past the script is a test error. Every wait also ends when the
// cleanup releases the transport.
type b208RT struct {
	t       *testing.T
	script  []b208Step
	entered chan int      // unbuffered; nil: no entry signal (the row calls fetchUpdates itself)
	gate    chan struct{} // closed by open or the cleanup
	done    chan struct{} // closed by the cleanup
	gateMu  sync.Once
	log     *testutil.LogRecorder
	logFrom int // the first log record enter's timeout label reads (set by the test goroutine; O-C3-03)

	mu      sync.Mutex
	calls   int
	paths   []string // per call: "ok" once the step returns its planned result
	cancel  context.CancelFunc
	cancels []func()
}

type b208Opt struct {
	edit    func(*Config)
	timeout time.Duration         // http.Client.Timeout
	log     *testutil.LogRecorder // nil: slog.DiscardHandler
	direct  bool                  // no entry signal
	opts    []PollingOption
}

// b208New builds a client whose transport serves script plus a terminal cancellable b208Wait. The cleanup releases
// the transport, cancels every context the row made and stops the client.
func b208New(t *testing.T, o b208Opt, script ...b208Step) (*PollingClient, *b208RT) {
	t.Helper()
	rt := &b208RT{t: t, script: append(slices.Clone(script), b208Wait), gate: make(chan struct{}),
		done: make(chan struct{}), log: o.log}
	if !o.direct {
		rt.entered = make(chan int)
	}
	cfg := DefaultConfig()
	cfg.BaseURL = "http://b208.invalid/bot"
	if o.edit != nil {
		o.edit(&cfg)
	}
	h := slog.DiscardHandler
	if o.log != nil {
		h = o.log
	}
	opts := append([]PollingOption{
		WithPollingRetryConfig(1*time.Second, 1*time.Second, 1),
		WithPollingHTTPClient(&http.Client{Transport: rt, Timeout: o.timeout}),
	}, o.opts...)
	c := NewPollingClient(tg.SecretToken("1:fake"), make(chan tg.Update, 4), slog.New(h), cfg, opts...)
	t.Cleanup(func() {
		close(rt.done)
		rt.open()
		rt.mu.Lock()
		cancels := slices.Clone(rt.cancels)
		rt.mu.Unlock()
		for _, f := range cancels {
			f()
		}
		c.Stop()
	})
	return c, rt
}

// open releases the gate of the hold steps.
func (rt *b208RT) open() { rt.gateMu.Do(func() { close(rt.gate) }) }

// use makes cancel the function the cancelling steps call, and the cleanup calls it too.
func (rt *b208RT) use(cancel context.CancelFunc) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.cancel = cancel
	rt.cancels = append(rt.cancels, cancel)
}

// ctx returns a new cancellable Start context.
func (rt *b208RT) ctx() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(rt.t.Context())
	rt.use(cancel)
	return ctx, cancel
}

// endCtx returns a Start context and the function that ends it: "cancel", "cause" (canceled with a cause) or
// "deadline" (a 2 s deadline; the function does nothing, the deadline passes while the row waits for Stop).
func (rt *b208RT) endCtx(kind string) (context.Context, func()) {
	switch kind {
	case "cause":
		ctx, cancel := context.WithCancelCause(rt.t.Context())
		rt.use(func() { cancel(nil) })
		return ctx, func() { cancel(errB208Cause) }
	case "deadline":
		ctx, cancel := context.WithTimeout(rt.t.Context(), 2*time.Second)
		rt.use(cancel)
		return ctx, func() {}
	default:
		ctx, cancel := rt.ctx()
		return ctx, cancel
	}
}

// setPath records how call n ended. The first outcome stays: a later read of the same body (fetchUpdates drains it
// after a read error) does not overwrite it (O-C1-07).
func (rt *b208RT) setPath(n int, p string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.paths[n-1] == "entered" {
		rt.paths[n-1] = p
	}
}

func (rt *b208RT) count() int {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.calls
}

// planned checks that call n returned its step's planned result (not an early end before or at its entry).
func (rt *b208RT) planned(t *testing.T, n int) {
	t.Helper()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	require.Greater(t, len(rt.paths), n-1, "call %d was not made", n)
	require.Equal(t, "ok", rt.paths[n-1], "call %d", n)
}

// signal sends the entry signal of call n; false if the request context ended or the cleanup came first.
func (rt *b208RT) signal(ctx context.Context, n int) bool {
	if rt.entered == nil {
		return true
	}
	select {
	case rt.entered <- n:
		return true
	case <-ctx.Done():
		rt.setPath(n, "context ended before the entry")
	case <-rt.done:
		rt.setPath(n, "released before the entry")
	}
	return false
}

// until waits for ch; false if the cleanup came first.
func (rt *b208RT) until(ch <-chan struct{}, n int) bool {
	select {
	case <-ch:
		rt.setPath(n, "ok")
		return true
	case <-rt.done:
		rt.setPath(n, "released")
		return false
	}
}

func b208Resp(req *http.Request, code int, body io.ReadCloser) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: body, Request: req}
}

func b208JSON(req *http.Request, code int, body string) *http.Response {
	return b208Resp(req, code, io.NopCloser(strings.NewReader(body)))
}

func b208Telegram(code int) string {
	return fmt.Sprintf(`{"ok":false,"error_code":%d,"description":"b208"}`, code)
}

func (rt *b208RT) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	rt.mu.Lock()
	rt.calls++
	n := rt.calls
	rt.paths = append(rt.paths, "entered")
	cancel := rt.cancel
	rt.mu.Unlock()
	if n > len(rt.script) {
		rt.t.Errorf("transport call %d is past the terminal step", n)
		select {
		case <-ctx.Done():
		case <-rt.done:
		}
		return nil, errB208Released
	}
	st := rt.script[n-1]
	if st >= b208WaitBody {
		code := http.StatusOK
		if st == b208WaitBody502 {
			code = http.StatusBadGateway
		}
		return b208Resp(req, code, &b208Body{rt: rt, n: n, st: st, ctx: ctx, cancel: cancel}), nil
	}
	if !rt.signal(ctx, n) {
		return nil, errB208Released
	}
	switch st {
	case b208Wait, b208WaitPlain:
		if !rt.until(ctx.Done(), n) {
			return nil, errB208Released
		}
		if st == b208WaitPlain {
			return nil, errB208Plain
		}
		return nil, ctx.Err()
	case b208HoldErr:
		if !rt.until(rt.gate, n) {
			return nil, errB208Released
		}
		return nil, errB208Hold
	}
	rt.setPath(n, "ok")
	switch st {
	case b208NetErr:
		return nil, errB208Net
	case b208Updates:
		return b208JSON(req, http.StatusOK, `{"ok":true,"result":[]}`), nil
	case b208Status409:
		return b208JSON(req, http.StatusConflict, b208Telegram(409)), nil
	case b208Status502:
		return b208JSON(req, http.StatusBadGateway, b208Telegram(502)), nil
	case b208OK400:
		return b208JSON(req, http.StatusOK, b208Telegram(400)), nil
	case b208OK500:
		return b208JSON(req, http.StatusOK, b208Telegram(500)), nil
	case b208Cancel502:
		cancel()
		return b208JSON(req, http.StatusBadGateway, b208Telegram(502)), nil
	case b208Cancel409:
		cancel()
		return b208JSON(req, http.StatusConflict, b208Telegram(409)), nil
	case b208DoErrCancels:
		return nil, &b208CancelErr{cancel: cancel}
	case b208ProxyCanceled:
		return nil, fmt.Errorf("proxy: %w", context.Canceled)
	case b208APIErr409Cancel:
		cancel()
		return nil, fmt.Errorf("b208 proxy: %w", b208Injected)
	case b208APIErr409:
		return nil, fmt.Errorf("b208 proxy: %w", b208Injected)
	}
	rt.t.Errorf("call %d: unknown step %d", n, st)
	return nil, errB208Released
}

// b208Body is a body step's body. Only the poll goroutine reads it; the entry signal is sent on the first Read only
// (fetchUpdates drains the body after a read error).
type b208Body struct {
	rt     *b208RT
	n      int
	st     b208Step
	ctx    context.Context
	cancel context.CancelFunc
	read   bool
}

func (b *b208Body) Read([]byte) (int, error) {
	if !b.read {
		b.read = true
		if !b.rt.signal(b.ctx, b.n) {
			return 0, errB208Released
		}
	}
	switch b.st {
	case b208WaitBody, b208WaitBody502, b208WaitBodyPlain:
		if !b.rt.until(b.ctx.Done(), b.n) {
			return 0, errB208Released
		}
		if b.st == b208WaitBodyPlain {
			return 0, errB208Plain
		}
		return 0, b.ctx.Err()
	case b208HoldBodyErr:
		if !b.rt.until(b.rt.gate, b.n) {
			return 0, errB208Released
		}
		return 0, errB208Hold
	}
	b.rt.setPath(b.n, "ok")
	switch b.st {
	case b208BodyErrCancels:
		return 0, &b208CancelErr{cancel: b.cancel}
	case b208BodyCanceled:
		return 0, fmt.Errorf("proxy: %w", context.Canceled)
	case b208BodyTokenErr:
		return 0, fmt.Errorf("read %s: %w", "fake", io.ErrUnexpectedEOF)
	default: // b208BodyPlainErr
		return 0, errB208Body
	}
}

func (*b208Body) Close() error { return nil }

// b208Named names a test-side timeout: "refused" only when a "fetch updates failed" record from index from on holds
// gobreaker.ErrOpenState (or gobreaker.ErrTooManyRequests: a half-open breaker with no free probe slot, I8/I8c), else
// "fixture timeout" (not a red).
func b208Named(lg *testutil.LogRecorder, from int) string {
	switch {
	case lg != nil && b208Refused(lg, from):
		return "refused (ErrOpenState recorded)"
	case lg != nil && b208RefusedBy(lg, from, gobreaker.ErrTooManyRequests):
		return "refused (ErrTooManyRequests recorded)"
	}
	return "fixture timeout"
}

func b208Refused(lg *testutil.LogRecorder, from int) bool {
	return b208RefusedBy(lg, from, gobreaker.ErrOpenState)
}

func b208RefusedBy(lg *testutil.LogRecorder, from int, target error) bool {
	recs := lg.Records()
	for _, r := range recs[min(from, len(recs)):] {
		if r.Message != "fetch updates failed" {
			continue
		}
		for _, a := range r.Attrs {
			if err, ok := a.Value.Any().(error); ok && a.Key == "error" && errors.Is(err, target) {
				return true
			}
		}
	}
	return false
}

// enter waits for call n to send its entry signal.
func (rt *b208RT) enter(t *testing.T, n int) {
	t.Helper()
	select {
	case got := <-rt.entered:
		require.Equal(t, n, got, "the transport call that started")
	case <-time.After(b208Bound):
		t.Fatalf("%s: transport call %d did not start within %v", b208Named(rt.log, rt.logFrom), n, b208Bound)
	}
}

func b208Go(f func()) chan struct{} {
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	return done
}

func b208Join(t *testing.T, done chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(b208Bound):
		t.Fatalf("fixture timeout: Stop did not return within %v", b208Bound)
	}
}

func b208Stop(t *testing.T, c *PollingClient) {
	t.Helper()
	b208Join(t, b208Go(c.Stop))
}

// b208Cycle is one shutdown: Start with a new context, wait for call n, cancel, Stop; call n must end on its plan.
func b208Cycle(t *testing.T, c *PollingClient, rt *b208RT, n int) {
	t.Helper()
	ctx, cancel := rt.ctx()
	require.NoError(t, c.Start(ctx))
	rt.enter(t, n)
	cancel()
	b208Stop(t, c)
	rt.planned(t, n)
}

// b208C is the breaker's totals.
type b208C struct{ Req, Succ, Fail, Excl uint32 }

func b208Of(c *PollingClient) b208C {
	k := c.breaker.Counts()
	return b208C{k.Requests, k.TotalSuccesses, k.TotalFailures, k.TotalExclusions}
}

func b208MaxReq(n uint32) func(*Config) { return func(cfg *Config) { cfg.BreakerMaxRequests = n } }

// b208HalfOpen opens the breaker with three live b208NetErr (calls 1-3), stops the loop, and moves fake time past
// BreakerTimeout (60 s; gobreaker's expiry check is strict). G checkpoints.
func b208HalfOpen(t *testing.T, c *PollingClient, rt *b208RT) {
	t.Helper()
	ctx, _ := rt.ctx()
	require.NoError(t, c.Start(ctx))
	for n := 1; n <= 3; n++ {
		rt.enter(t, n)
	}
	synctest.Wait()
	assert.Equal(t, gobreaker.StateOpen, c.breaker.State(), "after 3 netErr")
	b208Stop(t, c)
	time.Sleep(60 * time.Second)
	assert.Equal(t, gobreaker.StateOpen, c.breaker.State(), "at BreakerTimeout")
	time.Sleep(time.Nanosecond)
	assert.Equal(t, gobreaker.StateHalfOpen, c.breaker.State(), "at BreakerTimeout + 1 ns")
}

// b208Shutdown: a closed breaker, one Start whose context ends during the step: excluded, still closed.
func b208Shutdown(step b208Step, end string) func(*testing.T) {
	return func(t *testing.T) {
		c, rt := b208New(t, b208Opt{}, step)
		ctx, endFn := rt.endCtx(end)
		require.NoError(t, c.Start(ctx))
		rt.enter(t, 1)
		endFn()
		b208Stop(t, c)
		rt.planned(t, 1)
		require.Equal(t, b208C{Req: 1, Excl: 1}, b208Of(c), "counts after the shutdown")
		require.Equal(t, gobreaker.StateClosed, c.breaker.State())
	}
}

// b208LiveThenShutdown (I4, I5): a live first step that fails, then a b208Wait ended by cancel. G at call 2's entry
// (one failure), R after Stop (the shutdown excluded).
func b208LiveThenShutdown(step b208Step, timeout time.Duration) func(*testing.T) {
	return func(t *testing.T) {
		c, rt := b208New(t, b208Opt{timeout: timeout}, step, b208Wait)
		ctx, cancel := rt.ctx()
		require.NoError(t, c.Start(ctx))
		rt.enter(t, 1)
		rt.enter(t, 2)
		assert.Equal(t, b208C{Req: 2, Fail: 1}, b208Of(c), "G: the live error is a failure")
		cancel()
		b208Stop(t, c)
		rt.planned(t, 2)
		require.Equal(t, b208C{Req: 2, Fail: 1, Excl: 1}, b208Of(c), "R: the shutdown is excluded")
	}
}

// b208LiveFailure: the first step fails while the Start context is alive; at call 2's entry it is one failure.
func b208LiveFailure(step b208Step, timeout time.Duration) func(*testing.T) {
	return func(t *testing.T) {
		c, rt := b208New(t, b208Opt{timeout: timeout}, step)
		ctx, _ := rt.ctx()
		require.NoError(t, c.Start(ctx))
		rt.enter(t, 1)
		rt.enter(t, 2)
		require.Equal(t, b208C{Req: 2, Fail: 1}, b208Of(c))
	}
}

// b208StopWhileHeld (I4d, I4e): Stop runs while the request waits (the Start context alive); then the request fails.
func b208StopWhileHeld(step b208Step) func(*testing.T) {
	return func(t *testing.T) {
		c, rt := b208New(t, b208Opt{}, step)
		ctx, _ := rt.ctx()
		require.NoError(t, c.Start(ctx))
		rt.enter(t, 1)
		stopped := b208Go(c.Stop)
		synctest.Wait()
		rt.open()
		b208Join(t, stopped)
		rt.planned(t, 1)
		require.Equal(t, b208C{Req: 1, Fail: 1}, b208Of(c), "only the Start context decides")
	}
}

// b208EndsInStep (I7, I7c, I7d): the step itself ends the Start context after the branch has read it.
func b208EndsInStep(steps ...b208Step) func(*testing.T) {
	return func(t *testing.T) {
		for _, step := range steps {
			c, rt := b208New(t, b208Opt{}, step)
			ctx, _ := rt.ctx()
			require.NoError(t, c.Start(ctx))
			rt.enter(t, 1)
			b208Stop(t, c)
			rt.planned(t, 1)
			require.Equal(t, b208C{Req: 1, Fail: 1}, b208Of(c), "step %d", step)
		}
	}
}

// b208OpenCtx breaks the context contract: Err reports Canceled while Done never closes (B-183's brokenopen shape).
type b208OpenCtx struct {
	context.Context
	ch chan struct{}
}

func (c b208OpenCtx) Done() <-chan struct{} { return c.ch }

func (b208OpenCtx) Err() error { return context.Canceled }

// b208NilErrCtx breaks it the other way: Done closes when the row closes ch, while Err stays nil (B-183's nilerr).
type b208NilErrCtx struct {
	context.Context
	ch chan struct{}
}

func (c b208NilErrCtx) Done() <-chan struct{} { return c.ch }

func (b208NilErrCtx) Err() error { return nil }

// b208BrokenOpen (I7b, I7e): Done is open, so the error is a failure although Err is set.
func b208BrokenOpen(step b208Step) func(*testing.T) {
	return func(t *testing.T) {
		c, rt := b208New(t, b208Opt{}, step)
		require.NoError(t, c.Start(b208OpenCtx{Context: t.Context(), ch: make(chan struct{})}))
		rt.enter(t, 1)
		synctest.Wait()
		require.Equal(t, b208C{Req: 1, Fail: 1}, b208Of(c))
		b208Stop(t, c)
	}
}

// b208NilErr (I7f, I7g): Done closes while Err stays nil; the error after it is excluded.
func b208NilErr(step b208Step) func(*testing.T) {
	return func(t *testing.T) {
		c, rt := b208New(t, b208Opt{}, step)
		ch := make(chan struct{})
		require.NoError(t, c.Start(b208NilErrCtx{Context: t.Context(), ch: ch}))
		rt.enter(t, 1)
		close(ch)
		synctest.Wait()
		rt.planned(t, 1)
		require.Equal(t, b208C{Req: 1, Excl: 1}, b208Of(c))
		b208Stop(t, c)
	}
}

// b208ShutdownProbe (I8, I8c): in half-open (one slot) a shutdown probe leaves it half-open and frees its slot: the next
// live probe on the same breaker reaches the transport, and its success closes the breaker (O-C1-03).
func b208ShutdownProbe(probe b208Step) func(*testing.T) {
	return func(t *testing.T) {
		c, rt := b208New(t, b208Opt{edit: b208MaxReq(1), log: testutil.NewLogRecorder()},
			b208NetErr, b208NetErr, b208NetErr, probe, b208Updates)
		b208HalfOpen(t, c, rt)
		b208Cycle(t, c, rt, 4)
		require.Equal(t, gobreaker.StateHalfOpen, c.breaker.State(), "after the shutdown probe")
		require.Equal(t, b208C{Req: 1, Excl: 1}, b208Of(c))
		rt.logFrom = len(rt.log.Records()) // the label reads only the live probe's phase
		ctx, cancel := rt.ctx()
		require.NoError(t, c.Start(ctx))
		rt.enter(t, 5)
		rt.enter(t, 6)
		require.Equal(t, gobreaker.StateClosed, c.breaker.State(), "after the live probe on the freed slot")
		cancel()
		b208Stop(t, c)
	}
}

// b208LiveProbe (I8L, I8d): in half-open a live failing probe reaches the transport and reopens the breaker.
func b208LiveProbe(probe b208Step) func(*testing.T) {
	return func(t *testing.T) {
		c, rt := b208New(t, b208Opt{edit: b208MaxReq(1)}, b208NetErr, b208NetErr, b208NetErr, probe)
		b208HalfOpen(t, c, rt)
		ctx, _ := rt.ctx()
		require.NoError(t, c.Start(ctx))
		rt.enter(t, 4)
		synctest.Wait()
		require.Equal(t, gobreaker.StateOpen, c.breaker.State(), "after the live probe")
	}
}

// b208Trip: shut shutdown cycles, then one live Start through live; the state after each live step's result is
// closed, except open at live step openAt (1-based; 0 = never). PollingMaxErrors is 0 (unlimited): I11c needs 14
// failures in a row, and the default 10 would end the loop.
func b208Trip(shut int, live []b208Step, openAt int) func(*testing.T) {
	return func(t *testing.T) {
		unlimited := func(cfg *Config) { cfg.PollingMaxErrors = 0 }
		c, rt := b208New(t, b208Opt{edit: unlimited}, slices.Concat(slices.Repeat([]b208Step{b208Wait}, shut), live)...)
		for n := 1; n <= shut; n++ {
			b208Cycle(t, c, rt, n)
		}
		ctx, _ := rt.ctx()
		require.NoError(t, c.Start(ctx))
		for i := range live {
			n := shut + i + 1
			rt.enter(t, n)
			synctest.Wait()
			want := gobreaker.StateClosed
			if i+1 == openAt {
				want = gobreaker.StateOpen
			}
			require.Equal(t, want, c.breaker.State(), "after live step %d (call %d), counts %+v", i+1, n, b208Of(c))
		}
	}
}

func b208Rep(step b208Step, n int) []b208Step { return slices.Repeat([]b208Step{step}, n) }

// b208Custom is a breaker given with WithPollingCircuitBreaker; its IsSuccessful records each error. It has the default
// breaker's name, so a check by name in place of identity fails I13 (A-C1-05).
type b208Custom struct {
	mu   sync.Mutex
	errs []error
	cb   *gobreaker.CircuitBreaker[[]byte]
}

func b208NewCustom() *b208Custom {
	r := &b208Custom{}
	r.cb = gobreaker.NewCircuitBreaker[[]byte](gobreaker.Settings{Name: "galigo-polling", IsSuccessful: func(err error) bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.errs = append(r.errs, err)
		return err == nil
	}})
	return r
}

// check: one failure per request; paths[i] is "body" or "do" for the i-th recorded error (the baseline's values).
func (r *b208Custom) check(t *testing.T, paths ...string) {
	t.Helper()
	r.mu.Lock()
	errs := slices.Clone(r.errs)
	r.mu.Unlock()
	assert.EqualValues(t, len(paths), r.cb.Counts().TotalFailures, "custom failures")
	if !assert.Len(t, errs, len(paths)) {
		return
	}
	for i, p := range paths {
		e := errs[i]
		if p == "body" {
			assert.Same(t, context.Canceled, e, "body path: %T %v", e, e)
			continue
		}
		assert.Equal(t, "*scrub.scrubbedError", fmt.Sprintf("%T", e), "Do path")
		assert.ErrorIs(t, e, context.Canceled, "Do path")
	}
}

// b208CustomRow (I13, I13b): a custom breaker, at construction or applied before Start, gets the errors unmarked.
func b208CustomRow(late bool) func(*testing.T) {
	return func(t *testing.T) {
		r := b208NewCustom()
		var opts []PollingOption
		if !late {
			opts = append(opts, WithPollingCircuitBreaker(r.cb))
		}
		c, rt := b208New(t, b208Opt{opts: opts}, b208WaitBody, b208Wait)
		if late {
			WithPollingCircuitBreaker(r.cb)(c)
		}
		b208Cycle(t, c, rt, 1)
		b208Cycle(t, c, rt, 2)
		r.check(t, "body", "do")
	}
}

func TestB208(t *testing.T) {
	rows := []struct {
		id  string
		run func(*testing.T)
	}{
		{"I1", b208Shutdown(b208Wait, "cancel")},
		{"I1p", b208Shutdown(b208WaitPlain, "cancel")},
		{"I2", b208Shutdown(b208Wait, "deadline")},
		{"I2b", b208Shutdown(b208WaitBody, "deadline")},
		{"I2c", b208Shutdown(b208Wait, "cause")},
		{"I3", b208Shutdown(b208WaitBody, "cancel")},
		{"I3p", b208Shutdown(b208WaitBodyPlain, "cancel")},
		{"I3c", b208Shutdown(b208WaitBody502, "cancel")},
		{"I4", b208LiveThenShutdown(b208NetErr, 0)},
		{"I4b", b208LiveFailure(b208ProxyCanceled, 0)},
		{"I4c", b208LiveFailure(b208BodyCanceled, 0)},
		{"I4d", b208StopWhileHeld(b208HoldErr)},
		{"I4e", b208StopWhileHeld(b208HoldBodyErr)},
		{"I5", b208LiveThenShutdown(b208Wait, time.Second)},
		{"I5b", b208LiveFailure(b208WaitBody, time.Second)},
		{"I6", func(t *testing.T) {
			// HTTP 200 with ok:false is read after the breaker: a success for 400 and for 500.
			for _, step := range []b208Step{b208OK400, b208OK500} {
				c, rt := b208New(t, b208Opt{}, step)
				ctx, _ := rt.ctx()
				require.NoError(t, c.Start(ctx))
				rt.enter(t, 1)
				rt.enter(t, 2)
				require.Equal(t, b208C{Req: 2, Succ: 1}, b208Of(c), "step %d", step)
			}
		}},
		{"I6b", func(t *testing.T) {
			// A status that is not 200 is an error made inside the breaker: a failure, 4xx too.
			c, rt := b208New(t, b208Opt{}, b208Status409, b208Status502)
			ctx, _ := rt.ctx()
			require.NoError(t, c.Start(ctx))
			rt.enter(t, 1)
			synctest.Wait()
			require.Equal(t, b208C{Req: 1, Fail: 1}, b208Of(c), "after 409")
			rt.enter(t, 2)
			synctest.Wait()
			require.Equal(t, b208C{Req: 2, Fail: 2}, b208Of(c), "after 502")
		}},
		{"I6c", func(t *testing.T) {
			// A *APIError 409 inside the transport error: live, the 4xx rule makes it a success; after the context
			// ended, excluded. The loop sees the injected pointer one level below fetchUpdates' own *APIError.
			for _, ended := range []bool{false, true} {
				step, want := b208APIErr409, b208C{Req: 1, Succ: 1}
				if ended {
					step, want = b208APIErr409Cancel, b208C{Req: 1, Excl: 1}
				}
				c, rt := b208New(t, b208Opt{direct: true}, step)
				ctx, _ := rt.ctx()
				_, err := c.fetchUpdates(ctx)
				var a *APIError
				if assert.ErrorAs(t, errors.Unwrap(err), &a, "ended=%v", ended) {
					assert.Same(t, b208Injected, a, "ended=%v", ended)
					assert.Equal(t, 409, a.Code)
				}
				if ended {
					require.Equal(t, want, b208Of(c), "R: ended")
				} else {
					assert.Equal(t, want, b208Of(c), "G: live")
				}
			}
		}},
		{"I7", b208EndsInStep(b208Cancel502, b208Cancel409)},
		{"I7b", b208BrokenOpen(b208NetErr)},
		{"I7c", b208EndsInStep(b208BodyErrCancels)},
		{"I7d", b208EndsInStep(b208DoErrCancels)},
		{"I7e", b208BrokenOpen(b208BodyPlainErr)},
		{"I7f", b208NilErr(b208WaitPlain)},
		{"I7g", b208NilErr(b208WaitBodyPlain)},
		{"I8", b208ShutdownProbe(b208Wait)},
		{"I8L", b208LiveProbe(b208NetErr)},
		{"I8b", func(t *testing.T) {
			// Two slots: a successful probe, then a shutdown probe: still half-open (a success would close it).
			c, rt := b208New(t, b208Opt{edit: b208MaxReq(2)}, b208NetErr, b208NetErr, b208NetErr, b208Updates, b208Wait)
			b208HalfOpen(t, c, rt)
			ctx, cancel := rt.ctx()
			require.NoError(t, c.Start(ctx))
			rt.enter(t, 4)
			rt.enter(t, 5)
			cancel()
			b208Stop(t, c)
			rt.planned(t, 5)
			require.Equal(t, gobreaker.StateHalfOpen, c.breaker.State(), "after the shutdown probe")
			require.Equal(t, b208C{Req: 2, Succ: 1, Excl: 1}, b208Of(c))
		}},
		{"I8c", b208ShutdownProbe(b208WaitBody)},
		{"I8d", b208LiveProbe(b208BodyPlainErr)},
		{"I9", func(t *testing.T) {
			// 3 shutdowns leave it closed; it opens on exactly the 3rd netErr; the next Start is refused before the
			// transport.
			lg := testutil.NewLogRecorder()
			c, rt := b208New(t, b208Opt{log: lg}, b208Wait, b208Wait, b208Wait, b208NetErr, b208NetErr, b208NetErr)
			for n := 1; n <= 3; n++ {
				b208Cycle(t, c, rt, n)
			}
			require.Equal(t, gobreaker.StateClosed, c.breaker.State(), "after 3 shutdowns, counts %+v", b208Of(c))
			ctx, _ := rt.ctx()
			require.NoError(t, c.Start(ctx))
			for n := 4; n <= 6; n++ {
				rt.enter(t, n)
				synctest.Wait()
				want := gobreaker.StateClosed
				if n == 6 {
					want = gobreaker.StateOpen
				}
				require.Equal(t, want, c.breaker.State(), "after netErr %d", n-3)
			}
			b208Stop(t, c)
			from := len(lg.Records())
			ctx, _ = rt.ctx()
			require.NoError(t, c.Start(ctx))
			synctest.Wait()
			require.True(t, b208Refused(lg, from), "the next attempt logs ErrOpenState")
			require.Equal(t, 6, rt.count(), "transport calls")
		}},
		{"I10", b208Trip(1, b208Rep(b208NetErr, 2), 0)},
		{"I10b", b208Trip(0, []b208Step{b208NetErr, b208NetErr, b208Updates}, 0)},
		{"I10c", b208Trip(1, slices.Concat(b208Rep(b208Updates, 2), b208Rep(b208NetErr, 3)), 5)},
		{"I11", b208Trip(1, []b208Step{b208Updates, b208NetErr, b208NetErr}, 3)},
		{"I11b", b208Trip(0, slices.Concat(b208Rep(b208Updates, 3), b208Rep(b208NetErr, 5)), 8)},
		{"I11c", b208Trip(0, slices.Concat(b208Rep(b208Updates, 9), b208Rep(b208NetErr, 14)), 23)},
		{"I12", func(t *testing.T) {
			c, rt := b208New(t, b208Opt{direct: true}, b208Wait)
			ctx, cancel := rt.ctx()
			cancel()
			_, err := c.fetchUpdates(ctx)
			require.Error(t, err)
			assert.Equal(t, b208I12Text, err.Error(), "G: the baseline text")
			assert.ErrorIs(t, err, context.Canceled, "G")
			require.Equal(t, b208C{Req: 1, Excl: 1}, b208Of(c), "R")
		}},
		{"I12b", func(t *testing.T) {
			c, rt := b208New(t, b208Opt{direct: true}, b208BodyTokenErr)
			ctx, cancel := rt.ctx()
			cancel()
			_, err := c.fetchUpdates(ctx)
			require.Error(t, err)
			assert.Equal(t, b208I12bText, err.Error(), "G: the baseline text, the token piece scrubbed")
			assert.ErrorIs(t, err, io.ErrUnexpectedEOF, "G")
			require.Equal(t, b208C{Req: 1, Excl: 1}, b208Of(c), "R")
		}},
		{"I13", b208CustomRow(false)},
		{"I13b", b208CustomRow(true)},
		{"I13c", func(t *testing.T) {
			// The default breaker marks a shutdown (R); after Stop a custom breaker applied before the next Start gets
			// the error unmarked (G). The R snapshot is checked after the G part.
			c, rt := b208New(t, b208Opt{}, b208Wait, b208Wait)
			b208Cycle(t, c, rt, 1)
			def := b208Of(c)
			r := b208NewCustom()
			WithPollingCircuitBreaker(r.cb)(c)
			b208Cycle(t, c, rt, 2)
			r.check(t, "do")
			require.Equal(t, b208C{Req: 1, Excl: 1}, def, "R: the default breaker excluded the shutdown")
		}},
		{"I14", func(t *testing.T) {
			// A result from an older generation (BreakerInterval 1 s) is ignored.
			c, rt := b208New(t, b208Opt{edit: func(cfg *Config) { cfg.BreakerInterval = time.Second }}, b208HoldErr)
			ctx, _ := rt.ctx()
			require.NoError(t, c.Start(ctx))
			rt.enter(t, 1)
			time.Sleep(time.Second + time.Nanosecond)
			rt.open()
			synctest.Wait()
			rt.planned(t, 1)
			require.Equal(t, b208C{}, b208Of(c), "the new generation's counts")
			require.Equal(t, gobreaker.StateClosed, c.breaker.State())
		}},
	}
	for _, r := range rows {
		t.Run(r.id, func(t *testing.T) { synctest.Test(t, r.run) })
	}
}
