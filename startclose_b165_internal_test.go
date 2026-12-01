package galigo

// B-165: Bot.Start, Bot.Stop and Bot.Close at the same time. Close must reject new Start calls, wait for the
// admitted ones, and close the updates channel only after the last loop exited. Internal test (as B-162): the rows
// replace b.receiver with a PollingClient on an in-memory RoundTripper (synctest bubble, fake time, no socket),
// except S2b, which runs in real time. In the bubble rows the sender's rate limiter ticker keeps fake time moving,
// so every wait for a call to return is bounded.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/receiver"
)

const (
	b165BotStartMsg = "long polling started"
	b165ClosedText  = "galigo: Start after Close"
)

// b173InitClosed is ErrBotClosed as package initialisation set it (B-173). It is set before any test runs, so a
// comparison with it catches a value that Start, Close or an earlier test replaced.
var b173InitClosed = ErrBotClosed

// b165BotRT: the receiver_test b165RT for this package. deleteWebhook call n closes delEntered[n-1] and waits for
// delRelease[n-1] (true = ok, false = HTTP 500); getUpdates call n closes getEntered[n-1] and waits for a result
// array on getRelease[n-1]. Calls past the prepared ones: a delete answers ok at once; a getUpdates is counted and
// waits for the request context.
type b165BotRT struct {
	mu                                   sync.Mutex
	deletes, gets, inFlight, maxInFlight int
	delEntered                           []chan struct{}
	delRelease                           []chan bool
	getEntered                           []chan struct{}
	getRelease                           []chan string
}

func newB165BotRT(dels, gets int) *b165BotRT {
	rt := &b165BotRT{}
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

func (rt *b165BotRT) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if path.Base(req.URL.Path) == "deleteWebhook" {
		rt.mu.Lock()
		rt.deletes++
		n := rt.deletes
		rt.mu.Unlock()
		if n > len(rt.delEntered) {
			return b165BotResp(req, http.StatusOK, `{"ok":true,"result":true}`), nil
		}
		close(rt.delEntered[n-1])
		select {
		case ok := <-rt.delRelease[n-1]:
			if !ok {
				return b165BotResp(req, http.StatusInternalServerError,
					`{"ok":false,"error_code":500,"description":"b165 delete failed"}`), nil
			}
			return b165BotResp(req, http.StatusOK, `{"ok":true,"result":true}`), nil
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
		return b165BotResp(req, http.StatusOK, `{"ok":true,"result":`+result+`}`), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func b165BotResp(req *http.Request, code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{}, Request: req,
		Body: io.NopCloser(strings.NewReader(body))}
}

func (rt *b165BotRT) stats() (deletes, gets int) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.deletes, rt.gets
}

// b165Bot makes a polling Bot whose receiver uses rt, with the webhook delete on or off. The caller defers
// b.sender.Close (with its cancel), as in B-162.
func b165Bot(t *testing.T, rt http.RoundTripper, l *b162BotLog, del bool) *Bot {
	t.Helper()
	logger := slog.New(l)
	b, err := New("123456:b165-token-not-real", WithPolling(30, 100), WithLogger(logger), WithDeleteWebhook(del))
	require.NoError(t, err)
	cfg := receiver.DefaultConfig()
	cfg.Mode = receiver.ModeLongPolling
	cfg.PollingTimeout = 30
	cfg.UpdateDeliveryPolicy = receiver.DeliveryPolicyBlock
	cfg.BaseURL = "http://b165.invalid/bot"
	b.receiver = receiver.NewPollingClient(b.token, b.updates, logger, cfg,
		receiver.WithPollingHTTPClient(&http.Client{Transport: rt}), receiver.WithPollingDeleteWebhook(del))
	return b
}

// b165Arm makes the next record with message msg block until l.free (b162BotLog has no hold method).
func b165Arm(l *b162BotLog, msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holdOn, l.held, l.atHold, l.releaseHold = msg, false, make(chan struct{}), make(chan struct{})
}

// b165Within reports whether ch closes within d of fake time.
func b165Within(ch <-chan struct{}, d time.Duration) bool {
	select {
	case <-ch:
		return true
	case <-time.After(d):
		return false
	}
}

func b165BotEntered(t *testing.T, ch chan struct{}, what string) {
	t.Helper()
	synctest.Wait()
	select {
	case <-ch:
	default:
		t.Fatal(what)
	}
}

// RB1: Close while the first Start is in its webhook delete: Close waits for that Start; no loop runs.
func TestB165RB1CloseDuringDelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		rt, lg := newB165BotRT(1, 1), &b162BotLog{}
		b := b165Bot(t, rt, lg, true)
		defer func() { cancel(); _ = b.sender.Close() }()
		var startErr, closeErr error
		start := b162BotGo(func() { startErr = b.Start(ctx) })
		b165BotEntered(t, rt.delEntered[0], "deleteWebhook call 1 did not begin")
		closed := b162BotGo(func() { closeErr = b.Close() })
		synctest.Wait()
		time.Sleep(time.Hour)
		synctest.Wait()
		assert.False(t, b162BotDone(closed), "Close returned while Start was in its delete")
		assert.True(t, b162Open(b.updates), "updates channel closed while Start was in its delete")
		rt.delRelease[0] <- true
		require.True(t, b165Within(start, time.Hour), "Start after the delete")
		require.True(t, b165Within(closed, time.Hour), "Close after Start returned")
		assert.NoError(t, startErr, "Start overtaken by Close")
		assert.NoError(t, closeErr, "Close")
		assert.True(t, b162Closed(b.updates), "updates channel after Close")
		_, gets := rt.stats()
		assert.Equal(t, 0, gets, "getUpdates calls")
		assert.Equal(t, 0, lg.count(b165BotStartMsg), "start log lines")
	})
}

