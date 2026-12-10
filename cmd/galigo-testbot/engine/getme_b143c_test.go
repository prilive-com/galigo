package engine_test

// Bot API 10.5: the testbot adapter and GetMeStep carry BotFullInfo (B-143c, TEST-PLAN rows T9, T9b, T9c, T9d, T9e, T9f).
// Self-contained, so the 386 gate row can build this one file alone.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/cmd/galigo-testbot/engine"
	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/tg"
)

// b143cEngineFlags are BotFullInfo's 12 Boolean keys in spec order (is_bot is True: always true).
var b143cEngineFlags = []string{"can_join_groups", "can_read_all_group_messages", "supports_guest_queries",
	"supports_inline_queries", "needs_inline_query_location", "can_connect_to_business", "has_main_web_app",
	"has_topics_enabled", "allows_users_to_create_topics", "has_topic_sidebar", "can_manage_bots",
	"supports_join_request_queries"}

// b143cEngineBody: flag k (1..12) is true when bit j of k is set; inverse flips every flag (TEST-PLAN §1). The
// usernames are mixed case: Telegram keeps their case (c1 O-C1-06). The texts hold markup, "&" and outer spaces,
// which must come back as sent (c2 A-C2-02).
func b143cEngineBody(j int, inverse bool) map[string]any {
	m := map[string]any{"id": int64(7000000001), "is_bot": true, "first_name": " <b>Full</b> Info & Bot ", "username": "Full_Info_Bot",
		"active_usernames": []string{"Full_Info_Bot", "Full_Info_Alias"}, "inline_query_placeholder": " Search <i>here</i> & now "}
	for i, k := range b143cEngineFlags {
		m[k] = ((i+1)>>j&1 == 1) != inverse
	}
	return m
}

func b143cEngineBodies() map[string]map[string]any {
	out := map[string]map[string]any{}
	for j := range 4 {
		out["B"+strconv.Itoa(j)] = b143cEngineBody(j, false)
		out["N"+strconv.Itoa(j)] = b143cEngineBody(j, true)
	}
	a := b143cEngineBody(0, false)
	delete(a, "username")
	delete(a, "active_usernames")
	delete(a, "inline_query_placeholder")
	out["A"] = a
	s := b143cEngineBody(0, false)
	s["active_usernames"] = []string{"Full_Info_Alias"}
	out["S1"] = s // one active username, not the username (c2 O-C2-02, c3 O-C3-01)
	u0 := b143cEngineBody(0, false)
	delete(u0, "active_usernames")
	out["U0"] = u0 // a username and no active_usernames (c3 A-C3-02)
	u1 := b143cEngineBody(0, false)
	delete(u1, "username")
	out["U1"] = u1 // active_usernames and no username (c3 A-C3-02)
	return out
}

func b143cAdapter(t *testing.T, handler http.HandlerFunc) (*testutil.MockTelegramServer, *engine.SenderAdapter) {
	t.Helper()
	server := testutil.NewMockServer(t)
	server.On("/bot"+testutil.TestToken+"/getMe", handler)
	return server, engine.NewSenderAdapter(testutil.NewTestClient(t, server.BaseURL()))
}

func b143cReply(t *testing.T, body map[string]any) http.HandlerFunc {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	return func(w http.ResponseWriter, r *http.Request) { testutil.ReplyOK(w, json.RawMessage(raw)) }
}

// T9: the adapter returns the client's result as given, every key of each body, from one request.
func TestB143c_AdapterGetMe(t *testing.T) {
	for name, body := range b143cEngineBodies() {
		t.Run(name, func(t *testing.T) {
			server, adapter := b143cAdapter(t, b143cReply(t, body))
			got, err := adapter.GetMe(context.Background())
			require.NoError(t, err)
			require.NotNil(t, got)
			want, err := json.Marshal(body)
			require.NoError(t, err)
			enc, err := json.Marshal(got)
			require.NoError(t, err)
			assert.JSONEq(t, string(want), string(enc))
			if _, ok := body["active_usernames"]; !ok {
				// c3 A-C3-01. Through any: at the red commit GetMe returns *tg.User, which has no such field.
				if full, ok := any(got).(*tg.BotFullInfo); assert.True(t, ok, "getMe typed result: %T is not *tg.BotFullInfo", got) {
					assert.Nil(t, full.ActiveUsernames, "getMe typed result: an absent active_usernames stays nil")
				}
			}
			assert.Equal(t, 1, server.CaptureCount(), "getMe requests sent")
		})
	}
}

