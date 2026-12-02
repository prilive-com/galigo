package receiver_test

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/sony/gobreaker/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/receiver"
	"github.com/prilive-com/galigo/tg"
)

// B-158: the webhook handler's default circuit breaker ignores the result of a request refused while its body is read
// or decoded (invalid JSON, payload too large, failed to read body). A panic inside the breaker still counts.

const (
	b158Good = `{"update_id":1}`
	// b158Drop has a usable update_id and a field that does not decode: B-135 drops it and calls OnUpdateDropped
	// inside the breaker closure.
	b158Drop = `{"update_id":5,"message":{"message_id":1,"date":1,"chat":{"id":1,"type":"private"},"text":7}}`
)

// errB158Panic is the value the panicking drop callback panics with.
var errB158Panic = errors.New("b158 drop callback panic")

// b158Log records every log record's level, message and code attribute.
type b158Log struct {
	mu   sync.Mutex
	recs []b158Rec
}

type b158Rec struct {
	level slog.Level
	msg   string
	attrs string // every attribute as key=value, in order
}

func (l *b158Log) Enabled(context.Context, slog.Level) bool { return true }

func (l *b158Log) Handle(_ context.Context, r slog.Record) error {
	rec := b158Rec{level: r.Level, msg: r.Message}
	var attrs []string
	r.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, a.String())
		return true
	})
	rec.attrs = strings.Join(attrs, " ")
	l.mu.Lock()
	l.recs = append(l.recs, rec)
	l.mu.Unlock()
	return nil
}

func (l *b158Log) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *b158Log) WithGroup(string) slog.Handler      { return l }

// take returns the records since the last take.
func (l *b158Log) take() []b158Rec {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.recs
	l.recs = nil
	return r
}

// b158Config is the default config with a rate limit the rows cannot reach (the limiter runs before the breaker).
func b158Config() receiver.Config {
	cfg := receiver.DefaultConfig()
	cfg.RateLimitRequests = 1e6
	cfg.RateLimitBurst = 1e6
	return cfg
}

// b158Panicking sets OnUpdateDropped to panic with errB158Panic.
func b158Panicking(cfg *receiver.Config) {
	cfg.OnUpdateDropped = func(int, string) { panic(errB158Panic) }
}

type b158Answer struct {
	code int
	body string
}

// b158Serve sends one POST with body and returns the answer.
func b158Serve(h http.Handler, body io.Reader) b158Answer {
	req := httptest.NewRequest(http.MethodPost, "/", body)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return b158Answer{rec.Code, rec.Body.String()}
}

func b158Text(h http.Handler, body string) b158Answer {
	return b158Serve(h, strings.NewReader(body))
}

// b158ServePanic sends the drop body and returns the recovered panic value (nil if the request did not panic).
func b158ServePanic(h http.Handler) (v any) {
	defer func() { v = recover() }()
	b158Text(h, b158Drop)
	return nil
}

func b158Want(code int, msg string) b158Answer { return b158Answer{code, msg + "\n"} }

var b158Open = b158Want(http.StatusInternalServerError, "circuit breaker is open")

// b158Delivered checks that update 1 is in the channel.
func b158Delivered(t *testing.T, updates chan tg.Update) {
	t.Helper()
	select {
	case u := <-updates:
		assert.Equal(t, 1, u.UpdateID, "delivered update")
	default:
		t.Fatal("the good update was not delivered")
	}
}

func b158Empty(t *testing.T, updates chan tg.Update) {
	t.Helper()
	select {
	case u := <-updates:
		t.Fatalf("an update was delivered: %d", u.UpdateID)
	default:
	}
}

