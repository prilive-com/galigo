package tg_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-132: the two switch-inline-query fields of InlineKeyboardButton keep an empty query ("May be empty": the
// button then inserts only the bot's username), so an empty query is sent as "" and a field that is not set is
// left out. Every row here builds with the field typed string or *string: it checks the JSON, or uses reflect.

// b132Fields names each switch field with its JSON key.
var b132Fields = []struct{ field, key string }{
	{"SwitchInlineQuery", "switch_inline_query"},
	{"SwitchInlineQueryCurrentChat", "switch_inline_query_current_chat"},
}

// b132Builders names each builder with the key it must set.
var b132Builders = []struct {
	name  string
	build func(text, query string) tg.InlineKeyboardButton
	field string
	key   string
}{
	{"BtnSwitch", tg.BtnSwitch, "SwitchInlineQuery", "switch_inline_query"},
	{"BtnSwitchCurrent", tg.BtnSwitchCurrent, "SwitchInlineQueryCurrentChat", "switch_inline_query_current_chat"},
}

// b132JSON marshals v and fails the test on an error.
func b132JSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

// b132Obj is the JSON object {"text":text, key:query} plus the extra members, written in a fixed order.
func b132Obj(t *testing.T, text, key, query string, extra map[string]string) string {
	t.Helper()
	m := map[string]string{"text": text, key: query}
	for k, v := range extra {
		m[k] = v
	}
	return b132JSON(t, m)
}

// T1: each field is a *string with the spec's key and omitempty.
func TestB132_FieldShape(t *testing.T) {
	typ := reflect.TypeFor[tg.InlineKeyboardButton]()
	for _, f := range b132Fields {
		t.Run(f.field, func(t *testing.T) {
			sf, ok := typ.FieldByName(f.field)
			require.True(t, ok, "field %s", f.field)
			assert.Equal(t, "*string", sf.Type.String(), "field %s type", f.field)
			assert.Equal(t, f.key+",omitempty", sf.Tag.Get("json"), "field %s tag", f.field)
		})
	}
}

// T2: each builder sends its own key with the query as given, also an empty query, and no other switch key.
func TestB132_BuilderWire(t *testing.T) {
	for _, b := range b132Builders {
		t.Run(b.name, func(t *testing.T) {
			for _, q := range []struct{ name, query string }{{"empty", ""}, {"q", "q"}, {"spaced", "a b/ü"}} {
				t.Run(q.name, func(t *testing.T) {
					assert.JSONEq(t, b132Obj(t, "t", b.key, q.query, nil), b132JSON(t, b.build("t", q.query)))
				})
			}
		})
	}
}

// T3: a button with neither switch field set sends neither key.
func TestB132_NilAbsent(t *testing.T) {
	assert.JSONEq(t, `{"text":"t","callback_data":"d"}`, b132JSON(t, tg.InlineKeyboardButton{Text: "t", CallbackData: "d"}))
}

// T4: a received button decodes into a new value and encodes back to the same JSON.
func TestB132_DecodeRoundTrip(t *testing.T) {
	for _, tc := range []struct{ name, in string }{
		{"switch_empty", `{"text":"t","switch_inline_query":""}`},
		{"current_empty", `{"text":"t","switch_inline_query_current_chat":""}`},
		{"switch_q", `{"text":"t","switch_inline_query":"q"}`},
		{"current_q", `{"text":"t","switch_inline_query_current_chat":"q"}`},
		{"callback", `{"text":"t","callback_data":"d"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var btn tg.InlineKeyboardButton
			require.NoError(t, json.Unmarshal([]byte(tc.in), &btn))
			assert.JSONEq(t, tc.in, b132JSON(t, btn))
		})
	}
}

// T5: two buttons from the same builder and query do not share the query's storage.
func TestB132_OwnPointer(t *testing.T) {
	for _, b := range b132Builders {
		t.Run(b.name, func(t *testing.T) {
			for _, q := range []struct{ name, query string }{{"empty", ""}, {"q", "q"}} {
				t.Run(q.name, func(t *testing.T) {
					one, two := b.build("a", q.query), b.build("b", q.query)
					f1 := reflect.ValueOf(&one).Elem().FieldByName(b.field)
					f2 := reflect.ValueOf(&two).Elem().FieldByName(b.field)
					switch f1.Kind() {
					case reflect.String:
						return // a string field has no shared storage
					case reflect.Pointer:
						require.False(t, f1.IsNil(), "first %s is nil", b.field)
						require.False(t, f2.IsNil(), "second %s is nil", b.field)
						require.NotEqual(t, f1.Pointer(), f2.Pointer(), "the two buttons share one %s", b.field)
						f1.Elem().SetString("changed")
						require.Equal(t, q.query, f2.Elem().String(), "writing one button changed the other")
					default:
						t.Fatalf("unexpected kind %s of %s", f1.Kind(), b.field)
					}
				})
			}
		})
	}
}

// T10: a copy made by WithStyle or WithIcon keeps the switch query, also an empty one.
func TestB132_StyleCopy(t *testing.T) {
	for _, m := range []struct {
		name  string
		apply func(tg.InlineKeyboardButton) tg.InlineKeyboardButton
		key   string
		value string
	}{
		{"WithStyle", func(b tg.InlineKeyboardButton) tg.InlineKeyboardButton { return b.WithStyle("primary") }, "style", "primary"},
		{"WithIcon", func(b tg.InlineKeyboardButton) tg.InlineKeyboardButton { return b.WithIcon("123") }, "icon_custom_emoji_id", "123"},
	} {
		t.Run(m.name, func(t *testing.T) {
			for _, c := range []struct {
				name  string
				build func(text, query string) tg.InlineKeyboardButton
				key   string
				query string
			}{
				{"switch_empty", tg.BtnSwitch, "switch_inline_query", ""},
				{"current_empty", tg.BtnSwitchCurrent, "switch_inline_query_current_chat", ""},
				{"switch_q", tg.BtnSwitch, "switch_inline_query", "q"},
				{"current_q", tg.BtnSwitchCurrent, "switch_inline_query_current_chat", "q"},
			} {
				t.Run(c.name, func(t *testing.T) {
					want := b132Obj(t, "t", c.key, c.query, map[string]string{m.key: m.value})
					assert.JSONEq(t, want, b132JSON(t, m.apply(c.build("t", c.query))))
				})
			}
		})
	}
}
