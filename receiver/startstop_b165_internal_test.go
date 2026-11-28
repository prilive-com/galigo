package receiver

// B-165 white-box rows. b165LoopDone gives tests the current loop's done channel (it replaces c.wg.Wait). R3b
// checks the recheck of the Start context after the wait for an old loop; RP1 checks in a child process that a
// panicking poll loop does not close done; RG checks that a poll goroutine ended by runtime.Goexit closes it and
// clears running; RM1 checks that Stop clears running only under c.mu. The black-box rows are in
// startstop_b165_test.go.

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/internal/testutil"
)

// b165LoopDone returns the current loop's done channel, read under c.mu; a closed channel when no loop was started.
func b165LoopDone(c *PollingClient) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return c.done
}

// b165ProbeCtx: each Done() or Err() call made from (*PollingClient).Start (found in the first 8 caller frames)
// checks with TryLock that c.mu is not held; a failure is recorded. The context.Context contract holds.
type b165ProbeCtx struct {
	context.Context
	c   *PollingClient
	mu  sync.Mutex
	bad []string
}

func (p *b165ProbeCtx) probe(name string) {
	if !b165iFromStart() {
		return
	}
	if p.c.mu.TryLock() {
		p.c.mu.Unlock()
		return
	}
	p.mu.Lock()
	p.bad = append(p.bad, name+" called under c.mu")
	p.mu.Unlock()
}

func (p *b165ProbeCtx) Done() <-chan struct{} { p.probe("Done"); return p.Context.Done() }
func (p *b165ProbeCtx) Err() error            { p.probe("Err"); return p.Context.Err() }

func (p *b165ProbeCtx) violations() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.bad...)
}

func b165iFromStart() bool {
	pc := make([]uintptr, 8)
	frames := runtime.CallersFrames(pc[:runtime.Callers(3, pc)])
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

// b165RowR3b: a real old loop is in its request; Stop A waits for it and Start B waits for its done. Under c.mu the
// test lets the loop exit (done closes while B is parked on it), cancels B's context and, with bump, also counts a
// Stop. B must return its context's error and start nothing; no ctx method may run under c.mu.
func b165RowR3b(t *testing.T, bump bool) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rt := &b162iRT{entered: make(chan struct{}), release: make(chan string, 1)}
		lg := testutil.NewLogRecorder()
		c := b162iClient(rt, lg, 0)
		require.NoError(t, c.Start(ctx))
		synctest.Wait()
		stopA := b162iGo(c.Stop)
		synctest.Wait()
		bctx, bcancel := context.WithCancel(context.Background())
		defer bcancel()
		pctx := &b165ProbeCtx{Context: bctx, c: c}
		var bErr error
		b := b162iGo(func() { bErr = c.Start(pctx) })
		synctest.Wait()
		require.False(t, b162iDone(b), "Start B returned while the old loop was in its request")
		d := b165LoopDone(c)
		c.mu.Lock()
		rt.release <- "[]"
		select {
		case <-d:
		case <-time.After(time.Hour):
			t.Error("the old loop did not exit")
		}
		bcancel()
		if bump {
			c.stops++
		}
		c.mu.Unlock()
		synctest.Wait()
		require.True(t, b162iDone(b), "Start B after the old loop exited")
		assert.ErrorIs(t, bErr, context.Canceled, "Start B whose context ended while it waited")
		assert.True(t, b162iDone(stopA), "Stop A")
		assert.False(t, c.Running(), "Running")
		rt.mu.Lock()
		calls := rt.calls
		rt.mu.Unlock()
		assert.Equal(t, 1, calls, "getUpdates calls")
		assert.Equal(t, 1, b162iCount(lg, "long polling started"), "start log lines")
		assert.Empty(t, pctx.violations(), "ctx methods called while c.mu was held")
	})
}

// b165RowR3bCancelFirst (c3 O-C3-02): the same staging, but B's context ends while the old loop is still in its
// request, so B returns from its first wait. No ctx method may run under c.mu there either. The old request is
// released only after B has returned.
func b165RowR3bCancelFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rt := &b162iRT{entered: make(chan struct{}), release: make(chan string, 1)}
		lg := testutil.NewLogRecorder()
		c := b162iClient(rt, lg, 0)
		require.NoError(t, c.Start(ctx))
		synctest.Wait()
		stopA := b162iGo(c.Stop)
		synctest.Wait()
		bctx, bcancel := context.WithCancel(context.Background())
		defer bcancel()
		pctx := &b165ProbeCtx{Context: bctx, c: c}
		var bErr error
		b := b162iGo(func() { bErr = c.Start(pctx) })
		synctest.Wait()
		require.False(t, b162iDone(b), "Start B returned while the old loop was in its request")
		bcancel()
		synctest.Wait()
		done := b162iDone(b)
		rt.release <- "[]"
		synctest.Wait()
		require.True(t, done, "Start B after its context ended, while the old loop was in its request")
		assert.ErrorIs(t, bErr, context.Canceled, "Start B")
		assert.True(t, b162iDone(stopA), "Stop A")
		assert.False(t, c.Running(), "Running")
		assert.Equal(t, 1, b162iCount(lg, "long polling started"), "start log lines")
		assert.Empty(t, pctx.violations(), "ctx methods called while c.mu was held")
	})
}

