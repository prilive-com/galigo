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
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/cmd/galigo-testbot/cleanup"
	"github.com/prilive-com/galigo/cmd/galigo-testbot/config"
	"github.com/prilive-com/galigo/cmd/galigo-testbot/engine"
	"github.com/prilive-com/galigo/cmd/galigo-testbot/evidence"
	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/tg"
)

// B-124 + B-125 (TEST-PLAN rev t4, rows R14-R16, R19). Planted ids as in engine/privacy_b124_test.go.
const (
	b124A     int64 = 7700000001
	b124B     int64 = 7700000002
	b124N     int64 = 7700000099
	b124Group int64 = -1002000000077
)

var b124Forbidden = []string{"7700000001", "7700000002", "7700000003", "7700000004", "7700000099", "7700000101", "7700000102"}

func b124NoID(t *testing.T, s string) {
	t.Helper()
	for _, id := range b124Forbidden {
		assert.NotRegexp(t, regexp.MustCompile(`\b`+id+`\b`), s, "a planted id is printed")
	}
}

// b124Logger writes text lines at Debug level without the time attribute, so every other byte can be compared.
func b124Logger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		}}))
}

func b124Path(method string) string { return "/bot" + testutil.TestToken + "/" + method }

// R14: S14, serveUpdates logs a non-admin's id only for a command attempt; access is unchanged.
func TestB124_R14_ServeUpdates(t *testing.T) {
	msg := func(from *tg.User, text string) tg.Update {
		return tg.Update{Message: &tg.Message{MessageID: 1, From: from, Chat: &tg.Chat{ID: b124A, Type: "private"}, Text: text}}
	}
	user := func(id int64) *tg.User { return &tg.User{ID: id} }
	inGroup := func(u tg.Update) tg.Update { u.Message.Chat = &tg.Chat{ID: b124Group, Type: "supergroup"}; return u }
	for _, c := range []struct {
		name    string
		admins  []int64
		update  tg.Update
		wantLog string
		wantReq int
	}{
		{"non-admin hello", []int64{b124A}, msg(user(b124N), "hello"), "", 0},
		{"non-admin hello with a slash inside", []int64{b124A}, msg(user(b124N), "hello /help"), "", 0}, // O-T2-03
		{"non-admin command", []int64{b124A}, msg(user(b124N), "/run x"), "level=WARN msg=\"unauthorized user\" user_id=7700000099\n", 0},
		{"admin hello", []int64{b124A}, msg(user(b124A), "hello"), "", 0},
		{"admin help", []int64{b124A}, msg(user(b124A), "/help"), "", 1},
		{"admin help in a group", []int64{b124A}, inGroup(msg(user(b124A), "/help")), "", 1}, // O-C2-04: reply chat != sender
		{"admin run in a group", []int64{b124A}, inGroup(msg(user(b124A), "/run")), "", 1},   // O-C3-03: /run replies there too
		{"no From, help", []int64{b124A}, msg(nil, "/help"), "level=WARN msg=\"unauthorized user\" user_id=0\n", 0},
		{"no From, help, 0 an admin", []int64{0, b124A}, msg(nil, "/help"), "", 1},                                                            // O-T2-04
		{"admin help, second admin", []int64{b124B, b124A}, msg(user(b124A), "/help"), "", 1},                                                 // O-T3-01
		{"callback only", []int64{b124A}, tg.Update{CallbackQuery: &tg.CallbackQuery{ID: "7700000101", From: user(b124N), Data: "d"}}, "", 0}, // O-T3-02
	} {
		t.Run(c.name, func(t *testing.T) {
			server := testutil.NewMockServer(t)
			server.On(b124Path("sendMessage"), func(w http.ResponseWriter, _ *http.Request) { testutil.ReplyMessage(w, 2) })
			client := testutil.NewTestClient(t, server.BaseURL())
			var buf bytes.Buffer
			logger := b124Logger(&buf)
			adapter := engine.NewSenderAdapter(client)
			cleaner := cleanup.NewCleaner(adapter, logger)
			cfg := &config.Config{Admins: c.admins}
			updates := make(chan tg.Update, 1)
			updates <- c.update
			close(updates)
			require.NotPanics(t, func() {
				serveUpdates(context.Background(), cfg, client, adapter, cleaner, logger, updates)
			})
			assert.Equal(t, c.wantLog, buf.String())
			require.Equal(t, c.wantReq, server.CaptureCount())
			if c.wantReq == 1 {
				last := server.LastCapture()
				assert.Equal(t, b124Path("sendMessage"), last.Path, "the help reply")
				var body struct {
					ChatID int64  `json:"chat_id"`
					Text   string `json:"text"`
				}
				require.NoError(t, json.Unmarshal(last.Body, &body))
				assert.Equal(t, c.update.Message.Chat.ID, body.ChatID, "to the chat of the command")
				want := "galigo-testbot Commands:"
				if strings.HasPrefix(c.update.Message.Text, "/run") {
					want = "Usage: /run <suite>"
				}
				assert.True(t, strings.HasPrefix(body.Text, want), "the command's own reply, not another (O-C1-03)")
			}
		})
	}
}

