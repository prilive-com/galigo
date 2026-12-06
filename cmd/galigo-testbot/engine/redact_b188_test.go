package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-188 (TEST-PLAN rev t3a §0-§4): configured and run-time user ids print as "private" in the error and evidence
// text the testbot stores and logs. Fake ids only (E-0181).
const (
	b188A1 int64 = 7300000001 // first admin
	b188A2 int64 = 7300000002 // second admin, configured only
	b188PC int64 = 7300000003 // a private test chat that is not an admin
	b188TU int64 = 7300000004 // the runtime test user, run-time only
	b188GC int64 = -1007300000005
)

// b188ID is one id that a value must not hold, by name.
type b188ID struct{ name, id string }

var b188DefaultIDs = []b188ID{{"a1", "7300000001"}, {"a2", "7300000002"}, {"pc", "7300000003"}, {"tu", "7300000004"}}

// b188NoIDs fails with one fixed message per planted id that s holds as a whole number (leading zeros allowed).
func b188NoIDs(t *testing.T, row, place, s string, ids []b188ID) {
	t.Helper()
	for _, id := range ids {
		if regexp.MustCompile(`(^|[^0-9])0*` + id.id + `([^0-9]|$)`).MatchString(s) {
			t.Errorf("[b188:%s] noID: %s in %s: %q", row, id.name, place, s)
		}
	}
}

// b188Record is one decoded text-handler line: its keys in order and the decoded values.
type b188Record struct {
	keys []string
	vals map[string]string
}

func (r b188Record) get(k string) string { return r.vals[k] }