func TestB165R3bCancelWinsAfterWait(t *testing.T) {
	t.Run("no_stop", func(t *testing.T) { b165RowR3b(t, false) })
	t.Run("stop_too", func(t *testing.T) { b165RowR3b(t, true) })
	t.Run("cancel_first", b165RowR3bCancelFirst)
}

// b165Panic is the value the RP1 child's transport panics with; String reports whether done was closed when
// the runtime printed it (Go runs the deferred calls before it prints the value).
type b165Panic struct{ c *PollingClient }

func (p b165Panic) String() string {
	p.c.mu.Lock()
	d := p.c.done
	p.c.mu.Unlock()
	if d == nil {
		return "B165-RP1-DONE-NIL"
	}
	select {
	case <-d:
		return "B165-RP1-DONE-CLOSED"
	default:
		return "B165-RP1-DONE-OPEN"
	}
}

type b165PanicRT struct{ c *PollingClient }

func (rt *b165PanicRT) RoundTrip(*http.Request) (*http.Response, error) { panic(b165Panic{rt.c}) }

// RP1 (real time): a poll loop that panics must not close done, so a Stop or a waiting Start cannot return and
// let the program end before the panic is printed. The child process (B165_RP1_CHILD=1) panics; the parent checks
// its exit code and output.
func TestB165RP1PanicKeepsDoneOpen(t *testing.T) {
	if os.Getenv("B165_RP1_CHILD") == "1" {
		rt := &b165PanicRT{}
		c := b162iClient(&b162iRT{}, testutil.NewLogRecorder(), 0)
		c.client = &http.Client{Transport: rt}
		rt.c = c
		require.NoError(t, c.Start(context.Background()))
		time.Sleep(10 * time.Second)
		t.Fatal("child: the poll loop did not panic")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	exe, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestB165RP1PanicKeepsDoneOpen$", "-test.count=1") // #nosec G204 -- exe is this test binary; the arguments are fixed flags
	cmd.Env = append(os.Environ(), "B165_RP1_CHILD=1")
	out, err := cmd.CombinedOutput()
	require.Error(t, err, "the child must exit with an error (its loop panics)")
	assert.Contains(t, string(out), "B165-RP1-DONE-OPEN", "the panic value printed while done was still open")
	assert.NotContains(t, string(out), "child: the poll loop did not panic", fmt.Sprintf("exit: %v", err))
}

type b165GoexitRT struct{}

func (b165GoexitRT) RoundTrip(*http.Request) (*http.Response, error) {
	runtime.Goexit() // ends the poll goroutine with no return and no panic
	return nil, nil
}

// RG: a transport (or a log handler) that calls runtime.Goexit, as t.FailNow does, ends the poll goroutine without a
// return or a panic. Running must be false before any Stop, and done must still close, so Stop returns.
func TestB165RGGoexitClosesDone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c := b162iClient(&b162iRT{}, testutil.NewLogRecorder(), 0)
		c.client = &http.Client{Transport: b165GoexitRT{}}
		require.NoError(t, c.Start(ctx))
		synctest.Wait()
		assert.False(t, c.Running(), "Running after the poll goroutine ended, before Stop")
		stop := b162iGo(c.Stop)
		synctest.Wait()
		if !b162iDone(stop) {
			t.Error("Stop did not return after the poll goroutine ended with runtime.Goexit")
			c.mu.Lock()
			d := c.done
			c.mu.Unlock()
			close(d) // free the stuck Stop, so the bubble can end
			<-stop
		}
		assert.False(t, c.Running(), "Running")
	})
}

// RM1 (real time): while the test holds c.mu, a Stop on another goroutine must not change Running, because Stop
// clears running under the lock (a Stop that clears it before the lock lets a racing Start reserve a second loop).
// Running must stay true for 1000 yields; then the test unlocks and Stop returns.
func TestB165RM1StopClearsRunningUnderLock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt := &b162iRT{entered: make(chan struct{}), release: make(chan string, 1)}
	c := b162iClient(rt, testutil.NewLogRecorder(), 0)
	require.NoError(t, c.Start(ctx))
	c.mu.Lock()
	stop := b162iGo(c.Stop)
	changed := false
	for range 1000 {
		runtime.Gosched()
		if !c.Running() {
			changed = true
			break
		}
	}
	c.mu.Unlock()
	cancel()
	select {
	case <-stop:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not return within 10 s after the unlock")
	}
	assert.False(t, changed, "Running changed while c.mu was held: Stop cleared it outside the lock")
	assert.False(t, c.Running(), "Running after Stop")
}
