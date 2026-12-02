package receiver

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/sony/gobreaker/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-158 rows that read the breaker's state or set unexported fields.

const (
	b158iGood = `{"update_id":1}`
	b158iDrop = `{"update_id":5,"message":{"message_id":1,"date":1,"chat":{"id":1,"type":"private"},"text":7}}`
)

var errB158iPanic = errors.New("b158 drop callback panic")

type b158iAnswer struct {
	code int
	body string
}

func b158iWant(code int, msg string) b158iAnswer { return b158iAnswer{code, msg + "\n"} }

var (
	b158iOK      = b158iAnswer{http.StatusOK, ""}
	b158iBad     = b158iWant(http.StatusBadRequest, "invalid JSON")
	b158iOpen    = b158iWant(http.StatusInternalServerError, "circuit breaker is open")
	b158iTooMany = b158iWant(http.StatusInternalServerError, "too many requests")
	b158iRead    = b158iWant(http.StatusInternalServerError, "failed to read body")
	b158iPool    = b158iWant(http.StatusInternalServerError, "invalid buffer from pool")
	b158iTooBig  = b158iWant(http.StatusRequestEntityTooLarge, "payload too large")
)

// b158iKind is one refusal kind: its body and its answer. The handler has MaxBodySize 256.
type b158iKind struct {
	name string
	body func() io.Reader
	want b158iAnswer
}

var b158iKinds = []b158iKind{
	{"400", func() io.Reader { return strings.NewReader("not json") }, b158iBad},
	{"413", func() io.Reader { return strings.NewReader(strings.Repeat("x", 300)) }, b158iTooBig},
	{"read", func() io.Reader { return iotest.ErrReader(io.ErrUnexpectedEOF) }, b158iRead},
}

// b158iHandler builds a handler with the default breaker, one half-open slot and a rate limit the rows cannot reach.
// dropped is the OnUpdateDropped callback (nil = none).
func b158iHandler(dropped func(int, string)) (*WebhookHandler, chan tg.Update) {
	return b158iHandlerCfg(dropped, func(*Config) {})
}

// b158iHandlerCfg is b158iHandler with a config edit applied last.
func b158iHandlerCfg(dropped func(int, string), edit func(*Config)) (*WebhookHandler, chan tg.Update) {
	cfg := DefaultConfig()
	cfg.RateLimitRequests = 1e6
	cfg.RateLimitBurst = 1e6
	cfg.MaxBodySize = 256
	cfg.BreakerMaxRequests = 1
	cfg.OnUpdateDropped = dropped
	edit(&cfg)
	updates := make(chan tg.Update, 4)
	return NewWebhookHandler(slog.New(slog.DiscardHandler), updates, cfg), updates
}

func b158iPanicking(int, string) { panic(errB158iPanic) }

func b158iServe(h *WebhookHandler, body io.Reader) b158iAnswer {
	req := httptest.NewRequest(http.MethodPost, "/", body)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return b158iAnswer{rec.Code, rec.Body.String()}
}

func b158iText(h *WebhookHandler, body string) b158iAnswer {
	return b158iServe(h, strings.NewReader(body))
}

// b158iServePanic sends the drop body and returns the recovered panic value (nil if the request did not panic).
func b158iServePanic(h *WebhookHandler) (v any) {
	defer func() { v = recover() }()
	b158iText(h, b158iDrop)
	return nil
}

func b158iDelivered(t *testing.T, updates chan tg.Update) {
	t.Helper()
	select {
	case u := <-updates:
		assert.Equal(t, 1, u.UpdateID, "delivered update")
	default:
		t.Fatal("the good update was not delivered")
	}
}

// b158iTripHalfOpen opens the breaker with 6 panics and waits until it is half-open. Inside a synctest bubble.
func b158iTripHalfOpen(t *testing.T, h *WebhookHandler) {
	t.Helper()
	for i := range 6 {
		require.Equal(t, errB158iPanic, b158iServePanic(h), "panic %d", i+1)
	}
	require.Equal(t, gobreaker.StateOpen, h.breaker.State())
	time.Sleep(60 * time.Second) // the default BreakerTimeout is 60 s; gobreaker's expiry check is strict
	require.Equal(t, gobreaker.StateOpen, h.breaker.State(), "at 60 s")
	time.Sleep(time.Nanosecond)
	require.Equal(t, gobreaker.StateHalfOpen, h.breaker.State(), "at 60 s + 1 ns")
}

// R5: a refusal of each kind does not reset the failure streak: 5 panics, a refusal, one panic open the breaker.
func TestB158_R5_StreakNotReset(t *testing.T) {
	for _, k := range b158iKinds {
		t.Run(k.name, func(t *testing.T) {
			h, updates := b158iHandler(b158iPanicking)
			for i := range 5 {
				require.Equal(t, errB158iPanic, b158iServePanic(h), "panic %d", i+1)
			}
			require.Equal(t, k.want, b158iServe(h, k.body()))
			require.Equal(t, gobreaker.StateClosed, h.breaker.State(), "after the refusal")
			require.Equal(t, errB158iPanic, b158iServePanic(h), "the 6th failure")
			require.Equal(t, b158iOpen, b158iText(h, b158iGood))
			assert.Empty(t, updates)
		})
	}
}

