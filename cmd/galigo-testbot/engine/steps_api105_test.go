package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/sender"
	"github.com/prilive-com/galigo/tg"
)

// B-143b: SetMySettingsNoOpStep and SenderAdapter.SetMySettings (TEST-PLAN section 4). The fake records each request.

type b143bFake struct {
	SenderClient
	reqs []sender.SetMySettingsRequest
	ctxs []context.Context
	err  error
}

func (f *b143bFake) SetMySettings(ctx context.Context, req sender.SetMySettingsRequest) error {
	f.reqs = append(f.reqs, req)
	f.ctxs = append(f.ctxs, ctx)
	return f.err
}

type b143bCtxKey struct{}

// B1c: the step passes its context to the sender: its values, its deadline and its cancellation (a
// context.Background() or a context.WithoutCancel in the step loses the runner's scenario timeout and stop).
func TestB143b_StepContext(t *testing.T) {
	f := &b143bFake{}
	deadline := time.Now().Add(time.Hour)
	ctx, cancel := context.WithDeadline(context.WithValue(context.Background(), b143bCtxKey{}, "b143b"), deadline)
	_, err := (&SetMySettingsNoOpStep{}).Execute(ctx, NewRuntime(f, testutil.TestChatID, 0))
	require.NoError(t, err)
	require.Len(t, f.ctxs, 1)
	got := f.ctxs[0]
	assert.Equal(t, "b143b", got.Value(b143bCtxKey{}), "the step's context values reach the sender")
	d, ok := got.Deadline()
	assert.True(t, ok && d.Equal(deadline), "the deadline reaches the sender: %v %v", d, ok)
	cancel()
	select {
	case <-got.Done():
	default:
		t.Error("the step's cancellation does not reach the sender")
	}
}

// B1: one call, with the zero request; the name and the method are setMySettings; no evidence.
func TestB143b_StepZeroRequest(t *testing.T) {
	f := &b143bFake{}
	res, err := (&SetMySettingsNoOpStep{}).Execute(context.Background(), NewRuntime(f, testutil.TestChatID, 0))
	require.NoError(t, err)
	assert.Equal(t, &StepResult{StepName: "setMySettings", Method: "setMySettings"}, res)
	assert.Equal(t, "setMySettings", (&SetMySettingsNoOpStep{}).Name())
	require.Len(t, f.reqs, 1, "one call")
	assert.True(t, reflect.ValueOf(f.reqs[0]).IsZero(), "the zero request: %+v", f.reqs[0])
	b, err := json.Marshal(f.reqs[0])
	require.NoError(t, err)
	assert.Equal(t, "{}", string(b))
}

// B1b: the step returns the sender's error so the runner's errors.As finds the API error (its 429 path).
func TestB143b_StepError(t *testing.T) {
	apiErr := &tg.APIError{Code: 429, Description: "Too Many Requests: retry after 1", RetryAfter: time.Second}
	f := &b143bFake{err: apiErr}
	res, err := (&SetMySettingsNoOpStep{}).Execute(context.Background(), NewRuntime(f, testutil.TestChatID, 0))
	assert.Nil(t, res)
	var got *tg.APIError
	require.True(t, errors.As(err, &got), "error %v", err)
	assert.Same(t, apiErr, got)
	assert.Len(t, f.reqs, 1)
}

// b143bServer answers setMySettings with reply and records each body.
func b143bServer(t *testing.T, reply func(http.ResponseWriter)) (*testutil.MockTelegramServer, *SenderAdapter) {
	t.Helper()
	server := testutil.NewMockServer(t)
	server.On("/bot"+testutil.TestToken+"/setMySettings", func(w http.ResponseWriter, _ *http.Request) { reply(w) })
	return server, NewSenderAdapter(testutil.NewTestClient(t, server.BaseURL()))
}

func b143bTrue(w http.ResponseWriter) { testutil.ReplyOK(w, true) }

// b143bAdapterSpec is the setMySettings key, Go field, a meaningful zero and a non-zero value (JSON), as the sender's
// b143bSpec (sender/bot_settings_b143b_test.go), so the adapter is checked with every field (E-0149).
var b143bAdapterSpec = [][4]string{
	{"supports_inline_queries", "SupportsInlineQueries", `false`, `true`},
	{"inline_query_placeholder", "InlineQueryPlaceholder", `""`, `"find"`},
	{"needs_inline_query_location", "NeedsInlineQueryLocation", `false`, `true`},
	{"inline_feedback_share_denominator", "InlineFeedbackShareDenominator", `0`, `100`},
	{"can_join_groups", "CanJoinGroups", `false`, `true`},
	{"can_read_all_group_messages", "CanReadAllGroupMessages", `false`, `true`},
	{"can_connect_to_business", "CanConnectToBusiness", `false`, `true`},
	{"can_manage_bots", "CanManageBots", `false`, `true`},
	{"supports_guest_queries", "SupportsGuestQueries", `false`, `true`},
	{"supports_join_request_queries", "SupportsJoinRequestQueries", `false`, `true`},
	{"has_topics_enabled", "HasTopicsEnabled", `false`, `true`},
	{"allows_users_to_create_topics", "AllowsUsersToCreateTopics", `false`, `true`},
	{"has_topic_sidebar", "HasTopicSidebar", `false`, `true`},
	{"can_communicate_with_bots", "CanCommunicateWithBots", `false`, `true`},
	{"callback_query_mode", "CallbackQueryMode", `"default"`, `"inline"`},
}