// RB2: Start after Close returns ErrBotClosed and sends nothing.
func TestB165RB2StartAfterClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		rt := newB165BotRT(0, 0)
		b := b165Bot(t, rt, &b162BotLog{}, true)
		defer func() { cancel(); _ = b.sender.Close() }()
		require.NoError(t, b.Close())
		var startErr error
		start := b162BotGo(func() { startErr = b.Start(ctx) })
		require.True(t, b165Within(start, time.Hour), "Start after Close")
		assert.EqualError(t, startErr, b165ClosedText, "Start after Close")
		assert.ErrorIs(t, startErr, ErrBotClosed, "Start after Close: errors.Is")
		assert.Same(t, b173InitClosed, startErr, "Start after Close: the init value")
		deletes, gets := rt.stats()
		assert.Equal(t, 0, deletes, "deleteWebhook calls")
		assert.Equal(t, 0, gets, "getUpdates calls")
	})
}

// RB3: Stop A, Start B, Close while the old loop is in its request; a Start D after Close began is rejected.
// B never reaches "long polling started" (the armed hold would block it there).
func TestB165RB3CloseWithWaitingStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		rt, lg := newB165BotRT(0, 1), &b162BotLog{}
		b := b165Bot(t, rt, lg, false)
		defer func() { cancel(); _ = b.sender.Close() }()
		require.NoError(t, b.Start(ctx))
		b165BotEntered(t, rt.getEntered[0], "getUpdates call 1 did not begin")
		aErr := b.Start(ctx) // B-173: a second Start on the open bot gets the receiver's refusal
		assert.ErrorIs(t, aErr, receiver.ErrAlreadyRunning, "second Start on the open bot")
		assert.Same(t, receiver.ErrAlreadyRunning, aErr, "second Start on the open bot: the receiver's value, unwrapped")
		assert.NotErrorIs(t, aErr, ErrBotClosed, "second Start on the open bot")
		b165Arm(lg, b165BotStartMsg)
		defer lg.free()
		stopA := b162BotGo(b.Stop)
		synctest.Wait()
		var bErr, dErr, closeErr error
		start := b162BotGo(func() { bErr = b.Start(ctx) })
		synctest.Wait()
		closed := b162BotGo(func() { closeErr = b.Close() })
		synctest.Wait()
		d := b162BotGo(func() { dErr = b.Start(ctx) })
		require.True(t, b165Within(d, time.Minute), "Start D while Close stops the old loop")
		assert.EqualError(t, dErr, b165ClosedText, "Start D after Close began")
		assert.ErrorIs(t, dErr, ErrBotClosed, "Start D after Close began: errors.Is")
		assert.Same(t, b173InitClosed, dErr, "Start D after Close began: the init value")
		rt.getRelease[0] <- "[]"
		require.True(t, b165Within(stopA, time.Hour), "Stop A after the old loop exited")
		require.True(t, b165Within(start, time.Hour), "Start B after the old loop exited")
		require.True(t, b165Within(closed, time.Hour), "Close after the old loop exited")
		assert.NoError(t, bErr, "Start B overtaken by Close")
		assert.NoError(t, closeErr, "Close")
		deletes, gets := rt.stats()
		assert.Equal(t, 0, deletes, "deleteWebhook calls")
		assert.Equal(t, 1, gets, "getUpdates calls")
		assert.Equal(t, 1, lg.count(b165BotStartMsg), "start log lines")
		assert.True(t, b162Closed(b.updates), "updates channel after Close")
	})
}