// R9: in half-open a 400 keeps the breaker half-open; then one panic reopens it.
func TestB158_R9_HalfOpenRequestErrorThenPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, updates := b158iHandler(b158iPanicking)
		b158iTripHalfOpen(t, h)
		require.Equal(t, b158iBad, b158iText(h, "not json"))
		require.Equal(t, gobreaker.StateHalfOpen, h.breaker.State(), "after the 400")
		require.Equal(t, errB158iPanic, b158iServePanic(h))
		require.Equal(t, gobreaker.StateOpen, h.breaker.State(), "after the panic")
		require.Equal(t, b158iOpen, b158iText(h, b158iGood))
		assert.Empty(t, updates)
	})
}

// R10: in half-open a 413 frees its slot; then a good update is delivered and closes the breaker.
func TestB158_R10_HalfOpenRequestErrorThenGood(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, updates := b158iHandler(b158iPanicking)
		b158iTripHalfOpen(t, h)
		require.Equal(t, b158iTooBig, b158iServe(h, b158iKinds[1].body()))
		require.Equal(t, gobreaker.StateHalfOpen, h.breaker.State(), "after the 413")
		require.Equal(t, b158iOK, b158iText(h, b158iGood))
		b158iDelivered(t, updates)
		assert.Equal(t, gobreaker.StateClosed, h.breaker.State(), "after the good update")
	})
}

// R11: the classifier is true for a *WebhookError (also wrapped, any code) and false for anything else.
func TestB158_R11_Classifier(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"400", &WebhookError{Code: 400, Message: "invalid JSON"}, true},
		{"413", &WebhookError{Code: 413, Message: "payload too large"}, true},
		{"500", &WebhookError{Code: 500, Message: "failed to read body"}, true},
		{"wrapped_400", fmt.Errorf("x: %w", &WebhookError{Code: 400}), true},
		{"wrapped_418", fmt.Errorf("x: %w", &WebhookError{Code: 418, Message: "x"}), true},
		{"channel_blocked", ErrChannelBlocked, false},
		{"plain", errors.New("x"), false},
		{"plain_invalid_json_text", errors.New("invalid JSON"), false},
		{"open_state", gobreaker.ErrOpenState, false},
		{"panic_formatted", fmt.Errorf("%v", &WebhookError{Code: 400, Message: "invalid JSON"}), false}, //nolint:errorlint // gobreaker formats a recovered panic with %v
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, isWebhookRequestError(c.err))
		})
	}
}

// b158iSpy counts reads.
type b158iSpy struct{ reads atomic.Int32 }

func (s *b158iSpy) Read([]byte) (int, error) {
	s.reads.Add(1)
	return 0, io.EOF
}

// b158iBlock blocks the first Read until release is closed, then returns io.ErrUnexpectedEOF.
type b158iBlock struct {
	started chan struct{}
	release chan struct{}
}

func (b *b158iBlock) Read([]byte) (int, error) {
	close(b.started)
	<-b.release
	return 0, io.ErrUnexpectedEOF
}

// R13: the breaker admits a request before its body is read: open and half-open (with a request in flight) refuse
// without reading the body; a read error in half-open frees the slot without reopening.
func TestB158_R13_AdmitBeforeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, updates := b158iHandler(b158iPanicking)
		for i := range 6 {
			require.Equal(t, errB158iPanic, b158iServePanic(h), "panic %d", i+1)
		}
		spy := &b158iSpy{}
		require.Equal(t, b158iOpen, b158iServe(h, spy), "(a) open")
		require.Zero(t, spy.reads.Load(), "(a) the body was read while the breaker is open")

		time.Sleep(61 * time.Second)
		require.Equal(t, gobreaker.StateHalfOpen, h.breaker.State())
		blk := &b158iBlock{started: make(chan struct{}), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(blk.release) })
		result := make(chan b158iAnswer, 1)
		go func() { result <- b158iServe(h, blk) }()
		var a b158iAnswer
		got := false
		defer func() { // a failed assertion below must not leave request A blocked inside the bubble
			release()
			if !got {
				<-result
			}
		}()
		select { // O-C1-06: a request A answered before its first read fails here, it does not deadlock
		case <-blk.started:
		case a, got = <-result:
			require.Fail(t, "(b) the first request was answered before its body was read", "%v", a)
		}
		synctest.Wait()
		spyB := &b158iSpy{}
		require.Equal(t, b158iTooMany, b158iServe(h, spyB), "(b) a second request while the slot is taken")
		require.Zero(t, spyB.reads.Load(), "(b) the second body was read")
		release()
		a, got = <-result, true
		require.Equal(t, b158iRead, a, "(b) the blocked request")
		require.Equal(t, gobreaker.StateHalfOpen, h.breaker.State(), "(b) after the read error")
		require.Equal(t, b158iOK, b158iText(h, b158iGood), "(b) the good update")
		b158iDelivered(t, updates)
		assert.Equal(t, gobreaker.StateClosed, h.breaker.State())
	})
}

