package receiver

// B-170 white-box rows: the first return of a deliverer that waits. When deliverDropOldest or deliverBlocking leaves
// on ctx end or Stop, it must return the exit's error at once and keep the offset. These rows call deliverUpdate
// directly, so they also see a wrong exit that returns nil and then handles the next update without a select (a fast
// path), which the batch rows cannot see. TestB170ReadyExit also takes the exits at offset 101 while the buffer can
// move (room to send, or an update to drop). TestB170StopBatchRoom runs deliverUpdates with Stop ready while the
// buffer has room. The batch rows (deliverUpdates stops the batch) are in dropoldest_b170_test.go.

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/prilive-com/galigo/tg"
)

// b170iCtx cancels itself at 100 Done() or Deadline() calls (any caller): a deliverer that calls itself again on an
// exit fails the row instead of overflowing the stack.
type b170iCtx struct {
	context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	calls  int
}

func (c *b170iCtx) tick() {
	c.mu.Lock()
	c.calls++
	n := c.calls
	c.mu.Unlock()
	if n == 100 {
		c.cancel()
	}
}

func (c *b170iCtx) Done() <-chan struct{} {
	c.tick()
	return c.Context.Done()
}

func (c *b170iCtx) Deadline() (time.Time, bool) {
	c.tick()
	return c.Context.Deadline()
}

func TestB170DirectExit(t *testing.T) {
	for _, pol := range []struct {
		name    string
		policy  UpdateDeliveryPolicy
		timeout time.Duration // UpdateDeliveryTimeout
	}{
		{"dropoldest", DeliveryPolicyDropOldest, 0},
		{"dropoldest-timeout", DeliveryPolicyDropOldest, 5 * time.Second},
		{"block", DeliveryPolicyBlock, 0},
		{"block-timeout", DeliveryPolicyBlock, 5 * time.Second},
	} {
		for _, exit := range []string{"cancel", "deadline", "stop"} {
			t.Run(pol.name+"/"+exit, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var parent context.Context
					var cancel context.CancelFunc
					if exit == "deadline" {
						parent, cancel = context.WithTimeout(context.Background(), time.Second)
					} else {
						parent, cancel = context.WithCancel(context.Background())
					}
					t.Cleanup(cancel)
					ctx := &b170iCtx{Context: parent, cancel: cancel}
					c := &PollingClient{
						updates:         make(chan tg.Update), // nobody reads: the deliverer waits to send 10000
						stopCh:          make(chan struct{}),
						logger:          slog.New(slog.DiscardHandler),
						deliveryPolicy:  pol.policy,
						deliveryTimeout: pol.timeout,
					}
					errc := make(chan error, 1)
					go func() { errc <- c.deliverUpdate(ctx, tg.Update{UpdateID: 10000}) }()
					synctest.Wait()
					t0 := time.Now()
					var wait time.Duration
					switch exit {
					case "cancel":
						cancel()
					case "deadline":
						wait = time.Second // bubble time: to the deadline
						time.Sleep(wait)
					case "stop":
						close(c.stopCh)
					}
					synctest.Wait()
					assert.Equal(t, wait, time.Since(t0), "bubble time until the exit returned")
					if err, ok := b170iReturn(t, c, cancel, errc); ok {
						switch exit {
						case "cancel":
							assert.ErrorIs(t, err, context.Canceled, "the exit's error")
						case "deadline":
							assert.ErrorIs(t, err, context.DeadlineExceeded, "the exit's error")
						case "stop":
							assert.EqualError(t, err, "stop signal received", "the exit's error")
						}
					}
					assert.Zero(t, c.Offset(), "Offset")
				})
			})
		}
	}
}

// b170iReturn reads the first return of a deliverUpdate that runs in a goroutine and sends its result to errc, after
// synctest.Wait(). When nothing came, the row fails, both exits are opened (cancel, and stopCh closed if it is still
// open) and the update channel is read (until it is closed) while it waits for the return, so a late deliverer ends
// before the bubble does. A deliverer that never returns is reported by synctest (deadlock) or the test timeout. It
// reports whether the deliverer returned at the exit.
func b170iReturn(t *testing.T, c *PollingClient, cancel context.CancelFunc, errc <-chan error) (error, bool) {
	t.Helper()
	select {
	case err := <-errc:
		return err, true
	default:
	}
	t.Error("deliverUpdate did not return at the exit")
	cancel()
	select {
	case <-c.stopCh:
	default:
		close(c.stopCh)
	}
	updates := c.updates
	for {
		select {
		case <-errc:
			return nil, false
		case _, ok := <-updates:
			if !ok {
				updates = nil // closed: a nil channel case never proceeds
			}
		}
	}
}

