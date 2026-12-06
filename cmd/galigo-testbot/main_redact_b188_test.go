package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/cmd/galigo-testbot/config"
	"github.com/prilive-com/galigo/cmd/galigo-testbot/engine"
	"github.com/prilive-com/galigo/cmd/galigo-testbot/evidence"
	"github.com/prilive-com/galigo/internal/testutil"
)

// B-188 (TEST-PLAN rev t3a §0, §6). Fake ids only (E-0181); the same values as engine/redact_b188_test.go.
const (
	b188A1 int64 = 7300000001
	b188A2 int64 = 7300000002
	b188PC int64 = 7300000003
	b188TU int64 = 7300000004
	b188GC int64 = -1007300000005
)

var b188IDNames = [][2]string{{"a1", "7300000001"}, {"a2", "7300000002"}, {"pc", "7300000003"}, {"tu", "7300000004"}}

// b188NoID fails with one fixed message per planted id that s holds as a whole number (leading zeros allowed).
func b188NoID(t *testing.T, row, place, s string) {
	t.Helper()
	for _, id := range b188IDNames {
		if regexp.MustCompile(`(^|[^0-9])0*` + id[1] + `([^0-9]|$)`).MatchString(s) {
			t.Errorf("[b188:%s] noID: %s in %s: %q", row, id[0], place, s)
		}
	}
}

// b188Values decodes a slog text-handler log into its values (a quoted value is a Go-quoted string).
func b188Values(t *testing.T, row, log string) []map[string]string {
	t.Helper()
	var out []map[string]string
	for _, line := range strings.Split(strings.TrimSuffix(log, "\n"), "\n") {
		if line == "" {
			continue
		}
		rec := map[string]string{}
		i := 0
		for i < len(line) {
			eq := strings.IndexByte(line[i:], '=')
			require.GreaterOrEqual(t, eq, 0, "[b188:%s:fixture] log line decodes: %q", row, line)
			key := line[i : i+eq]
			i += eq + 1
			if i < len(line) && line[i] == '"' {
				j := i + 1
				for j < len(line) && line[j] != '"' {
					if line[j] == '\\' {
						j++
					}
					j++
				}
				require.Less(t, j, len(line), "[b188:%s:fixture] quote closes: %q", row, line)
				v, err := strconv.Unquote(line[i : j+1])
				require.NoError(t, err, "[b188:%s:fixture] unquote: %q", row, line)
				_, dup := rec[key]
				require.False(t, dup, "[b188:%s:fixture] duplicate key %q in %q", row, key, line)
				rec[key] = v
				i = j + 1
			} else {
				sp := strings.IndexByte(line[i:], ' ')
				if sp < 0 {
					sp = len(line) - i
				}
				_, dup := rec[key]
				require.False(t, dup, "[b188:%s:fixture] duplicate key %q in %q", row, key, line)
				rec[key] = line[i : i+sp]
				i += sp
			}
			if i < len(line) && line[i] == ' ' {
				i++
			}
		}
		out = append(out, rec)
	}
	return out
}

// b188Line returns the one line of text that starts with prefix (a fixture check).
func b188Line(t *testing.T, row, text, prefix string) string {
	t.Helper()
	var found []string
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, prefix) {
			found = append(found, l)
		}
	}
	require.Len(t, found, 1, "[b188:%s:fixture] one line starts with %q", row, prefix)
	return found[0]
}

// b188JSONStrings returns every string in a JSON document with its path.
func b188JSONStrings(t *testing.T, row string, raw []byte) map[string]string {
	t.Helper()
	var v any
	require.NoError(t, json.Unmarshal(raw, &v), "[b188:%s:fixture] JSON decodes", row)
	out := map[string]string{}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch x := v.(type) {
		case string:
			out[path] = x
		case map[string]any:
			for k, e := range x {
				walk(path+"."+k, e)
			}
		case []any:
			for i, e := range x {
				walk(fmt.Sprintf("%s[%d]", path, i), e)
			}
		}
	}
	walk("$", v)
	return out
}

