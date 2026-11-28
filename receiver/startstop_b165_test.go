package receiver_test

// B-165: Start and Stop at the same time. A Stop during Start's webhook delete must leave no loop; a restart must
// wait for a stopping loop; a stale delete result must not touch a newer Start's state. Every row uses an in-memory
// RoundTripper (no socket, no Telegram) and runs in a testing/synctest bubble, except S2r, which runs in real time.
// The B-162 helpers in stop_b162_test.go are reused (b162Log, b162Go, b162Done, b162WaitReal).

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"path"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/receiver"
	"github.com/prilive-com/galigo/tg"
)

const (
	b165StartMsg = "long polling started"
	b165StopMsg  = "long polling stopped"
)

// b165RT routes by the Bot API method at the end of the URL path. deleteWebhook call n closes delEntered[n-1] and
// waits for delRelease[n-1] (true = ok, false = HTTP 500) or the request context; getUpdates call n closes
// getEntered[n-1] and waits for a result array on getRelease[n-1] or the request context. Calls past the prepared
// ones: a delete answers ok at once; a getUpdates is counted and waits for the request context.
type b165RT struct {
	mu                                   sync.Mutex
	deletes, gets, inFlight, maxInFlight int
	delEntered                           []chan struct{}
	delRelease                           []chan bool
	getEntered                           []chan struct{}
	getRelease                           []chan string
}

func newB165RT(dels, gets int) *b165RT {
	rt := &b165RT{}
	for range dels {
		rt.delEntered = append(rt.delEntered, make(chan struct{}))
		rt.delRelease = append(rt.delRelease, make(chan bool, 1))
	}
	for range gets {
		rt.getEntered = append(rt.getEntered, make(chan struct{}))
		rt.getRelease = append(rt.getRelease, make(chan string, 1))
	}
	return rt
}

