package sender_test

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sony/gobreaker/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/sender"
	"github.com/prilive-com/galigo/tg"
)

// B-143b: setMySettings (Bot API 10.5), TEST-PLAN section 2. Requests are built by setting each field by its Go name
// with reflect (b143bReq), so a field whose tag is swapped or mistyped sends the wrong key, and a mutant that changes a
// field's Go type still builds; bodies are compared as decoded maps.

// b143bSpec is the setMySettings parameter table of the Bot API page fetched 2026-12-08
// (lookups/spec-b143b-setmysettings-full.txt), in spec order: key, Go field, Go type, a meaningful zero value and a
// non-zero value (as JSON), and the spec's description cell (curly quotes written straight).
var b143bSpec = []struct{ key, field, goType, zero, nonZero, doc string }{
	{"supports_inline_queries", "SupportsInlineQueries", "*bool", `false`, `true`,
		`Pass True to enable inline mode for the bot or False to disable it`},
	{"inline_query_placeholder", "InlineQueryPlaceholder", "*string", `""`, `"find"`,
		`New placeholder for inline queries, which is shown in the input field after the bot's username. Pass an empty string to use the default placeholder.`},
	{"needs_inline_query_location", "NeedsInlineQueryLocation", "*bool", `false`, `true`,
		`Pass True to request the location of the user with every inline query to the bot or False to stop requesting it`},
	{"inline_feedback_share_denominator", "InlineFeedbackShareDenominator", "*int", `0`, `100`,
		`Denominator of the share of chosen inline results received by the bot; the bot receives 1 out of inline_feedback_share_denominator chosen results. Must be one of 1, 10, 100, or 1000. Pass 0 to stop receiving chosen inline results.`},
	{"can_join_groups", "CanJoinGroups", "*bool", `false`, `true`,
		`Pass True to allow adding the bot to groups or False to disallow it`},
	{"can_read_all_group_messages", "CanReadAllGroupMessages", "*bool", `false`, `true`,
		`Pass True to disable privacy mode for the bot or False to enable it`},
	{"can_connect_to_business", "CanConnectToBusiness", "*bool", `false`, `true`,
		`Pass True to allow connecting the bot to user accounts to manage them or False to disallow it`},
	{"can_manage_bots", "CanManageBots", "*bool", `false`, `true`,
		`Pass True to allow creating other bots that will be controlled by the bot or False to disallow it`},
	{"supports_guest_queries", "SupportsGuestQueries", "*bool", `false`, `true`,
		`Pass True to allow guest queries to the bot from chats it isn't a member of or False to disallow them`},
	{"supports_join_request_queries", "SupportsJoinRequestQueries", "*bool", `false`, `true`,
		`Pass True to allow assigning the bot to process join request queries or False to disallow it`},
	{"has_topics_enabled", "HasTopicsEnabled", "*bool", `false`, `true`,
		`Pass True to enable forum topic mode in private chats with the bot or False to disable it`},
	{"allows_users_to_create_topics", "AllowsUsersToCreateTopics", "*bool", `false`, `true`,
		`Pass True to allow users to create and delete topics in private chats with the bot or False to disallow it`},
	{"has_topic_sidebar", "HasTopicSidebar", "*bool", `false`, `true`,
		`Pass True to show topics in private chats with the bot in a sidebar or False to stop showing them in a sidebar`},
	{"can_communicate_with_bots", "CanCommunicateWithBots", "*bool", `false`, `true`,
		`Pass True to allow the bot to communicate with other bots in groups, private chats, and through business accounts or False to disallow it`},
	{"callback_query_mode", "CallbackQueryMode", "string", `"default"`, `"inline"`,
		`Mode in which the bot receives callback queries from buttons in messages sent by the bot. Must be one of "default" (the field message is always used and contains an InaccessibleMessage if the message is inaccessible to the bot), "auto" (the field inline_message_id is used instead of the field message if the message is inaccessible to the bot; the field message can still contain an inaccessible message if the message has just been deleted), or "inline" (the field inline_message_id is always used instead of the field message).`},
}

// b143bReq builds a request from key/JSON-value pairs: each key's spec row names the Go field, which is set by
// reflect from the JSON value. A key outside the spec table, or a field that does not exist, fails the test.
func b143bReq(t *testing.T, kv ...string) sender.SetMySettingsRequest {
	t.Helper()
	require.Zero(t, len(kv)%2, "pairs")
	var req sender.SetMySettingsRequest
	rv := reflect.ValueOf(&req).Elem()
	for i := 1; i < len(kv); i += 2 {
		key, val := kv[i-1], kv[i]
		var field string
		for _, p := range b143bSpec {
			if p.key == key {
				field = p.field
			}
		}
		require.NotEmpty(t, field, "key %s is not in the spec table", key)
		f := rv.FieldByName(field)
		require.True(t, f.IsValid(), "SetMySettingsRequest has no field %s", field)
		require.NoError(t, json.Unmarshal([]byte(val), f.Addr().Interface()), "%s = %s", field, val)
	}
	return req
}

