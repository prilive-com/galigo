package main

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/cmd/galigo-testbot/config"
	"github.com/prilive-com/galigo/cmd/galigo-testbot/engine"
	"github.com/prilive-com/galigo/cmd/galigo-testbot/evidence"
	"github.com/prilive-com/galigo/internal/scrub"
	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/sender"
	"github.com/prilive-com/galigo/tg"
)

// B-116 (TEST-PLAN rev t3a §2 main rows): main.go passes the bot token to the runners and the logger, and the /run
// replies hold no piece of it. Fake tokens only; every client is on the local mock server.

const b116Pass = "975318642:QQPASSEDQQkLmNoPqRsTuVwXyZaBcDe" // #nosec G101 -- a fake token for the tests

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

// b116Client is a client on the mock server with the B-155 rate-limit options, so no row waits for a limiter.
func b116Client(t *testing.T, server *testutil.MockTelegramServer) *sender.Client {
	t.Helper()
	return testutil.NewTestClient(t, server.BaseURL(), sender.WithRateLimit(1000, 100),
		sender.WithGroupRateLimit(1000, 100), sender.WithPerChatRateLimit(1000, 100))
}

func TestB116_Wiring(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, 0)
	require.NoError(t, err, "[b116:wiring:fixture] parse main.go")
	funcs := map[string]*ast.FuncDecl{}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil {
			funcs[fd.Name.Name] = fd
		}
	}
	src := func(n ast.Node) string { return b188Src(fset, n) }

	t.Run("literals", func(t *testing.T) {
		for _, name := range []string{"runSuiteCommand", "runInteractiveSuite", "handleRun"} {
			fd, ok := funcs[name]
			require.True(t, ok, "[b116:literals:fixture] func %s", name)
			n := 0
			ast.Inspect(fd, func(nd ast.Node) bool {
				cl, ok := nd.(*ast.CompositeLit)
				if !ok || cl.Type == nil || src(cl.Type) != "engine.RunnerConfig" {
					return true
				}
				n++
				val := ""
				for _, e := range cl.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok && src(kv.Key) == "Token" {
						val = src(kv.Value)
					}
				}
				assert.Equal(t, "cfg.Token", val, "[b116:literals] %s: RunnerConfig Token", name)
				return true
			})
			assert.Equal(t, 1, n, "[b116:literals:fixture] %s has one engine.RunnerConfig literal", name)
		}
	})

	t.Run("loggers", func(t *testing.T) {
		fd, ok := funcs["main"]
		require.True(t, ok, "[b116:loggers:fixture] func main")
		var args []string
		ast.Inspect(fd, func(nd ast.Node) bool {
			if c, ok := nd.(*ast.CallExpr); ok && src(c.Fun) == "engine.NewLogger" {
				if len(c.Args) == 4 {
					args = append(args, src(c.Args[3]))
				} else {
					args = append(args, "<"+src(c)+">")
				}
			}
			return true
		})
		require.Len(t, args, 2, "[b116:loggers:fixture] two engine.NewLogger calls in main()")
		assert.Equal(t, `""`, args[0], "[b116:loggers] first")
		assert.Equal(t, "cfg.Token", args[1], "[b116:loggers] second")
	})
}

// b116RunReply runs /run suite through handleRun on the mock server and returns every sendMessage text and the log.
func b116RunReply(t *testing.T, row string, cfg *config.Config, suite string, getChat func(w http.ResponseWriter)) ([]string, string) {
	t.Helper()
	server := testutil.NewMockServer(t)
	getChats := 0
	server.On(b124Path("getChat"), func(w http.ResponseWriter, _ *http.Request) {
		getChats++
		getChat(w)
	})
	server.On(b124Path("sendMessage"), func(w http.ResponseWriter, _ *http.Request) { testutil.ReplyMessage(w, 2) })
	client := b116Client(t, server)
	var logBuf bytes.Buffer
	logger := engine.NewLogger(&logBuf, slog.LevelDebug, privateIDs(cfg), cfg.Token)
	handleRun(context.Background(), cfg, client, engine.NewSenderAdapter(client), logger, b188GC, suite, nil)
	if suite == "chat-info-94" {
		assert.Equal(t, 1, getChats, "[b116:%s:fixture] getChat called once", row)
	}
	var texts []string
	for _, c := range server.Captures() {
		if c.Path != b124Path("sendMessage") {
			continue
		}
		var body map[string]any
		require.NoError(t, json.Unmarshal(c.Body, &body), "[b116:%s:fixture] sendMessage body", row)
		text, _ := body["text"].(string)
		texts = append(texts, text)
	}
	require.NotEmpty(t, texts, "[b116:%s:fixture] replies sent", row)
	return texts, logBuf.String()
}

func b116Cfg(tok string, dir string) *config.Config {
	return &config.Config{Token: tg.SecretToken(tok), Admins: []int64{b188A1, b188A2}, ChatID: b188PC,
		MaxMessagesPerRun: 40, StorageDir: dir}
}

func b116PlainChat(w http.ResponseWriter) {
	testutil.ReplyOK(w, map[string]any{"id": b188GC, "type": "supergroup"})
}