// R15: S1, the start line names no chat or admin id.
func TestB124_R15_LogStart(t *testing.T) {
	run := func(chatID int64, admins []int64) string {
		var buf bytes.Buffer
		logStart(b124Logger(&buf), &config.Config{Mode: "polling", ChatID: chatID, Admins: admins})
		return buf.String()
	}
	a, b := run(b124A, []int64{b124A, b124B}), run(b124B, []int64{b124B, b124A})
	assert.Equal(t, "level=INFO msg=\"galigo-testbot starting\" mode=polling chat_id=private admin_count=2\n", a)
	assert.Equal(t, a, b, "byte-equal across the pair")
	b124NoID(t, a+b)
	assert.Equal(t, "level=INFO msg=\"galigo-testbot starting\" mode=polling chat_id=-1002000000077 admin_count=1\n",
		run(b124Group, []int64{b124A}))
}

// b124Seed tracks a rich source message in the runtime chat, as a send would (no request).
type b124Seed struct{}

func (b124Seed) Name() string { return "seed" }

func (b124Seed) Execute(_ context.Context, rt *engine.Runtime) (*engine.StepResult, error) {
	rt.LastMessage = &tg.Message{MessageID: 7, Chat: &tg.Chat{ID: rt.ChatID, Type: "private"},
		RichMessage: &tg.RichMessage{Blocks: tg.RichBlocks{tg.RichBlockParagraph{Type: "paragraph", Text: tg.RichText{Plain: "a"}}}}}
	rt.TrackMessage(rt.ChatID, 7)
	return &engine.StepResult{StepName: "seed", Method: "seed", MessageIDs: []int{7}}, nil
}

