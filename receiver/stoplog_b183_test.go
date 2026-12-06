package receiver_test

// B-183: after a failed getUpdates the loop waits before it tries again (the backoff). When the loop stops in that
// wait, it writes the same stop record as the select at the top of the loop (B-171), so the last record does not
// read as if the failed request ended the loop. B-161: when the Start context has ended by the time getUpdates
// fails (the context may have ended the request), that is not a fetch error: no "fetch updates failed" record and no
// error count, only the stop record. Each row fails getUpdates in one way, ends the loop with one cause, and checks
// every record the client wrote and the error count.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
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

// b183RT fails every getUpdates; call n fails as kinds[n-1] (the last kind repeats). Kind "status502": a 502
// response; "neterr": a transport error; "ctx": the call waits until the request's context ends and returns
// context.Cause of it, as net/http's transport does (the common shutdown: the context ends a running getUpdates);
// "block": the call waits until release is closed; "dlerr" / "cancelerr": the call fails at once with
// context.DeadlineExceeded / context.Canceled while the Start context is live (a client Timeout gives such an error,
// net/http's timeout error "wraps context.DeadlineExceeded"). A call waits for gate first, when gate is set.
type b183RT struct {
	mu      sync.Mutex
	kinds   []string
	gate    chan struct{}
	release chan struct{}
	calls   int
}

func (rt *b183RT) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.mu.Lock()
	rt.calls++
	gate, kind := rt.gate, rt.kinds[min(rt.calls, len(rt.kinds))-1]
	rt.mu.Unlock()
	if gate != nil {
		<-gate
	}
	switch kind {
	case "status502":
		return &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{},
			Body: io.NopCloser(strings.NewReader("bad gateway")), Request: req}, nil
	case "neterr":
		return nil, errors.New("b183: connection refused")
	case "block":
		<-rt.release
		return nil, errors.New("b183: released")
	case "dlerr":
		return nil, context.DeadlineExceeded
	case "cancelerr":
		return nil, context.Canceled
	default: // "ctx"
		<-req.Context().Done()
		return nil, context.Cause(req.Context())
	}
}

// b183Broken breaks the context contract: Err is the parent's, but Done is nil, so the loop can never see the
// context end through Done (a hand-written wrapper that forgot to forward Done).
type b183Broken struct{ context.Context }

func (b183Broken) Done() <-chan struct{} { return nil }

// b183OpenDone breaks the contract another way: Err is the parent's, but Done is a channel that never closes.
type b183OpenDone struct {
	context.Context
	ch chan struct{}
}

func (c b183OpenDone) Done() <-chan struct{} { return c.ch }

// b183NilErr breaks the contract the third way: Done closes when the test closes ch, but Err stays nil.
type b183NilErr struct {
	context.Context
	ch chan struct{}
}

func (c b183NilErr) Done() <-chan struct{} { return c.ch }

func (b183NilErr) Err() error { return nil }

func (rt *b183RT) callCount() int {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.calls
}

// b183Poller starts a polling client whose backoff after the first failure is between 1 h and 1.25 h (1 h plus up to
// 25% jitter), so no second getUpdates runs before a cause that comes within 2 s of fake time. maxErrors is
// PollingMaxErrors (the default is 10).
func b183Poller(t *testing.T, ctx context.Context, rt *b183RT, maxErrors int) (*receiver.PollingClient, *testutil.LogRecorder) {
	t.Helper()
	log := testutil.NewLogRecorder()
	cfg := receiver.DefaultConfig()
	cfg.PollingTimeout = 1
	cfg.PollingMaxErrors = maxErrors
	cfg.RetryInitialDelay = time.Hour
	cfg.RetryMaxDelay = time.Hour
	cfg.BaseURL = "http://b183.invalid/bot"
	p := receiver.NewPollingClient(tg.SecretToken("123:fake"), make(chan tg.Update), slog.New(log), cfg,
		receiver.WithPollingHTTPClient(&http.Client{Transport: rt}))
	require.NoError(t, p.Start(ctx))
	return p, log
}

