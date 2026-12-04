package main

import (
	"bytes"
	"context"
	"encoding/json"
	stdlog "log"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/cmd/galigo-testbot/engine"
	"github.com/prilive-com/galigo/cmd/galigo-testbot/evidence"
	"github.com/prilive-com/galigo/cmd/galigo-testbot/suites"
	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/sender"
)

// B-189 (TEST-PLAN rows R8, R8b): S39 and S40 through runScenarios, the real Runner and sender on the mock server,
// then report.Save. The saved report and the log hold no value of the admin's profile audio. Planted values as in
// engine/profile_audio_b189_test.go. Every assertion message starts with its ID ([b189:<id>], TEST-PLAN §3).
const b189Admin int64 = 7700000189 // the first admin, and the private test chat

// b189AudioJSON is a profile audio with every field set from the planted set "Alpha" or "Bravo", as the server sends it.
func b189AudioJSON(set string) map[string]any {
	n := map[string]int{"Alpha": 1, "Bravo": 2}[set]
	lower := map[string]string{"Alpha": "alpha", "Bravo": "bravo"}[set]
	return map[string]any{
		"file_id": "B189FileId" + set, "file_unique_id": "B189Uniq" + set, "duration": 4189000 + n,
		"performer": "B189Perf" + set, "title": "B189Song-" + set, "file_name": "B189" + set + ".mp3",
		"mime_type": "audio/b189" + lower, "file_size": 4189100 + n,
		"thumbnail": map[string]any{"file_id": "B189Thumb" + set, "file_unique_id": "B189ThumbU" + set,
			"width": 4189200 + n, "height": 4189300 + n, "file_size": 4189400 + n},
	}
}

// Any b189 at all (a report or a log never holds one), and the 10 planted numbers as whole numbers.
var (
	b189Text   = regexp.MustCompile(`(?i)b189`)
	b189Number = regexp.MustCompile(`\b4189[0-4]0[12]\b`)
)

// b189Logger is b124Logger's shape (text, Debug, no time attribute) and also writes "D" for an attribute whose key is
// "duration" and whose value is a time.Duration: the Runner's three measured times (runner.go:143,257,265). Any other
// attribute, also another Duration, is printed as it is (O-T1-04, O-T3-10).
func b189Logger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			if a.Key == "duration" && a.Value.Kind() == slog.KindDuration {
				return slog.String(a.Key, "D")
			}
			return a
		}}))
}

// b189Clockless decodes a saved report, deletes the clock fields outside the evidence objects (TEST-PLAN §5), sorts
// summary.methods_covered, and marshals the rest again.
func b189Clockless(t *testing.T, saved []byte) string {
	t.Helper()
	var rep map[string]any
	require.NoError(t, json.Unmarshal(saved, &rep), "[b189:r8-shape] the report decodes")
	for _, k := range []string{"run_id", "start_time", "end_time", "duration"} {
		delete(rep, k)
	}
	summary, ok := rep["summary"].(map[string]any)
	require.True(t, ok, "[b189:r8-shape] summary is an object")
	delete(summary, "total_duration")
	methods, ok := summary["methods_covered"].([]any)
	require.True(t, ok, "[b189:r8-shape] methods_covered is a list")
	names := make([]string, 0, len(methods))
	for _, m := range methods {
		s, _ := m.(string)
		names = append(names, s)
	}
	slices.Sort(names)
	require.Equal(t, []string{"getChat", "getUserProfileAudios"}, names, "[b189:r8-report] the covered methods")
	summary["methods_covered"] = names
	scenarios, ok := rep["scenarios"].([]any)
	require.True(t, ok, "[b189:r8-shape] scenarios is a list")
	for _, sc := range scenarios {
		scm, ok := sc.(map[string]any)
		require.True(t, ok, "[b189:r8-shape] a scenario is an object")
		for _, k := range []string{"start_time", "end_time", "duration"} {
			delete(scm, k)
		}
		steps, _ := scm["steps"].([]any)
		for _, st := range steps {
			stm, ok := st.(map[string]any)
			require.True(t, ok, "[b189:r8-shape] a step is an object")
			delete(stm, "duration")
		}
	}
	out, err := json.Marshal(rep)
	require.NoError(t, err, "[b189:r8-shape] the report marshals")
	return string(out)
}