// R1-R3: 50 refusals of one kind, then a good update is delivered. Each refusal keeps its answer and its one Error log.
func TestB158_R1R3_RefusalsDoNotTrip(t *testing.T) {
	big := strings.Repeat("x", 100)
	cases := []struct {
		name string
		max  int64
		body func() io.Reader
		want b158Answer
	}{
		{"R1_invalid_json", 0, func() io.Reader { return strings.NewReader("not json") }, b158Want(http.StatusBadRequest, "invalid JSON")},
		{"R2_payload_too_large", 64, func() io.Reader { return strings.NewReader(big) }, b158Want(http.StatusRequestEntityTooLarge, "payload too large")},
		{"R3_read_error", 0, func() io.Reader { return iotest.ErrReader(io.ErrUnexpectedEOF) }, b158Want(http.StatusInternalServerError, "failed to read body")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := b158Config()
			if c.max > 0 {
				cfg.MaxBodySize = c.max
			}
			lg := &b158Log{}
			updates := make(chan tg.Update, 4)
			h := receiver.NewWebhookHandler(slog.New(lg), updates, cfg)
			lg.take()
			for i := range 50 {
				require.Equal(t, c.want, b158Serve(h, c.body()), "refusal %d", i+1)
				msg := strings.TrimSuffix(c.want.body, "\n")
				want := []b158Rec{{slog.LevelError, msg, "code=" + strconv.Itoa(c.want.code)}}
				require.Equal(t, want, lg.take(), "log of refusal %d", i+1)
			}
			require.Equal(t, b158Answer{http.StatusOK, ""}, b158Text(h, b158Good), "the good update after 50 refusals")
			b158Delivered(t, updates)
		})
	}
}

// R4a: 5 panics inside the breaker do not open it, and a good update resets the failure streak.
func TestB158_R4a_FivePanicsDoNotTrip(t *testing.T) {
	cfg := b158Config()
	b158Panicking(&cfg)
	updates := make(chan tg.Update, 4)
	h := receiver.NewWebhookHandler(slog.New(&b158Log{}), updates, cfg)
	for i := range 5 {
		require.Equal(t, errB158Panic, b158ServePanic(h), "panic %d", i+1)
	}
	require.Equal(t, b158Answer{http.StatusOK, ""}, b158Text(h, b158Good))
	b158Delivered(t, updates)
	require.Equal(t, errB158Panic, b158ServePanic(h), "panic 6, after a good update")
	require.Equal(t, b158Answer{http.StatusOK, ""}, b158Text(h, b158Good), "the streak was reset by the good update")
	b158Delivered(t, updates)
}

// R4b: 6 panics inside the breaker open it.
func TestB158_R4b_SixPanicsTrip(t *testing.T) {
	cfg := b158Config()
	b158Panicking(&cfg)
	updates := make(chan tg.Update, 4)
	h := receiver.NewWebhookHandler(slog.New(&b158Log{}), updates, cfg)
	for i := range 6 {
		require.Equal(t, errB158Panic, b158ServePanic(h), "panic %d", i+1)
	}
	require.Equal(t, b158Open, b158Text(h, b158Good))
	b158Empty(t, updates)
}

// R6: a breaker passed with WithWebhookCircuitBreaker keeps its own rules: gobreaker's defaults count the 400s.
func TestB158_R6_CallerBreakerKept(t *testing.T) {
	updates := make(chan tg.Update, 4)
	cb := gobreaker.NewCircuitBreaker[any](gobreaker.Settings{})
	h := receiver.NewWebhookHandler(slog.New(&b158Log{}), updates, b158Config(), receiver.WithWebhookCircuitBreaker(cb))
	for i := range 6 {
		require.Equal(t, b158Want(http.StatusBadRequest, "invalid JSON"), b158Text(h, "not json"), "refusal %d", i+1)
	}
	require.Equal(t, b158Open, b158Text(h, b158Good))
	b158Empty(t, updates)
}

