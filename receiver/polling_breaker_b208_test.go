package receiver_test

// B-208 public-API rows (TEST-PLAN.md rev t3): Start → cancel (or a deadline) → Stop cycles must not open the polling
// client's breaker, so the next Start receives updates. The white-box rows are in
// polling_breaker_b208_internal_test.go.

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

	"github.com/sony/gobreaker/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/receiver"
	"github.com/prilive-com/galigo/tg"
)

const b208eBound = 5 * time.Second

var errB208eReleased = errors.New("b208e: released by the cleanup")

// b208eRT serves its script: "wait" sends the call number on entered (unbuffered), then waits until the request
// context ends and returns its error; "update" answers one update (update_id 208) at once. A call past the script
// is a test error.
type b208eRT struct {
	t       *testing.T
	script  []string
	entered chan int
	done    chan struct{}
	mu      sync.Mutex
	calls   int
}

func (rt *b208eRT) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.mu.Lock()
	rt.calls++
	n := rt.calls
	rt.mu.Unlock()
	ctx := req.Context()
	if n > len(rt.script) {
		rt.t.Errorf("transport call %d is past the terminal step", n)
	} else if rt.script[n-1] == "update" {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: req,
			Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":[{"update_id":208}]}`))}, nil
	}
	select {
	case rt.entered <- n:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-rt.done:
		return nil, errB208eReleased
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-rt.done:
		return nil, errB208eReleased
	}
}

// b208eRow runs cycles shutdown cycles (deadline[i]: cycle i+1 ends by a 2 s deadline, else by cancel), then a live
// Start that must deliver update 208 within 5 s. A test-side timeout is named: "refused" only with a recorded
// gobreaker.ErrOpenState in that Start's phase, else "fixture timeout".
func b208eRow(t *testing.T, deadline []bool) {
	lg := testutil.NewLogRecorder()
	script := make([]string, 0, len(deadline)+2)
	for range deadline {
		script = append(script, "wait")
	}
	script = append(script, "update", "wait")
	rt := &b208eRT{t: t, script: script, entered: make(chan int), done: make(chan struct{})}
	cfg := receiver.DefaultConfig()
	cfg.BaseURL = "http://b208.invalid/bot"
	updates := make(chan tg.Update, 1)
	c := receiver.NewPollingClient(tg.SecretToken("1:fake"), updates, slog.New(lg), cfg,
		receiver.WithPollingRetryConfig(1*time.Second, 1*time.Second, 1),
		receiver.WithPollingHTTPClient(&http.Client{Transport: rt}))
	var cancels []func()
	t.Cleanup(func() {
		close(rt.done)
		for _, f := range cancels {
			f()
		}
		c.Stop()
	})
	named := func(from int) string {
		for _, r := range lg.Records()[from:] {
			for _, a := range r.Attrs {
				if err, ok := a.Value.Any().(error); ok && r.Message == "fetch updates failed" && a.Key == "error" &&
					errors.Is(err, gobreaker.ErrOpenState) {
					return "refused (ErrOpenState recorded)"
				}
			}
		}
		return "fixture timeout"
	}
	for i, dl := range deadline {
		var ctx context.Context
		var cancel context.CancelFunc
		if dl {
			ctx, cancel = context.WithTimeout(t.Context(), 2*time.Second)
		} else {
			ctx, cancel = context.WithCancel(t.Context())
		}
		cancels = append(cancels, cancel)
		from := len(lg.Records())
		require.NoError(t, c.Start(ctx))
		select {
		case n := <-rt.entered:
			require.Equal(t, i+1, n, "transport call")
		case <-time.After(b208eBound):
			t.Fatalf("cycle %d: %s: getUpdates did not start within %v", i+1, named(from), b208eBound)
		}
		if !dl {
			cancel()
		}
		stopped := make(chan struct{})
		go func() { defer close(stopped); c.Stop() }()
		select {
		case <-stopped:
		case <-time.After(b208eBound):
			t.Fatalf("cycle %d: fixture timeout: Stop did not return within %v", i+1, b208eBound)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancels = append(cancels, cancel)
	from := len(lg.Records())
	require.NoError(t, c.Start(ctx))
	select {
	case u := <-updates:
		assert.Equal(t, 208, u.UpdateID)
	case <-time.After(b208eBound):
		t.Fatalf("start %d: %s: no update within %v", len(deadline)+1, named(from), b208eBound)
	}
}

func TestB208Public(t *testing.T) {
	rows := []struct {
		id       string
		deadline []bool
	}{
		{"E1", []bool{false, false, false}},
		{"E2", []bool{true, false, true, false, true, false}},
	}
	for _, r := range rows {
		t.Run(r.id, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { b208eRow(t, r.deadline) })
		})
	}
}