func (rt *b165RT) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if path.Base(req.URL.Path) == "deleteWebhook" {
		rt.mu.Lock()
		rt.deletes++
		n := rt.deletes
		rt.mu.Unlock()
		if n > len(rt.delEntered) {
			return b165Resp(req, true), nil
		}
		close(rt.delEntered[n-1])
		select {
		case ok := <-rt.delRelease[n-1]:
			return b165Resp(req, ok), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	rt.mu.Lock()
	rt.gets++
	n := rt.gets
	rt.inFlight++
	rt.maxInFlight = max(rt.maxInFlight, rt.inFlight)
	rt.mu.Unlock()
	defer func() {
		rt.mu.Lock()
		rt.inFlight--
		rt.mu.Unlock()
	}()
	if n > len(rt.getEntered) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	close(rt.getEntered[n-1])
	select {
	case result := <-rt.getRelease[n-1]:
		return b162Resp(req, result), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func b165Resp(req *http.Request, ok bool) *http.Response {
	code, body := http.StatusOK, `{"ok":true,"result":true}`
	if !ok {
		code, body = http.StatusInternalServerError, `{"ok":false,"error_code":500,"description":"b165 delete failed"}`
	}
	return &http.Response{StatusCode: code, Header: http.Header{}, Request: req,
		Body: io.NopCloser(strings.NewReader(body))}
}

// stats returns the getUpdates calls and the most that were in flight at once.
func (rt *b165RT) stats() (gets, maxInFlight int) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.gets, rt.maxInFlight
}

func b165Client(rt http.RoundTripper, l *b162Log, del bool) *receiver.PollingClient {
	cfg := receiver.DefaultConfig()
	cfg.Mode = receiver.ModeLongPolling
	cfg.PollingTimeout = 30
	cfg.PollingMaxErrors = 0
	cfg.UpdateDeliveryPolicy = receiver.DeliveryPolicyBlock
	cfg.BaseURL = "http://b165.invalid/bot"
	return receiver.NewPollingClient(tg.SecretToken("123:fake"), make(chan tg.Update, 10), slog.New(l), cfg,
		receiver.WithPollingHTTPClient(&http.Client{Transport: rt}), receiver.WithPollingDeleteWebhook(del))
}

// b165Entered: after synctest.Wait, ch must be closed (a non-blocking check, so a call that never begins fails
// the row instead of deadlocking the bubble).
func b165Entered(t *testing.T, ch chan struct{}, what string) {
	t.Helper()
	synctest.Wait()
	select {
	case <-ch:
	default:
		t.Fatal(what)
	}
}

// b165DeleteFailed: Start's error wraps the delete's *receiver.APIError (code 500, the fixture's description).
func b165DeleteFailed(t *testing.T, err error) {
	t.Helper()
	require.ErrorContains(t, err, "failed to delete webhook")
	var apiErr *receiver.APIError
	require.True(t, errors.As(err, &apiErr), "the delete error must keep its *receiver.APIError: %v", err)
	assert.Equal(t, 500, apiErr.Code, "APIError.Code")
	assert.Equal(t, "b165 delete failed", apiErr.Description, "APIError.Description")
}

// b165Ctx runs hook on the first Done() call made from (*PollingClient).Start (found in the first 8 caller
// frames); the hook may block on a bubble channel. Err() keeps the context.Context contract.
type b165Ctx struct {
	context.Context
	once sync.Once
	hook func()
}

func (c *b165Ctx) Done() <-chan struct{} {
	if b165FromStart() {
		c.once.Do(c.hook)
	}
	return c.Context.Done()
}

func b165FromStart() bool {
	pc := make([]uintptr, 8)
	frames := runtime.CallersFrames(pc[:runtime.Callers(2, pc)])
	for {
		f, more := frames.Next()
		if strings.HasSuffix(f.Function, "receiver.(*PollingClient).Start") {
			return true
		}
		if !more {
			return false
		}
	}
}

// R1: Stop while the first Start is in its webhook delete. Stop returns at once; after the delete the Start
// returns nil and starts no loop.
func TestB165R1StopDuringDelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rt, lg := newB165RT(1, 1), &b162Log{}
		c := b165Client(rt, lg, true)
		var startErr error
		start := b162Go(func() { startErr = c.Start(ctx) })
		b165Entered(t, rt.delEntered[0], "deleteWebhook call 1 did not begin")
		stop := b162Go(c.Stop)
		synctest.Wait()
		assert.True(t, b162Done(stop), "Stop returned before the delete was released")
		rt.delRelease[0] <- true
		synctest.Wait()
		require.True(t, b162Done(start), "Start after the delete")
		assert.NoError(t, startErr, "a Start that a Stop overtook")
		time.Sleep(time.Hour)
		synctest.Wait()
		gets, _ := rt.stats()
		assert.Equal(t, 0, gets, "getUpdates calls")
		assert.False(t, c.Running(), "Running after the overtaken Start")
		assert.Equal(t, 0, lg.count(b165StartMsg), "start log lines")
		assert.Equal(t, 1, lg.count(b165StopMsg), "stop log lines")
	})
}

// R1b: as R1, but the delete fails: Start returns the delete error and no loop runs.
func TestB165R1bStopDuringFailedDelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rt, lg := newB165RT(1, 1), &b162Log{}
		c := b165Client(rt, lg, true)
		var startErr error
		start := b162Go(func() { startErr = c.Start(ctx) })
		b165Entered(t, rt.delEntered[0], "deleteWebhook call 1 did not begin")
		stop := b162Go(c.Stop)
		synctest.Wait()
		assert.True(t, b162Done(stop), "Stop returned before the delete was released")
		rt.delRelease[0] <- false
		synctest.Wait()
		require.True(t, b162Done(start), "Start after the delete")
		b165DeleteFailed(t, startErr)
		gets, _ := rt.stats()
		assert.Equal(t, 0, gets, "getUpdates calls")
		assert.False(t, c.Running(), "Running after the failed Start")
		assert.Equal(t, 0, lg.count(b165StartMsg), "start log lines")
	})
}

// R1c: the delete fails with no Stop: Running is false, and a new Start works.
func TestB165R1cFailedDeleteThenStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rt, lg := newB165RT(2, 1), &b162Log{}
		c := b165Client(rt, lg, true)
		rt.delRelease[0] <- false
		b165DeleteFailed(t, c.Start(ctx))
		assert.False(t, c.Running(), "Running after the failed Start")
		rt.delRelease[1] <- true
		require.NoError(t, c.Start(ctx), "Start after a failed Start")
		b165Entered(t, rt.getEntered[0], "getUpdates call 1 did not begin")
		gets, _ := rt.stats()
		assert.Equal(t, 1, gets, "getUpdates calls")
		cancel()
		c.Stop()
	})
}

