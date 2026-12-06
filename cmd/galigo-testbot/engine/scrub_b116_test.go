package engine

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-116 (TEST-PLAN rev t3a §1, §2): the testbot removes every piece of the bot token (the B-71 rule) from the error
// and evidence text it stores and logs, after the B-188 id rule. Fake tokens and ids only.
const (
	b116Raw        = "7192800000:B116fakeSECRETxyzQRSTUVWzz"
	b116Edge       = "987654321:QQatesQQkLmNoPqRs"
	b116Dec        = "123456789:QQ%41BBzzKkLlMmNnOoPp"
	b116Quo        = "123456789:QQq\"uoteZZKkLlMmNnOoPp"
	b116Acte       = "123456789:QQACTEQQkLmNoPqRsTuV"
	b116A1   int64 = 719284644
)

var b116IDs = []int64{b116A1, 7300000001}

// b116Leak is the backstop: s holds an 8-byte run of raw or of url.QueryEscape(raw).
func b116Leak(s, raw string) bool {
	for _, form := range []string{raw, url.QueryEscape(raw)} {
		for i := 0; i+8 <= len(form); i++ {
			if strings.Contains(s, form[i:i+8]) {
				return true
			}
		}
	}
	return false
}

// b116NilErr returns its text also for a nil receiver.
type b116NilErr struct{}

func (*b116NilErr) Error() string { return "nil " + b116Raw }

// b116Fmt is an error whose Error() is safe and whose %+v holds the token (B-188 b188Fmt shape).
type b116Fmt struct{ short, full string }

func (e *b116Fmt) Error() string { return e.short }
func (e *b116Fmt) Format(f fmt.State, verb rune) {
	if verb == 'v' && f.Flag('+') {
		_, _ = fmt.Fprint(f, e.full)
		return
	}
	_, _ = fmt.Fprint(f, e.short)
}

// §2 engine/scrub_b116_test.go.
func TestB116_RedactSecrets(t *testing.T) {
	tok := tg.SecretToken(b116Raw)
	rows := []struct {
		name, in, want string
		ids            []int64
		tok            tg.SecretToken
	}{
		{"token-whole", "x " + b116Raw + " y", "x [REDACTED] y", b116IDs, tok},
		{"token-escaped", "GET /bot" + url.QueryEscape(b116Raw) + "/getMe", "GET /bot[REDACTED]/getMe", b116IDs, tok},
		{"token-piece", "id fakeS 7192 end", "id [REDACTED] [REDACTED] end", b116IDs, tok},
		{"token-decoded", "xx QABBzz yy", "xx [REDACTED] yy", b116IDs, b116Dec},
		{"token-quoted", `xx q\"uo yy`, "xx [REDACTED] yy", b116IDs, b116Quo},
		{"one-pass", "x " + b116Acte + " y", "x [REDACTED] y", b116IDs, b116Acte},
		{"ids-then-token", "user 719284644 bot " + b116Raw, "user private bot [REDACTED]", b116IDs, tok},
		{"order-residual", "x 123456789:abc7300000001def y", "x [REDACTED]privatedef y", []int64{7300000001},
			"123456789:abc7300000001def"},
		{"bot-id-equal", "x 7300000001:QwErTyUiOpAsDfGhJkLzXcVbNmQwErTyUiO y", "x private[REDACTED] y", []int64{7300000001},
			"7300000001:QwErTyUiOpAsDfGhJkLzXcVbNmQwErTyUiO"},
		{"marker-in-token", "chat 1234567890 failed", "chat [REDACTED] failed", []int64{1234567890},
			"987654321:AAHprivateQwErTy"},
		{"marker-edge", "x 1234567890suffix", "x priv[REDACTED]uffix", []int64{1234567890}, b116Edge},
		{"id-and-token", "7300000001 " + b116Raw, "private [REDACTED]", b116IDs, tok},
		{"no-secret", "count 4242 ok", "count 4242 ok", b116IDs, tok},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			if r.name == "token-escaped" {
				require.NotEqual(t, b116Raw, url.QueryEscape(b116Raw), "[b116:%s:fixture] the escaped form differs", r.name)
			}
			assert.Equal(t, r.want, redactSecrets(r.in, r.ids, r.tok), "[b116:%s] redactSecrets(%q)", r.name, r.in)
		})
	}
	t.Run("empty-token", func(t *testing.T) {
		ids := []int64{7300000001, 7300000002}
		maxID := []int64{math.MaxInt64}
		for _, c := range []struct {
			ids []int64
			in  string
		}{
			{ids, "7300000001"}, {ids, "7300000001 x"}, {ids, "x 7300000002"}, {ids, "id7300000001x"},
			{ids, "Bad Request: chat not found"}, {ids, ""}, {ids, "chat -7300000001"}, {ids, "007300000001"},
			{ids, strings.Repeat("0", 18) + "7300000001"}, {ids, "7300000001,7300000001"}, {ids, "7300000001 7300000002"},
			{ids, "97300000001"}, {ids, "73000000019"}, {[]int64{7300000001}, "7300000002"}, {ids, "-1007300000005"},
			{maxID, "9223372036854775807"}, {maxID, "09223372036854775807"}, {maxID, "9223372036854775808"},
			{maxID, "9999999999999999999"}, {maxID, "12345678901234567890"}, {ids, "\xff7300000001\xfe"},
			{ids, "\x017300000001"}, {ids, "７7300000001"}, {ids, "７３０００００００１"}, {ids, "7300000001７"},
			{[]int64{0, -5}, "0 -5 5"}, {[]int64{1}, "step 1 failed; 12; 01"},
		} {
			assert.Equal(t, redactIDs(c.in, c.ids), redactSecrets(c.in, c.ids, ""), "[b116:empty-token] %q", c.in)
		}
	})
}