func TestB116_RunReply(t *testing.T) {
	t.Run("unknown-suite", func(t *testing.T) {
		texts, _ := b116RunReply(t, "unknown-suite", b116Cfg(testutil.TestToken, t.TempDir()),
			"x"+testutil.TestToken+" yABCdef", b116PlainChat)
		require.Len(t, texts, 1, "[b116:unknown-suite:fixture] one reply")
		assert.Equal(t, "Unknown suite: x[REDACTED] y[REDACTED]", texts[0], "[b116:unknown-suite] reply")
	})

	t.Run("summary-path", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "kLmNoPq")
		texts, _ := b116RunReply(t, "summary-path", b116Cfg(b116Pass, dir), "chat-info-94", b116PlainChat)
		files, err := filepath.Glob(filepath.Join(dir, "reports", "*"))
		require.NoError(t, err, "[b116:summary-path:fixture] glob")
		require.Len(t, files, 1, "[b116:summary-path:fixture] one saved report")
		_, err = os.Stat(files[0])
		require.NoError(t, err, "[b116:summary-path:fixture] the report is at its raw path")
		last := texts[len(texts)-1]
		lines := strings.Split(last, "\n")
		assert.Contains(t, lines, "Status: [REDACTED]", "[b116:summary-path] status")
		assert.NotContains(t, last, "PASSED", "[b116:summary-path] status")
		sep := string(filepath.Separator)
		lastLine := lines[len(lines)-1]
		assert.Equal(t, "Report: "+scrub.TokenFromText(files[0], tg.SecretToken(b116Pass)), lastLine,
			"[b116:summary-path] path")
		assert.Contains(t, lastLine, sep+"[REDACTED]"+sep+"reports"+sep, "[b116:summary-path] path")
	})

	t.Run("summary-save-fail", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "a-file")
		require.NoError(t, os.WriteFile(file, []byte("x"), 0o600), "[b116:summary-save-fail:fixture] a regular file")
		texts, _ := b116RunReply(t, "summary-save-fail", b116Cfg(b116Pass, file), "chat-info-94", b116PlainChat)
		last := texts[len(texts)-1]
		assert.Contains(t, strings.Split(last, "\n"), "Status: [REDACTED]", "[b116:summary-save-fail] status")
		assert.NotContains(t, last, "PASSED", "[b116:summary-save-fail] status")
		assert.NotContains(t, last, "Report:", "[b116:summary-save-fail] no path")
	})

	t.Run("chat-info-94", func(t *testing.T) {
		dir := t.TempDir()
		texts, log := b116RunReply(t, "chat-info-94", b116Cfg(testutil.TestToken, dir), "chat-info-94",
			func(w http.ResponseWriter) {
				testutil.ReplyOK(w, map[string]any{"id": b188GC, "type": testutil.TestToken})
			})
		files, err := filepath.Glob(filepath.Join(dir, "reports", "*"))
		require.NoError(t, err, "[b116:chat-info-94:fixture] glob")
		require.Len(t, files, 1, "[b116:chat-info-94:fixture] one saved report")
		saved, err := os.ReadFile(filepath.Clean(files[0])) // the path comes from the test's own temp dir
		require.NoError(t, err, "[b116:chat-info-94:fixture] read")
		var rep struct {
			Scenarios []struct {
				Steps []struct {
					Evidence map[string]any `json:"evidence"`
				} `json:"steps"`
			} `json:"scenarios"`
		}
		require.NoError(t, json.Unmarshal(saved, &rep), "[b116:chat-info-94:fixture] report decodes")
		require.True(t, len(rep.Scenarios) == 1 && len(rep.Scenarios[0].Steps) > 0, "[b116:chat-info-94:fixture] a step")
		assert.Equal(t, "[REDACTED]", rep.Scenarios[0].Steps[0].Evidence["chat_type"], "[b116:chat-info-94] chat_type")
		for i, tx := range texts {
			assert.False(t, b116Leak(tx, testutil.TestToken), "[b116:chat-info-94] leak in reply %d: %q", i, tx)
		}
		b116LogScan(t, "chat-info-94", log, testutil.TestToken)
	})
}

// b116LogScan: no leak in the in-scope log values (msg, error, reason, evidence, data), not times or durations.
func b116LogScan(t *testing.T, row, log, raw string) {
	t.Helper()
	for _, rec := range b188Values(t, row, log) {
		for _, k := range []string{"msg", "error", "reason", "evidence", "data"} {
			assert.False(t, b116Leak(rec[k], raw), "[b116:%s] leak in log %s: %q", row, k, rec[k])
		}
	}
}

// b116Strings appends every string in v (decoded JSON).
func b116Strings(v any, out *[]string) {
	switch x := v.(type) {
	case string:
		*out = append(*out, x)
	case map[string]any:
		for _, e := range x {
			b116Strings(e, out)
		}
	case []any:
		for _, e := range x {
			b116Strings(e, out)
		}
	}
}