// R1d: a second Start while the first is in its delete gets ErrAlreadyRunning.
func TestB165R1dStartDuringDelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rt, lg := newB165RT(1, 1), &b162Log{}
		c := b165Client(rt, lg, true)
		var startErr error
		start := b162Go(func() { startErr = c.Start(ctx) })
		b165Entered(t, rt.delEntered[0], "deleteWebhook call 1 did not begin")
		var bErr error
		b := b162Go(func() { bErr = c.Start(ctx) })
		synctest.Wait()
		require.True(t, b162Done(b), "second Start while the first is in its delete")
		assert.ErrorIs(t, bErr, receiver.ErrAlreadyRunning, "second Start")
		assert.True(t, c.Running(), "Running while the first Start is in its delete")
		rt.delRelease[0] <- true
		synctest.Wait()
		require.True(t, b162Done(start), "first Start after the delete")
		assert.NoError(t, startErr, "first Start")
		b165Entered(t, rt.getEntered[0], "getUpdates call 1 did not begin")
		gets, _ := rt.stats()
		assert.Equal(t, 1, gets, "getUpdates calls")
		cancel()
		c.Stop()
	})
}

// b165RowStale: Start A is in its delete; Stop; Start B (delete 2). Case a: B's delete is pre-released, so B's loop
// is in getUpdates 1 when A's delete ends. Case b: B is held in delete 2 while A's delete ends. A's late result
// (aOK) must not change Running, and a Start C must get ErrAlreadyRunning; only B starts a loop.
func b165RowStale(t *testing.T, aOK, bHeld bool) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rt, lg := newB165RT(2, 1), &b162Log{}
		c := b165Client(rt, lg, true)
		var aErr, bErr, cErr error
		a := b162Go(func() { aErr = c.Start(ctx) })
		b165Entered(t, rt.delEntered[0], "deleteWebhook call 1 did not begin")
		stop := b162Go(c.Stop)
		synctest.Wait()
		require.True(t, b162Done(stop), "Stop during A's delete")
		if !bHeld {
			rt.delRelease[1] <- true
		}
		b := b162Go(func() { bErr = c.Start(ctx) })
		if bHeld {
			b165Entered(t, rt.delEntered[1], "B's deleteWebhook (call 2) did not begin")
		} else {
			b165Entered(t, rt.getEntered[0], "B's getUpdates call 1 did not begin")
			require.True(t, b162Done(b), "B after its delete")
			require.NoError(t, bErr, "B")
		}
		rt.delRelease[0] <- aOK
		synctest.Wait()
		require.True(t, b162Done(a), "A after its delete")
		if aOK {
			assert.NoError(t, aErr, "A (overtaken by the Stop)")
		} else {
			b165DeleteFailed(t, aErr)
		}
		assert.True(t, c.Running(), "Running after A's stale result")
		cs := b162Go(func() { cErr = c.Start(ctx) })
		synctest.Wait()
		require.True(t, b162Done(cs), "Start C")
		assert.ErrorIs(t, cErr, receiver.ErrAlreadyRunning, "Start C after A's stale result")
		if bHeld {
			rt.delRelease[1] <- true
			b165Entered(t, rt.getEntered[0], "B's getUpdates call 1 did not begin")
			require.True(t, b162Done(b), "B after its delete")
			assert.NoError(t, bErr, "B")
		}
		gets, maxIn := rt.stats()
		assert.Equal(t, 1, gets, "getUpdates calls")
		assert.Equal(t, 1, maxIn, "getUpdates calls in flight at once")
		assert.Equal(t, 1, lg.count(b165StartMsg), "start log lines (B only)")
		cancel()
		c.Stop()
	})
}

// R9: A's delete fails after a Stop and a newer Start B: Running stays true (H5).
func TestB165R9StaleFailedDelete(t *testing.T) {
	t.Run("b_loop", func(t *testing.T) { b165RowStale(t, false, false) })
	t.Run("b_in_delete", func(t *testing.T) { b165RowStale(t, false, true) })
}

