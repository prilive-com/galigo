package receiver_test

// B-170: when the deliverer of an update leaves on ctx end or Stop, deliverUpdates must stop the whole batch. A nil
// return from such an exit would let it go on to the next update of the same batch, which can then be sent, so the
// offset moves past an update that was not sent. The rows cover the deliverers that wait: deliverDropOldest
// (DeliveryPolicyDropOldest, its inner select) and deliverBlocking (DeliveryPolicyBlock, the default policy), each
// with no UpdateDeliveryTimeout and with the default 5 s, at offset 0 and at offset 101 (for Block also with a full
// buffer that gets room after the exit was chosen; for DropOldest also with a buffer that b164Refill keeps full, so
// the deliverer drops until it takes the exit). No reader is left for 10000, so the deliverer waits there, and
// b170Ctx counts one call per select the deliverer enters: Done() called directly by the deliverer's select, or
// (with a delivery timeout in deliverBlocking) the Deadline() call that context.WithTimeout makes on the Start
// context. The counts assume one such call per select: a deliverer that also checks the context before its select
// counts one more, as one that went on to 10001 does; one that checks it at the top of the batch loop instead can
// count one fewer. Such a design must change these counts. The correct code reaches only 10000 after the updates before
// it. The rows reuse the B-163 helpers (dropoldest_b163_test.go): b163Row, b163RT, b163Body, and b164Refill
// (dropoldest_b164_test.go). The first return of each exit is checked directly in dropoldest_b170_internal_test.go.

import (
	"context"
	"log/slog"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/receiver"
	"github.com/prilive-com/galigo/tg"
)

const b170BlockFn = "github.com/prilive-com/galigo/receiver.(*PollingClient).deliverBlocking"

// b170Ctx counts the Done() calls whose direct caller is fn, and the Deadline() calls with fn on the call stack. At
// 100 counted calls it cancels itself (spin guard: a deliverer that loops without blocking fails the row instead of
// hanging it). With drain set, the first Err() call made directly by fn after the context ended takes one update
// from drain: the buffer has room only after the deliverer chose its exit.
type b170Ctx struct {
	context.Context
	cancel    context.CancelFunc
	fn        string
	drain     chan tg.Update
	mu        sync.Mutex
	dones     int
	deadlines int
	spin      bool
	drained   bool
	taken     []int
}

// count adds one to *n and fires the spin guard at 100 counted calls; c.mu is held.
func (c *b170Ctx) count(n *int) {
	*n++
	if c.dones+c.deadlines >= 100 && !c.spin {
		c.spin = true
		c.cancel()
	}
}

func (c *b170Ctx) caller() string {
	pcs := make([]uintptr, 1)
	if runtime.Callers(3, pcs) != 1 {
		return ""
	}
	fr, _ := runtime.CallersFrames(pcs).Next()
	return fr.Function
}

func (c *b170Ctx) Done() <-chan struct{} {
	if c.caller() == c.fn {
		c.mu.Lock()
		c.count(&c.dones)
		c.mu.Unlock()
	}
	return c.Context.Done()
}

func (c *b170Ctx) Deadline() (time.Time, bool) {
	pcs := make([]uintptr, 16)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		fr, more := frames.Next()
		if fr.Function == c.fn {
			c.mu.Lock()
			c.count(&c.deadlines)
			c.mu.Unlock()
			break
		}
		if !more {
			break
		}
	}
	return c.Context.Deadline()
}

func (c *b170Ctx) Err() error {
	err := c.Context.Err()
	if err != nil && c.drain != nil && c.caller() == c.fn {
		c.mu.Lock()
		if !c.drained {
			c.drained = true
			select {
			case u := <-c.drain:
				c.taken = append(c.taken, u.UpdateID)
			default:
			}
		}
		c.mu.Unlock()
	}
	return err
}

func (c *b170Ctx) stats() (calls []int, spin bool, taken []int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return []int{c.dones, c.deadlines}, c.spin, slices.Clone(c.taken)
}

