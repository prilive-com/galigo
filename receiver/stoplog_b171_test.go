package receiver_test

// B-171: the record pollLoop writes when it stops names the real cause. A context that ended with its deadline is
// logged as a deadline, not as "stop signal" (the delivery branch) or "context cancelled" (the top of the loop).
// Each row ends the loop at one place (the deliverer's wait, or the select at the top of the loop) with one cause
// (cancel, deadline, Stop), while only that cause is ready, and checks the one stop record the loop writes.

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/receiver"
	"github.com/prilive-com/galigo/tg"
)

// b171RT answers each getUpdates with the next body. A call waits for gate first, when gate is set.
type b171RT struct {
	mu     sync.Mutex
	bodies []string
	gate   chan struct{}
	calls  int
}

func (rt *b171RT) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.mu.Lock()
	rt.calls++
	n, gate := rt.calls, rt.gate
	rt.mu.Unlock()
	if gate != nil {
		<-gate
	}
	body := `{"ok":true,"result":[]}`
	if n <= len(rt.bodies) {
		body = rt.bodies[n-1]
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

// b171Ctx wraps the Start context and records whether a deliverer (deliverBlocking or deliverDropOldest) itself
// called Err() after the context ended: both return ctx.Err() on their context exit and do not call it on their Stop
// exit (receiver/polling.go), so this tells which exit the deliverer took without a hook in the product code.
type b171Ctx struct {
	context.Context
	mu      sync.Mutex
	ctxExit bool
}

func (c *b171Ctx) Err() error {
	err := c.Context.Err()
	pcs := make([]uintptr, 1)
	if err != nil && runtime.Callers(2, pcs) == 1 {
		fr, _ := runtime.CallersFrames(pcs).Next()
		switch fr.Function {
		case "github.com/prilive-com/galigo/receiver.(*PollingClient).deliverBlocking",
			"github.com/prilive-com/galigo/receiver.(*PollingClient).deliverDropOldest":
			c.mu.Lock()
			c.ctxExit = true
			c.mu.Unlock()
		}
	}
	return err
}

func (c *b171Ctx) tookCtxExit() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ctxExit
}

// b171Pol is a waiting policy: Block with no delivery timeout, Block with the default delivery timeout (the deliverer
// then waits on a child context), and DropOldest.
type b171Pol struct {
	name    string
	p       receiver.UpdateDeliveryPolicy
	timeout time.Duration
}

var b171Pols = []b171Pol{
	{"block", receiver.DeliveryPolicyBlock, 0},
	{"block-timeout", receiver.DeliveryPolicyBlock, receiver.DefaultConfig().UpdateDeliveryTimeout},
	{"dropoldest", receiver.DeliveryPolicyDropOldest, 0},
}

func b171Poller(t *testing.T, ctx context.Context, pol b171Pol, rt *b171RT) (*receiver.PollingClient, *testutil.LogRecorder) {
	t.Helper()
	log := testutil.NewLogRecorder()
	cfg := receiver.DefaultConfig()
	cfg.UpdateDeliveryPolicy = pol.p
	cfg.UpdateDeliveryTimeout = pol.timeout
	cfg.PollingTimeout = 1
	cfg.BaseURL = "http://b171.invalid/bot"
	p := receiver.NewPollingClient(tg.SecretToken("123:fake"), make(chan tg.Update), slog.New(log), cfg,
		receiver.WithPollingHTTPClient(&http.Client{Transport: rt}))
	require.NoError(t, p.Start(ctx))
	return p, log
}

// b171Records returns every record as "LEVEL message", and fails the test if the record at index reason has any
// attribute (the stop records carry none).
func b171Records(t *testing.T, log *testutil.LogRecorder, reason int) []string {
	t.Helper()
	var got []string
	for i, r := range log.Records() {
		got = append(got, r.Level.String()+" "+r.Message)
		if i == reason {
			assert.Empty(t, r.Attrs, "attributes of %q", r.Message)
		}
	}
	return got
}