// b188ParseLine decodes one slog text-handler line (key=value pairs; a quoted value is a Go-quoted string). A repeated
// key is an error, so no value can hide behind a later one.
func b188ParseLine(line string) (b188Record, error) {
	rec := b188Record{vals: map[string]string{}}
	i := 0
	for i < len(line) {
		eq := strings.IndexByte(line[i:], '=')
		if eq < 0 {
			return rec, fmt.Errorf("no '=' after %q", line[i:])
		}
		key := line[i : i+eq]
		i += eq + 1
		var val string
		if i < len(line) && line[i] == '"' {
			j := i + 1
			for j < len(line) && line[j] != '"' {
				if line[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(line) {
				return rec, fmt.Errorf("unterminated quote in %q", line)
			}
			v, err := strconv.Unquote(line[i : j+1])
			if err != nil {
				return rec, err
			}
			val = v
			i = j + 1
		} else {
			sp := strings.IndexByte(line[i:], ' ')
			if sp < 0 {
				sp = len(line) - i
			}
			val = line[i : i+sp]
			i += sp
		}
		if _, dup := rec.vals[key]; dup {
			return rec, fmt.Errorf("duplicate key %q in %q", key, line)
		}
		rec.keys = append(rec.keys, key)
		rec.vals[key] = val
		if i < len(line) && line[i] == ' ' {
			i++
		}
	}
	return rec, nil
}

// b188ParseLog decodes every line of a text-handler log; a line that does not decode is a fixture failure.
func b188ParseLog(t *testing.T, row, log string) []b188Record {
	t.Helper()
	var out []b188Record
	for _, line := range strings.Split(strings.TrimSuffix(log, "\n"), "\n") {
		if line == "" {
			continue
		}
		rec, err := b188ParseLine(line)
		require.NoError(t, err, "[b188:%s:fixture] log line decodes: %q", row, line)
		out = append(out, rec)
	}
	return out
}

// b188LogNoID runs noID on every decoded value of the whole log.
func b188LogNoID(t *testing.T, row, log string, ids []b188ID) {
	t.Helper()
	for _, rec := range b188ParseLog(t, row, log) {
		for _, k := range rec.keys {
			b188NoIDs(t, row, "log "+k, rec.get(k), ids)
		}
	}
}

// b188Fmt is an error whose renderings differ: Error() short, %v plain, %+v detail, %s str (TEST-PLAN §1).
type b188Fmt struct {
	short, plain, detail, str string
	inner                     error
}

func (e *b188Fmt) Error() string { return e.short }
func (e *b188Fmt) Unwrap() error { return e.inner }
func (e *b188Fmt) Format(f fmt.State, verb rune) {
	switch {
	case verb == 'v' && f.Flag('+'):
		_, _ = fmt.Fprint(f, e.detail)
	case verb == 'v':
		_, _ = fmt.Fprint(f, e.plain)
	default:
		_, _ = fmt.Fprint(f, e.str)
	}
}

// b188Err dereferences its receiver in Error(), so a typed nil panics there.
type b188Err struct{ s string }

func (e *b188Err) Error() string { return e.s }

// §2.
func TestB188_RedactIDs(t *testing.T) {
	ids := []int64{b188A1, b188A2}
	maxID := []int64{math.MaxInt64}
	type pair struct{ in, want string }
	rows := []struct {
		name  string
		ids   []int64
		pairs []pair
	}{
		{"alone", ids, []pair{{"7300000001", "private"}}},
		{"start", ids, []pair{{"7300000001 x", "private x"}}},
		{"end", ids, []pair{{"x 7300000002", "x private"}}},
		{"letters", ids, []pair{{"id7300000001x", "idprivatex"}, {"Bad Request: chat not found", "Bad Request: chat not found"},
			{"", ""}}},
		{"minus", ids, []pair{{"chat -7300000001", "chat -private"}}},
		{"zeros", ids, []pair{{"007300000001", "private"}}},
		{"many-zeros", ids, []pair{{strings.Repeat("0", 18) + "7300000001", "private"}}},
		{"twice", ids, []pair{{"7300000001,7300000001", "private,private"}}},
		{"both", ids, []pair{{"7300000001 7300000002", "private private"}}},
		{"longer-left", ids, []pair{{"97300000001", "97300000001"}}},
		{"longer-right", ids, []pair{{"73000000019", "73000000019"}}},
		{"neighbour", []int64{b188A1}, []pair{{"7300000002", "7300000002"}}},
		{"group", ids, []pair{{"-1007300000005", "-1007300000005"}}},
		{"max", maxID, []pair{{"9223372036854775807", "private"}, {"09223372036854775807", "private"}}},
		{"overflow", maxID, []pair{{"9223372036854775808", "9223372036854775808"}, {"9999999999999999999", "9999999999999999999"},
			{"12345678901234567890", "12345678901234567890"}}},
		{"invalid-utf8", ids, []pair{{"\xff7300000001\xfe", "\xffprivate\xfe"}}},
		{"control-byte", ids, []pair{{"\x017300000001", "\x01private"}}},
		{"fullwidth-left", ids, []pair{{"７7300000001", "７private"}, {"７３０００００００１", "７３０００００００１"}}},
		{"fullwidth-right", ids, []pair{{"7300000001７", "private７"}}},
		{"non-positive", []int64{0, -5}, []pair{{"0 -5 5", "0 -5 5"}}},
		{"smallest", []int64{1}, []pair{{"step 1 failed; 12; 01", "step private failed; 12; private"}}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			for _, p := range r.pairs {
				assert.Equal(t, p.want, redactIDs(p.in, r.ids), "[b188:%s] redactIDs(%q)", r.name, p.in)
			}
		})
	}
	t.Run("idempotent", func(t *testing.T) {
		for _, r := range rows {
			for _, p := range r.pairs {
				out := redactIDs(p.in, r.ids)
				assert.Equal(t, out, redactIDs(out, r.ids), "[b188:idempotent] %s: a second pass changes %q", r.name, out)
			}
		}
	})
}

// §3.
func TestB188_RedactEvidence(t *testing.T) {
	ids := []int64{b188A1}
	eq := func(t *testing.T, row string, want, got any) {
		t.Helper()
		assert.Equal(t, reflect.TypeOf(want), reflect.TypeOf(got), "[b188:%s] the result has the input's type", row)
		assert.Equal(t, want, got, "[b188:%s] value", row)
	}
	t.Run("nil-untyped", func(t *testing.T) {
		assert.Nil(t, redactEvidence(nil, ids, ""), "[b188:nil-untyped] nil in, nil out")
	})
	for _, c := range []struct {
		name string
		in   any
	}{
		{"nil-map", map[string]any(nil)},
		{"nil-strings", []string(nil)},
		{"nil-anys", []any(nil)},
		{"nil-maps", []map[string]any(nil)},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := redactEvidence(c.in, ids, "")
			assert.Equal(t, reflect.TypeOf(c.in), reflect.TypeOf(got), "[b188:%s] the same type", c.name)
			if got != nil {
				assert.True(t, reflect.ValueOf(got).IsNil(), "[b188:%s] still nil", c.name)
			}
		})
	}
	t.Run("string", func(t *testing.T) { eq(t, "string", "u private", redactEvidence("u 7300000001", ids, "")) })
	t.Run("map-top", func(t *testing.T) {
		eq(t, "map-top", map[string]any{"d": "user private"}, redactEvidence(map[string]any{"d": "user 7300000001"}, ids, ""))
	})
	t.Run("map-nested", func(t *testing.T) {
		eq(t, "map-nested", map[string]any{"n": map[string]any{"d": "x private"}},
			redactEvidence(map[string]any{"n": map[string]any{"d": "x 7300000001"}}, ids, ""))
	})
	t.Run("anys", func(t *testing.T) {
		eq(t, "anys", []any{"x private", map[string]any{"d": "y private"}},
			redactEvidence([]any{"x 7300000001", map[string]any{"d": "y 7300000001"}}, ids, ""))
	})
	t.Run("strings", func(t *testing.T) {
		eq(t, "strings", []string{"x private"}, redactEvidence([]string{"x 7300000001"}, ids, ""))
	})
	t.Run("maps", func(t *testing.T) {
		eq(t, "maps", []map[string]any{{"d": "x private"}}, redactEvidence([]map[string]any{{"d": "x 7300000001"}}, ids, ""))
	})
	t.Run("scalars", func(t *testing.T) {
		// "i" is a native int, so it uses an id that fits in 32 bits (GOARCH=386 compiles this file too).
		in := map[string]any{"i": 73000001, "i64": int64(7300000001), "b": true, "f": float64(7300000001),
			"n": json.Number("7300000001")}
		eq(t, "scalars", map[string]any{"i": 73000001, "i64": int64(7300000001), "b": true, "f": float64(7300000001),
			"n": json.Number("7300000001")}, redactEvidence(in, append(append([]int64{}, ids...), 73000001), ""))
	})
	t.Run("struct-kept", func(t *testing.T) {
		in := struct{ S string }{"x 7300000001"}
		eq(t, "struct-kept", in, redactEvidence(in, ids, ""))
	})
	t.Run("map-string-string-kept", func(t *testing.T) {
		eq(t, "map-string-string-kept", map[string]string{"d": "x 7300000001"},
			redactEvidence(map[string]string{"d": "x 7300000001"}, ids, ""))
	})
	t.Run("error-leaf-kept", func(t *testing.T) {
		e := errors.New("x 7300000001")
		got := redactEvidence(map[string]any{"e": e}, ids, "")
		m, ok := got.(map[string]any)
		require.True(t, ok, "[b188:error-leaf-kept:fixture] a map")
		assert.Same(t, e, m["e"], "[b188:error-leaf-kept] the error value is kept")
	})
	fixture := func() (map[string]any, map[string]any) {
		mk := func() map[string]any {
			return map[string]any{
				"d":       "x 7300000001",
				"nested":  map[string]any{"d": "y 7300000001"},
				"anys":    []any{"z 7300000001"},
				"strings": []string{"w 7300000001"},
				"maps":    []map[string]any{{"d": "v 7300000001"}},
				"clean":   map[string]any{"d": "no id"},
				// Slices with no id: the walk still returns a new slice, not the input (c3 A-C3-01).
				"clean-anys":    []any{"no id"},
				"clean-strings": []string{"no id"},
				"clean-maps":    []map[string]any{{"d": "no id"}},
			}
		}
		return mk(), mk()
	}
	t.Run("input-unchanged", func(t *testing.T) {
		in, copyOf := fixture()
		_ = redactEvidence(in, ids, "")
		assert.Equal(t, copyOf, in, "[b188:input-unchanged] the input is not changed")
	})
	t.Run("result-owned", func(t *testing.T) {
		in, _ := fixture()
		origMap0 := in["maps"].([]map[string]any)[0]
		out, ok := redactEvidence(in, ids, "").(map[string]any)
		require.True(t, ok, "[b188:result-owned:fixture] a map")
		const mark = "b188-written"
		if m, ok := out["maps"].([]map[string]any); ok && len(m) > 0 {
			m[0][mark] = true
			m[0] = map[string]any{"b188-new": true}
		}
		if m, ok := out["nested"].(map[string]any); ok {
			m[mark] = true
		}
		if m, ok := out["clean"].(map[string]any); ok {
			m[mark] = true
		}
		if a, ok := out["anys"].([]any); ok && len(a) > 0 {
			a[0] = mark
		}
		if a, ok := out["strings"].([]string); ok && len(a) > 0 {
			a[0] = mark
		}
		if a, ok := out["clean-anys"].([]any); ok && len(a) > 0 {
			a[0] = mark
		}
		if a, ok := out["clean-strings"].([]string); ok && len(a) > 0 {
			a[0] = mark
		}
		if m, ok := out["clean-maps"].([]map[string]any); ok && len(m) > 0 {
			m[0] = map[string]any{"b188-new": true}
		}
		out[mark] = true
		changed := func(path string, yes bool) {
			if yes {
				t.Errorf("[b188:result-owned] input changed at %s", path)
			}
		}
		_, c := in[mark]
		changed("$", c)
		_, c = in["nested"].(map[string]any)[mark]
		changed("$.nested", c)
		changed("$.anys", in["anys"].([]any)[0] == mark)
		changed("$.strings", in["strings"].([]string)[0] == mark)
		_, c = in["maps"].([]map[string]any)[0]["b188-new"]
		changed("$.maps", c)
		_, c = origMap0[mark]
		changed("$.maps[0]", c)
		_, c = in["clean"].(map[string]any)[mark]
		changed("$.clean", c)
		changed("$.clean-anys", in["clean-anys"].([]any)[0] == mark)
		changed("$.clean-strings", in["clean-strings"].([]string)[0] == mark)
		_, c = in["clean-maps"].([]map[string]any)[0]["b188-new"]
		changed("$.clean-maps", c)
	})
}