func TestB116_EvidenceToken(t *testing.T) {
	tok := tg.SecretToken(b116Raw)
	t.Run("string", func(t *testing.T) {
		assert.Equal(t, "got [REDACTED] for private", redactEvidence("got fakeS for 7300000001", b116IDs, tok),
			"[b116:string] value")
	})
	rows := []struct {
		name string
		mk   func() any
		want any
	}{
		{"map-top", func() any { return map[string]any{"t": "got fakeS", "i": "7300000001"} },
			map[string]any{"t": "got [REDACTED]", "i": "private"}},
		{"map-nested", func() any { return map[string]any{"n": map[string]any{"t": "got fakeS", "i": "7300000001"}} },
			map[string]any{"n": map[string]any{"t": "got [REDACTED]", "i": "private"}}},
		{"anys", func() any { return []any{"got fakeS", "7300000001"} }, []any{"got [REDACTED]", "private"}},
		{"strings", func() any { return []string{"got fakeS", "7300000001"} }, []string{"got [REDACTED]", "private"}},
		{"maps", func() any { return []map[string]any{{"t": "got fakeS"}, {"i": "7300000001"}} },
			[]map[string]any{{"t": "got [REDACTED]"}, {"i": "private"}}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			in, before := r.mk(), r.mk()
			assert.Equal(t, r.want, redactEvidence(in, b116IDs, tok), "[b116:%s] value", r.name)
			assert.Equal(t, before, in, "[b116:%s] unchanged", r.name)
		})
	}
	// Control: types the walk does not know are returned as they are (stated limit, PLAN §3).
	t.Run("typed-kept", func(t *testing.T) {
		type s struct{ T string }
		st := s{T: b116Raw}
		ms := map[string]string{"t": b116Raw}
		assert.Equal(t, st, redactEvidence(st, b116IDs, tok), "[b116:typed-kept] struct")
		assert.Equal(t, ms, redactEvidence(ms, b116IDs, tok), "[b116:typed-kept] map[string]string")
	})
}

func TestB116_LoggerToken(t *testing.T) {
	run := func(tok tg.SecretToken, fn func(l *slog.Logger)) string {
		var buf bytes.Buffer
		fn(NewLogger(&buf, slog.LevelDebug, b116IDs, tok))
		return buf.String()
	}
	rows := []struct {
		name, key, want string
		fn              func(l *slog.Logger)
	}{
		{"msg", "msg", "got [REDACTED]", func(l *slog.Logger) { l.Info("got " + b116Raw) }},
		{"string", "v", "got [REDACTED]", func(l *slog.Logger) { l.Info("m", "v", "got fakeS") }},
		{"error", "err", "got [REDACTED]", func(l *slog.Logger) { l.Info("m", "err", errors.New("got "+b116Raw)) }},
		{"error-typed-nil", "err", "nil [REDACTED]", func(l *slog.Logger) { l.Info("m", "err", error((*b116NilErr)(nil))) }},
		{"error-formatter", "err", "full [REDACTED]", func(l *slog.Logger) {
			l.Info("m", "err", &b116Fmt{short: "safe", full: "full " + b116Raw})
		}},
		{"evidence", "evidence", "map[t:got [REDACTED]]", func(l *slog.Logger) {
			l.Info("m", "evidence", map[string]any{"t": "got fakeS"})
		}},
		{"evidence-strings", "evidence", "[got [REDACTED]]", func(l *slog.Logger) {
			l.Info("m", "evidence", []string{"got fakeS"})
		}},
		{"evidence-anys", "evidence", "[got [REDACTED]]", func(l *slog.Logger) { l.Info("m", "evidence", []any{"got fakeS"}) }},
		{"evidence-maps", "evidence", "[map[t:got [REDACTED]]]", func(l *slog.Logger) {
			l.Info("m", "evidence", []map[string]any{{"t": "got fakeS"}})
		}},
		{"group", "g.v", "got [REDACTED]", func(l *slog.Logger) { l.Info("m", slog.Group("g", "v", "got fakeS")) }},
		{"with", "v", "got [REDACTED]", func(l *slog.Logger) { l.With("v", "got fakeS").Info("m") }},
		{"debug-callback", "data", "[REDACTED]", func(l *slog.Logger) { l.Debug("forwarded callback query", "data", b116Raw) }},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			out := run(tg.SecretToken(b116Raw), r.fn)
			plain := run("", r.fn)
			recs := b188ParseLog(t, r.name, out)
			plainRecs := b188ParseLog(t, r.name, plain)
			require.Len(t, recs, 1, "[b116:%s:fixture] one record", r.name)
			assert.Equal(t, r.want, recs[0].get(r.key), "[b116:%s] %s", r.name, r.key)
			assert.False(t, b116Leak(out, b116Raw), "[b116:%s] leak in %q", r.name, out)
			require.Len(t, plainRecs, 1, "[b116:%s:fixture] one record without the token", r.name)
			assert.Equal(t, plainRecs[0].keys, recs[0].keys, "[b116:%s] keys as without the token", r.name)
		})
	}
}