// R9b: A's delete succeeds after a Stop and a newer Start B: A starts no loop and leaves Running alone.
func TestB165R9bStaleOkDelete(t *testing.T) {
	t.Run("b_loop", func(t *testing.T) { b165RowStale(t, true, false) })
	t.Run("b_in_delete", func(t *testing.T) { b165RowStale(t, true, true) })
}

// b165Held: a loop is in getUpdates 1 (no delete); Stop A waits for it. It returns the client and Stop A's channel.
func b165Held(t *testing.T, ctx context.Context, rt *b165RT, lg *b162Log) (*receiver.PollingClient, chan struct{}) {
	t.Helper()
	c := b165Client(rt, lg, false)
	require.NoError(t, c.Start(ctx))
	b165Entered(t, rt.getEntered[0], "getUpdates call 1 did not begin")
	stopA := b162Go(c.Stop)
	synctest.Wait()
	require.False(t, b162Done(stopA), "Stop A returned while the loop was in its request")
	return c, stopA
}

// R2: a restart during a Stop waits for the loop, not for the Stop call: B returns and the new loop polls while
// Stop A is still held in its "long polling stopped" record.
func TestB165R2RestartWaitsForLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rt, lg := newB165RT(0, 2), &b162Log{}
		lg.hold(b165StopMsg)
		defer lg.free()
		c, stopA := b165Held(t, ctx, rt, lg)
		var bErr error
		b := b162Go(func() { bErr = c.Start(ctx) })
		synctest.Wait()
		time.Sleep(time.Hour)
		synctest.Wait()
		assert.False(t, b162Done(b), "Start B returned while the old loop was in its request")
		assert.False(t, b162Done(stopA), "Stop A returned while the old loop was in its request")
		gets, _ := rt.stats()
		assert.Equal(t, 1, gets, "getUpdates calls while the old loop is held")
		assert.False(t, c.Running(), "Running while Start B waits")
		rt.getRelease[0] <- "[]"
		b165Entered(t, rt.getEntered[1], "the new loop's getUpdates call 2 did not begin")
		require.True(t, b162Done(b), "Start B after the old loop exited")
		assert.NoError(t, bErr, "Start B")
		assert.True(t, c.Running(), "Running after the restart")
		assert.False(t, b162Done(stopA), "Stop A is held in its log record")
		_, maxIn := rt.stats()
		assert.Equal(t, 1, maxIn, "getUpdates calls in flight at once")
		lg.free()
		synctest.Wait()
		assert.True(t, b162Done(stopA), "Stop A after its log record was freed")
		last := b162Go(c.Stop)
		synctest.Wait()
		rt.getRelease[1] <- "[]"
		synctest.Wait()
		assert.True(t, b162Done(last), "the last Stop after the new loop exited")
		assert.Equal(t, 2, lg.count(b165StartMsg), "start log lines")
		assert.Equal(t, 2, lg.count(b165StopMsg), "stop log lines")
	})
}

// R3: a waiting restart returns its context's error when that context ends; no loop starts.
func TestB165R3WaitingStartCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rt, lg := newB165RT(0, 1), &b162Log{}
		c, stopA := b165Held(t, ctx, rt, lg)
		bctx, bcancel := context.WithCancel(context.Background())
		defer bcancel()
		var bErr error
		b := b162Go(func() { bErr = c.Start(bctx) })
		synctest.Wait()
		assert.False(t, b162Done(b), "Start B returned while the old loop was in its request")
		bcancel()
		synctest.Wait()
		require.True(t, b162Done(b), "Start B after its context ended")
		assert.ErrorIs(t, bErr, context.Canceled, "Start B")
		rt.getRelease[0] <- "[]"
		synctest.Wait()
		assert.True(t, b162Done(stopA), "Stop A after the old loop exited")
		gets, _ := rt.stats()
		assert.Equal(t, 1, gets, "getUpdates calls")
		assert.False(t, c.Running(), "Running")
		assert.Equal(t, 1, lg.count(b165StartMsg), "start log lines")
	})
}