// §6 TestB188_PrivateIDs.
func TestB188_PrivateIDs(t *testing.T) {
	admins := make([]int64, 2, 8)
	admins[0], admins[1] = b188A1, b188A2
	cfg := &config.Config{Admins: admins, ChatID: b188PC}
	got := privateIDs(cfg)
	assert.Equal(t, []int64{b188A1, b188A2, b188PC}, got, "[b188:TestB188_PrivateIDs] admins and the test chat")
	if len(got) > 0 {
		got[0] = 1
		_ = append(got[:2], 99)
	}
	assert.Equal(t, []int64{b188A1, b188A2}, cfg.Admins, "[b188:TestB188_PrivateIDs] cfg.Admins unchanged")
	assert.Equal(t, []int64{b188A1, b188A2}, admins[:2:2], "[b188:TestB188_PrivateIDs] the backing array unchanged")
	assert.Equal(t, []int64{b188A1, b188A2, b188GC}, privateIDs(&config.Config{Admins: []int64{b188A1, b188A2}, ChatID: b188GC}),
		"[b188:TestB188_PrivateIDs] a group test chat is listed as given")
}

// b188Src prints an expression as source text.
func b188Src(fset *token.FileSet, n ast.Node) string {
	var b bytes.Buffer
	_ = printer.Fprint(&b, fset, n)
	return b.String()
}