// RB5: a Start while Close waits for an admitted Start (held in its delete) is rejected, and Close keeps waiting.
func TestB165RB5StartWhileCloseWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		rt := newB165BotRT(1, 0)
		b := b165Bot(t, rt, &b162BotLog{}, true)
		defer func() { cancel(); _ = b.sender.Close() }()
		var aErr, cErr error
		a := b162BotGo(func() { aErr = b.Start(ctx) })
		b165BotEntered(t, rt.delEntered[0], "deleteWebhook call 1 did not begin")
		closed := b162BotGo(func() { _ = b.Close() })
		synctest.Wait()
		c := b162BotGo(func() { cErr = b.Start(ctx) })
		require.True(t, b165Within(c, time.Minute), "Start C while Close waits")
		assert.EqualError(t, cErr, b165ClosedText, "Start C while Close waits")
		assert.ErrorIs(t, cErr, ErrBotClosed, "Start C while Close waits: errors.Is")
		assert.Same(t, b173InitClosed, cErr, "Start C while Close waits: the init value")
		assert.False(t, b162BotDone(closed), "Close returned while an admitted Start was in its delete")
		assert.True(t, b162Open(b.updates), "updates channel closed while an admitted Start was in its delete")
		deletes, gets := rt.stats()
		assert.Equal(t, 1, deletes, "deleteWebhook calls")
		assert.Equal(t, 0, gets, "getUpdates calls")
		rt.delRelease[0] <- true
		require.True(t, b165Within(a, time.Hour), "Start A after its delete")
		require.True(t, b165Within(closed, time.Hour), "Close after Start A returned")
		assert.NoError(t, aErr, "Start A overtaken by Close")
	})
}

// RB7a: Start A is held in its own "long polling started" record after its loop was committed; Stop joins the
// loop and returns; Close must still wait for A.
func TestB165RB7aCloseWaitsForStartInLog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		rt, lg := newB165BotRT(0, 1), &b162BotLog{}
		b := b165Bot(t, rt, lg, false)
		defer func() { cancel(); _ = b.sender.Close() }()
		b165Arm(lg, b165BotStartMsg)
		defer lg.free()
		var aErr error
		a := b162BotGo(func() { aErr = b.Start(ctx) })
		b165BotEntered(t, rt.getEntered[0], "getUpdates call 1 did not begin")
		b165BotEntered(t, lg.atHold, "Start A did not reach its start log record")
		stop := b162BotGo(b.Stop)
		synctest.Wait()
		rt.getRelease[0] <- "[]"
		require.True(t, b165Within(stop, time.Hour), "Stop after the loop exited")
		closed := b162BotGo(func() { _ = b.Close() })
		synctest.Wait()
		time.Sleep(time.Hour)
		synctest.Wait()
		assert.False(t, b162BotDone(closed), "Close returned while Start A was in its log record")
		assert.True(t, b162Open(b.updates), "updates channel closed while Start A was in its log record")
		lg.free()
		require.True(t, b165Within(a, time.Hour), "Start A after its log record was freed")
		assert.NoError(t, aErr, "Start A")
		require.True(t, b165Within(closed, time.Hour), "Close after Start A returned")
		assert.True(t, b162Closed(b.updates), "updates channel after Close")
	})
}