func TestB116_WholeRun(t *testing.T) {
	const row = "WholeRun"
	tok := testutil.TestToken
	server := testutil.NewMockServer(t)
	server.On(b124Path("getChat"), func(w http.ResponseWriter, _ *http.Request) {
		testutil.ReplyOK(w, map[string]any{"id": b188GC, "type": "supergroup", "title": tok})
	})
	server.On(b124Path("sendRichMessage"), func(w http.ResponseWriter, _ *http.Request) {
		testutil.ReplyOK(w, map[string]any{"message_id": 9, "date": 1, "chat": map[string]any{"id": b188GC, "type": "supergroup"},
			"rich_message": map[string]any{}, "text": tok})
	})
	server.On(b124Path("deleteMessage"), func(w http.ResponseWriter, _ *http.Request) {
		testutil.ReplyBadRequest(w, "message to delete not found")
	})
	cfg := &config.Config{Admins: []int64{b188A1, b188A2}, ChatID: b188PC}
	var logBuf bytes.Buffer
	logger := engine.NewLogger(&logBuf, slog.LevelDebug, privateIDs(cfg), tg.SecretToken(tok))
	adapter := engine.NewSenderAdapter(b116Client(t, server))
	rt := engine.NewRuntime(adapter, b188GC, b188A1)
	rt.TestUserID = b188TU
	runner := engine.NewRunner(rt, engine.RunnerConfig{Token: tg.SecretToken(tok), UserIDs: privateIDs(cfg), MaxMessages: 100},
		logger)
	scn := func(name string, steps ...engine.Step) engine.Scenario {
		return &engine.BaseScenario{ScenarioName: name, ScenarioTimeout: 30 * time.Second, ScenarioSteps: steps}
	}
	report := evidence.NewReport()
	runScenarios(context.Background(), runner, []engine.Scenario{
		scn("b116-s1", &engine.GetChatStep{}),
		scn("b116-s2", &engine.SendRichMessageStep{RichMessage: tg.InputRichMessage{Markdown: "galigo 10.1 **rich** message"},
			WantBlocks: []string{"paragraph"}}),
	}, report, logger)
	file, err := report.Save(t.TempDir())
	require.NoError(t, err, "[b116:%s:fixture] save", row)
	saved, err := os.ReadFile(filepath.Clean(file)) // the path comes from report.Save(t.TempDir())
	require.NoError(t, err, "[b116:%s:fixture] read", row)
	summary := report.FormatSummary()

	var rep struct {
		Scenarios []struct {
			Success    bool   `json:"success"`
			Error      string `json:"error"`
			SkipReason string `json:"skip_reason"`
			Steps      []struct {
				Error    string   `json:"error"`
				FileIDs  []string `json:"file_ids"`
				Evidence any      `json:"evidence"`
			} `json:"steps"`
		} `json:"scenarios"`
	}
	require.NoError(t, json.Unmarshal(saved, &rep), "[b116:%s:fixture] report decodes", row)
	require.Len(t, rep.Scenarios, 2, "[b116:%s:fixture] two scenarios", row)
	s1, s2 := rep.Scenarios[0], rep.Scenarios[1]
	require.NotEmpty(t, s1.Steps, "[b116:%s:fixture] scenario 1 step", row)
	ev1, _ := s1.Steps[0].Evidence.(map[string]any)
	assert.Equal(t, "[REDACTED]", ev1["title"], "[b116:%s] title", row)
	assert.True(t, s1.Success, "[b116:%s] scenario 1 passes", row)
	const stepErr = `sendRichMessage: the reply has text "[REDACTED]"`
	const scnErr = `step "sendRichMessage" failed: ` + stepErr +
		"; cleanup after stop: message -1007300000005/9: galigo: deleteMessage failed: Bad Request: message to delete not found (code=400)"
	require.NotEmpty(t, s2.Steps, "[b116:%s:fixture] scenario 2 step", row)
	assert.Equal(t, stepErr, s2.Steps[0].Error, "[b116:%s] step error", row)
	assert.Equal(t, scnErr, s2.Error, "[b116:%s] scenario error", row)
	assert.Equal(t, "FAILED: b116-s2 - "+scnErr, b188Line(t, row, summary, "FAILED: b116-s2 - "), "[b116:%s] summary line", row)
	stepLog := ""
	for _, rec := range b188Values(t, row, logBuf.String()) {
		if rec["msg"] == "step failed" {
			stepLog = rec["error"]
		}
	}
	assert.Equal(t, stepErr, stepLog, "[b116:%s] step failed log", row)

	// In-scope text only (O-T3-04).
	var scan []string
	for _, s := range rep.Scenarios {
		scan = append(scan, s.Error, s.SkipReason)
		for _, st := range s.Steps {
			scan = append(scan, st.Error)
			scan = append(scan, st.FileIDs...)
			b116Strings(st.Evidence, &scan)
		}
	}
	for _, l := range strings.Split(summary, "\n") {
		if strings.HasPrefix(l, "FAILED:") {
			scan = append(scan, l)
		}
	}
	for _, s := range scan {
		assert.False(t, b116Leak(s, tok), "[b116:%s] leak in %q", row, s)
	}
	b116LogScan(t, row, logBuf.String(), tok)
}