// b189Run runs S39 and S40 against a mock server that answers with the planted set (checks 1 and 2); it returns the
// saved report, its clock-free form, the two evidence objects, the log, and what reached the default logger during the
// run (O-C2-09; no test of this package runs in parallel, so the swap is safe). slog.SetDefault also points the std
// log package at the new handler with flags 0, and restoring the original default does not undo that, so the cleanup
// restores the std log writer and flags too (A-C3-01).
func b189Run(t *testing.T, set string) (saved []byte, clockless string, evs []json.RawMessage, log, defLog string) {
	t.Helper()
	var defBuf bytes.Buffer
	oldDefault, oldW, oldF := slog.Default(), stdlog.Writer(), stdlog.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&defBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(oldDefault); stdlog.SetOutput(oldW); stdlog.SetFlags(oldF) })
	server := testutil.NewMockServer(t)
	server.On(b124Path("getUserProfileAudios"), func(w http.ResponseWriter, _ *http.Request) {
		testutil.ReplyOK(w, map[string]any{"total_count": 3, "audios": []any{b189AudioJSON(set)}})
	})
	server.On(b124Path("getChat"), func(w http.ResponseWriter, _ *http.Request) {
		testutil.ReplyOK(w, map[string]any{"id": b189Admin, "type": "private", "first_name": "x",
			"first_profile_audio": b189AudioJSON(set),
			"unique_gift_colors": map[string]any{"model_custom_emoji_id": "1", "symbol_custom_emoji_id": "2",
				"light_theme_main_color": 0x123456, "light_theme_other_colors": []int{},
				"dark_theme_main_color": 0x654321, "dark_theme_other_colors": []int{}},
			"paid_message_star_count": 77})
	})

	var logBuf bytes.Buffer
	logger := b189Logger(&logBuf)
	// The sender gets the same logger, as main.go does (O-C1-01).
	adapter := engine.NewSenderAdapter(testutil.NewTestClient(t, server.BaseURL(), sender.WithLogger(logger)))
	rt := engine.NewRuntime(adapter, b189Admin, b189Admin) // a private test chat equals its admin (E-0181)
	runner := engine.NewRunner(rt, engine.RunnerConfig{MaxMessages: 100}, logger)
	report := evidence.NewReport()
	runScenarios(context.Background(), runner, []engine.Scenario{suites.S39_ProfileAudios(), suites.S40_ChatInfo94()},
		report, logger)
	file, err := report.Save(t.TempDir())
	require.NoError(t, err, "[b189:r8-shape] the report saves")
	saved, err = os.ReadFile(filepath.Clean(file)) // the path comes from report.Save(t.TempDir())
	require.NoError(t, err, "[b189:r8-shape] the report reads back")

	var rep struct {
		Success   bool `json:"success"`
		Scenarios []struct {
			Steps []struct {
				Method   string          `json:"method"`
				Success  bool            `json:"success"`
				Evidence json.RawMessage `json:"evidence"`
			} `json:"steps"`
		} `json:"scenarios"`
	}
	require.NoError(t, json.Unmarshal(saved, &rep), "[b189:r8-shape] the report decodes")
	// 1: a successful report, two scenarios of one successful step each.
	assert.True(t, rep.Success, "[b189:r8-report] the report is successful")
	require.Len(t, rep.Scenarios, 2, "[b189:r8-shape] two scenarios")
	for i, method := range []string{"getUserProfileAudios", "getChat"} {
		require.Len(t, rep.Scenarios[i].Steps, 1, "[b189:r8-shape] one step in scenario %d", i)
		s := rep.Scenarios[i].Steps[0]
		assert.Equal(t, method, s.Method, "[b189:r8-report] the method of scenario %d", i)
		assert.True(t, s.Success, "[b189:r8-report] the step of scenario %d succeeds", i)
		evs = append(evs, s.Evidence)
	}
	// 2: one request per method, to the admin (O-T1-03). The test decodes the body itself, so a bad body fails with an
	// ID (BodyMap's own require has none, O-T3-05); JSON numbers decode as float64 (O-T2-02).
	captures := server.Captures()
	if assert.Len(t, captures, 2, "[b189:r8-requests] one getUserProfileAudios and one getChat request") {
		for i, c := range []struct{ method, field string }{{"getUserProfileAudios", "user_id"}, {"getChat", "chat_id"}} {
			assert.Equal(t, b124Path(c.method), captures[i].Path, "[b189:r8-requests] request %d path", i)
			var body map[string]any
			if assert.NoError(t, json.Unmarshal(captures[i].Body, &body), "[b189:r8-body] request %d body decodes", i) {
				assert.Equal(t, float64(b189Admin), body[c.field], "[b189:r8-requests] request %d %s", i, c.field)
			}
		}
	}
	return saved, b189Clockless(t, saved), evs, logBuf.String(), defBuf.String()
}