// RB7b: as RB7a, plus Start B admitted before Close and held in its delete (call 2). A returns first; Close must
// still wait for B.
func TestB165RB7bCloseWaitsForEveryStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		rt, lg := newB165BotRT(2, 1), &b162BotLog{}
		b := b165Bot(t, rt, lg, true)
		defer func() { cancel(); _ = b.sender.Close() }()
		rt.delRelease[0] <- true
		b165Arm(lg, b165BotStartMsg)
		defer lg.free()
		var aErr, bErr error
		a := b162BotGo(func() { aErr = b.Start(ctx) })
		b165BotEntered(t, rt.getEntered[0], "getUpdates call 1 did not begin")
		b165BotEntered(t, lg.atHold, "Start A did not reach its start log record")
		stop := b162BotGo(b.Stop)
		synctest.Wait()
		rt.getRelease[0] <- "[]"
		require.True(t, b165Within(stop, time.Hour), "Stop after the loop exited")
		bs := b162BotGo(func() { bErr = b.Start(ctx) })
		b165BotEntered(t, rt.delEntered[1], "Start B's deleteWebhook (call 2) did not begin")
		closed := b162BotGo(func() { _ = b.Close() })
		synctest.Wait()
		lg.free()
		require.True(t, b165Within(a, time.Hour), "Start A after its log record was freed")
		assert.NoError(t, aErr, "Start A")
		synctest.Wait()
		assert.False(t, b162BotDone(closed), "Close returned while Start B was in its delete")
		assert.True(t, b162Open(b.updates), "updates channel closed while Start B was in its delete")
		rt.delRelease[1] <- true
		require.True(t, b165Within(bs, time.Hour), "Start B after its delete")
		assert.NoError(t, bErr, "Start B overtaken by Close")
		require.True(t, b165Within(closed, time.Hour), "Close after Start B returned")
		assert.True(t, b162Closed(b.updates), "updates channel after Close")
	})
}

// b165StressRT (real time): deleteWebhook answers ok and getUpdates one new update, each after a random pause of up to
// 200 µs; it records the most getUpdates calls in flight at once.
type b165StressRT struct {
	mu              sync.Mutex
	next, in, maxIn int
}

func (rt *b165StressRT) RoundTrip(req *http.Request) (*http.Response, error) {
	pause := time.Duration(rand.IntN(200)) * time.Microsecond // #nosec G404 -- test jitter, not security
	if path.Base(req.URL.Path) == "deleteWebhook" {
		time.Sleep(pause)
		return b165BotResp(req, http.StatusOK, `{"ok":true,"result":true}`), nil
	}
	rt.mu.Lock()
	rt.next++
	id := rt.next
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
		return b165BotResp(req, http.StatusOK, `{"ok":true,"result":[{"update_id":`+strconv.Itoa(id)+`}]}`), nil
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
}