// §6 TestB188_Wiring: main.go's logger and runner wiring, by source (go/ast).
func TestB188_Wiring(t *testing.T) {
	const row = "TestB188_Wiring"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, 0)
	require.NoError(t, err, "[b188:%s:fixture] parse main.go", row)
	funcs := map[string]*ast.FuncDecl{}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil {
			funcs[fd.Name.Name] = fd
		}
	}
	for _, name := range []string{"main", "runSuiteCommand", "runInteractiveSuite", "runInteractive", "handleRun"} {
		require.Contains(t, funcs, name, "[b188:%s:fixture] func %s", row, name)
	}
	src := func(n ast.Node) string { return b188Src(fset, n) }
	isIdent := func(e ast.Expr, name string) bool { id, ok := e.(*ast.Ident); return ok && id.Name == name }

	// main()'s direct statements, in order.
	idx := map[string]int{}
	body := funcs["main"].Body.List
	for i, st := range body {
		switch s := st.(type) {
		case *ast.AssignStmt:
			if len(s.Lhs) == 1 && isIdent(s.Lhs[0], "logger") && len(s.Rhs) == 1 {
				switch {
				case s.Tok == token.DEFINE && src(s.Rhs[0]) == `engine.NewLogger(os.Stdout, logLevel, nil, "")`:
					idx["define"] = i
				case s.Tok == token.ASSIGN && src(s.Rhs[0]) == "engine.NewLogger(os.Stdout, logLevel, privateIDs(cfg), cfg.Token)":
					idx["rebuild"] = i
				}
			}
			if len(s.Rhs) == 1 && strings.HasPrefix(src(s.Rhs[0]), "config.Load(") {
				idx["load"] = i
			}
			if len(s.Rhs) == 1 && strings.HasPrefix(src(s.Rhs[0]), "sender.New(") {
				idx["sender"] = i
				call := s.Rhs[0].(*ast.CallExpr)
				withLogger := false
				for _, a := range call.Args {
					if src(a) == "sender.WithLogger(logger)" {
						withLogger = true
					}
				}
				assert.True(t, withLogger, "[b188:%s] sender.New gets sender.WithLogger(logger)", row)
			}
		case *ast.ExprStmt:
			if c, ok := s.X.(*ast.CallExpr); ok && isIdent(c.Fun, "logStart") {
				idx["logStart"] = i
			}
		}
	}
	for _, k := range []string{"define", "load", "rebuild", "logStart", "sender"} {
		if _, ok := idx[k]; !ok {
			t.Errorf("[b188:%s] main() has no direct %s statement", row, k)
		}
	}
	if len(idx) == 5 {
		assert.True(t, idx["define"] < idx["load"] && idx["load"] < idx["rebuild"] && idx["rebuild"] < idx["logStart"] &&
			idx["logStart"] < idx["sender"], "[b188:%s] order define < config.Load < rebuild < logStart < sender.New: %v", row, idx)
		if ifs, ok := body[idx["load"]+1].(*ast.IfStmt); assert.True(t, ok, "[b188:%s] config.Load is followed by its if", row) {
			assert.Equal(t, "err != nil", src(ifs.Cond), "[b188:%s] the if checks err", row)
		}
	}

	// Calls by name over the whole file, with the function that holds each.
	type call struct {
		fn   string
		expr *ast.CallExpr
	}
	var calls []call
	for name, fd := range funcs {
		ast.Inspect(fd, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				calls = append(calls, call{name, c})
			}
			return true
		})
	}
	count := func(fun string) (n int, in []string) {
		for _, c := range calls {
			if src(c.expr.Fun) == fun {
				n++
				in = append(in, c.fn)
			}
		}
		return n, in
	}
	n, in := count("engine.NewLogger")
	assert.Equal(t, 2, n, "[b188:%s] engine.NewLogger is called twice", row)
	for _, fn := range in {
		assert.Equal(t, "main", fn, "[b188:%s] engine.NewLogger is called only in main()", row)
	}
	for _, banned := range []string{"slog.New", "slog.NewTextHandler", "slog.Default"} {
		n, _ := count(banned)
		assert.Equal(t, 0, n, "[b188:%s] main.go calls %s", row, banned)
	}
	argIs := func(fn, fun string, i int, want string) {
		found := 0
		for _, c := range calls {
			if c.fn == fn && src(c.expr.Fun) == fun {
				found++
				if assert.Greater(t, len(c.expr.Args), i, "[b188:%s] %s args", row, fun) {
					assert.True(t, isIdent(c.expr.Args[i], want), "[b188:%s] %s in %s passes %s, got %s", row, fun, fn, want, src(c.expr.Args[i]))
				}
			}
		}
		assert.Positive(t, found, "[b188:%s] %s calls %s", row, fn, fun)
	}
	argIs("main", "runSuiteCommand", 2, "logger")
	argIs("main", "runInteractive", 2, "logger")
	argIs("runSuiteCommand", "runInteractiveSuite", 2, "logger")
	argIs("runInteractiveSuite", "receiver.NewPollingClient", 2, "logger")
	argIs("runInteractive", "receiver.NewPollingClient", 2, "logger")
	for _, fn := range []string{"runSuiteCommand", "runInteractiveSuite", "handleRun"} {
		argIs(fn, "engine.NewRunner", 2, "logger")
	}
	pn, _ := count("receiver.NewPollingClient")
	assert.Equal(t, 2, pn, "[b188:%s] two polling clients", row)

	// logger in main(): defined once, assigned once, never copied into another name.
	defs, assigns := 0, 0
	ast.Inspect(funcs["main"], func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			for i, l := range s.Lhs {
				if isIdent(l, "logger") {
					if s.Tok == token.DEFINE {
						defs++
					} else {
						assigns++
					}
				}
				if i < len(s.Rhs) && len(s.Lhs) == len(s.Rhs) && isIdent(s.Rhs[i], "logger") {
					t.Errorf("[b188:%s] main() copies logger into %s", row, src(l))
				}
			}
		case *ast.ValueSpec:
			for _, v := range s.Values {
				if isIdent(v, "logger") {
					t.Errorf("[b188:%s] main() copies logger into a var", row)
				}
			}
			if s.Type != nil && src(s.Type) == "*slog.Logger" {
				t.Errorf("[b188:%s] main() declares another *slog.Logger", row)
			}
		}
		return true
	})
	assert.Equal(t, 1, defs, "[b188:%s] logger defined once in main()", row)
	assert.Equal(t, 1, assigns, "[b188:%s] logger assigned once in main()", row)

	// The logger parameter is never assigned or shadowed in the four functions.
	for _, fn := range []string{"runSuiteCommand", "runInteractiveSuite", "runInteractive", "handleRun"} {
		ast.Inspect(funcs[fn].Body, func(n ast.Node) bool {
			switch s := n.(type) {
			case *ast.AssignStmt:
				for _, l := range s.Lhs {
					if isIdent(l, "logger") {
						t.Errorf("[b188:%s] %s assigns its logger parameter", row, fn)
					}
				}
			case *ast.ValueSpec:
				for _, nm := range s.Names {
					if nm.Name == "logger" {
						t.Errorf("[b188:%s] %s shadows its logger parameter", row, fn)
					}
				}
			case *ast.FuncLit:
				for _, fl := range s.Type.Params.List {
					for _, nm := range fl.Names {
						if nm.Name == "logger" {
							t.Errorf("[b188:%s] %s shadows its logger parameter in a func literal", row, fn)
						}
					}
				}
			case *ast.RangeStmt:
				if (s.Key != nil && isIdent(s.Key, "logger")) || (s.Value != nil && isIdent(s.Value, "logger")) {
					t.Errorf("[b188:%s] %s shadows its logger parameter in a range", row, fn)
				}
			}
			return true
		})
	}

	// Exactly three RunnerConfig literals, each with UserIDs: privateIDs(cfg).
	lits := 0
	ast.Inspect(f, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok || cl.Type == nil || src(cl.Type) != "engine.RunnerConfig" {
			return true
		}
		lits++
		has := false
		for _, e := range cl.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok && isIdent(kv.Key, "UserIDs") && src(kv.Value) == "privateIDs(cfg)" {
				has = true
			}
		}
		assert.True(t, has, "[b188:%s] a RunnerConfig literal without UserIDs: privateIDs(cfg) at %s", row, fset.Position(cl.Pos()))
		return true
	})
	assert.Equal(t, 3, lits, "[b188:%s] three engine.RunnerConfig literals", row)
}