func TestB189_R8_WholeRun(t *testing.T) {
	type run struct {
		clockless, log string
	}
	var runs []run
	for _, set := range []string{"Alpha", "Bravo"} {
		saved, clockless, evs, log, defLog := b189Run(t, set)
		// 3: the exact evidence objects.
		assert.JSONEq(t, `{"user":"first_admin","total_count":3,"audio_count":1,"has_first_audio_title":true}`,
			string(evs[0]), "[b189:r8-s39-evidence] set %s", set)
		assert.JSONEq(t, `{"chat_id":"private","chat_type":"private","has_first_profile_audio":true,`+
			`"has_unique_gift_colors":true,"unique_gift_colors_light_main":1193046,"unique_gift_colors_dark_main":6636321,`+
			`"paid_message_star_count":77}`, string(evs[1]), "[b189:r8-s40-evidence] set %s", set)
		// 4a: the checked buffer is the run's log (O-T2-10).
		for _, line := range []string{`msg="running scenario" name=S39-ProfileAudios`, `msg="running scenario" name=S40-ChatInfo94`} {
			assert.Contains(t, log, line, "[b189:r8-log-lines] set %s", set)
		}
		assert.Equal(t, 2, strings.Count(log, `msg="step completed"`), "[b189:r8-log-lines] two step lines, set %s", set)
		// 4b, 4c: no planted value.
		assert.NotRegexp(t, b189Text, string(saved), "[b189:r8-text-report] a planted profile audio value is printed, set %s", set)
		assert.NotRegexp(t, b189Text, log, "[b189:r8-text-log] a planted profile audio value is printed, set %s", set)
		for i, ev := range evs {
			assert.NotRegexp(t, b189Number, string(ev), "[b189:r8-number-evidence] a planted profile audio value is printed, evidence %d, set %s", i, set)
		}
		assert.NotRegexp(t, b189Number, clockless, "[b189:r8-number-report] a planted profile audio value is printed, set %s", set)
		assert.NotRegexp(t, b189Number, log, "[b189:r8-number-log] a planted profile audio value is printed, set %s", set)
		// 4d: nothing at all reaches the default logger (O-C2-09).
		assert.Empty(t, defLog, "[b189:r8-default-log] the run writes to the default logger, set %s", set)
		runs = append(runs, run{clockless, log})
	}
	// 5: A and B differ only in the clock fields and the measured times.
	assert.Equal(t, runs[0].clockless, runs[1].clockless, "[b189:r8-ab-report] the A and B clock-free reports")
	assert.Equal(t, runs[0].log, runs[1].log, "[b189:r8-ab-log] the A and B filtered logs")
}

// R8b: the R8 logger hides a time.Duration under the key "duration", and keeps an integer under that key and a
// time.Duration under any other key (O-T1-04, O-T3-10).
func TestB189_R8b_DurationFilter(t *testing.T) {
	var buf bytes.Buffer
	logger := b189Logger(&buf)
	logger.Info("int", slog.Int("duration", 4189001))
	logger.Info("time", slog.Duration("duration", 4189001*time.Nanosecond))
	logger.Info("other", slog.Duration("profile_duration", 4189001*time.Nanosecond))
	lines := strings.Split(buf.String(), "\n")
	require.Len(t, lines, 4, "[b189:r8b-lines] three lines and the final newline")
	assert.Equal(t, "level=INFO msg=int duration=4189001", lines[0], "[b189:r8b-int] the integer stays")
	assert.Equal(t, "level=INFO msg=time duration=D", lines[1], "[b189:r8b-duration] the measured time is hidden")
	assert.Equal(t, "level=INFO msg=other profile_duration=4.189001ms", lines[2], "[b189:r8b-other] another Duration stays")
}