// b143bWant is the body expected for key/JSON-value pairs.
func b143bWant(t *testing.T, kv ...string) map[string]any {
	t.Helper()
	require.Zero(t, len(kv)%2, "pairs")
	m := map[string]any{}
	for i := 1; i < len(kv); i += 2 {
		key, val := kv[i-1], kv[i]
		var v any
		require.NoError(t, json.Unmarshal([]byte(val), &v))
		m[key] = v
	}
	return m
}

// b143bServer answers every setMySettings request with reply.
func b143bServer(t *testing.T, reply func(http.ResponseWriter)) *testutil.MockTelegramServer {
	t.Helper()
	server := testutil.NewMockServer(t)
	server.On(b65iPath("setMySettings"), func(w http.ResponseWriter, _ *http.Request) { reply(w) })
	return server
}

func b143bTrue(w http.ResponseWriter) { testutil.ReplyOK(w, true) }

// b143bBody returns the one captured body as a map, after checking it was one POST to setMySettings.
func b143bBody(t *testing.T, server *testutil.MockTelegramServer) map[string]any {
	t.Helper()
	require.Equal(t, 1, server.CaptureCount(), "exactly one request")
	c := server.LastCapture()
	assert.Equal(t, http.MethodPost, c.Method)
	assert.Equal(t, b65iPath("setMySettings"), c.Path)
	var got map[string]any
	require.NoError(t, json.Unmarshal(c.Body, &got), "body %s", c.Body)
	return got
}

// b143bCall sends req to a mock server that answers true, and returns the one captured body as a map.
func b143bCall(t *testing.T, req sender.SetMySettingsRequest) map[string]any {
	t.Helper()
	server := b143bServer(t, b143bTrue)
	client := testutil.NewTestClient(t, server.BaseURL())
	require.NoError(t, client.SetMySettings(context.Background(), req))
	return b143bBody(t, server)
}

func TestB143b_SetMySettingsWire(t *testing.T) {
	t.Run("S1 zero request sends {}", func(t *testing.T) {
		server := b143bServer(t, b143bTrue)
		client := testutil.NewTestClient(t, server.BaseURL())
		require.NoError(t, client.SetMySettings(context.Background(), sender.SetMySettingsRequest{}))
		require.Equal(t, 1, server.CaptureCount())
		c := server.LastCapture()
		assert.Equal(t, b65iPath("setMySettings"), c.Path)
		assert.Equal(t, "{}", strings.TrimSpace(string(c.Body)))
	})
	require.Len(t, b143bSpec, 15, "the spec table")
	for _, p := range b143bSpec {
		t.Run("S2 meaningful zero "+p.key, func(t *testing.T) {
			assert.Equal(t, b143bWant(t, p.key, p.zero), b143bCall(t, b143bReq(t, p.key, p.zero)))
		})
		t.Run("S3 non-zero "+p.key, func(t *testing.T) {
			assert.Equal(t, b143bWant(t, p.key, p.nonZero), b143bCall(t, b143bReq(t, p.key, p.nonZero)))
		})
	}
	t.Run("S4 all fields", func(t *testing.T) {
		kv := make([]string, 0, 2*len(b143bSpec))
		for _, p := range b143bSpec {
			kv = append(kv, p.key, p.nonZero)
		}
		got := b143bCall(t, b143bReq(t, kv...))
		assert.Len(t, got, 15)
		assert.Equal(t, b143bWant(t, kv...), got)
	})
}

func TestB143b_SetMySettingsResult(t *testing.T) {
	t.Run("S5 true", func(t *testing.T) {
		b143bCall(t, sender.SetMySettingsRequest{})
	})
	t.Run("S5 api error", func(t *testing.T) {
		server := b143bServer(t, func(w http.ResponseWriter) { testutil.ReplyBadRequest(w, "test") })
		client := testutil.NewTestClient(t, server.BaseURL())
		err := client.SetMySettings(context.Background(), sender.SetMySettingsRequest{})
		var apiErr *tg.APIError
		require.True(t, errors.As(err, &apiErr), "error %v", err)
		assert.Equal(t, 400, apiErr.Code)
		assert.Equal(t, "Bad Request: test", apiErr.Description)
		assert.Equal(t, 1, server.CaptureCount())
	})
}