func TestB170ExitStopsBatch(t *testing.T) {
	for _, pol := range []struct {
		name    string
		policy  receiver.UpdateDeliveryPolicy
		timeout time.Duration // UpdateDeliveryTimeout
		fn      string
		buf     bool    // offset101 and room: 100 fills a buffer of 1 (else: a parked reader takes 100 from an unbuffered channel)
		want    [][]int // Done() and Deadline() calls of the correct code, at offset0 and at offset101 / room (refill: counted)
	}{
		{"dropoldest", receiver.DeliveryPolicyDropOldest, 0, b163PollFn, false, [][]int{{1, 0}, {1, 0}}},
		{"dropoldest-timeout", receiver.DeliveryPolicyDropOldest, 5 * time.Second, b163PollFn, false, [][]int{{1, 0}, {1, 0}}},
		{"block", receiver.DeliveryPolicyBlock, 0, b170BlockFn, true, [][]int{{1, 0}, {2, 0}}},
		{"block-timeout", receiver.DeliveryPolicyBlock, 5 * time.Second, b170BlockFn, true, [][]int{{0, 1}, {0, 2}}},
	} {
		for _, start := range []struct {
			name   string
			ids    []int // the first getUpdates batch
			offset int   // the offset when the deliverer waits for 10000
			room   bool  // Block only: the Err() hook makes room after the context exit was chosen (EXITROOM)
			refill bool  // DropOldest only: 100 fills a buffer of 1 and b164Refill refills each drop, so the buffer stays
			// full; at the first drop it cancels (cancel), waits for the deadline (deadline) or holds until Stop
			// was called (stop). For the context exits the Err() hook takes the refilled update after the exit
			// was chosen
		}{
			{"offset0", []int{10000, 10001}, 0, false, false},
			{"offset101", []int{100, 10000, 10001}, 101, false, false},
			{"room", []int{100, 10000, 10001}, 101, true, false},
			{"refill", []int{100, 10000, 10001}, 101, false, true},
		} {
			for _, exit := range []struct {
				name     string
				deadline time.Duration // the Start context's deadline (0 = none); the row sleeps to it
				stop     bool          // leave by Stop, not by the context
			}{
				{"cancel", 0, false},
				{"deadline", time.Second, false},
				{"stop", 0, true},
			} {
				if start.room && (!pol.buf || exit.stop) {
					continue // the stop case calls nothing on the context, and DropOldest has no full buffer here
				}
				if start.refill && pol.buf {
					continue // Block does not drop
				}
				want := pol.want[min(start.offset, 1)]
				t.Run(pol.name+"/"+start.name+"/"+exit.name, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						buffered := (pol.buf || start.refill) && start.offset > 0
						ch := make(chan tg.Update)
						if buffered {
							ch = make(chan tg.Update, 1)
						}
						r := b163NewRow(t, ch)
						bc := r.ctx(exit.deadline, nil) // its cancel is in r.cancels
						ctx := &b170Ctx{Context: bc.Context, cancel: bc.cancel, fn: pol.fn}
						if start.room || start.refill {
							ctx.drain = r.ch
						}
						var got chan int
						if start.offset > 0 && !buffered {
							got = make(chan int, 1)
							go func() { // ends when it has one update, or when the cleanup cancels the context
								select {
								case u := <-r.ch:
									got <- u.UpdateID
								case <-bc.Context.Done():
								}
							}()
							synctest.Wait() // the reader waits for one update
						}
						cfg := r.cfg(pol.timeout)
						cfg.UpdateDeliveryPolicy = pol.policy
						var refill *b164Refill
						if start.refill {
							refill = &b164Refill{r: r}
							cfg.OnUpdateDropped = refill.dropped
							switch {
							case exit.stop:
								refill.holdAt, refill.release = 1, make(chan struct{})
							case exit.deadline > 0:
								first := true // the hook runs on the poll goroutine only
								cfg.OnUpdateDropped = func(id int, reason string) {
									refill.dropped(id, reason)
									if first {
										first = false
										<-bc.Context.Done() // the deadline has ended the context before the next select
									}
								}
							default:
								refill.cancel = ctx.cancel
							}
						}
						rt := &b163RT{bodies: []string{b163Body(start.ids...)}}
						p := receiver.NewPollingClient(tg.SecretToken("123:fake"), r.ch, slog.New(slog.DiscardHandler), cfg,
							receiver.WithPollingHTTPClient(&http.Client{Transport: rt}))
						r.pollers = append(r.pollers, p)
						require.NoError(t, p.Start(ctx))
						synctest.Wait() // the deliverer waits to send 10000
						t0 := time.Now()
						var wait time.Duration
						switch {
						case exit.stop:
							done := make(chan struct{})
							go func() { p.Stop(); close(done) }()
							if refill != nil {
								synctest.Wait() // Stop closed the stop channel and waits for the poll goroutine
								close(refill.release)
							}
							r.returned(done, "Stop")
						case exit.deadline > 0:
							wait = exit.deadline
							time.Sleep(wait) // bubble time: to the deadline
							synctest.Wait()
						default:
							ctx.cancel()
							synctest.Wait()
						}
						assert.Equal(t, wait, time.Since(t0), "bubble time until the exit returned")
						assert.False(t, p.Running(), "Running after the exit")
						drops := r.drops.get()
						if refill != nil { // 100 is dropped first, then each refilled update up to the one taken
							_, refills := refill.counts()
							want = []int{len(drops) + 1, 0}
							wantDrops := []string{"100:channel_full_drop_oldest"}
							for id := 200; id < 199+len(drops); id++ {
								wantDrops = append(wantDrops, strconv.Itoa(id)+":channel_full_drop_oldest")
							}
							assert.Equal(t, wantDrops, drops, "drops")
							assert.Equal(t, len(drops), refills, "refills")
						} else {
							assert.Empty(t, drops, "drops")
						}
						assert.Equal(t, []string{"0"}, rt.offsets(), "requests")
						assert.EqualValues(t, start.offset, p.Offset(), "Offset")
						if got != nil {
							select {
							case id := <-got:
								assert.Equal(t, 100, id, "the reader's update")
							default:
								t.Error("the reader got no update")
							}
						}
						var left []int // a non-blocking read of what is still in the channel
						for more := true; more; {
							select {
							case u, ok := <-r.ch:
								if !ok {
									t.Error("the update channel is closed")
									more = false
									continue
								}
								left = append(left, u.UpdateID)
							default:
								more = false
							}
						}
						var wantLeft []int
						if buffered && !start.room && !start.refill {
							wantLeft = []int{100} // the full buffer keeps 100
						}
						if start.refill && exit.stop {
							wantLeft = []int{199 + len(drops)} // the last refill: Stop calls no Err(), so the hook takes nothing
						}
						assert.Equal(t, wantLeft, left, "left in the channel after the exit")
						calls, spin, taken := ctx.stats()
						assert.False(t, spin, "spin guard fired")
						if start.room {
							assert.Equal(t, []int{100}, taken, "taken from the buffer after the exit was chosen")
						} else if start.refill && !exit.stop {
							assert.Equal(t, []int{199 + len(drops)}, taken, "taken from the buffer after the exit was chosen")
						} else {
							assert.Empty(t, taken, "taken from the buffer")
						}
						assert.Equal(t, want, calls, "selects the deliverer entered: Done() and Deadline() calls (one more: it went on to 10001, or checked the context before a select)")
					})
				})
			}
		}
	}
}