// R4: Stop A, Start B, Stop C: B waits, then returns nil without a loop.
func TestB165R4StopAfterWaitingStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rt, lg := newB165RT(0, 1), &b162Log{}
		c, stopA := b165Held(t, ctx, rt, lg)
		var bErr error
		b := b162Go(func() { bErr = c.Start(ctx) })
		synctest.Wait()
		stopC := b162Go(c.Stop)
		synctest.Wait()
		assert.False(t, b162Done(b), "Start B returned while the old loop was in its request")
		rt.getRelease[0] <- "[]"
		synctest.Wait()
		assert.True(t, b162Done(stopA), "Stop A")
		assert.True(t, b162Done(stopC), "Stop C")
		require.True(t, b162Done(b), "Start B")
		assert.NoError(t, bErr, "Start B overtaken by Stop C")
		time.Sleep(time.Hour)
		synctest.Wait()
		gets, _ := rt.stats()
		assert.Equal(t, 1, gets, "getUpdates calls")
		assert.False(t, c.Running(), "Running")
		assert.Equal(t, 1, lg.count(b165StartMsg), "start log lines")
		assert.Equal(t, 1, lg.count(b165StopMsg), "stop log lines")
	})
}

// R5: two restarts wait for the same loop; exactly one starts a loop, the other gets ErrAlreadyRunning.
func TestB165R5TwoWaitingStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rt, lg := newB165RT(0, 2), &b162Log{}
		c, _ := b165Held(t, ctx, rt, lg)
		var bErr, cErr error
		b := b162Go(func() { bErr = c.Start(ctx) })
		cs := b162Go(func() { cErr = c.Start(ctx) })
		synctest.Wait()
		assert.False(t, b162Done(b), "Start B returned while the old loop was in its request")
		assert.False(t, b162Done(cs), "Start C returned while the old loop was in its request")
		rt.getRelease[0] <- "[]"
		b165Entered(t, rt.getEntered[1], "the new loop's getUpdates call 2 did not begin")
		require.True(t, b162Done(b), "Start B")
		require.True(t, b162Done(cs), "Start C")
		errs := []error{bErr, cErr}
		nils, already := 0, 0
		for _, err := range errs {
			switch {
			case err == nil:
				nils++
			case errors.Is(err, receiver.ErrAlreadyRunning):
				already++
			}
		}
		assert.Equal(t, 1, nils, "one waiting Start wins: %v", errs)
		assert.Equal(t, 1, already, "the other gets ErrAlreadyRunning: %v", errs)
		gets, maxIn := rt.stats()
		assert.Equal(t, 2, gets, "getUpdates calls")
		assert.Equal(t, 1, maxIn, "getUpdates calls in flight at once")
		cancel()
		c.Stop()
	})
}

// R5b: B wins the old loop's end but its delete fails; C, held in its wait until then, starts normally.
func TestB165R5bWaiterAfterFailedReserve(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rt, lg := newB165RT(2, 2), &b162Log{}
		c := b165Client(rt, lg, true)
		rt.delRelease[0] <- true
		require.NoError(t, c.Start(ctx))
		b165Entered(t, rt.getEntered[0], "getUpdates call 1 did not begin")
		stopA := b162Go(c.Stop)
		synctest.Wait()
		var bErr, cErr error
		b := b162Go(func() { bErr = c.Start(ctx) })
		synctest.Wait()
		hooked, free := make(chan struct{}), make(chan struct{})
		var freeOnce sync.Once
		release := func() { freeOnce.Do(func() { close(free) }) }
		defer release() // a failed check before the release must not leave C in its hook
		cctx := &b165Ctx{Context: ctx, hook: func() { close(hooked); <-free }}
		cs := b162Go(func() { cErr = c.Start(cctx) })
		b165Entered(t, hooked, "C not in its Done hook (it did not wait for the old loop)")
		rt.getRelease[0] <- "[]"
		b165Entered(t, rt.delEntered[1], "B's deleteWebhook (call 2) did not begin")
		assert.True(t, b162Done(stopA), "Stop A after the old loop exited")
		rt.delRelease[1] <- false
		synctest.Wait()
		require.True(t, b162Done(b), "Start B after its failed delete")
		b165DeleteFailed(t, bErr)
		release()
		b165Entered(t, rt.getEntered[1], "C's getUpdates call 2 did not begin")
		require.True(t, b162Done(cs), "Start C")
		assert.NoError(t, cErr, "Start C after B's failed reserve")
		assert.True(t, c.Running(), "Running")
		_, maxIn := rt.stats()
		assert.Equal(t, 1, maxIn, "getUpdates calls in flight at once")
		cancel()
		c.Stop()
	})
}