// TestB143b_SetMySettingsNoRetry: S6. Retries are on (NewRetryTestClient, FakeSleeper); setMySettings sends once on a
// 429, a 500 and a transport timeout, while the SendMessage control on the same client is retried.
func TestB143b_SetMySettingsNoRetry(t *testing.T) {
	for _, f := range []struct {
		name  string
		reply func(http.ResponseWriter)
		code  int
	}{
		{"429", func(w http.ResponseWriter) { testutil.ReplyRateLimit(w, 1) }, 429},
		{"500", func(w http.ResponseWriter) { testutil.ReplyServerError(w, 500, "Internal Server Error") }, 500},
	} {
		t.Run("S6 "+f.name, func(t *testing.T) {
			server := testutil.NewMockServer(t)
			server.On(b65iPath("setMySettings"), func(w http.ResponseWriter, _ *http.Request) { f.reply(w) })
			server.On(b65iPath("sendMessage"), func(w http.ResponseWriter, _ *http.Request) { f.reply(w) })
			sleeper := &testutil.FakeSleeper{}
			client := testutil.NewRetryTestClient(t, server.BaseURL(), sleeper, b65iFast()...)
			err := client.SetMySettings(context.Background(), sender.SetMySettingsRequest{})
			var apiErr *tg.APIError
			require.True(t, errors.As(err, &apiErr), "error %v", err)
			assert.Equal(t, f.code, apiErr.Code)
			assert.Equal(t, 1, server.CaptureCount(), "exactly one request")
			assert.Equal(t, 0, sleeper.CallCount(), "no backoff sleep")

			server.ResetCaptures()
			_, err = client.SendMessage(context.Background(), sender.SendMessageRequest{ChatID: api100Chat, Text: "hi"})
			require.Error(t, err)
			assert.GreaterOrEqual(t, server.CaptureCount(), 2, "the control call is retried")
		})
	}
	t.Run("S6 transport timeout", func(t *testing.T) {
		rt := &api101bFailTransport{}
		sleeper := &testutil.FakeSleeper{}
		client := testutil.NewRetryTestClient(t, "http://galigo.invalid", sleeper,
			append(b65iFast(), sender.WithHTTPClient(&http.Client{Transport: rt}))...)
		err := client.SetMySettings(context.Background(), sender.SetMySettingsRequest{})
		var ne net.Error
		require.True(t, errors.As(err, &ne) && ne.Timeout(), "error %v", err)
		assert.Equal(t, int32(1), rt.n.Load(), "exactly one round trip")

		rt.n.Store(0)
		_, err = client.SendMessage(context.Background(), sender.SendMessageRequest{ChatID: api100Chat, Text: "hi"})
		require.Error(t, err)
		assert.GreaterOrEqual(t, rt.n.Load(), int32(2), "the control call is retried")
	})
}

func TestB143b_SetMySettingsLimiterAndContext(t *testing.T) {
	t.Run("S9 no per-chat limiter", func(t *testing.T) {
		server := b143bServer(t, b143bTrue)
		client := testutil.NewTestClient(t, server.BaseURL())
		require.NoError(t, client.SetMySettings(context.Background(), b143bReq(t, "can_join_groups", "false")))
		assert.Equal(t, 0, client.ChatLimiterCount())
	})
	t.Run("S10 canceled context", func(t *testing.T) {
		server := b143bServer(t, b143bTrue)
		client := testutil.NewTestClient(t, server.BaseURL())
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := client.SetMySettings(ctx, sender.SetMySettingsRequest{})
		assert.True(t, errors.Is(err, context.Canceled), "error %v", err)
		assert.Equal(t, 0, server.CaptureCount(), "no request")
	})
	t.Run("S12 global limiter", func(t *testing.T) {
		server := b143bServer(t, b143bTrue)
		client := testutil.NewTestClient(t, server.BaseURL(), sender.WithRateLimit(0, 0))
		err := client.SetMySettings(context.Background(), sender.SetMySettingsRequest{})
		assert.EqualError(t, err, "rate: Wait(n=1) exceeds limiter's burst 0")
		assert.Equal(t, 0, server.CaptureCount(), "no request")
	})
	t.Run("S13 breaker", func(t *testing.T) {
		server := b143bServer(t, func(w http.ResponseWriter) { testutil.ReplyServerError(w, 500, "Internal Server Error") })
		client := testutil.NewBreakerTestClient(t, server.BaseURL())
		for i := range 2 {
			var apiErr *tg.APIError
			err := client.SetMySettings(context.Background(), sender.SetMySettingsRequest{})
			require.True(t, errors.As(err, &apiErr), "call %d: error %v", i, err)
			assert.Equal(t, 500, apiErr.Code, "call %d", i)
		}
		err := client.SetMySettings(context.Background(), sender.SetMySettingsRequest{})
		assert.ErrorIs(t, err, gobreaker.ErrOpenState)
		assert.ErrorIs(t, err, tg.ErrCircuitOpen)
		assert.Equal(t, 2, server.CaptureCount(), "the refused request was not sent")
	})
}

