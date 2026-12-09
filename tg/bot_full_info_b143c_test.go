package tg_test

// Bot API 10.5: BotFullInfo is the result of getMe, and User loses the 7 getMe-only fields (B-143c, TEST-PLAN rows
// T1-T6). The spec tables are copied byte for byte from the Bot API page of 2026-12-09 (key | spec type | req/opt).

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

const b143cBotFullInfoTable = `id | Integer | req
is_bot | True | req
first_name | String | req
username | String | opt
active_usernames | Array of String | opt
can_join_groups | Boolean | req
can_read_all_group_messages | Boolean | req
supports_guest_queries | Boolean | req
supports_inline_queries | Boolean | req
inline_query_placeholder | String | opt
needs_inline_query_location | Boolean | req
can_connect_to_business | Boolean | req
has_main_web_app | Boolean | req
has_topics_enabled | Boolean | req
allows_users_to_create_topics | Boolean | req
has_topic_sidebar | Boolean | req
can_manage_bots | Boolean | req
supports_join_request_queries | Boolean | req`

const b143cUserTable = `id | Integer | req
is_bot | Boolean | req
first_name | String | req
last_name | String | opt
username | String | opt
language_code | String | opt
is_premium | True | opt
added_to_attachment_menu | True | opt`

type b143cRow struct{ key, typ, req string }

func b143cRows(table string) []b143cRow {
	var rows []b143cRow
	for _, line := range strings.Split(table, "\n") {
		p := strings.Split(line, " | ")
		rows = append(rows, b143cRow{p[0], p[1], p[2]})
	}
	return rows
}

// b143cGoName is the Go field name of a spec key (PLAN §3): the key in CamelCase, "id" as "ID".
func b143cGoName(key string) string {
	if key == "id" {
		return "ID"
	}
	var b strings.Builder
	for _, w := range strings.Split(key, "_") {
		b.WriteString(strings.ToUpper(w[:1]) + w[1:])
	}
	return b.String()
}

var b143cGoType = map[string]string{"Integer": "int64", "Boolean": "bool", "True": "bool", "String": "string",
	"Array of String": "[]string"}

func b143cTag(r b143cRow) string {
	if r.req == "opt" {
		return r.key + ",omitempty"
	}
	return r.key
}

func b143cCheckField(t *testing.T, f reflect.StructField, r b143cRow) {
	t.Helper()
	assert.Equal(t, b143cGoName(r.key), f.Name, "Go name")
	assert.Equal(t, b143cGoType[r.typ], f.Type.String(), "Go type")
	assert.Equal(t, b143cTag(r), f.Tag.Get("json"), "json tag")
	assert.False(t, f.Anonymous, "not embedded (E-0126)")
}

// The removed User fields (10.5 changelog: "fields that were returned only in getMe were removed from the class User").
var b143cRemoved = []string{"CanJoinGroups", "CanReadAllGroupMessages", "SupportsInlineQueries", "AllowsUsersToCreateTopics",
	"CanManageBots", "SupportsGuestQueries", "SupportsJoinRequestQueries"}

// T1: BotFullInfo's fields, one leaf per spec row, plus the count leaf (a guard in red).
func TestB143c_BotFullInfoShape(t *testing.T) {
	rt := reflect.TypeOf(tg.BotFullInfo{})
	for i, r := range b143cRows(b143cBotFullInfoTable) {
		t.Run(r.key, func(t *testing.T) {
			require.Less(t, i, rt.NumField(), "field %d exists", i)
			b143cCheckField(t, rt.Field(i), r)
		})
	}
	t.Run("count", func(t *testing.T) {
		assert.Equal(t, 18, rt.NumField(), "BotFullInfo has the 18 spec fields")
		assert.Len(t, b143cRows(b143cBotFullInfoTable), 18, "the pasted BotFullInfo table has 18 rows")
		assert.Len(t, b143cRows(b143cUserTable), 8, "the pasted User table has 8 rows")
	})
}

// T2: User has exactly the 8 spec fields; none of the 7 removed names exists. One leaf (TEST-PLAN §2).
func TestB143c_UserShape(t *testing.T) {
	rt := reflect.TypeOf(tg.User{})
	assert.Equal(t, 8, rt.NumField(), "User has the 8 spec fields")
	for i, r := range b143cRows(b143cUserTable) {
		if i < rt.NumField() {
			b143cCheckField(t, rt.Field(i), r)
		}
	}
	for _, name := range b143cRemoved {
		_, ok := rt.FieldByName(name)
		assert.False(t, ok, "User.%s is removed in 10.5", name)
	}
}

// b143cFlags are the 12 Boolean fields in spec order (is_bot is True: always true).
func b143cFlags() []string {
	var keys []string
	for _, r := range b143cRows(b143cBotFullInfoTable) {
		if r.typ == "Boolean" {
			keys = append(keys, r.key)
		}
	}
	return keys
}

