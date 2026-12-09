package tg_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-143b: WriteAccessAllowed and Message.write_access_allowed (Bot API 10.5 inviter), TEST-PLAN section 3. Messages are
// built by JSON decode and the new field is read by reflection, so a mutant that changes its Go type still builds.

const (
	b143bUser  = `{"id":7770007771,"is_bot":false,"first_name":"Ann","last_name":"Lee","username":"ann_b143b","language_code":"en","is_premium":true}`
	b143bAll   = `{"from_request":true,"web_app_name":"app b143b","from_attachment_menu":true,"inviter":` + b143bUser + `}`
	b143bMsgJS = `{"message_id":1,"date":2,"chat":{"id":7770007771,"type":"private"},"write_access_allowed":`
)

// b143bWAA returns the decoded Message's WriteAccessAllowed field as a reflect.Value (any Go type).
func b143bWAA(t *testing.T, js string) reflect.Value {
	t.Helper()
	var m tg.Message
	require.NoError(t, json.Unmarshal([]byte(js), &m), "fixture %s", js)
	f := reflect.ValueOf(m).FieldByName("WriteAccessAllowed")
	require.True(t, f.IsValid(), "Message.WriteAccessAllowed")
	return f
}

// b143bJSON marshals v and decodes it into a generic value, for comparisons that do not depend on key order.
func b143bJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	var out any
	require.NoError(t, json.Unmarshal(b, &out))
	return out
}

func b143bGeneric(t *testing.T, js string) any {
	t.Helper()
	var out any
	require.NoError(t, json.Unmarshal([]byte(js), &out))
	return out
}

func TestB143b_WriteAccessAllowedDecode(t *testing.T) {
	t.Run("T1 all fields", func(t *testing.T) {
		f := b143bWAA(t, b143bMsgJS+b143bAll+`}`)
		require.Equal(t, reflect.Pointer, f.Kind())
		require.False(t, f.IsNil(), "write_access_allowed decoded")
		w := f.Elem()
		assert.Equal(t, true, w.FieldByName("FromRequest").Interface())
		assert.Equal(t, "app b143b", w.FieldByName("WebAppName").Interface())
		assert.Equal(t, true, w.FieldByName("FromAttachmentMenu").Interface())
		inv := w.FieldByName("Inviter")
		require.Equal(t, reflect.Pointer, inv.Kind(), "Inviter is a pointer")
		require.False(t, inv.IsNil())
		var user tg.User
		require.NoError(t, json.Unmarshal([]byte(b143bUser), &user))
		assert.Equal(t, user, inv.Elem().Interface())
	})
	for _, tc := range []struct{ name, js, set string }{
		{"from_request", `{"from_request":true}`, "FromRequest"},
		{"web_app_name", `{"web_app_name":"w"}`, "WebAppName"},
		{"from_attachment_menu", `{"from_attachment_menu":true}`, "FromAttachmentMenu"},
		{"inviter", `{"inviter":{"id":5,"is_bot":false,"first_name":"I"}}`, "Inviter"},
		{"empty object", `{}`, ""},
	} {
		t.Run("T2 alone "+tc.name, func(t *testing.T) {
			f := b143bWAA(t, b143bMsgJS+tc.js+`}`)
			require.Equal(t, reflect.Pointer, f.Kind())
			require.False(t, f.IsNil())
			w := f.Elem()
			for i := range w.NumField() {
				name := w.Type().Field(i).Name
				assert.Equal(t, name == tc.set, !w.Field(i).IsZero(), "%s set", name)
			}
			if tc.set == "Inviter" {
				inv := w.FieldByName("Inviter")
				require.Equal(t, reflect.Pointer, inv.Kind(), "Inviter is a pointer")
				require.False(t, inv.IsNil(), "Inviter decoded")
				assert.Equal(t, tg.User{ID: 5, FirstName: "I"}, inv.Elem().Interface())
			}
		})
	}
	t.Run("T3 absent", func(t *testing.T) {
		f := b143bWAA(t, `{"message_id":1,"date":2,"chat":{"id":1,"type":"private"}}`)
		require.Equal(t, reflect.Pointer, f.Kind(), "a pointer field")
		assert.True(t, f.IsNil())
	})
}

func TestB143b_WriteAccessAllowedRoundTrip(t *testing.T) {
	for _, js := range []string{b143bAll, `{"from_request":true}`, `{"web_app_name":"w"}`, `{"from_attachment_menu":true}`, `{"inviter":{"id":5,"is_bot":false,"first_name":"I"}}`} {
		t.Run("T4 "+js, func(t *testing.T) {
			var m tg.Message
			require.NoError(t, json.Unmarshal([]byte(b143bMsgJS+js+`}`), &m))
			out, ok := b143bJSON(t, m).(map[string]any)
			require.True(t, ok)
			assert.Equal(t, b143bGeneric(t, js), out["write_access_allowed"])
		})
	}
	t.Run("T4 empty value", func(t *testing.T) {
		assert.Equal(t, map[string]any{}, b143bJSON(t, tg.WriteAccessAllowed{}))
	})
	t.Run("T4 absent holder", func(t *testing.T) {
		var m tg.Message
		require.NoError(t, json.Unmarshal([]byte(`{"message_id":1,"date":2,"chat":{"id":1,"type":"private"}}`), &m))
		out, ok := b143bJSON(t, m).(map[string]any)
		require.True(t, ok)
		assert.NotContains(t, out, "write_access_allowed")
	})
}