// R7: a caller breaker with the IsExcluded setting of ExampleWithWebhookCircuitBreaker (R12 checks the text is the
// same) and its own one-failure rule: the three refusal kinds do not count, one panic opens it.
func TestB158_R7_CallerRules(t *testing.T) {
	cfg := b158Config()
	cfg.MaxBodySize = 256
	b158Panicking(&cfg)
	updates := make(chan tg.Update, 4)
	settings := gobreaker.Settings{
		IsExcluded: func(err error) bool {
			var we *receiver.WebhookError
			return errors.As(err, &we)
		},
		ReadyToTrip: func(c gobreaker.Counts) bool { return c.ConsecutiveFailures >= 1 },
	}
	cb := gobreaker.NewCircuitBreaker[any](settings)
	h := receiver.NewWebhookHandler(slog.New(&b158Log{}), updates, cfg, receiver.WithWebhookCircuitBreaker(cb))
	big := strings.Repeat("x", 300)
	for i := range 50 {
		require.Equal(t, b158Want(http.StatusBadRequest, "invalid JSON"), b158Text(h, "not json"), "400, round %d", i+1)
		require.Equal(t, b158Want(http.StatusRequestEntityTooLarge, "payload too large"), b158Text(h, big), "413, round %d", i+1)
		require.Equal(t, b158Want(http.StatusInternalServerError, "failed to read body"),
			b158Serve(h, iotest.ErrReader(io.ErrUnexpectedEOF)), "read error, round %d", i+1)
	}
	require.Equal(t, b158Answer{http.StatusOK, ""}, b158Text(h, b158Good))
	b158Delivered(t, updates)
	require.Equal(t, uint32(1), cb.Counts().TotalSuccesses, "the good update is a success for the caller's breaker")
	require.Equal(t, errB158Panic, b158ServePanic(h))
	require.Equal(t, b158Open, b158Text(h, b158Good), "the caller's one-failure rule")
	b158Empty(t, updates)
}

// b158IsExcludedText returns the printed IsExcluded value in the composite literal inside function fn of file path.
func b158IsExcludedText(t *testing.T, path, fn string) string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	require.NoError(t, err)
	var out []string
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != fn {
			continue
		}
		ast.Inspect(fd, func(n ast.Node) bool {
			kv, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "IsExcluded" {
				var b bytes.Buffer
				require.NoError(t, printer.Fprint(&b, fset, kv.Value))
				out = append(out, b.String())
			}
			return true
		})
	}
	require.Len(t, out, 1, "IsExcluded values in %s %s", path, fn)
	return out[0]
}

// b158FuncSource returns the printed statements of function fn in file path, one per line.
func b158FuncSource(t *testing.T, path, fn string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	require.NoError(t, err)
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != fn {
			continue
		}
		var out []string
		for _, st := range fd.Body.List {
			var b bytes.Buffer
			require.NoError(t, printer.Fprint(&b, fset, st))
			out = append(out, b.String())
		}
		return out
	}
	t.Fatalf("no function %s in %s", fn, path)
	return nil
}

// R12: the Example never runs, so its IsExcluded text must be the one R7 tests, and the Example must pass the breaker
// built from those settings to NewWebhookHandler. b158IsExcludedText already found exactly one IsExcluded in the
// Example, so the settings statement holding an IsExcluded key holds that one.
func TestB158_R12_ExampleTextIsTested(t *testing.T) {
	ex := b158IsExcludedText(t, "example_test.go", "ExampleWithWebhookCircuitBreaker")
	tested := b158IsExcludedText(t, "webhook_breaker_b158_test.go", "TestB158_R7_CallerRules")
	assert.NotEmpty(t, ex)
	assert.Equal(t, tested, ex)

	src := b158FuncSource(t, "example_test.go", "ExampleWithWebhookCircuitBreaker")
	has := func(pred func(string) bool) bool {
		for _, st := range src {
			if pred(st) {
				return true
			}
		}
		return false
	}
	assert.True(t, has(func(st string) bool {
		return strings.HasPrefix(st, "settings := gobreaker.Settings{") && strings.Contains(st, "IsExcluded:")
	}), "settings := gobreaker.Settings{... IsExcluded ...}")
	assert.True(t, has(func(st string) bool { return st == "breaker := gobreaker.NewCircuitBreaker[any](settings)" }),
		"breaker := gobreaker.NewCircuitBreaker[any](settings)")
	assert.True(t, has(func(st string) bool {
		return strings.HasPrefix(st, "handler := receiver.NewWebhookHandler(") &&
			strings.Contains(st, "receiver.WithWebhookCircuitBreaker(breaker))")
	}), "handler := receiver.NewWebhookHandler(..., receiver.WithWebhookCircuitBreaker(breaker))")
	assert.True(t, has(func(st string) bool { return st == `http.Handle("/webhook", handler)` }),
		`http.Handle("/webhook", handler)`)
	n := 0
	for _, st := range src {
		n += strings.Count(st, "receiver.NewWebhookHandler(")
	}
	assert.Equal(t, 1, n, "NewWebhookHandler calls in the Example")
}