// R6: a loop that ends by itself (its context ends) leaves Running false, and a new Start works.
func TestB165R6LoopEndsByItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx1, cancel1 := context.WithCancel(context.Background())
		defer cancel1()
		rt, lg := newB165RT(0, 2), &b162Log{}
		c := b165Client(rt, lg, false)
		require.NoError(t, c.Start(ctx1))
		b165Entered(t, rt.getEntered[0], "getUpdates call 1 did not begin")
		cancel1()
		synctest.Wait()
		assert.False(t, c.Running(), "Running after the loop ended by itself")
		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		require.NoError(t, c.Start(ctx2), "Start after the loop ended by itself")
		b165Entered(t, rt.getEntered[1], "getUpdates call 2 did not begin")
		gets, _ := rt.stats()
		assert.Equal(t, 2, gets, "getUpdates calls")
		cancel2()
		c.Stop()
	})
}

// b165StressRT (real time): deleteWebhook answers ok (with failDel, a random half of the calls fail) and getUpdates
// an empty batch, each after a random pause of up to 200 µs; it records the most getUpdates calls in flight at once.
type b165StressRT struct {
	failDel   bool
	mu        sync.Mutex
	in, maxIn int
}

func (rt *b165StressRT) RoundTrip(req *http.Request) (*http.Response, error) {
	pause := time.Duration(rand.IntN(200)) * time.Microsecond // #nosec G404 -- test jitter, not security
	if path.Base(req.URL.Path) == "deleteWebhook" {
		time.Sleep(pause)
		return b165Resp(req, !rt.failDel || rand.IntN(2) == 0), nil // #nosec G404 -- test jitter, not security
	}
	rt.mu.Lock()
	rt.in++
	rt.maxIn = max(rt.maxIn, rt.in)
	rt.mu.Unlock()
	defer func() {
		rt.mu.Lock()
		rt.in--
		rt.mu.Unlock()
	}()
	select {
	case <-time.After(pause):
		return b162Resp(req, "[]"), nil
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
}

// S2r (real time, B-162 S2 rule): 6 goroutines make 30 random Start or Stop calls each on one client (webhook delete
// on in odd trials; in every fourth trial half of the deletes fail, c3 O-C3-01), then one more Stop. A wrong order in Start or Stop can let two poll loops run at once. Never
// more than one getUpdates call may be in flight; after the last Stop nothing may run.
func TestB165S2StressReceiver(t *testing.T) {
	for trial := range 300 {
		ctx, cancel := context.WithCancel(context.Background())
		rt := &b165StressRT{failDel: trial%4 == 3}
		c := b165Client(rt, &b162Log{}, trial%2 == 1)
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				for range 30 {
					if rand.IntN(2) == 0 { // #nosec G404 -- test jitter, not security
						_ = c.Start(ctx)
					} else {
						c.Stop()
					}
				}
			})
		}
		if !b162WaitReal(&wg, 20*time.Second) {
			cancel() // no other Stop here: it could hang the test goroutine as well
			t.Fatalf("trial %d: the Start and Stop calls did not return within 20 s", trial)
		}
		final := b162Go(c.Stop)
		select {
		case <-final:
		case <-time.After(10 * time.Second):
			cancel()
			t.Fatalf("trial %d: the last Stop did not return within 10 s", trial)
		}
		cancel()
		rt.mu.Lock()
		in, maxIn := rt.in, rt.maxIn
		rt.mu.Unlock()
		if c.Running() || in != 0 || maxIn > 1 {
			t.Fatalf("trial %d: Running %v, getUpdates in flight %d, most at once %d (want false, 0, <= 1)",
				trial, c.Running(), in, maxIn)
		}
	}
}