// b188Seed tracks message 7 in the runtime chat, as a send would (no request).
type b188Seed struct{}

func (b188Seed) Name() string { return "seed" }
func (b188Seed) Execute(_ context.Context, rt *engine.Runtime) (*engine.StepResult, error) {
	rt.TrackMessage(rt.ChatID, 7)
	return &engine.StepResult{StepName: "seed", Method: "seed", MessageIDs: []int{7}}, nil
}

type b188SkipStep struct{}

func (b188SkipStep) Name() string { return "b188-skip" }
func (b188SkipStep) Execute(context.Context, *engine.Runtime) (*engine.StepResult, error) {
	return nil, engine.Skip("skip for 7300000004")
}

// §6 TestB188_WholeRun: three scenarios through runScenarios, the real Runner and sender on the mock server, the
// saved report, the summary and the log.
func TestB188_WholeRun(t *testing.T) {
	const row = "TestB188_WholeRun"
	server := testutil.NewMockServer(t)
	server.On(b124Path("deleteMessage"), func(w http.ResponseWriter, _ *http.Request) {
		testutil.ReplyBadRequest(w, "message of 7300000003 can't be deleted")
	})
	server.On(b124Path("getChat"), func(w http.ResponseWriter, _ *http.Request) {
		testutil.ReplyBadRequest(w, "chat 7300000003 not found")
	})
	server.On(b124Path("getUniqueGift"), func(w http.ResponseWriter, _ *http.Request) {
		testutil.ReplyBadRequest(w, "UNIQUE_GIFT_INVALID for 7300000002")
	})
	cfg := &config.Config{Admins: []int64{b188A1, b188A2}, ChatID: b188PC}
	var logBuf bytes.Buffer
	logger := engine.NewLogger(&logBuf, slog.LevelDebug, privateIDs(cfg), "")
	adapter := engine.NewSenderAdapter(testutil.NewTestClient(t, server.BaseURL()))
	rt := engine.NewRuntime(adapter, b188GC, b188A1)
	rt.TestUserID = b188TU
	runner := engine.NewRunner(rt, engine.RunnerConfig{UserIDs: privateIDs(cfg), MaxMessages: 100}, logger)
	scn := func(name string, steps ...engine.Step) engine.Scenario {
		return &engine.BaseScenario{ScenarioName: name, ScenarioTimeout: 30 * time.Second, ScenarioSteps: steps}
	}
	report := evidence.NewReport()
	runScenarios(context.Background(), runner, []engine.Scenario{
		scn("b188-s1", b188Seed{}, &engine.GetChatStep{}),
		scn("b188-s2", b188SkipStep{}),
		scn("b188-s3", &engine.GetUniqueGiftStep{GiftName: "x", WantError: "UNIQUE_GIFT_INVALID for 7300000002"}),
	}, report, logger)
	logger.Error("direct", "error", errors.New("raw 7300000002"))
	file, err := report.Save(t.TempDir())
	require.NoError(t, err, "[b188:%s:fixture] save", row)
	saved, err := os.ReadFile(filepath.Clean(file)) // the path comes from report.Save(t.TempDir())
	require.NoError(t, err, "[b188:%s:fixture] read", row)
	summary := report.FormatSummary()

	var rep struct {
		Scenarios []struct {
			Name       string `json:"scenario_name"`
			Success    bool   `json:"success"`
			Error      string `json:"error"`
			SkipReason string `json:"skip_reason"`
			Steps      []struct {
				Error    string         `json:"error"`
				Evidence map[string]any `json:"evidence"`
			} `json:"steps"`
		} `json:"scenarios"`
	}
	require.NoError(t, json.Unmarshal(saved, &rep), "[b188:%s:fixture] report decodes", row)
	require.Len(t, rep.Scenarios, 3, "[b188:%s:fixture] three scenarios", row)
	const getChat = "galigo: getChat failed: Bad Request: chat private not found (code=400)"
	const line = "message -1007300000005/7: galigo: deleteMessage failed: Bad Request: message of private can't be deleted (code=400)"
	const s1 = `step "getChat" failed: ` + getChat + "; cleanup after stop: " + line
	s := rep.Scenarios[0]
	require.Len(t, s.Steps, 3, "[b188:%s:fixture] seed, getChat, cleanup", row)
	assert.Equal(t, getChat, s.Steps[1].Error, "[b188:%s] getChat step error", row)
	assert.Equal(t, line, s.Steps[2].Error, "[b188:%s] cleanup step error", row)
	assert.Equal(t, []any{line}, s.Steps[2].Evidence["failed"], "[b188:%s] cleanup evidence failed", row)
	assert.Equal(t, s1, s.Error, "[b188:%s] scenario 1 error", row)
	assert.Equal(t, "FAILED: b188-s1 - "+s1, b188Line(t, row, summary, "FAILED: b188-s1 - "), "[b188:%s] summary line", row)
	assert.Equal(t, "skipped: skip for private", rep.Scenarios[1].SkipReason, "[b188:%s] skip reason", row)
	if assert.True(t, rep.Scenarios[2].Success, "[b188:%s] scenario 3 passes (the step read the original text)", row) &&
		assert.NotEmpty(t, rep.Scenarios[2].Steps, "[b188:%s] scenario 3 step", row) {
		assert.Equal(t, "Bad Request: UNIQUE_GIFT_INVALID for private", rep.Scenarios[2].Steps[0].Evidence["description"],
			"[b188:%s] refusal description", row)
	}
	var warn, direct string
	for _, rec := range b188Values(t, row, logBuf.String()) {
		switch rec["msg"] {
		case "cleanup after stop failed":
			warn = rec["evidence"]
		case "direct":
			direct = rec["error"]
		}
		for k, v := range rec {
			b188NoID(t, row, "log "+k, v)
		}
	}
	assert.Equal(t, "map[deleted_count:0 failed:["+line+"]]", warn, "[b188:%s] WARN log evidence", row)
	assert.Equal(t, "raw private", direct, "[b188:%s] direct log", row)
	for p, v := range b188JSONStrings(t, row, saved) {
		b188NoID(t, row, "report "+p, v)
	}
	for _, l := range strings.Split(summary, "\n") {
		b188NoID(t, row, "summary", l)
	}
}