// TestB171StopRecord: place x policy x cause. "delivery": the first getUpdates returns update 100 and nobody reads
// the unbuffered channel, so the deliverer waits; the cause then ends that wait ("cancel" only: getUpdates waits on a
// gate, the cause happens and its deadline passes, then the gate opens with update 100, so the deliverer sees a
// cancel whose deadline time has passed). "top": the first getUpdates waits on a gate; the cause happens, the gate
// opens, the empty batch is delivered, and the select at the top of the loop sees the cause. With an empty batch the
// deliverer reads no policy, so the policies run the same code at "top"; they are kept as a guard for a later
// policy-specific path (they also catch a top branch that reads the delivery timeout, or the policy for Block or
// DropOldest; DropNewest has no row, since its deliverer never waits). The record follows Err(), not the context's
// cause, the presence of a deadline or the deadline's time:
// "cancel" cancels a child of a 1 s timed context with the cause DeadlineExceeded, and the parent's deadline then
// passes too (before the deliverer or the top select runs); "cancel-plain" cancels a context with no deadline, with
// the same cause; "deadline" uses a timeout whose cause is Canceled; "deadline-plain" is a plain timeout (Cause and Err
// are both DeadlineExceeded, the case B-171 reports); "stop" runs on a context with a live deadline, and "stop-plain" on
// a context with no deadline.
func TestB171StopRecord(t *testing.T) {
	stopRec := map[string]string{
		"delivery/cancel":         "INFO stopping update delivery: context cancelled",
		"delivery/cancel-plain":   "INFO stopping update delivery: context cancelled",
		"delivery/deadline":       "INFO stopping update delivery: context deadline exceeded",
		"delivery/deadline-plain": "INFO stopping update delivery: context deadline exceeded",
		"delivery/stop":           "INFO stopping update delivery: stop signal",
		"delivery/stop-plain":     "INFO stopping update delivery: stop signal",
		"top/cancel":              "INFO polling stopped: context cancelled",
		"top/cancel-plain":        "INFO polling stopped: context cancelled",
		"top/deadline":            "INFO polling stopped: context deadline exceeded",
		"top/deadline-plain":      "INFO polling stopped: context deadline exceeded",
		"top/stop":                "INFO polling stopped: stop signal",
		"top/stop-plain":          "INFO polling stopped: stop signal",
	}
	for _, place := range []string{"delivery", "top"} {
		for _, pol := range b171Pols {
			for _, cause := range []string{"cancel", "cancel-plain", "deadline", "deadline-plain", "stop", "stop-plain"} {
				t.Run(place+"/"+pol.name+"/"+cause, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						var ctx context.Context
						end := func() {}
						switch cause {
						case "cancel":
							timed, cancelTimed := context.WithTimeout(context.Background(), time.Second)
							defer cancelTimed()
							c, cancelCause := context.WithCancelCause(timed)
							ctx, end = c, func() { cancelCause(context.DeadlineExceeded); time.Sleep(2 * time.Second) }
							defer cancelCause(nil)
						case "cancel-plain":
							c, cancelCause := context.WithCancelCause(context.Background())
							ctx, end = c, func() { cancelCause(context.DeadlineExceeded) }
							defer cancelCause(nil)
						case "deadline":
							c, cancelTimed := context.WithTimeoutCause(context.Background(), time.Second, context.Canceled)
							defer cancelTimed()
							ctx, end = c, func() { time.Sleep(2 * time.Second) }
						case "deadline-plain": // a plain timeout: Cause == Err == DeadlineExceeded
							c, cancelTimed := context.WithTimeout(context.Background(), time.Second)
							defer cancelTimed()
							ctx, end = c, func() { time.Sleep(2 * time.Second) }
						case "stop": // Stop, on a context with a live deadline: the record must not follow the deadline's presence
							c, cancelTimed := context.WithTimeout(context.Background(), time.Hour)
							defer cancelTimed()
							ctx = c
						default: // "stop-plain": Stop, on a context with no deadline
							ctx = context.Background()
						}
						rt := &b171RT{}
						if place == "delivery" {
							rt.bodies = []string{`{"ok":true,"result":[{"update_id":100}]}`}
						}
						if place == "top" || cause == "cancel" {
							rt.gate = make(chan struct{})
						}
						p, log := b171Poller(t, ctx, pol, rt)
						synctest.Wait() // the loop waits: in the deliverer, or in the first getUpdates
						if strings.HasPrefix(cause, "stop") {
							go p.Stop()
						} else {
							end()
						}
						synctest.Wait()
						if rt.gate != nil {
							close(rt.gate)
							synctest.Wait() // the loop reaches its top select or its deliverer with only the cause ready, and ends
						}
						p.Stop()
						want := []string{"INFO long polling started", stopRec[place+"/"+cause]}
						if strings.HasPrefix(cause, "stop") {
							want = append(want, "INFO long polling stopped")
						}
						assert.Equal(t, want, b171Records(t, log, 1), "every record the client wrote")
						rt.mu.Lock()
						assert.Equal(t, 1, rt.calls, "getUpdates calls")
						rt.mu.Unlock()
					})
				})
			}
		}
	}
}

