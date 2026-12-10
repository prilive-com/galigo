package sender_test

// Bot API 10.5: getMe returns BotFullInfo (B-143c, TEST-PLAN rows T7, T8, T8b, T8c). Self-contained, so the 386
// gate row can build this one file alone (`GOARCH=386 go test ./sender/getme_b143c_test.go`).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/sender"
	"github.com/prilive-com/galigo/tg"
)

// b143cSenderFlags are BotFullInfo's 12 Boolean keys in spec order (is_bot is True: always true).
var b143cSenderFlags = []string{"can_join_groups", "can_read_all_group_messages", "supports_guest_queries",
	"supports_inline_queries", "needs_inline_query_location", "can_connect_to_business", "has_main_web_app",
	"has_topics_enabled", "allows_users_to_create_topics", "has_topic_sidebar", "can_manage_bots",
	"supports_join_request_queries"}

// b143cSenderBody: flag k (1..12) is true when bit j of k is set; inverse flips every flag (TEST-PLAN §1). The
// usernames are mixed case: Telegram keeps their case (c1 O-C1-06). The texts hold markup, "&" and outer spaces,
// which must come back as sent (c2 A-C2-02).
func b143cSenderBody(j int, inverse bool) map[string]any {
	m := map[string]any{"id": int64(7000000001), "is_bot": true, "first_name": " <b>Full</b> Info & Bot ", "username": "Full_Info_Bot",
		"active_usernames": []string{"Full_Info_Bot", "Full_Info_Alias"}, "inline_query_placeholder": " Search <i>here</i> & now "}
	for i, k := range b143cSenderFlags {
		m[k] = ((i+1)>>j&1 == 1) != inverse
	}
	return m
}

// b143cSenderBodies: the eight flag bodies, body A (B0 without the three optional keys), body S1 (B0 with one
// active username that is not the username), U0 (B0 without active_usernames) and U1 (B0 without username).
func b143cSenderBodies() map[string]map[string]any {
	out := map[string]map[string]any{}
	for j := range 4 {
		out["B"+strconv.Itoa(j)] = b143cSenderBody(j, false)
		out["N"+strconv.Itoa(j)] = b143cSenderBody(j, true)
	}
	a := b143cSenderBody(0, false)
	delete(a, "username")
	delete(a, "active_usernames")
	delete(a, "inline_query_placeholder")
	out["A"] = a
	s := b143cSenderBody(0, false)
	s["active_usernames"] = []string{"Full_Info_Alias"}
	out["S1"] = s // one active username, not the username (c2 O-C2-02, c3 O-C3-01)
	u0 := b143cSenderBody(0, false)
	delete(u0, "active_usernames")
	out["U0"] = u0 // a username and no active_usernames (c3 A-C3-02)
	u1 := b143cSenderBody(0, false)
	delete(u1, "username")
	out["U1"] = u1 // active_usernames and no username (c3 A-C3-02)
	return out
}

func b143cServe(t *testing.T, body map[string]any) (*testutil.MockTelegramServer, *sender.Client) {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	server := testutil.NewMockServer(t)
	server.On("/bot"+testutil.TestToken+"/getMe", func(w http.ResponseWriter, r *http.Request) {
		testutil.ReplyOK(w, json.RawMessage(raw))
	})
	return server, testutil.NewTestClient(t, server.BaseURL())
}

func b143cSameJSON(t *testing.T, want map[string]any, got any, msg string) {
	t.Helper()
	w, err := json.Marshal(want)
	require.NoError(t, err)
	g, err := json.Marshal(got)
	require.NoError(t, err)
	assert.JSONEq(t, string(w), string(g), msg)
}

// T7: GetMe's result type is *tg.BotFullInfo.
func TestB143c_GetMeResultType(t *testing.T) {
	assert.Equal(t, reflect.TypeOf(&tg.BotFullInfo{}), reflect.TypeOf((*sender.Client).GetMe).Out(0))
}

// T8: GetMe returns every value of each body, and sends one getMe request with an empty JSON object.
func TestB143c_GetMeBodies(t *testing.T) {
	for name, body := range b143cSenderBodies() {
		t.Run(name, func(t *testing.T) {
			server, client := b143cServe(t, body)
			got, err := client.GetMe(context.Background())
			require.NoError(t, err)
			require.NotNil(t, got)
			b143cSameJSON(t, body, got, "getMe response")
			if _, ok := body["active_usernames"]; !ok {
				// c3 A-C3-01. Through any: at the red commit GetMe returns *tg.User, which has no such field.
				if full, ok := any(got).(*tg.BotFullInfo); assert.True(t, ok, "getMe typed result: %T is not *tg.BotFullInfo", got) {
					assert.Nil(t, full.ActiveUsernames, "getMe typed result: an absent active_usernames stays nil")
				}
			}
			assert.Equal(t, 1, server.CaptureCount(), "getMe requests sent")
			c := server.LastCapture()
			require.NotNil(t, c)
			c.AssertPath(t, "/bot"+testutil.TestToken+"/getMe")
			assert.JSONEq(t, `{}`, string(c.Body), "getMe request body")
		})
	}
}

// T8b: the 10.5 type decides which wrong-typed values fail: a BotFullInfo key fails, a User-only key does not.
func TestB143c_GetMeDecodeChange(t *testing.T) {
	t.Run("active_usernames_wrong_type", func(t *testing.T) {
		body := b143cSenderBody(0, false)
		body["active_usernames"] = false
		server, client := b143cServe(t, body)
		got, err := client.GetMe(context.Background())
		assert.Nil(t, got)
		var te *json.UnmarshalTypeError
		require.True(t, errors.As(err, &te), "error %v reaches *json.UnmarshalTypeError", err)
		assert.Equal(t, "active_usernames", te.Field)
		assert.Equal(t, 1, server.CaptureCount(), "getMe requests sent") // c3 O-C3-02: no retry on a decode error
	})
	t.Run("last_name_wrong_type", func(t *testing.T) {
		body := b143cSenderBody(0, false)
		withLast := map[string]any{"last_name": false}
		for k, v := range body {
			withLast[k] = v
		}
		server, client := b143cServe(t, withLast)
		got, err := client.GetMe(context.Background())
		require.NoError(t, err)
		b143cSameJSON(t, body, got, "getMe response")
		assert.Equal(t, 1, server.CaptureCount(), "getMe requests sent")
	})
}

// T8c: an unknown key is ignored and the known values stay.
func TestB143c_GetMeUnknownKey(t *testing.T) {
	for name, body := range b143cSenderBodies() {
		if name == "A" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			extra := map[string]any{"new_10_6_key": 1}
			for k, v := range body {
				extra[k] = v
			}
			server, client := b143cServe(t, extra)
			got, err := client.GetMe(context.Background())
			require.NoError(t, err)
			b143cSameJSON(t, body, got, "getMe response")
			assert.Equal(t, 1, server.CaptureCount(), "getMe requests sent")
		})
	}
}
