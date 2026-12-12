package sender_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/sender"
	"github.com/prilive-com/galigo/tg"
)

// B-132: an empty switch query reaches the server as "" on the JSON path and the form path, and a received empty
// query survives the decode. The rows build with the switch fields typed string or *string.

// b132Markup is one row of four buttons: an empty and a non-empty query for each switch field.
func b132Markup() *tg.InlineKeyboardMarkup {
	return &tg.InlineKeyboardMarkup{InlineKeyboard: [][]tg.InlineKeyboardButton{{
		tg.BtnSwitch("s", ""), tg.BtnSwitchCurrent("c", ""), tg.BtnSwitch("s2", "q"), tg.BtnSwitchCurrent("c2", "q"),
	}}}
}

const b132MarkupJSON = `{"inline_keyboard":[[{"text":"s","switch_inline_query":""},` +
	`{"text":"c","switch_inline_query_current_chat":""},{"text":"s2","switch_inline_query":"q"},` +
	`{"text":"c2","switch_inline_query_current_chat":"q"}]]}`

// T7: the JSON path.
func TestB132_WireJSON(t *testing.T) {
	mediaType, _, _, raw, err := b48c1WireCall(t, "sendMessage", b65dMsgReply, func(ctx context.Context, c *sender.Client) error {
		_, err := c.SendMessage(ctx, sender.SendMessageRequest{ChatID: testutil.TestChatID, Text: "m", ReplyMarkup: b132Markup()})
		return err
	})
	require.NoError(t, err)
	assert.Equal(t, "application/json", mediaType)
	assert.JSONEq(t, b132MarkupJSON, string(raw["reply_markup"]))
}

// T8: the form path (an upload).
func TestB132_WireForm(t *testing.T) {
	mediaType, args, _, _, err := b48c1WireCall(t, "sendPhoto", b65dMsgReply, func(ctx context.Context, c *sender.Client) error {
		_, err := c.SendPhoto(ctx, sender.SendPhotoRequest{ChatID: testutil.TestChatID,
			Photo: sender.FromBytes([]byte("ph"), "p.jpg"), ReplyMarkup: b132Markup()})
		return err
	})
	require.NoError(t, err)
	assert.Equal(t, "multipart/form-data", mediaType)
	assert.JSONEq(t, b132MarkupJSON, args["reply_markup"])
}

// b132ReplyMarkupJSON is the markup of the fixed reply in T9: both switch fields empty and set, and a callback button.
const b132ReplyMarkupJSON = `{"inline_keyboard":[[{"text":"s","switch_inline_query":""},` +
	`{"text":"c","switch_inline_query_current_chat":""},{"text":"s2","switch_inline_query":"q"},` +
	`{"text":"c2","switch_inline_query_current_chat":"q"},{"text":"cb","callback_data":"d"}]]}`

// T9: a reply with these buttons decodes into a markup that encodes back to the same JSON.
func TestB132_DecodeReply(t *testing.T) {
	reply := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":42,"date":1,"chat":{"id":-1001,"type":"supergroup"},` +
			`"text":"m","reply_markup":` + b132ReplyMarkupJSON + `}}`))
	}
	server := testutil.NewMockServer(t)
	server.On("/bot"+testutil.TestToken+"/sendMessage", reply)
	msg, err := testutil.NewTestClient(t, server.BaseURL()).SendMessage(context.Background(),
		sender.SendMessageRequest{ChatID: testutil.TestChatID, Text: "m"})
	require.NoError(t, err)
	require.NotNil(t, msg.ReplyMarkup)
	got, err := json.Marshal(msg.ReplyMarkup)
	require.NoError(t, err)
	assert.JSONEq(t, b132ReplyMarkupJSON, string(got))
}