// R16: one scenario through runScenarios, the real Runner and sender on the mock server, then report.Save. Every
// changed site reaches the saved report, and the saved bytes and the log hold no planted id.
func TestB124_R16_WholeRun(t *testing.T) {
	server := testutil.NewMockServer(t)
	server.On(b124Path("forwardMessage"), func(w http.ResponseWriter, _ *http.Request) { testutil.ReplyMessage(w, 8) })
	server.On(b124Path("getChat"), func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatID int64 `json:"chat_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		testutil.ReplyOK(w, map[string]any{"id": req.ChatID, "type": "private", "first_name": "x"})
	})
	server.On(b124Path("getUserProfilePhotos"), func(w http.ResponseWriter, _ *http.Request) {
		testutil.ReplyOK(w, map[string]any{"total_count": 0, "photos": []any{}})
	})
	server.On(b124Path("getUserProfileAudios"), func(w http.ResponseWriter, _ *http.Request) {
		testutil.ReplyOK(w, map[string]any{"total_count": 0, "audios": []any{}})
	})
	server.On(b124Path("sendMessageDraft"), func(w http.ResponseWriter, _ *http.Request) { testutil.ReplyBool(w, true) })
	server.On(b124Path("sendMessage"), func(w http.ResponseWriter, _ *http.Request) {
		chat := &tg.Chat{ID: b124A, Type: "private"}
		testutil.ReplyOK(w, &tg.Message{MessageID: 9, Date: 1, Chat: chat,
			ReplyToMessage: &tg.Message{MessageID: 7, Date: 1, Chat: chat},
			Quote: &tg.TextQuote{IsManual: true, RichTexts: []tg.RichText{{Node: tg.RichTextTextMention{
				Type: "text_mention", Text: tg.RichText{Plain: "m"}, User: tg.User{ID: b124A, FirstName: "x"}}}}}})
	})
	server.On(b124Path("deleteMessage"), func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			MessageID int `json:"message_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.MessageID == 7 {
			testutil.ReplyBadRequest(w, "Bad Request: b124 fixed failure")
			return
		}
		testutil.ReplyBool(w, true)
	})

	var logBuf bytes.Buffer
	logger := b124Logger(&logBuf)
	adapter := engine.NewSenderAdapter(testutil.NewTestClient(t, server.BaseURL()))
	rt := engine.NewRuntime(adapter, b124A, b124A) // a private test chat equals its admin (E-0181)
	runner := engine.NewRunner(rt, engine.RunnerConfig{MaxMessages: 100}, logger)
	scenario := &engine.BaseScenario{ScenarioName: "b124", ScenarioTimeout: 30 * time.Second, ScenarioSteps: []engine.Step{
		b124Seed{},
		&engine.ForwardMessageStep{},
		&engine.GetChatStep{},
		&engine.VerifyChatInfo94Step{},
		&engine.GetUserProfilePhotosStep{},
		&engine.GetUserProfileAudiosStep{},
		&engine.EmptyDraft100Step{},
		&engine.ReplyRichQuoteStep{Label: "L", Texts: []tg.RichText{{Plain: "q"}}},
	}}
	report := evidence.NewReport()
	runScenarios(context.Background(), runner, []engine.Scenario{scenario}, report, logger)
	file, err := report.Save(t.TempDir())
	require.NoError(t, err)
	saved, err := os.ReadFile(filepath.Clean(file)) // the path comes from report.Save(t.TempDir())
	require.NoError(t, err)

	var rep struct {
		Success   bool `json:"success"`
		Scenarios []struct {
			Error string `json:"error"`
			Steps []struct {
				Method   string          `json:"method"`
				Success  bool            `json:"success"`
				Error    string          `json:"error"`
				Evidence json.RawMessage `json:"evidence"`
			} `json:"steps"`
		} `json:"scenarios"`
	}
	require.NoError(t, json.Unmarshal(saved, &rep))
	assert.False(t, rep.Success)
	require.Len(t, rep.Scenarios, 1)
	steps := rep.Scenarios[0].Steps
	const quoteErr = "sendMessage: quote rich_texts differ from the sent value at index 0 (1 texts, want 1)"
	const cleanupLine = "message private/7: galigo: deleteMessage failed: Bad Request: Bad Request: b124 fixed failure (code=400)"
	want := []struct {
		method, ev, err string
		ok              bool
	}{
		{"seed", "", "", true},
		{"forwardMessage", `{"original_message_id":7,"forwarded_message_id":8,"to_chat_id":"private"}`, "", true}, // S4
		{"getChat", `{"chat_id":"private","type":"private","title":""}`, "", true},                                // S7
		{"getChat", `{"chat_id":"private","chat_type":"private","has_first_profile_audio":false,` + // S7
			`"has_unique_gift_colors":false,"has_paid_message_star_count":false}`, "", true},
		{"getUserProfilePhotos", `{"user":"first_admin","total_count":0,"photo_count":0}`, "", true},         // S8
		{"getUserProfileAudios", `{"user":"first_admin","total_count":0,"audio_count":0}`, "", true},         // S9
		{"sendMessageDraft", `{"chat_id":"private","draft_id":100}`, "", true},                               // S6
		{"sendMessage", `{"label":"L","quote_text_count":1,"position":0,"is_manual":true}`, quoteErr, false}, // S12
	}
	assert.Len(t, steps, len(want)+1, "the planned steps, then the cleanup after stop")
	for i, w := range want { // by position: both getChat rows are checked on their own (A-T3-02)
		if i >= len(steps) {
			break
		}
		s := steps[i]
		assert.Equal(t, w.method, s.Method, "row %d", i)
		assert.Equal(t, w.ok, s.Success, "row %d", i)
		assert.Equal(t, w.err, s.Error, "row %d", i)
		if w.ev == "" {
			assert.Empty(t, s.Evidence, "row %d", i)
		} else {
			assert.JSONEq(t, w.ev, string(s.Evidence), "row %d", i)
		}
	}
	if len(steps) == len(want)+1 { // S2: only the seed's delete fails (A-T3-03)
		c := steps[len(want)]
		assert.Equal(t, "deleteMessage", c.Method)
		assert.False(t, c.Success)
		var ev map[string]any
		require.NoError(t, json.Unmarshal(c.Evidence, &ev))
		assert.Len(t, ev, 2, "deleted_count and failed only")
		assert.Equal(t, float64(2), ev["deleted_count"])
		failed, _ := ev["failed"].([]any)
		if assert.Len(t, failed, 1) {
			line, _ := failed[0].(string)
			assert.Equal(t, cleanupLine, line) // the whole line (O-C1-04)
			assert.Equal(t, line, c.Error)
		}
	}
	assert.Equal(t, `step "sendMessage (rich quote L)" failed: `+quoteErr+"; cleanup after stop: "+cleanupLine,
		rep.Scenarios[0].Error, "the whole scenario error: the quote failure and the cleanup, nothing else (O-C1-04)")
	b124NoID(t, string(saved))
	b124NoID(t, logBuf.String())
}