// S2b (real time, B-162 S2 rule): on a new Bot per trial (webhook delete on in odd trials), 6 goroutines make 20
// random Start or Stop calls each while one Close runs, released together (Close after a random pause of up to 2 ms
// in two trials of three). A reader drains the updates channel until it closes. Never more than one getUpdates call
// may be in flight; the channel must close (no send after it closed); after every call returned nothing may run.
func TestB165S2StressBot(t *testing.T) {
	for trial := range 300 {
		ctx, cancel := context.WithCancel(context.Background())
		rt := &b165StressRT{}
		b := b165Bot(t, rt, &b162BotLog{}, trial%2 == 1)
		drained, quit := make(chan struct{}), make(chan struct{})
		go func() {
			for {
				select {
				case _, ok := <-b.updates:
					if !ok {
						close(drained)
						return
					}
				case <-quit: // the test gave up on this trial
					return
				}
			}
		}()
		gate, all := make(chan struct{}), make(chan struct{})
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				<-gate
				for range 20 {
					if rand.IntN(3) < 2 { // #nosec G404 -- test jitter, not security
						_ = b.Start(ctx)
					} else {
						b.Stop()
					}
				}
			})
		}
		wg.Go(func() {
			<-gate
			if trial%3 != 0 {
				time.Sleep(time.Duration(rand.IntN(2000)) * time.Microsecond) // #nosec G404 -- test jitter, not security
			}
			_ = b.Close()
		})
		go func() {
			wg.Wait()
			close(all)
		}()
		close(gate)
		returned := b165WithinReal(all, 20*time.Second)
		closed := b165WithinReal(drained, 10*time.Second)
		cancel()
		rt.mu.Lock()
		in, maxIn := rt.in, rt.maxIn
		rt.mu.Unlock()
		close(quit)
		if !returned || !closed || b.receiver.Running() || in != 0 || maxIn > 1 {
			_ = b.sender.Close() // Close may not have reached it; no second Close here, it could hang
			t.Fatalf("trial %d: calls returned %v, updates closed %v, Running %v, getUpdates in flight %d, most at "+
				"once %d (want true, true, false, 0, <= 1)", trial, returned, closed, b.receiver.Running(), in, maxIn)
		}
	}
}

// b165WithinReal reports whether ch closes within d of real time.
func b165WithinReal(ch <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ch:
		return true
	case <-t.C:
		return false
	}
}

// B-173 R5: a Start that Close admitted keeps the receiver's error (the whole value, not ErrBotClosed), and a second
// Start while the first deletes its webhook gets the receiver's refusal. The fake token and the fixture's
// description share "b165", so the B-71 scrub prints "[REDACTED] delete failed".
func TestB173AdmittedStartKeepsReceiverError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		rt := newB165BotRT(1, 0)
		b := b165Bot(t, rt, &b162BotLog{}, true)
		defer func() { cancel(); _ = b.sender.Close() }()
		var startErr, closeErr error
		start := b162BotGo(func() { startErr = b.Start(ctx) })
		b165BotEntered(t, rt.delEntered[0], "deleteWebhook call 1 did not begin")
		aErr := b.Start(ctx)
		assert.ErrorIs(t, aErr, receiver.ErrAlreadyRunning, "second Start while the first deletes its webhook")
		assert.Same(t, receiver.ErrAlreadyRunning, aErr,
			"second Start while the first deletes its webhook: the receiver's value, unwrapped")
		assert.NotErrorIs(t, aErr, ErrBotClosed, "second Start while the first deletes its webhook")
		closed := b162BotGo(func() { closeErr = b.Close() })
		synctest.Wait()
		assert.False(t, b162BotDone(closed), "Close returned while an admitted Start was in its delete")
		rt.delRelease[0] <- false
		require.True(t, b165Within(start, time.Hour), "Start after the failed delete")
		require.True(t, b165Within(closed, time.Hour), "Close after Start returned")
		assert.EqualError(t, startErr, "failed to delete webhook: telegram API error 500: [REDACTED] delete failed",
			"admitted Start")
		var apiErr *receiver.APIError
		require.ErrorAs(t, startErr, &apiErr, "admitted Start: the receiver's cause")
		assert.Same(t, apiErr, errors.Unwrap(startErr), "admitted Start: the immediate cause")
		assert.Equal(t, 500, apiErr.Code, "APIError.Code")
		assert.NotErrorIs(t, startErr, ErrBotClosed, "admitted Start")
		assert.NoError(t, closeErr, "Close")
	})
}