// b188LogOne logs through fn and returns the one decoded record.
func b188LogOne(t *testing.T, row string, ids []int64, fn func(l *slog.Logger)) b188Record {
	t.Helper()
	var buf bytes.Buffer
	fn(NewLogger(&buf, slog.LevelInfo, ids, ""))
	recs := b188ParseLog(t, row, buf.String())
	require.Len(t, recs, 1, "[b188:%s:fixture] one record", row)
	return recs[0]
}

type b188LV struct{ s string }

func (v b188LV) LogValue() slog.Value { return slog.StringValue(v.s) }

// §4.
func TestB188_Logger(t *testing.T) {
	ids := []int64{b188A1, b188A2}
	for _, c := range []struct {
		row, key, want string
		log            func(l *slog.Logger)
	}{
		{"msg", "msg", "chat private", func(l *slog.Logger) { l.Info("chat 7300000001") }},
		{"string-attr", "k", "x private", func(l *slog.Logger) { l.Info("m", "k", "x 7300000001") }},
		{"error-attr", "err", "w: user private", func(l *slog.Logger) {
			l.Info("m", "err", fmt.Errorf("w: %w", errors.New("user 7300000002")))
		}},
		{"joined", "err", "x private\ny private", func(l *slog.Logger) {
			l.Info("m", "err", errors.Join(errors.New("x 7300000001"), errors.New("y 7300000001")))
		}},
		{"api-error", "err", "galigo: b188m failed: Bad Request: user private (code=400)", func(l *slog.Logger) {
			l.Info("m", "err", &tg.APIError{Code: 400, Method: "b188m", Description: "Bad Request: user 7300000001"})
		}},
		{"formatter", "err", "detail private", func(l *slog.Logger) {
			l.Info("m", "err", &b188Fmt{short: "short", plain: "plain", detail: "detail 7300000001", str: "str"})
		}},
		{"group", "g.s", "x private", func(l *slog.Logger) { l.Info("m", slog.Group("g", "s", "x 7300000001")) }},
		{"with", "w", "private", func(l *slog.Logger) { l.With("w", "7300000002").Info("m") }},
		{"with-group", "wg.k", "private", func(l *slog.Logger) { l.WithGroup("wg").Info("m", "k", "7300000001") }},
		{"logvaluer", "g.lv", "lv private", func(l *slog.Logger) {
			l.Info("m", slog.Group("g", slog.Any("lv", b188LV{"lv 7300000001"})))
		}},
		{"map-attr", "evidence", "map[failed:[x private]]", func(l *slog.Logger) {
			l.Info("m", "evidence", map[string]any{"failed": []string{"x 7300000002"}})
		}},
		{"strings-attr", "v", "[x private]", func(l *slog.Logger) { l.Info("m", "v", []string{"x 7300000001"}) }},
		{"anys-attr", "v", "[x private]", func(l *slog.Logger) { l.Info("m", "v", []any{"x 7300000001"}) }},
		{"maps-attr", "v", "[map[d:x private]]", func(l *slog.Logger) {
			l.Info("m", "v", []map[string]any{{"d": "x 7300000001"}})
		}},
		{"map-string-string", "v", "map[d:x 7300000001]", func(l *slog.Logger) {
			l.Info("m", "v", map[string]string{"d": "x 7300000001"})
		}},
		{"int-attr", "user_id", "7300000001", func(l *slog.Logger) { l.Info("m", "user_id", int64(7300000001)) }},
	} {
		t.Run(c.row, func(t *testing.T) {
			rec := b188LogOne(t, c.row, ids, c.log)
			assert.Equal(t, c.want, rec.get(c.key), "[b188:%s] value of %s", c.row, c.key)
		})
	}
	t.Run("typed-nil", func(t *testing.T) {
		var buf bytes.Buffer
		l := NewLogger(&buf, slog.LevelInfo, ids, "")
		var e error = (*b188Err)(nil)
		if assert.NotPanics(t, func() { l.Info("m", "err", e) }, "[b188:typed-nil] logging a typed nil error") {
			recs := b188ParseLog(t, "typed-nil", buf.String())
			require.Len(t, recs, 1, "[b188:typed-nil:fixture] one record")
			assert.Equal(t, "<nil>", recs[0].get("err"), "[b188:typed-nil] value")
		}
	})
	t.Run("level", func(t *testing.T) {
		var buf bytes.Buffer
		NewLogger(&buf, slog.LevelInfo, ids, "").Debug("x 7300000001")
		assert.Equal(t, "", buf.String(), "[b188:level] Debug is not written at Info")
		buf.Reset()
		NewLogger(&buf, slog.LevelDebug, ids, "").Debug("d")
		recs := b188ParseLog(t, "level", buf.String())
		require.Len(t, recs, 1, "[b188:level] one Debug record is written at Debug")
		assert.Equal(t, "DEBUG", recs[0].get("level"), "[b188:level] Debug is written at Debug")
		assert.Equal(t, "d", recs[0].get("msg"), "[b188:level] the Debug message")
	})
	t.Run("ids-copied", func(t *testing.T) {
		var buf bytes.Buffer
		s := []int64{b188A1}
		l := NewLogger(&buf, slog.LevelInfo, s, "")
		s[0] = 7300000099
		l.Info("m", "k", "7300000001")
		l.Info("m", "k", "7300000099")
		recs := b188ParseLog(t, "ids-copied", buf.String())
		require.Len(t, recs, 2, "[b188:ids-copied:fixture] two records")
		assert.Equal(t, "private", recs[0].get("k"), "[b188:ids-copied] the id given at NewLogger")
		assert.Equal(t, "7300000099", recs[1].get("k"), "[b188:ids-copied] the caller's later value")
	})
	noTime := regexp.MustCompile(`(?m)^time=\S+ `)
	records := func(l *slog.Logger) {
		l.Info("chat none")
		l.Info("m", "k", "x none")
		l.Info("m", "err", fmt.Errorf("w: %w", errors.New("user none")))
		l.Info("m", "err", errors.Join(errors.New("x"), errors.New("y")))
		l.Info("m", "err", &tg.APIError{Code: 400, Method: "b188m", Description: "Bad Request: none"})
		l.Info("m", "err", &b188Fmt{short: "short", plain: "plain", detail: "detail none", str: "str"})
		l.Info("m", slog.Group("g", "s", "x none"))
		l.With("w", "none").Info("m")
		l.WithGroup("wg").Info("m", "k", "none")
		l.Info("m", slog.Group("g", slog.Any("lv", b188LV{"lv none"})))
		l.Info("m", "evidence", map[string]any{"failed": []string{"x none"}, "n": 42})
		l.Info("m", "v", []string{"x none"})
		l.Info("m", "v", []any{"x none", 3})
		l.Info("m", "v", []map[string]any{{"d": "x none"}})
		l.Info("m", "v", map[string]string{"d": "x none"})
		l.Info("m", "user_id", int64(42), "q", "a \"quoted\" value\n")
	}
	plain := func() string {
		var b bytes.Buffer
		records(slog.New(slog.NewTextHandler(&b, &slog.HandlerOptions{Level: slog.LevelInfo})))
		return noTime.ReplaceAllString(b.String(), "")
	}()
	for _, c := range []struct {
		row string
		ids []int64
	}{{"nil-ids-identity", nil}, {"no-id-identity", ids}} {
		t.Run(c.row, func(t *testing.T) {
			var b bytes.Buffer
			records(NewLogger(&b, slog.LevelInfo, c.ids, ""))
			assert.Equal(t, plain, noTime.ReplaceAllString(b.String(), ""), "[b188:%s] byte-identical to a plain handler", c.row)
		})
	}
	t.Run("concurrent", func(t *testing.T) {
		var buf bytes.Buffer
		l := NewLogger(&buf, slog.LevelInfo, ids, "")
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range 100 {
					id := "7300000001"
					if (g+i)%2 == 1 {
						id = "7300000002"
					}
					l.Info("m", "k", id)
				}
			}()
		}
		wg.Wait()
		recs := b188ParseLog(t, "concurrent", buf.String())
		require.Len(t, recs, 800, "[b188:concurrent:fixture] 800 records")
		bad := 0
		for _, r := range recs {
			if r.get("k") != "private" {
				bad++
			}
		}
		assert.Equal(t, 0, bad, "[b188:concurrent] records whose value is not private")
	})
}