// R19 (guard): main.go wiring. runInteractive hands its updates to serveUpdates and checks no admin itself; main
// writes the start line through logStart only (A-T3-01, O-T3-06).
func TestB124_R19_Wiring(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, parser.SkipObjectResolution)
	require.NoError(t, err)
	funcs := map[string]*ast.FuncDecl{}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil {
			funcs[fd.Name.Name] = fd
		}
	}
	count := func(n ast.Node, match func(ast.Node) bool) int {
		c := 0
		ast.Inspect(n, func(m ast.Node) bool {
			if m != nil && match(m) {
				c++
			}
			return true
		})
		return c
	}
	callOf := func(name string) func(ast.Node) bool {
		return func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return false
			}
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				return fn.Name == name
			case *ast.SelectorExpr:
				return fn.Sel.Name == name
			}
			return false
		}
	}
	isRange := func(n ast.Node) bool { _, ok := n.(*ast.RangeStmt); return ok }
	startLit := func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		return ok && lit.Value == `"galigo-testbot starting"`
	}
	for _, name := range []string{"main", "runInteractive", "serveUpdates", "logStart"} {
		require.NotNil(t, funcs[name], name)
	}
	ri := funcs["runInteractive"]
	assert.Equal(t, 1, count(ri, callOf("serveUpdates")), "runInteractive calls serveUpdates once")
	// A plain statement at the top level of the body: not under go, defer, a func literal or a branch, so
	// runInteractive always waits for it (O-C1-02, O-C2-03, A-C2-01).
	direct := 0
	for _, st := range ri.Body.List {
		if es, ok := st.(*ast.ExprStmt); ok && callOf("serveUpdates")(es.X) {
			direct++
		}
	}
	assert.Equal(t, 1, direct, "runInteractive calls serveUpdates as a top-level statement of its body")
	// It reads the channel the poller writes to (O-C3-02): the last argument is the same variable as the second
	// argument of the one NewPollingClient call.
	var pollCh, serveCh string
	ast.Inspect(ri, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			last := func(i int) string {
				if id, ok := call.Args[i].(*ast.Ident); ok {
					return id.Name
				}
				return "<not a variable>"
			}
			if callOf("NewPollingClient")(call) && len(call.Args) > 1 {
				pollCh = last(1)
			}
			if callOf("serveUpdates")(call) && len(call.Args) > 0 {
				serveCh = last(len(call.Args) - 1)
			}
		}
		return true
	})
	require.NotEmpty(t, pollCh, "runInteractive builds the poller")
	assert.Equal(t, pollCh, serveCh, "serveUpdates reads the poller's channel")
	assert.Equal(t, 0, count(ri, isRange), "runInteractive has no update loop of its own")
	assert.Equal(t, 0, count(ri, callOf("IsAdmin")))
	assert.Equal(t, 1, count(f, callOf("IsAdmin")), "one admin check in main.go")
	assert.Equal(t, 1, count(funcs["serveUpdates"], callOf("IsAdmin")), "and it is in serveUpdates")
	assert.Equal(t, 1, count(funcs["main"], callOf("logStart")), "main calls logStart once")
	assert.Equal(t, 1, count(f, startLit), "one start line in main.go")
	assert.Equal(t, 1, count(funcs["logStart"], startLit), "and it is in logStart")
}