// b170rCtx makes room in the update channel at its first Done() call: it takes one update (if there is one) and
// records it. deliverDropOldest's outer send has no context case, so the first Done() call is made when its inner
// select is entered, before that select chooses (Go spec, "Select statements": the operands are evaluated once, on
// entry). A deliverer that calls Done() before that select (for example an early context check) moves the hook there.
type b170rCtx struct {
	context.Context
	ch    chan tg.Update
	mu    sync.Mutex
	done  bool
	taken []int
}

func (c *b170rCtx) Done() <-chan struct{} {
	c.mu.Lock()
	if !c.done {
		c.done = true
		select {
		case u := <-c.ch:
			c.taken = append(c.taken, u.UpdateID)
		default:
		}
	}
	c.mu.Unlock()
	return c.Context.Done()
}

func (c *b170rCtx) took() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.taken
}

// TestB170ReadyExit: the exit is ready before deliverUpdate(10000) chooses, and so is a send or a drop, at offset 101
// (the steady state after the first batch). Starts, each with a buffer of 1:
//   - full: it holds 100, so DropOldest's inner select has the drop and the exit ready;
//   - room (DropOldest): it holds 100 and b170rCtx takes 100 at the first Done() call, so the inner select has the send
//     and the exit ready (B-170's DropOldest EXITROOM);
//   - room (Block): it is empty, so the send and the exit are ready.
//
// The select takes one ready case at random (Go spec, "Select statements"), so each of the 64 tries ends in one of
// two exact states: the exit (its own error at once, offset 101, the buffer as it was after the hook, no drops) or
// the send (nil, offset 10001, the buffer [10000], full: 100 dropped). A wrong exit that returns nil, the wrong error,
// late, or moves the offset only when the buffer has room, only with a buffer, only above offset 0, or only for one
// error kind, gives a mixed state. The exit branch must be seen: if the select's choices are independent and uniform,
// the correct code fails that check with a probability of about 2^-64 per leaf. A send is allowed, not required
// (docs/architecture.md: while the poller stops it can still send an update when the channel has space). The exit
// check pins the current design (one select that holds the exit and the send); no docs rule asks for the exit when a
// send is ready, so a send-first design fails it and must change these rows.
func TestB170ReadyExit(t *testing.T) {
	for _, pol := range []struct {
		name    string
		policy  UpdateDeliveryPolicy
		timeout time.Duration // UpdateDeliveryTimeout
		fill    bool          // the buffer holds 100 at the start
		hook    bool          // b170rCtx takes 100 at the first Done() call
	}{
		{"dropoldest-full", DeliveryPolicyDropOldest, 0, true, false},
		{"dropoldest-timeout-full", DeliveryPolicyDropOldest, 5 * time.Second, true, false},
		{"dropoldest-room", DeliveryPolicyDropOldest, 0, true, true},
		{"dropoldest-timeout-room", DeliveryPolicyDropOldest, 5 * time.Second, true, true},
		{"block-room", DeliveryPolicyBlock, 0, false, false},
		{"block-timeout-room", DeliveryPolicyBlock, 5 * time.Second, false, false},
	} {
		for _, exit := range []string{"cancel", "deadline", "stop"} {
			t.Run(pol.name+"/"+exit, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					exits := 0
					for range 64 {
						var parent context.Context
						var cancel context.CancelFunc
						if exit == "deadline" {
							parent, cancel = context.WithTimeout(context.Background(), time.Second)
						} else {
							parent, cancel = context.WithCancel(context.Background())
						}
						var drops []int
						c := &PollingClient{
							updates:         make(chan tg.Update, 1),
							stopCh:          make(chan struct{}),
							logger:          slog.New(slog.DiscardHandler),
							deliveryPolicy:  pol.policy,
							deliveryTimeout: pol.timeout,
							onUpdateDropped: func(id int, _ string) { drops = append(drops, id) },
						}
						c.offset.Store(101)
						if pol.fill {
							c.updates <- tg.Update{UpdateID: 100}
						}
						rctx := &b170rCtx{Context: parent, ch: c.updates}
						if !pol.hook {
							rctx.done = true
						}
						switch exit {
						case "cancel":
							cancel()
						case "deadline":
							time.Sleep(time.Second) // bubble time: to the deadline
							<-parent.Done()         // the timer's cancel can run after the sleep ends at the same instant
						case "stop":
							close(c.stopCh)
						}
						errc := make(chan error, 1)
						t0 := time.Now()
						go func() { errc <- c.deliverUpdate(rctx, tg.Update{UpdateID: 10000}) }()
						synctest.Wait()
						err, returned := b170iReturn(t, c, cancel, errc)
						cancel()
						if !returned {
							return
						}
						assert.Zero(t, time.Since(t0), "bubble time until deliverUpdate returned")
						var left []int
						for more := true; more; {
							select {
							case u, ok := <-c.updates:
								if !ok {
									t.Error("the update channel is closed")
									return
								}
								left = append(left, u.UpdateID)
							default:
								more = false
							}
						}
						var wantTaken, wantLeft, wantDrops []int
						if pol.hook {
							wantTaken = []int{100}
						}
						wantOffset := int64(101)
						if err != nil {
							exits++
							if pol.fill && !pol.hook {
								wantLeft = []int{100}
							}
						} else {
							wantOffset, wantLeft = 10001, []int{10000}
							if pol.fill && !pol.hook {
								wantDrops = []int{100}
							}
						}
						branch := map[bool]string{true: "exit branch (an error): ", false: "send branch (nil): "}[err != nil]
						if err != nil {
							switch exit {
							case "cancel":
								if !assert.ErrorIs(t, err, context.Canceled, branch+"the exit's error") {
									return
								}
							case "deadline":
								if !assert.ErrorIs(t, err, context.DeadlineExceeded, branch+"the exit's error") {
									return
								}
							case "stop":
								if !assert.EqualError(t, err, "stop signal received", branch+"the exit's error") {
									return
								}
							}
						}
						if !assert.Equal(t, wantOffset, c.Offset(), branch+"Offset") ||
							!assert.Equal(t, wantLeft, left, branch+"left in the channel") ||
							!assert.Equal(t, wantDrops, drops, branch+"drops") ||
							!assert.Equal(t, wantTaken, rctx.took(), branch+"taken by the Done() hook") {
							return
						}
					}
					assert.Positive(t, exits, "the exit branch was taken")
				})
			})
		}
	}
}