// TestB171MixedReady: Stop and a context end are both ready when the loop chooses. The first getUpdates waits on a
// gate until both causes happened; it then returns update 100 ("delivery": nobody reads the unbuffered channel, so the
// deliverer's select has both exits ready) or an empty batch ("top": the select at the top of the loop has both
// ready; no policy is read, so one policy). A select takes one ready case at random (Go spec, "Select statements").
// At "delivery" b171Ctx tells which exit the deliverer took, and the record must name exactly that exit. At "top" the
// record must be one of the two true texts. At both places both texts must be seen in 64 tries: if the choices are
// independent and uniform, the correct code fails that check with a probability of about 2^-63 per leaf. The context
// ends by "cancel" (a live 1 h deadline; cancelled with the cause DeadlineExceeded), "cancel-plain" (no deadline;
// cancelled with the cause DeadlineExceeded), "cancel-past" (cancelled, then its 1 s deadline passes) or "deadline"
// (its 1 s deadline passes; the cause is Canceled), so the Stop record follows neither the deadline, nor its time, nor
// the context's cause.
func TestB171MixedReady(t *testing.T) {
	type leaf struct {
		place string
		pol   b171Pol
	}
	leaves := []leaf{{"top", b171Pols[0]}}
	for _, pol := range b171Pols {
		leaves = append(leaves, leaf{"delivery", pol})
	}
	for _, lf := range leaves {
		for _, end := range []string{"cancel", "cancel-plain", "cancel-past", "deadline"} {
			t.Run(lf.place+"/"+lf.pol.name+"/stop+"+end, func(t *testing.T) {
				prefix := map[string]string{"delivery": "INFO stopping update delivery: ", "top": "INFO polling stopped: "}[lf.place]
				ctxText := prefix + "context cancelled"
				if end == "deadline" {
					ctxText = prefix + "context deadline exceeded"
				}
				stopText := prefix + "stop signal"
				seen := map[string]int{}
				for range 64 {
					synctest.Test(t, func(t *testing.T) {
						var parent context.Context
						var cancel context.CancelFunc
						switch end {
						case "cancel": // a live deadline, so only the cancel ends the context; Cause differs from Err
							timed, cancelTimed := context.WithTimeout(context.Background(), time.Hour)
							defer cancelTimed()
							c, cancelCause := context.WithCancelCause(timed)
							parent, cancel = c, func() { cancelCause(context.DeadlineExceeded) }
						case "cancel-plain": // no deadline, and Cause differs from Err
							c, cancelCause := context.WithCancelCause(context.Background())
							parent, cancel = c, func() { cancelCause(context.DeadlineExceeded) }
						case "cancel-past": // cancelled, then the 1 s deadline passes while getUpdates waits
							parent, cancel = context.WithTimeout(context.Background(), time.Second)
						default: // "deadline": the 1 s deadline passes while getUpdates waits; Cause differs from Err
							parent, cancel = context.WithTimeoutCause(context.Background(), time.Second, context.Canceled)
						}
						defer cancel()
						ctx := &b171Ctx{Context: parent}
						rt := &b171RT{gate: make(chan struct{})}
						if lf.place == "delivery" {
							rt.bodies = []string{`{"ok":true,"result":[{"update_id":100}]}`}
						}
						p, log := b171Poller(t, ctx, lf.pol, rt)
						synctest.Wait() // the loop waits in the first getUpdates
						if end != "deadline" {
							cancel()
						}
						if end == "cancel-past" || end == "deadline" {
							time.Sleep(2 * time.Second)
						}
						go p.Stop()
						synctest.Wait()
						close(rt.gate)
						synctest.Wait()
						p.Stop()
						got := b171Records(t, log, 1)
						if assert.Len(t, got, 3, "records: %q", got) {
							assert.Equal(t, "INFO long polling started", got[0])
							if lf.place == "delivery" {
								want := stopText
								if ctx.tookCtxExit() {
									want = ctxText
								}
								assert.Equal(t, want, got[1], "the record of the exit the deliverer took")
							} else {
								assert.Contains(t, []string{stopText, ctxText}, got[1], "the stop record")
							}
							assert.Equal(t, "INFO long polling stopped", got[2])
							seen[got[1]]++
						}
						rt.mu.Lock()
						assert.Equal(t, 1, rt.calls, "getUpdates calls")
						rt.mu.Unlock()
					})
				}
				assert.Positive(t, seen[stopText], "a Stop exit in 64 tries: %v", seen)
				assert.Positive(t, seen[ctxText], "a context exit in 64 tries: %v", seen)
			})
		}
	}
}