// b143bAdapterCase sends a request built from key/JSON-value pairs (each field set by its Go name with reflect) through
// the real adapter and checks the one body is exactly those pairs.
func b143bAdapterCase(t *testing.T, kv ...string) {
	t.Helper()
	require.Zero(t, len(kv)%2, "pairs")
	var req sender.SetMySettingsRequest
	rv := reflect.ValueOf(&req).Elem()
	want := map[string]any{}
	for i := 1; i < len(kv); i += 2 {
		key, val := kv[i-1], kv[i]
		var field string
		for _, p := range b143bAdapterSpec {
			if p[0] == key {
				field = p[1]
			}
		}
		require.NotEmpty(t, field, "key %s", key)
		f := rv.FieldByName(field)
		require.True(t, f.IsValid(), "SetMySettingsRequest has no field %s", field)
		require.NoError(t, json.Unmarshal([]byte(val), f.Addr().Interface()))
		var v any
		require.NoError(t, json.Unmarshal([]byte(val), &v))
		want[key] = v
	}
	server, a := b143bServer(t, b143bTrue)
	require.NoError(t, a.SetMySettings(context.Background(), req))
	require.Equal(t, 1, server.CaptureCount())
	var got map[string]any
	require.NoError(t, json.Unmarshal(server.LastCapture().Body, &got))
	assert.Equal(t, want, got)
}

// B2: the adapter passes the request it is given: the zero one, every field alone at zero and non-zero, all fields,
// and values the adapter must not change (E-0149).
func TestB143b_Adapter(t *testing.T) {
	t.Run("zero", func(t *testing.T) {
		server, a := b143bServer(t, b143bTrue)
		require.NoError(t, a.SetMySettings(context.Background(), sender.SetMySettingsRequest{}))
		require.Equal(t, 1, server.CaptureCount())
		assert.Equal(t, "{}", strings.TrimSpace(string(server.LastCapture().Body)))
	})
	all := make([]string, 0, 2*len(b143bAdapterSpec))
	for _, p := range b143bAdapterSpec {
		t.Run("zero "+p[0], func(t *testing.T) { b143bAdapterCase(t, p[0], p[2]) })
		t.Run("non-zero "+p[0], func(t *testing.T) { b143bAdapterCase(t, p[0], p[3]) })
		all = append(all, p[0], p[3])
	}
	t.Run("all fields", func(t *testing.T) { b143bAdapterCase(t, all...) })
	kept := [][2]string{
		{"inline_query_placeholder", `"  <Find>  "`},
		{"callback_query_mode", `"auto"`},
		{"callback_query_mode", `"later"`},
		{"inline_feedback_share_denominator", `1`},
		{"inline_feedback_share_denominator", `10`},
		{"inline_feedback_share_denominator", `1000`},
		{"inline_feedback_share_denominator", `7`},
		{"inline_feedback_share_denominator", `-1`},
	}
	if strconv.IntSize == 64 {
		kept = append(kept, [2]string{"inline_feedback_share_denominator", `2147483648`})
	}
	for _, kv := range kept {
		t.Run("kept "+kv[0]+"="+kv[1], func(t *testing.T) { b143bAdapterCase(t, kv[0], kv[1]) })
	}
}

// B2c: an API error comes back through the real adapter with its details (the runner reads RetryAfter; L0 reads the
// description).
func TestB143b_AdapterError(t *testing.T) {
	t.Run("400", func(t *testing.T) {
		_, a := b143bServer(t, func(w http.ResponseWriter) { testutil.ReplyBadRequest(w, "CALLBACK_QUERY_MODE_INVALID") })
		err := a.SetMySettings(context.Background(), sender.SetMySettingsRequest{})
		var apiErr *tg.APIError
		require.True(t, errors.As(err, &apiErr), "error %v", err)
		assert.Equal(t, 400, apiErr.Code)
		assert.Equal(t, "Bad Request: CALLBACK_QUERY_MODE_INVALID", apiErr.Description)
		assert.Equal(t, "setMySettings", apiErr.Method)
	})
	t.Run("429", func(t *testing.T) {
		_, a := b143bServer(t, func(w http.ResponseWriter) { testutil.ReplyRateLimit(w, 3) })
		err := a.SetMySettings(context.Background(), sender.SetMySettingsRequest{})
		var apiErr *tg.APIError
		require.True(t, errors.As(err, &apiErr), "error %v", err)
		assert.Equal(t, 429, apiErr.Code)
		assert.Equal(t, 3*time.Second, apiErr.RetryAfter)
		assert.Equal(t, "setMySettings", apiErr.Method)
		assert.ErrorIs(t, err, tg.ErrTooManyRequests)
	})
}

// B2d: the adapter passes its context (a canceled context sends nothing).
func TestB143b_AdapterContext(t *testing.T) {
	server, a := b143bServer(t, b143bTrue)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := a.SetMySettings(ctx, sender.SetMySettingsRequest{})
	assert.True(t, errors.Is(err, context.Canceled), "error %v", err)
	assert.Equal(t, 0, server.CaptureCount(), "no request")
}

// B2b: the step through the real adapter puts {} on the wire.
func TestB143b_StepThroughAdapter(t *testing.T) {
	server, a := b143bServer(t, b143bTrue)
	_, err := (&SetMySettingsNoOpStep{}).Execute(context.Background(), NewRuntime(a, testutil.TestChatID, 0))
	require.NoError(t, err)
	require.Equal(t, 1, server.CaptureCount())
	assert.Equal(t, "/bot"+testutil.TestToken+"/setMySettings", server.LastCapture().Path)
	assert.Equal(t, "{}", strings.TrimSpace(string(server.LastCapture().Body)))
}