// TestB143b_SetMySettingsPassThrough: S14, values the spec does not list are sent as given (no local check).
func TestB143b_SetMySettingsPassThrough(t *testing.T) {
	kvs := [][2]string{
		{"callback_query_mode", `"default"`},
		{"callback_query_mode", `"auto"`},
		{"callback_query_mode", `"inline"`},
		{"callback_query_mode", `"later"`},
		{"inline_feedback_share_denominator", `1`},
		{"inline_feedback_share_denominator", `10`},
		{"inline_feedback_share_denominator", `1000`},
		{"inline_feedback_share_denominator", `7`},
		{"inline_feedback_share_denominator", `-1`},
		{"inline_query_placeholder", `"  <Find>  "`},
	}
	if strconv.IntSize == 64 {
		kvs = append(kvs, [2]string{"inline_feedback_share_denominator", `2147483648`})
	}
	for _, kv := range kvs {
		t.Run("S14 "+kv[0]+"="+kv[1], func(t *testing.T) {
			assert.Equal(t, b143bWant(t, kv[0], kv[1]), b143bCall(t, b143bReq(t, kv[0], kv[1])))
		})
	}
	t.Run("S14 refusal comes back", func(t *testing.T) {
		server := b143bServer(t, func(w http.ResponseWriter) { testutil.ReplyBadRequest(w, "CALLBACK_QUERY_MODE_INVALID") })
		client := testutil.NewTestClient(t, server.BaseURL())
		err := client.SetMySettings(context.Background(), b143bReq(t, "callback_query_mode", `"later"`))
		var apiErr *tg.APIError
		require.True(t, errors.As(err, &apiErr), "error %v", err)
		assert.Equal(t, 400, apiErr.Code)
		assert.Equal(t, b143bWant(t, "callback_query_mode", `"later"`), b143bBody(t, server))
	})
}

// TestB143b_SetMySettingsSignature: S15, the method's exact type (a request of another type would still build every
// call above).
func TestB143b_SetMySettingsSignature(t *testing.T) {
	m, ok := reflect.TypeFor[*sender.Client]().MethodByName("SetMySettings")
	require.True(t, ok)
	assert.Equal(t, "func(*sender.Client, context.Context, sender.SetMySettingsRequest) error", m.Type.String())
}

func TestB143b_SetMySettingsConstants(t *testing.T) {
	assert.Equal(t, "default", sender.CallbackQueryModeDefault)
	assert.Equal(t, "auto", sender.CallbackQueryModeAuto)
	assert.Equal(t, "inline", sender.CallbackQueryModeInline)
}

func TestB143b_SetMySettingsShape(t *testing.T) {
	rt := reflect.TypeFor[sender.SetMySettingsRequest]()
	require.Equal(t, len(b143bSpec), rt.NumField(), "field count")
	for i, p := range b143bSpec {
		f := rt.Field(i)
		assert.Equal(t, p.field, f.Name, "field %d", i)
		assert.Equal(t, p.goType, f.Type.String(), "%s type", f.Name)
		assert.Equal(t, p.key+",omitempty", f.Tag.Get("json"), "%s tag", f.Name)
		assert.False(t, f.Anonymous, "%s embedded", f.Name)
	}
	assert.Equal(t, 0, rt.NumMethod(), "methods")
	assert.Equal(t, 0, reflect.PointerTo(rt).NumMethod(), "pointer methods")
}

// b143bNorm collapses runs of white space, so a comment wrapped over lines compares with one line.
func b143bNorm(s string) string { return strings.Join(strings.Fields(s), " ") }

// b143bFieldDocs returns, for type name in file, each field's own doc comment and line comment (go/parser; go doc
// would print the struct tags, which name the keys without any comment).
func b143bFieldDocs(t *testing.T, file, name string) map[string]string {
	t.Helper()
	af, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ParseComments|parser.SkipObjectResolution)
	require.NoError(t, err)
	docs := map[string]string{}
	ast.Inspect(af, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != name {
			return true
		}
		if st, ok := ts.Type.(*ast.StructType); ok {
			for _, f := range st.Fields.List {
				for _, id := range f.Names {
					docs[id.Name] = b143bNorm(f.Doc.Text() + " " + f.Comment.Text())
				}
			}
		}
		return false
	})
	require.NotEmpty(t, docs, "no fields of %s in %s", name, file)
	return docs
}

// TestB143b_SetMySettingsDocs: S11, each field's own comment holds its spec description (AC5 for the mode field).
func TestB143b_SetMySettingsDocs(t *testing.T) {
	docs := b143bFieldDocs(t, "bot_settings.go", "SetMySettingsRequest")
	for _, p := range b143bSpec {
		t.Run(p.key, func(t *testing.T) {
			assert.Contains(t, docs[p.field], b143bNorm(p.doc), "%s comment", p.field)
		})
	}
}