// §6 TestB188_RunReply: the real /run route; every reply holds no id and the summary line is redacted.
func TestB188_RunReply(t *testing.T) {
	const row = "TestB188_RunReply"
	server := testutil.NewMockServer(t)
	getChats := 0
	server.On(b124Path("getChat"), func(w http.ResponseWriter, _ *http.Request) {
		getChats++
		testutil.ReplyBadRequest(w, "chat 7300000003 not found")
	})
	server.On(b124Path("sendMessage"), func(w http.ResponseWriter, _ *http.Request) { testutil.ReplyMessage(w, 2) })
	cfg := &config.Config{Admins: []int64{b188A1, b188A2}, ChatID: b188PC, MaxMessagesPerRun: 40, StorageDir: t.TempDir()}
	client := testutil.NewTestClient(t, server.BaseURL())
	adapter := engine.NewSenderAdapter(client)
	var logBuf bytes.Buffer
	logger := engine.NewLogger(&logBuf, slog.LevelDebug, privateIDs(cfg), "")
	handleRun(context.Background(), cfg, client, adapter, logger, b188GC, "chat-info-94", nil)
	assert.Equal(t, 1, getChats, "[b188:%s:fixture] getChat called once", row)
	var texts []string
	var lastChat any
	for _, c := range server.Captures() {
		if c.Path != b124Path("sendMessage") {
			continue
		}
		var body map[string]any
		require.NoError(t, json.Unmarshal(c.Body, &body), "[b188:%s:fixture] sendMessage body", row)
		text, _ := body["text"].(string)
		texts = append(texts, text)
		lastChat = body["chat_id"]
	}
	require.NotEmpty(t, texts, "[b188:%s:fixture] replies sent", row)
	assert.Equal(t, float64(b188GC), lastChat, "[b188:%s] the summary goes to the command's chat", row)
	const want = `FAILED: S40-ChatInfo94 - step "getChat (9.4 fields)" failed: galigo: getChat failed: Bad Request: chat private not found (code=400)`
	assert.Equal(t, want, b188Line(t, row, texts[len(texts)-1], "FAILED: S40-ChatInfo94 - "), "[b188:%s] summary line", row)
	for i, tx := range texts {
		b188NoID(t, row, fmt.Sprintf("reply %d", i), tx)
	}
}