// TestB170StopBatchRoom (O-C3-01, A-C3-02): Stop is closed before a Block batch [10000, 10001] starts, at offset 101,
// with an empty buffer of 1, so the first select has the send and the stop ready. The correct code ends in one of two
// states: the stop first (offset 101, nothing sent) or 10000 sent and then the stop at 10001 (the buffer is full;
// offset 10001, [10000]). Both return the stop error. A deliverUpdates that goes on after the stop error while there is
// room (or sends the rest without a select) sends 10001 past the unsent 10000: offset 10002, [10001]. No state rule
// asks for either branch, so the 64 tries check only that every try ends in one of the two states.
func TestB170StopBatchRoom(t *testing.T) {
	for _, pol := range []struct {
		name    string
		timeout time.Duration // UpdateDeliveryTimeout
	}{
		{"block", 0},
		{"block-timeout", 5 * time.Second},
	} {
		t.Run(pol.name+"/stop", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				for range 64 {
					ctx, cancel := context.WithCancel(context.Background())
					c := &PollingClient{
						updates:         make(chan tg.Update, 1),
						stopCh:          make(chan struct{}),
						logger:          slog.New(slog.DiscardHandler),
						deliveryPolicy:  DeliveryPolicyBlock,
						deliveryTimeout: pol.timeout,
					}
					c.offset.Store(101)
					close(c.stopCh)
					batch := pollBatch{updates: []tg.Update{{UpdateID: 10000}, {UpdateID: 10001}}}
					errc := make(chan error, 1)
					go func() { errc <- c.deliverUpdates(ctx, batch) }()
					synctest.Wait()
					err, returned := b170iReturn(t, c, cancel, errc)
					cancel()
					if !returned {
						return
					}
					var left []int
					for more := true; more; {
						select {
						case u, ok := <-c.updates:
							if !ok {
								t.Error("the update channel is closed")
								return
							}
							left = append(left, u.UpdateID)
						default:
							more = false
						}
					}
					if !assert.EqualError(t, err, "stop signal received", "the batch's error") {
						return
					}
					state := map[int64][]int{101: nil, 10001: {10000}}
					want, ok := state[c.Offset()]
					if !assert.True(t, ok, "Offset %d: it went on after the stop and passed an unsent update", c.Offset()) ||
						!assert.Equal(t, want, left, "left in the channel at offset %d", c.Offset()) {
						return
					}
				}
			})
		})
	}
}