// B-173 R7: a Start that waits for a stopping loop and was admitted before Close keeps its context error.
func TestB173AdmittedStartKeepsCtxError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		ctxB, cancelB := context.WithCancel(context.Background())
		rt, lg := newB165BotRT(0, 1), &b162BotLog{}
		b := b165Bot(t, rt, lg, false)
		defer func() { cancelB(); cancel(); _ = b.sender.Close() }()
		require.NoError(t, b.Start(ctx))
		b165BotEntered(t, rt.getEntered[0], "getUpdates call 1 did not begin")
		stopA := b162BotGo(b.Stop)
		synctest.Wait()
		var bErr, closeErr error
		start := b162BotGo(func() { bErr = b.Start(ctxB) })
		synctest.Wait()
		closed := b162BotGo(func() { closeErr = b.Close() })
		synctest.Wait()
		cancelB()
		require.True(t, b165Within(start, time.Minute), "Start B after its context ended")
		assert.ErrorIs(t, bErr, context.Canceled, "admitted Start B")
		assert.Same(t, context.Canceled, bErr, "admitted Start B: the receiver's value, unwrapped")
		assert.EqualError(t, bErr, "context canceled", "admitted Start B")
		assert.NotErrorIs(t, bErr, ErrBotClosed, "admitted Start B")
		rt.getRelease[0] <- "[]"
		require.True(t, b165Within(stopA, time.Hour), "Stop A after the old loop exited")
		require.True(t, b165Within(closed, time.Hour), "Close after the old loop exited")
		assert.NoError(t, closeErr, "Close")
		assert.Equal(t, 1, lg.count(b165BotStartMsg), "start log lines")
		assert.True(t, b162Closed(b.updates), "updates channel after Close")
	})
}

// B-173 R9 (c3 O-C3-05): like R7, but Start B's context ends by its deadline: Start B keeps context.DeadlineExceeded.
func TestB173AdmittedStartKeepsDeadlineError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		ctxB, cancelB := context.WithTimeout(context.Background(), time.Minute)
		rt, lg := newB165BotRT(0, 1), &b162BotLog{}
		b := b165Bot(t, rt, lg, false)
		defer func() { cancelB(); cancel(); _ = b.sender.Close() }()
		require.NoError(t, b.Start(ctx))
		b165BotEntered(t, rt.getEntered[0], "getUpdates call 1 did not begin")
		stopA := b162BotGo(b.Stop)
		synctest.Wait()
		var bErr, closeErr error
		start := b162BotGo(func() { bErr = b.Start(ctxB) })
		synctest.Wait()
		closed := b162BotGo(func() { closeErr = b.Close() })
		synctest.Wait()
		time.Sleep(2 * time.Minute) // fake time: ctxB passes its deadline
		require.True(t, b165Within(start, time.Minute), "Start B after its context ended")
		assert.ErrorIs(t, bErr, context.DeadlineExceeded, "admitted Start B")
		assert.IsType(t, context.DeadlineExceeded, bErr, "admitted Start B: the receiver's value, unwrapped")
		assert.Equal(t, context.DeadlineExceeded, bErr, "admitted Start B: the receiver's value, unwrapped")
		assert.EqualError(t, bErr, "context deadline exceeded", "admitted Start B")
		assert.NotErrorIs(t, bErr, ErrBotClosed, "admitted Start B")
		rt.getRelease[0] <- "[]"
		require.True(t, b165Within(stopA, time.Hour), "Stop A after the old loop exited")
		require.True(t, b165Within(closed, time.Hour), "Close after the old loop exited")
		assert.NoError(t, closeErr, "Close")
		assert.Equal(t, 1, lg.count(b165BotStartMsg), "start log lines")
		assert.True(t, b162Closed(b.updates), "updates channel after Close")
	})
}