// T9b: GetMeStep through the real adapter records the bot's username, id and first name.
func TestB143c_GetMeStep(t *testing.T) {
	_, adapter := b143cAdapter(t, b143cReply(t, b143cEngineBody(0, false)))
	rt := engine.NewRuntime(adapter, testutil.TestChatID, testutil.TestUserID)
	res, err := (&engine.GetMeStep{}).Execute(context.Background(), rt)
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, "getMe", res.Method)
	ev, ok := res.Evidence.(map[string]any)
	require.True(t, ok, "evidence is a map, got %T", res.Evidence)
	assert.Equal(t, "Full_Info_Bot", ev["username"])
	assert.Equal(t, int64(7000000001), ev["id"])
	assert.Equal(t, " <b>Full</b> Info & Bot ", ev["first_name"])
}

// T9c: an API error reaches the caller through the adapter, with its type, code, method and sentinel, from one
// request (c3 A-C3-03, O-C3-02: no retry on an error).
func TestB143c_AdapterGetMeError(t *testing.T) {
	server, adapter := b143cAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized"}`))
	})
	got, err := adapter.GetMe(context.Background())
	assert.Nil(t, got)
	var apiErr *tg.APIError
	require.True(t, errors.As(err, &apiErr), "error %v reaches *tg.APIError", err)
	assert.Equal(t, 401, apiErr.Code)
	assert.Equal(t, "getMe", apiErr.Method)
	assert.True(t, errors.Is(err, tg.ErrUnauthorized))
	assert.Equal(t, 1, server.CaptureCount(), "getMe requests sent")
}

// T9d: a canceled context stops the call before any request.
func TestB143c_AdapterGetMeCanceled(t *testing.T) {
	server, adapter := b143cAdapter(t, b143cReply(t, b143cEngineBody(0, false)))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := adapter.GetMe(ctx)
	assert.Nil(t, got)
	assert.True(t, errors.Is(err, context.Canceled), "error %v is context.Canceled", err)
	assert.Equal(t, 0, server.CaptureCount())
}

// T9e: a context canceled while the request is in flight stops the call (c1 O-C1-07, c2 O-C2-01). The server waits
// for the request's context to end and records it; if it is not canceled, it answers after 2 seconds. The call must
// return context.Canceled within 1 second, and the server's request context must end within 1 second after that.
// 300 ms later the server must still have seen one request only (c3 O-C3-02: no retry after the cancel).
func TestB143c_AdapterGetMeCanceledInFlight(t *testing.T) {
	seen, ended := make(chan struct{}), make(chan struct{})
	var seenOnce, endedOnce sync.Once
	server, adapter := b143cAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		seenOnce.Do(func() { close(seen) })
		select {
		case <-r.Context().Done():
			endedOnce.Do(func() { close(ended) })
		case <-time.After(2 * time.Second):
			b143cReply(t, b143cEngineBody(0, false))(w, r)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-seen:
			cancel()
		case <-ctx.Done(): // GetMe returned with no request: the deferred cancel ends this goroutine
		}
	}()
	start := time.Now()
	got, err := adapter.GetMe(ctx)
	took := time.Since(start)
	assert.Nil(t, got, "in-flight request did not cancel")
	assert.True(t, errors.Is(err, context.Canceled), "in-flight request did not cancel: error %v is not context.Canceled", err)
	assert.Less(t, took, time.Second, "in-flight request did not cancel: GetMe took %v", took)
	select {
	case <-ended:
	case <-time.After(time.Second):
		t.Error("in-flight request did not cancel: the server's request context did not end")
	}
	time.Sleep(300 * time.Millisecond)
	assert.Equal(t, 1, server.CaptureCount(), "getMe requests sent")
}

// T9f: after a good result the adapter sends no later request (c3 O-C3-02): 300 ms after the call the server has seen
// one request only.
func TestB143c_AdapterGetMeNoLaterRequest(t *testing.T) {
	server, adapter := b143cAdapter(t, b143cReply(t, b143cEngineBody(0, false)))
	got, err := adapter.GetMe(context.Background())
	require.NoError(t, err)
	require.NotNil(t, got)
	time.Sleep(300 * time.Millisecond)
	assert.Equal(t, 1, server.CaptureCount(), "getMe requests sent")
}