// b143cBody is a full BotFullInfo body. Flag k (1..12, spec order) is true when bit j of k is set; inverse flips
// every flag (TEST-PLAN §1, the flag bodies). j < 0 sets every flag to all.
func b143cBody(j int, inverse, all bool) map[string]any {
	m := map[string]any{"id": int64(7000000001), "is_bot": true, "first_name": "Full Info Bot", "username": "full_info_bot",
		"active_usernames": []string{"full_info_bot", "full_info_alias"}, "inline_query_placeholder": "Search here"}
	for i, k := range b143cFlags() {
		v := all
		if j >= 0 {
			v = (i+1)>>j&1 == 1
		}
		m[k] = v != inverse
	}
	return m
}

func b143cBodies() map[string]map[string]any {
	out := map[string]map[string]any{}
	for j := 0; j < 4; j++ {
		out["B"+string(rune('0'+j))] = b143cBody(j, false, false)
		out["N"+string(rune('0'+j))] = b143cBody(j, true, false)
	}
	return out
}

func b143cJSON(t *testing.T, m map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return b
}

// b143cWant builds the BotFullInfo a body decodes to, field by field through the PLAN §3 names.
func b143cWant(t *testing.T, m map[string]any) tg.BotFullInfo {
	t.Helper()
	var w tg.BotFullInfo
	v := reflect.ValueOf(&w).Elem()
	for k, val := range m {
		f := v.FieldByName(b143cGoName(k))
		require.True(t, f.IsValid(), "field for %q", k)
		f.Set(reflect.ValueOf(val))
	}
	return w
}

// T3: full 10.5 bodies decode strictly into BotFullInfo.
func TestB143c_FullDecode(t *testing.T) {
	cases := b143cBodies()
	cases["all_true"] = b143cBody(-1, false, true)
	for name, m := range cases {
		t.Run(name, func(t *testing.T) {
			var got tg.BotFullInfo
			require.NoError(t, api96Strict(t, b143cJSON(t, m), &got))
			assert.Equal(t, b143cWant(t, m), got)
		})
	}
	t.Run("all_false", func(t *testing.T) {
		m := b143cBody(-1, false, false)
		delete(m, "username")
		delete(m, "active_usernames")
		delete(m, "inline_query_placeholder")
		var got tg.BotFullInfo
		require.NoError(t, api96Strict(t, b143cJSON(t, m), &got))
		assert.Equal(t, tg.BotFullInfo{ID: 7000000001, IsBot: true, FirstName: "Full Info Bot"}, got)
	})
}

// T4: encoding writes every required key (the flags as false) and an optional key only when set.
func TestB143c_Encode(t *testing.T) {
	t.Run("required_only", func(t *testing.T) {
		b, err := json.Marshal(tg.BotFullInfo{ID: 7000000001, IsBot: true, FirstName: "Full Info Bot"})
		require.NoError(t, err)
		var m map[string]any
		require.NoError(t, json.Unmarshal(b, &m))
		for _, r := range b143cRows(b143cBotFullInfoTable) {
			_, ok := m[r.key]
			assert.Equal(t, r.req == "req", ok, "key %q written only when required", r.key)
		}
		for _, k := range b143cFlags() {
			assert.Equal(t, false, m[k], "flag %q written as false", k)
		}
		assert.Len(t, m, 15)
	})
	t.Run("optional_set", func(t *testing.T) {
		b, err := json.Marshal(tg.BotFullInfo{ID: 7000000001, IsBot: true, FirstName: "Full Info Bot", Username: "u",
			ActiveUsernames: []string{"u", "v"}, InlineQueryPlaceholder: "p"})
		require.NoError(t, err)
		var m map[string]any
		require.NoError(t, json.Unmarshal(b, &m))
		assert.Equal(t, "u", m["username"])
		assert.Equal(t, []any{"u", "v"}, m["active_usernames"])
		assert.Equal(t, "p", m["inline_query_placeholder"])
		assert.Len(t, m, 18)
	})
}

// T5: the three captured live getMe replies decode strictly into BotFullInfo, with no key deleted, and every
// captured value survives a round trip.
func TestB143c_ProbesStrict(t *testing.T) {
	for name, probe := range map[string]string{"api96Probe01": api96Probe01, "api100Probe01": api100Probe01,
		"api101bGetMe": api101bGetMe} {
		t.Run(name, func(t *testing.T) {
			var got tg.BotFullInfo
			require.NoError(t, api96Strict(t, []byte(probe), &got))
			enc, err := json.Marshal(got)
			require.NoError(t, err)
			var src, out map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(probe), &src))
			require.NoError(t, json.Unmarshal(enc, &out))
			for k, v := range src {
				assert.JSONEq(t, string(v), string(out[k]), "key %q", k)
			}
		})
	}
}

// T6: User ignores the keys it no longer has, even with a wrong type.
func TestB143c_UserIgnoresOldKeys(t *testing.T) {
	var u tg.User
	require.NoError(t, json.Unmarshal([]byte(api96Probe01), &u))
	assert.Equal(t, tg.User{ID: 123456789, IsBot: true, FirstName: "Test Bot", Username: "testbot"}, u)

	wrong := strings.Replace(api96Probe01, `"can_join_groups":true`, `"can_join_groups":"yes"`, 1)
	require.NotEqual(t, api96Probe01, wrong)
	var w tg.User
	assert.NoError(t, json.Unmarshal([]byte(wrong), &w), "a removed key is ignored, whatever its type")
}