// R14: a B-135 drop returns nil inside the breaker, so it is a success: in half-open it closes the breaker. The
// callback panics until the flag is cleared after the trip; then it only records.
func TestB158_R14_DropIsSuccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var panicking atomic.Bool
		panicking.Store(true)
		var drops []string
		h, updates := b158iHandler(func(_ int, reason string) {
			if panicking.Load() {
				panic(errB158iPanic)
			}
			drops = append(drops, reason)
		})
		b158iTripHalfOpen(t, h)
		panicking.Store(false)
		require.Equal(t, b158iOK, b158iText(h, b158iDrop))
		assert.Equal(t, []string{"webhook_decode_error"}, drops)
		assert.Empty(t, updates)
		assert.Equal(t, gobreaker.StateClosed, h.breaker.State())
	})
}

// R15: the pool guard's error is not a request refusal, so it still counts: 6 open the breaker.
func TestB158_R15_PoolGuardCounts(t *testing.T) {
	h, _ := b158iHandler(nil)
	h.bufferPool.New = func() any { return "not a buffer" }
	for i := range 6 {
		require.Equal(t, b158iPool, b158iText(h, b158iGood), "request %d", i+1)
	}
	require.Equal(t, b158iOpen, b158iText(h, b158iGood))
}

// R16: the default breaker keeps the Config's Breaker settings (Interval, Timeout, MaxRequests), to the nanosecond.
func TestB158_R16_SettingsKept(t *testing.T) {
	edit := func(c *Config) {
		c.BreakerMaxRequests = 2
		c.BreakerInterval = 10 * time.Second
		c.BreakerTimeout = 30 * time.Second
	}
	t.Run("interval", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h, updates := b158iHandlerCfg(b158iPanicking, edit)
			for i := range 5 {
				require.Equal(t, errB158iPanic, b158iServePanic(h), "panic %d", i+1)
			}
			time.Sleep(10 * time.Second)
			require.Equal(t, gobreaker.StateClosed, h.breaker.State()) // State refreshes the counts
			require.Equal(t, uint32(5), h.breaker.Counts().ConsecutiveFailures, "at 10 s")
			time.Sleep(time.Nanosecond) // the closed-state interval clears the counts
			require.Equal(t, gobreaker.StateClosed, h.breaker.State())
			require.Equal(t, uint32(0), h.breaker.Counts().ConsecutiveFailures, "at 10 s + 1 ns")
			require.Equal(t, errB158iPanic, b158iServePanic(h), "panic 6, after the interval")
			require.Equal(t, b158iOK, b158iText(h, b158iGood))
			b158iDelivered(t, updates)
		})
	})
	t.Run("timeout_and_max_requests", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h, updates := b158iHandlerCfg(b158iPanicking, edit)
			for i := range 6 {
				require.Equal(t, errB158iPanic, b158iServePanic(h), "panic %d", i+1)
			}
			require.Equal(t, gobreaker.StateOpen, h.breaker.State())
			time.Sleep(30 * time.Second)
			require.Equal(t, gobreaker.StateOpen, h.breaker.State(), "at 30 s")
			time.Sleep(time.Nanosecond)
			require.Equal(t, gobreaker.StateHalfOpen, h.breaker.State(), "at 30 s + 1 ns")
			require.Equal(t, b158iOK, b158iText(h, b158iGood))
			b158iDelivered(t, updates)
			require.Equal(t, gobreaker.StateHalfOpen, h.breaker.State(), "after one good update (MaxRequests 2)")
			require.Equal(t, b158iOK, b158iText(h, b158iGood))
			b158iDelivered(t, updates)
			assert.Equal(t, gobreaker.StateClosed, h.breaker.State(), "after two good updates")
		})
	})
	t.Run("default_max_requests", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h, updates := b158iHandlerCfg(b158iPanicking, func(c *Config) {
				c.BreakerMaxRequests = DefaultConfig().BreakerMaxRequests
			})
			require.Equal(t, uint32(5), DefaultConfig().BreakerMaxRequests)
			b158iTripHalfOpen(t, h)
			for i := range 4 {
				require.Equal(t, b158iOK, b158iText(h, b158iGood), "good %d", i+1)
				b158iDelivered(t, updates)
				require.Equal(t, gobreaker.StateHalfOpen, h.breaker.State(), "after good %d", i+1)
			}
			require.Equal(t, b158iOK, b158iText(h, b158iGood), "good 5")
			b158iDelivered(t, updates)
			assert.Equal(t, gobreaker.StateClosed, h.breaker.State(), "after 5 good updates")
		})
	})
}