// b183Records returns every record as "LEVEL message", and fails the test if the record at index reason has any
// attribute (the stop records carry none).
func b183Records(t *testing.T, log *testutil.LogRecorder, reason int) []string {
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

// b183Cause returns the Start context for a cause and the function that makes the cause happen (nothing for the
// Stop causes; the caller calls Stop). The causes are B-171's: the record follows Err(), not the context's cause, the
// presence of a deadline or the deadline's time. "cancel" cancels a child of a 1 s timed context with the cause
// DeadlineExceeded, and the parent's deadline then passes too; "cancel-plain" cancels a context with no deadline, with
// the same cause; "deadline" uses a timeout whose cause is Canceled; "deadline-plain" is a plain timeout; "stop" runs on
// a context with a live deadline, and "stop-plain" on a context with no deadline. Cleanups go to t.Cleanup.
func b183Cause(t *testing.T, cause string) (context.Context, func()) {
	switch cause {
	case "cancel":
		timed, cancelTimed := context.WithTimeout(context.Background(), time.Second)
		c, cancelCause := context.WithCancelCause(timed)
		t.Cleanup(func() { cancelCause(nil); cancelTimed() })
		return c, func() { cancelCause(context.DeadlineExceeded); time.Sleep(2 * time.Second) }
	case "cancel-plain":
		c, cancelCause := context.WithCancelCause(context.Background())
		t.Cleanup(func() { cancelCause(nil) })
		return c, func() { cancelCause(context.DeadlineExceeded) }
	case "deadline":
		c, cancelTimed := context.WithTimeoutCause(context.Background(), time.Second, context.Canceled)
		t.Cleanup(cancelTimed)
		return c, func() { time.Sleep(2 * time.Second) }
	case "deadline-plain":
		c, cancelTimed := context.WithTimeout(context.Background(), time.Second)
		t.Cleanup(cancelTimed)
		return c, func() { time.Sleep(2 * time.Second) }
	case "deadline-late": // a plain timeout at 2 h, for a row that first waits 90 min
		c, cancelTimed := context.WithTimeout(context.Background(), 2*time.Hour)
		t.Cleanup(cancelTimed)
		return c, func() { time.Sleep(time.Hour) }
	case "stop":
		c, cancelTimed := context.WithTimeout(context.Background(), 3*time.Hour)
		t.Cleanup(cancelTimed)
		return c, func() {}
	default: // "stop-plain"
		return context.Background(), func() {}
	}
}

// TestB183StopRecord: place x kind x cause.
//   - "backoff": getUpdates fails at once ("status502" or "neterr"), and the cause comes while the loop waits in its
//     backoff. The fetch error is logged and counted as before; then the stop record.
//   - "fetch": getUpdates waits until its context ends ("ctx"), so the cause itself fails the request (the common
//     shutdown). Only the stop record; no error count.
//   - "late": the context ends while getUpdates runs, and then getUpdates fails for another reason ("status502" or
//     "neterr"; the test transport does not read the context). Only the stop record; no error count: the loop checks
//     the context, not the error value.
//   - "max1": as "fetch", with PollingMaxErrors 1: the ended context does not count toward the limit, so the record is
//     the stop record, not "max consecutive errors exceeded".
//   - "retry": getUpdates fails at once twice; the first backoff ends by its timer (90 min of fake time; the first wait
//     is at most 1.25 h, the second ends at 2 h or later), the second getUpdates runs and fails, and Stop comes in the
//     second wait. Both failures are logged and counted, then the stop record.
//   - "retryctx": the first getUpdates fails at once ("status502" or "neterr"), the timer ends the wait, and the
//     second getUpdates waits until the context ends ("cancel-plain", or "deadline-late": a 2 h timeout). The ended
//     context does not change the count: it stays 1.
//   - "liveerr": as "backoff" with cause "stop", but getUpdates fails with a context error value ("dlerr",
//     "cancelerr") while the Start context is live. It is a fetch error: logged, counted, backoff (the loop checks the
//     context, not the error value). A second getUpdates would block ("block"), so a wrong loop that skips it waits
//     there and the row sees it.
//   - "stopreq": Stop comes while the first getUpdates waits on the gate (the context stays live; Stop does not end a
//     request); then getUpdates fails at once. The failure is logged and counted, and the loop goes through the
//     backoff select to the top select, which writes the stop record.
//   - "broken": the Start context breaks the contract (b183Broken: Err non-nil, Done nil). It is cancelled while the
//     first getUpdates waits on the gate; then getUpdates fails at once. The loop cannot see the end through Done, so
//     it treats the failure as before (logged, counted, backoff), and Stop ends the wait. A loop that read Err would go
//     straight to the next getUpdates with no record and no backoff ("block" holds that call so the test sees it).
//   - "brokenopen": as "broken", but Done is a channel that never closes (b183OpenDone). The same safe path.
//   - "nilerr": the third contract break (b183NilErr): the test closes Done while the first getUpdates waits on the
//     gate, and Err stays nil; then getUpdates fails at once. The loop sees the end through Done: no fetch error, no
//     count, and the top select writes "polling stopped: context cancelled" (Err is not DeadlineExceeded).
//
// Stop does not end a request, so "fetch", "late" and "max1" have no Stop cause. In every row the first getUpdates
// waits on a gate until Start has written "long polling started" (Start writes it after the loop begins, so a
// getUpdates that fails at once could log first).
func TestB183StopRecord(t *testing.T) {
	stopRec := map[string]string{
		"cancel":         "INFO polling stopped: context cancelled",
		"cancel-plain":   "INFO polling stopped: context cancelled",
		"deadline":       "INFO polling stopped: context deadline exceeded",
		"deadline-plain": "INFO polling stopped: context deadline exceeded",
		"deadline-late":  "INFO polling stopped: context deadline exceeded",
		"stop":           "INFO polling stopped: stop signal",
		"stop-plain":     "INFO polling stopped: stop signal",
		"close":          "INFO polling stopped: context cancelled",
	}
	ctxCauses := []string{"cancel", "cancel-plain", "deadline", "deadline-plain"}
	type leaf struct{ place, kind, cause string }
	var leaves []leaf
	for _, kind := range []string{"status502", "neterr"} {
		for _, cause := range append(append([]string{}, ctxCauses...), "stop", "stop-plain") {
			leaves = append(leaves, leaf{"backoff", kind, cause})
		}
	}
	for _, cause := range ctxCauses {
		leaves = append(leaves, leaf{"fetch", "ctx", cause})
	}
	for _, kind := range []string{"status502", "neterr"} {
		for _, cause := range ctxCauses {
			leaves = append(leaves, leaf{"late", kind, cause})
		}
	}
	for _, cause := range []string{"cancel-plain", "deadline-plain"} {
		leaves = append(leaves, leaf{"max1", "ctx", cause})
	}
	for _, kind := range []string{"status502", "neterr"} {
		leaves = append(leaves, leaf{"retry", kind, "stop"})
	}
	for _, kind := range []string{"status502", "neterr"} {
		for _, cause := range []string{"cancel-plain", "deadline-late"} {
			leaves = append(leaves, leaf{"retryctx", kind + "+ctx", cause})
		}
	}
	for _, kind := range []string{"dlerr", "cancelerr"} {
		leaves = append(leaves, leaf{"liveerr", kind + "+block", "stop"})
	}
	for _, kind := range []string{"status502", "neterr"} {
		leaves = append(leaves, leaf{"stopreq", kind, "stop"})
	}
	for _, kind := range []string{"status502", "neterr"} {
		leaves = append(leaves, leaf{"broken", kind + "+block", "cancel+stop"})
	}
	for _, kind := range []string{"status502", "neterr"} {
		leaves = append(leaves, leaf{"brokenopen", kind + "+block", "cancel+stop"})
	}
	for _, kind := range []string{"status502", "neterr"} {
		leaves = append(leaves, leaf{"nilerr", kind, "close"})
	}
	for _, lf := range leaves {
		t.Run(lf.place+"/"+lf.kind+"/"+lf.cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var ctx context.Context
				var end func()
				switch lf.place {
				case "broken":
					parent, cancel := context.WithCancel(context.Background())
					t.Cleanup(cancel)
					ctx, end = b183Broken{parent}, cancel
				case "brokenopen":
					parent, cancel := context.WithCancel(context.Background())
					t.Cleanup(cancel)
					ctx, end = b183OpenDone{parent, make(chan struct{})}, cancel
				case "nilerr":
					ch := make(chan struct{})
					ctx, end = b183NilErr{context.Background(), ch}, func() { close(ch) }
				default:
					ctx, end = b183Cause(t, lf.cause)
				}
				maxErrors := receiver.DefaultConfig().PollingMaxErrors
				if lf.place == "max1" {
					maxErrors = 1
				}
				rt := &b183RT{kinds: strings.Split(lf.kind, "+"), gate: make(chan struct{}), release: make(chan struct{})}
				p, log := b183Poller(t, ctx, rt, maxErrors)
				synctest.Wait()
				switch lf.place {
				case "late", "broken", "brokenopen", "nilerr":
					end() // the context ends while getUpdates waits on the gate
					synctest.Wait()
				case "stopreq":
					go p.Stop() // Stop while getUpdates waits on the gate; it waits for the loop
					synctest.Wait()
				}
				close(rt.gate)
				synctest.Wait() // "backoff", "liveerr", "retry", "retryctx": the loop waits in its backoff; "fetch", "max1": in getUpdates
				if lf.place == "retry" || lf.place == "retryctx" {
					time.Sleep(90 * time.Minute) // the first backoff ends; the second getUpdates fails, or waits ("retryctx")
					synctest.Wait()
				}
				switch {
				case lf.place == "stopreq" || lf.place == "late" || lf.place == "nilerr":
				case strings.HasPrefix(lf.cause, "stop") || lf.place == "broken" || lf.place == "brokenopen":
					go p.Stop()
				default:
					end()
				}
				synctest.Wait() // the loop has ended; less than the 1 h backoff passed after the cause
				assert.False(t, p.Running(), "the loop is still running")
				want := []string{"INFO long polling started", stopRec[lf.cause]}
				wantErrors, wantCalls := int32(0), 1
				switch lf.place {
				case "backoff", "liveerr":
					want = []string{"INFO long polling started", "ERROR fetch updates failed", stopRec[lf.cause]}
					wantErrors = 1
				case "retry":
					want = []string{"INFO long polling started", "ERROR fetch updates failed", "ERROR fetch updates failed",
						stopRec[lf.cause]}
					wantErrors, wantCalls = 2, 2
				case "retryctx":
					want = []string{"INFO long polling started", "ERROR fetch updates failed", stopRec[lf.cause]}
					wantErrors, wantCalls = 1, 2
				case "broken", "brokenopen", "stopreq":
					want = []string{"INFO long polling started", "ERROR fetch updates failed", stopRec["stop"]}
					wantErrors = 1
				}
				reason := len(want) - 1 // the stop record
				if strings.HasPrefix(lf.cause, "stop") || lf.place == "broken" || lf.place == "brokenopen" {
					want = append(want, "INFO long polling stopped")
				}
				assert.Equal(t, want, b183Records(t, log, reason), "every record the client wrote")
				assert.Equal(t, wantErrors, p.ConsecutiveErrors(), "consecutive errors")
				assert.Equal(t, wantCalls, rt.callCount(), "getUpdates calls")
				close(rt.release) // a wrong loop may wait in a "block" call
				p.Stop()
			})
		})
	}
}