func TestB143b_WriteAccessAllowedShape(t *testing.T) {
	t.Run("T5 WriteAccessAllowed", func(t *testing.T) {
		rt := reflect.TypeFor[tg.WriteAccessAllowed]()
		want := []struct{ name, typ, tag string }{
			{"FromRequest", "bool", "from_request,omitempty"},
			{"WebAppName", "string", "web_app_name,omitempty"},
			{"FromAttachmentMenu", "bool", "from_attachment_menu,omitempty"},
			{"Inviter", "*tg.User", "inviter,omitempty"},
		}
		require.Equal(t, len(want), rt.NumField())
		for i, w := range want {
			f := rt.Field(i)
			assert.Equal(t, w.name, f.Name)
			assert.Equal(t, w.typ, f.Type.String(), f.Name)
			assert.Equal(t, w.tag, f.Tag.Get("json"), f.Name)
			assert.False(t, f.Anonymous, f.Name)
		}
		assert.Equal(t, 0, rt.NumMethod())
		assert.Equal(t, 0, reflect.PointerTo(rt).NumMethod())
	})
	t.Run("T5a Message.WriteAccessAllowed", func(t *testing.T) {
		f, ok := reflect.TypeFor[tg.Message]().FieldByName("WriteAccessAllowed")
		require.True(t, ok)
		assert.Equal(t, "*tg.WriteAccessAllowed", f.Type.String())
		assert.Equal(t, "write_access_allowed,omitempty", f.Tag.Get("json"))
		assert.False(t, f.Anonymous)
	})
	t.Run("T5b place", func(t *testing.T) {
		rt := reflect.TypeFor[tg.Message]()
		f, ok := rt.FieldByName("ChatOwnerChanged")
		require.True(t, ok)
		require.Len(t, f.Index, 1)
		assert.Equal(t, "WriteAccessAllowed", rt.Field(f.Index[0]+1).Name)
	})
}

// b143bCallbackDocs are the sentences the CallbackQuery docs must hold (TEST-PLAN T6): the scope (buttons on messages
// sent by the bot), the three modes of the setMySettings cell, and the inline-mode case; and the InlineMessageID
// comment holds the spec cell of inline_message_id (lookups/api.html, CallbackQuery).
var (
	b143bCallbackTypeDoc = []string{
		"For a button on a message sent by the bot, the field that identifies the message depends on the bot's callback query mode (sender.SetMySettingsRequest.CallbackQueryMode, Bot API 10.5):",
		`"default": Message is always set; it holds an inaccessible message if the message is inaccessible to the bot.`,
		`"auto": InlineMessageID is set instead of Message if the message is inaccessible to the bot; Message can still hold an inaccessible message if the message has just been deleted.`,
		`"inline": InlineMessageID is always set instead of Message.`,
		"For a message sent via the bot in inline mode, InlineMessageID is set.",
	}
	b143bInlineIDDoc = "Identifier of the message sent via the bot in inline mode, that originated the query. Can also be present for messages sent by the bot, depending on the parameter callback_query_mode of the method setMySettings (sender.SetMySettingsRequest.CallbackQueryMode)."
)

// TestB143b_CallbackQueryDocs: T6, the CallbackQuery docs give the three callback query modes with their scope (AC5),
// read with go/parser; white space is normalised.
func TestB143b_CallbackQueryDocs(t *testing.T) {
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	af, err := parser.ParseFile(token.NewFileSet(), "update.go", nil, parser.ParseComments|parser.SkipObjectResolution)
	require.NoError(t, err)
	var typeDoc, idDoc string
	for _, d := range af.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, sp := range gd.Specs {
			ts, ok := sp.(*ast.TypeSpec)
			if !ok || ts.Name.Name != "CallbackQuery" {
				continue
			}
			typeDoc = norm(gd.Doc.Text() + " " + ts.Doc.Text())
			for _, f := range ts.Type.(*ast.StructType).Fields.List {
				for _, n := range f.Names {
					if n.Name == "InlineMessageID" {
						idDoc = norm(f.Doc.Text() + " " + f.Comment.Text())
					}
				}
			}
		}
	}
	for _, w := range b143bCallbackTypeDoc {
		assert.Contains(t, typeDoc, w)
	}
	assert.Contains(t, idDoc, b143bInlineIDDoc)
	assert.False(t, strings.Contains(typeDoc+idDoc, "MaybeInaccessibleMessage"), "no claim that the Go type changed")
}