// TestB183MixedReady: Stop and a context end both happen while the first getUpdates waits on a gate; then it fails
// ("status502" or "neterr"; the test transport does not read the context). The loop goes to the select at the top,
// where both are ready; a select takes one ready case at random (Go spec, "Select statements"). The record must be one
// of the two true texts, with no fetch error and no error count, and both texts must be seen in 64 tries (if the
// choices are independent and uniform, the correct code fails that check with a probability of about 2^-63 per leaf).
// The context ends by "cancel" (a live 1 h deadline; cancelled with the cause DeadlineExceeded) or "deadline" (its 1 s
// deadline passes; the cause is Canceled).
func TestB183MixedReady(t *testing.T) {
	for _, kind := range []string{"status502", "neterr"} {
		for _, end := range []string{"cancel", "deadline"} {
			t.Run(kind+"/stop+"+end, func(t *testing.T) {
				ctxText := "INFO polling stopped: context cancelled"
				if end == "deadline" {
					ctxText = "INFO polling stopped: context deadline exceeded"
				}
				stopText := "INFO polling stopped: stop signal"
				seen := map[string]int{}
				for range 64 {
					synctest.Test(t, func(t *testing.T) {
						var ctx context.Context
						var cancel context.CancelFunc
						if end == "cancel" {
							timed, cancelTimed := context.WithTimeout(context.Background(), time.Hour)
							defer cancelTimed()
							c, cancelCause := context.WithCancelCause(timed)
							ctx, cancel = c, func() { cancelCause(context.DeadlineExceeded) }
						} else {
							ctx, cancel = context.WithTimeoutCause(context.Background(), time.Second, context.Canceled)
						}
						defer cancel()
						rt := &b183RT{kinds: []string{kind}, gate: make(chan struct{})}
						p, log := b183Poller(t, ctx, rt, receiver.DefaultConfig().PollingMaxErrors)
						synctest.Wait() // the loop waits in the first getUpdates
						if end == "cancel" {
							cancel()
						} else {
							time.Sleep(2 * time.Second)
						}
						go p.Stop()
						synctest.Wait()
						close(rt.gate)
						synctest.Wait()
						p.Stop()
						got := b183Records(t, log, 1)
						if assert.Len(t, got, 3, "records: %q", got) {
							assert.Equal(t, "INFO long polling started", got[0])
							assert.Contains(t, []string{stopText, ctxText}, got[1], "the stop record")
							assert.Equal(t, "INFO long polling stopped", got[2])
							seen[got[1]]++
						}
						assert.Equal(t, int32(0), p.ConsecutiveErrors(), "consecutive errors")
						assert.Equal(t, 1, rt.callCount(), "getUpdates calls")
					})
				}
				assert.Positive(t, seen[stopText], "a Stop exit in 64 tries: %v", seen)
				assert.Positive(t, seen[ctxText], "a context exit in 64 tries: %v", seen)
			})
		}
	}
}
