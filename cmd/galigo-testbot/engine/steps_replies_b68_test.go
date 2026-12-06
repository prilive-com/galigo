package engine

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-68: ForwardMessageStep{CheckOrigin: true}, ReplyQuoteStep and ExternalReplyStep (TEST-PLAN §3). Every assertion
// message is "[b68:<row>] <check>". The ids are distinct and never equal to a message id (7, 8, 41) or the position (43).

const (
	b68Chat    int64 = -1007300042 // the run's chat, a supergroup
	b68Admin   int64 = 7300061
	b68Bot     int64 = 8400073 // the source's sender
	b68Private int64 = 5100099 // a private run chat of another user
	b68Date    int64 = 1764990001
	b68Src           = 7
	b68Reply         = 41

	b68ChannelReason = "the source chat is a channel; this step checks user origins only"
	b68PrivateReason = "the run's chat is a private chat; an external reply needs a group source"
	b68ServerQuote   = "SERVER-QUOTE-TEXT"
)

var errB68 = errors.New("b68: the send failed")

// b68IDs are the user ids and the positive chat id that no new evidence value, error, skip reason or step name may
// print (PLAN AC5). The negative group chat id is not one of them.
var b68IDs = []int64{b68Admin, b68Bot, b68Private}

func b68Source(chatType string) *tg.Message {
	m := &tg.Message{MessageID: b68Src, Date: b68Date, From: &tg.User{ID: b68Bot, IsBot: true}, Text: "source"}
	if chatType != "" {
		m.Chat = &tg.Chat{ID: b68Chat, Type: chatType}
	}
	return m
}

func b68Origin() *tg.MessageOrigin {
	return &tg.MessageOrigin{Type: "user", Date: b68Date, SenderUser: &tg.User{ID: b68Bot, IsBot: true}}
}

type b68Forward struct {
	chatID, fromChatID int64
	messageID          int
}

// b68Fake records SendMessage (through fake96) and ForwardMessage calls and returns the scripted replies in order.
type b68Fake struct {
	*fake96
	forwards []b68Forward
}

func (f *b68Fake) ForwardMessage(_ context.Context, chatID, fromChatID int64, messageID int) (*tg.Message, error) {
	f.forwards = append(f.forwards, b68Forward{chatID, fromChatID, messageID})
	r := f.next()
	return r.msg, r.err
}

func b68New(chat, admin int64, src *tg.Message, replies ...fake96Reply) (*b68Fake, *Runtime) {
	f := &b68Fake{fake96: &fake96{replies: replies}}
	rt := NewRuntime(f, chat, admin)
	rt.LastMessage = src
	return f, rt
}

// b68Ev is the step's evidence map (StepResult.Evidence is an any), or nil.
func b68Ev(res *StepResult) map[string]any {
	m, _ := res.Evidence.(map[string]any)
	return m
}

var b68Digits = regexp.MustCompile(`\d+`)

// b68NoIDs checks, with the assertion message msg, that no whole digit run of text is one of ids and that text does
// not hold the server's quote text.
// The caller has already checked that the value it scans is present (an error, or an evidence key).
func b68NoIDs(t *testing.T, msg, text string, ids []int64) {
	t.Helper()
	for _, run := range b68Digits.FindAllString(text, -1) {
		r := strings.TrimLeft(run, "0")
		for _, id := range ids {
			assert.NotEqual(t, fmt.Sprint(id), r, msg)
		}
	}
	assert.NotContains(t, text, b68ServerQuote, msg)
}

// ==================== ForwardMessageStep{CheckOrigin: true} ====================

func TestB68_Forward(t *testing.T) {
	t.Run("fwd-ok", func(t *testing.T) {
		fwd := &tg.Message{MessageID: b68Reply, ForwardOrigin: b68Origin()}
		f, rt := b68New(b68Chat, b68Admin, b68Source("supergroup"), fake96Reply{msg: fwd})
		src := rt.LastMessage
		res, err := (&ForwardMessageStep{CheckOrigin: true}).Execute(context.Background(), rt)
		require.NoError(t, err, "[b68:fwd-ok] error")
		assert.Equal(t, []b68Forward{{b68Chat, b68Chat, b68Src}}, f.forwards, "[b68:fwd-ok] request")
		require.NotNil(t, res, "[b68:fwd-ok] result")
		assert.Equal(t, []int{b68Reply}, res.MessageIDs, "[b68:fwd-ok] message_ids")
		assert.Equal(t, []CreatedMessage{{b68Chat, b68Reply}}, rt.CreatedMessages, "[b68:fwd-ok] tracked")
		assert.Equal(t, map[string]any{"original_message_id": b68Src, "forwarded_message_id": b68Reply,
			"to_chat_id": ChatRef(b68Chat), "origin_type": "user"}, res.Evidence, "[b68:fwd-ok] evidence")
		assert.Same(t, src, rt.LastMessage, "[b68:fwd-ok] last_message")
	})

	// A source with no chat, or a group source, does not skip; the checks run (AC1; A-T3-01, X-T3-01).
	for _, c := range []struct{ row, chatType string }{{"fwd-nil-chat", ""}, {"fwd-group", "group"}} {
		t.Run(c.row, func(t *testing.T) {
			tag := "[b68:" + c.row + "] "
			fwd := &tg.Message{MessageID: b68Reply, ForwardOrigin: b68Origin()}
			f, rt := b68New(b68Chat, b68Admin, b68Source(c.chatType), fake96Reply{msg: fwd})
			res, err := (&ForwardMessageStep{CheckOrigin: true}).Execute(context.Background(), rt)
			require.NoError(t, err, tag+"error")
			assert.Len(t, f.forwards, 1, tag+"request")
			require.NotNil(t, res, tag+"result")
			assert.Equal(t, map[string]any{"original_message_id": b68Src, "forwarded_message_id": b68Reply,
				"to_chat_id": ChatRef(b68Chat), "origin_type": "user"}, res.Evidence, tag+"evidence")
		})
	}

	t.Run("fwd-channel", func(t *testing.T) {
		f, rt := b68New(b68Chat, b68Admin, b68Source("channel"), fake96Reply{msg: &tg.Message{MessageID: b68Reply}})
		_, err := (&ForwardMessageStep{CheckOrigin: true}).Execute(context.Background(), rt)
		var skip SkipError
		if assert.True(t, errors.As(err, &skip), "[b68:fwd-channel] skip") {
			assert.Equal(t, b68ChannelReason, skip.Reason, "[b68:fwd-channel] reason")
		}
		assert.Empty(t, f.forwards, "[b68:fwd-channel] forwards")
	})

	// GUARD: CheckOrigin with no source keeps today's error, before any read of the source (X-T2-07).
	t.Run("fwd-no-source", func(t *testing.T) {
		f, rt := b68New(b68Chat, b68Admin, nil, fake96Reply{msg: &tg.Message{MessageID: b68Reply, ForwardOrigin: b68Origin()}})
		_, err := (&ForwardMessageStep{CheckOrigin: true}).Execute(context.Background(), rt)
		assert.EqualError(t, err, "no message to forward", "[b68:fwd-no-source] error")
		assert.Empty(t, f.forwards, "[b68:fwd-no-source] forwards")
	})

	// GUARDS: CheckOrigin false keeps today's step exactly, also for a channel source.
	for _, c := range []struct{ row, chatType string }{{"fwd-guard-off", "supergroup"}, {"fwd-guard-off-channel", "channel"}} {
		t.Run(c.row, func(t *testing.T) {
			tag := "[b68:" + c.row + "] "
			// An origin that every check would refuse, so the row also proves that no check runs (A-T3-04).
			origin := &tg.MessageOrigin{Type: "chat", Date: b68Date + 1, SenderUser: &tg.User{ID: b68Bot + 1}}
			f, rt := b68New(b68Chat, b68Admin, b68Source(c.chatType), fake96Reply{msg: &tg.Message{MessageID: b68Reply, ForwardOrigin: origin}})
			res, err := (&ForwardMessageStep{}).Execute(context.Background(), rt)
			assert.NoError(t, err, tag+"error")
			assert.Len(t, f.forwards, 1, tag+"forwards")
			assert.Equal(t, &StepResult{Method: "forwardMessage", MessageIDs: []int{b68Reply}, Evidence: map[string]any{
				"original_message_id": b68Src, "forwarded_message_id": b68Reply, "to_chat_id": ChatRef(b68Chat),
			}}, res, tag+"result")
		})
	}

	for _, c := range []struct {
		row   string
		src   func(*tg.Message)
		fwd   func(*tg.Message)
		want  string
		noIDs bool
	}{
		{"fwd-no-from", func(m *tg.Message) { m.From = nil }, nil, "forwardMessage: forward_origin: the source message has no from", false},
		{"fwd-nil-origin", nil, func(m *tg.Message) { m.ForwardOrigin = nil }, "forwardMessage: no forward_origin", false},
		{"fwd-type-chat", nil, func(m *tg.Message) { m.ForwardOrigin.Type = "chat" }, `forwardMessage: forward_origin: type "chat", want "user"`, false},
		{"fwd-nil-sender", nil, func(m *tg.Message) { m.ForwardOrigin.SenderUser = nil }, "forwardMessage: forward_origin: sender_user is missing", false},
		{"fwd-other-sender", nil, func(m *tg.Message) { m.ForwardOrigin.SenderUser.ID = b68Bot + 1 }, "forwardMessage: forward_origin: sender_user is not the source's sender", true},
		{"fwd-other-date", nil, func(m *tg.Message) { m.ForwardOrigin.Date = b68Date + 1 }, "forwardMessage: forward_origin: date is not the source's date", true},
		{"fwd-lower-sender", nil, func(m *tg.Message) { m.ForwardOrigin.SenderUser.ID = b68Bot - 1 }, "forwardMessage: forward_origin: sender_user is not the source's sender", true},
		{"fwd-earlier-date", nil, func(m *tg.Message) { m.ForwardOrigin.Date = b68Date - 1 }, "forwardMessage: forward_origin: date is not the source's date", true},
		{"fwd-nil-chat-other-sender", func(m *tg.Message) { m.Chat = nil }, func(m *tg.Message) { m.ForwardOrigin.SenderUser.ID = b68Bot + 1 }, "forwardMessage: forward_origin: sender_user is not the source's sender", true},
		{"fwd-group-other-sender", func(m *tg.Message) { m.Chat.Type = "group" }, func(m *tg.Message) { m.ForwardOrigin.SenderUser.ID = b68Bot + 1 }, "forwardMessage: forward_origin: sender_user is not the source's sender", true},
	} {
		t.Run(c.row, func(t *testing.T) {
			tag := "[b68:" + c.row + "] "
			src := b68Source("supergroup")
			if c.src != nil {
				c.src(src)
			}
			fwd := &tg.Message{MessageID: b68Reply, ForwardOrigin: b68Origin()}
			if c.fwd != nil {
				c.fwd(fwd)
			}
			_, rt := b68New(b68Chat, b68Admin, src, fake96Reply{msg: fwd})
			res, err := (&ForwardMessageStep{CheckOrigin: true}).Execute(context.Background(), rt)
			if assert.Error(t, err, tag+"error") {
				assert.EqualError(t, err, c.want, tag+"error_text")
				if c.noIDs {
					b68NoIDs(t, tag+"no_ids", err.Error(), append(b68IDs, b68Bot+1, b68Bot-1))
				}
			}
			assert.Equal(t, []CreatedMessage{{b68Chat, b68Reply}}, rt.CreatedMessages, tag+"tracked")
			if assert.NotNil(t, res, tag+"result") {
				assert.Equal(t, []int{b68Reply}, res.MessageIDs, tag+"message_ids")
				b68NoIDs(t, tag+"evidence_ids", fmt.Sprint(res.Evidence), append(b68IDs, b68Bot+1, b68Bot-1))
				// A failed check adds no origin_type: the live checker reads origin_type "user" as the check passed (A-C2-01).
				assert.NotContains(t, res.Evidence, "origin_type", tag+"no_origin_type")
			}
			assert.Same(t, src, rt.LastMessage, tag+"last_message")
		})
	}
}

// ==================== ReplyQuoteStep ====================

func b68QuoteReply() *tg.Message {
	return &tg.Message{MessageID: b68Reply, ReplyToMessage: &tg.Message{MessageID: b68Src},
		Quote: &tg.TextQuote{Text: "quote-target", Position: 43, IsManual: true}}
}

func b68QuoteStep() *ReplyQuoteStep { return &ReplyQuoteStep{Quote: "quote-target", Position: 43} }

func TestB68_Quote(t *testing.T) {
	t.Run("q-ok", func(t *testing.T) {
		f, rt := b68New(b68Chat, b68Admin, b68Source("supergroup"), fake96Reply{msg: b68QuoteReply()})
		src := rt.LastMessage
		res, err := b68QuoteStep().Execute(context.Background(), rt)
		require.NoError(t, err, "[b68:q-ok] error")
		require.Len(t, f.messages, 1, "[b68:q-ok] request")
		assert.Equal(t, fake96Message{b68Chat, "galigo-testbot: plain-text quote reply", SendOptions{
			ReplyParameters: &tg.ReplyParameters{MessageID: b68Src, Quote: "quote-target", QuotePosition: 43},
		}}, f.messages[0], "[b68:q-ok] request")
		require.NotNil(t, res, "[b68:q-ok] result")
		assert.Equal(t, "sendMessage (plain-text quote)", res.StepName, "[b68:q-ok] step_name")
		assert.Equal(t, "sendMessage", res.Method, "[b68:q-ok] method")
		assert.Equal(t, []int{b68Reply}, res.MessageIDs, "[b68:q-ok] message_ids")
		assert.Equal(t, []CreatedMessage{{b68Chat, b68Reply}}, rt.CreatedMessages, "[b68:q-ok] tracked")
		assert.Equal(t, map[string]any{"quote_matches": true, "position": 43, "is_manual": true}, res.Evidence, "[b68:q-ok] evidence")
		assert.Same(t, src, rt.LastMessage, "[b68:q-ok] last_message")
	})

	t.Run("q-no-source", func(t *testing.T) {
		f, rt := b68New(b68Chat, b68Admin, nil, fake96Reply{msg: b68QuoteReply()})
		_, err := b68QuoteStep().Execute(context.Background(), rt)
		assert.EqualError(t, err, "sendMessage (plain-text quote): no message to reply to", "[b68:q-no-source] error")
		assert.Empty(t, f.messages, "[b68:q-no-source] sends")
	})

	t.Run("q-send-error", func(t *testing.T) {
		_, rt := b68New(b68Chat, b68Admin, b68Source("supergroup"), fake96Reply{err: errB68})
		res, err := b68QuoteStep().Execute(context.Background(), rt)
		assert.ErrorIs(t, err, errB68, "[b68:q-send-error] error")
		if assert.NotNil(t, res, "[b68:q-send-error] result") {
			assert.Equal(t, "sendMessage (plain-text quote)", res.StepName, "[b68:q-send-error] step_name")
		}
		assert.Empty(t, rt.CreatedMessages, "[b68:q-send-error] tracked")
	})

	t.Run("q-nil-msg", func(t *testing.T) {
		_, rt := b68New(b68Chat, b68Admin, b68Source("supergroup"), fake96Reply{})
		res, err := b68QuoteStep().Execute(context.Background(), rt)
		assert.EqualError(t, err, "sendMessage (plain-text quote): no message in the reply", "[b68:q-nil-msg] error")
		assert.NotNil(t, res, "[b68:q-nil-msg] result")
		assert.Empty(t, rt.CreatedMessages, "[b68:q-nil-msg] tracked")
	})

	for _, c := range []struct {
		row   string
		reply func(*tg.Message)
		want  string
		noIDs bool
	}{
		{"q-no-reply-to", func(m *tg.Message) { m.ReplyToMessage = nil }, "sendMessage (plain-text quote): reply_to_message is not the source", false},
		{"q-wrong-reply-to", func(m *tg.Message) { m.ReplyToMessage.MessageID = 8 }, "sendMessage (plain-text quote): reply_to_message is not the source", false},
		{"q-nil-quote", func(m *tg.Message) { m.Quote = nil }, "sendMessage (plain-text quote): no quote", false},
		{"q-other-text", func(m *tg.Message) { m.Quote.Text = b68ServerQuote }, "sendMessage (plain-text quote): quote text differs from the sent quote", true},
		{"q-other-position", func(m *tg.Message) { m.Quote.Position = 44 }, "sendMessage (plain-text quote): quote position 44, want 43", false},
		{"q-not-manual", func(m *tg.Message) { m.Quote.IsManual = false }, "sendMessage (plain-text quote): quote is_manual is false", false},
		{"q-lower-reply-to", func(m *tg.Message) { m.ReplyToMessage.MessageID = 6 }, "sendMessage (plain-text quote): reply_to_message is not the source", false},
		{"q-lower-position", func(m *tg.Message) { m.Quote.Position = 42 }, "sendMessage (plain-text quote): quote position 42, want 43", false},
	} {
		t.Run(c.row, func(t *testing.T) {
			tag := "[b68:" + c.row + "] "
			reply := b68QuoteReply()
			c.reply(reply)
			_, rt := b68New(b68Chat, b68Admin, b68Source("supergroup"), fake96Reply{msg: reply})
			src := rt.LastMessage
			res, err := b68QuoteStep().Execute(context.Background(), rt)
			if assert.Error(t, err, tag+"error") {
				assert.EqualError(t, err, c.want, tag+"error_text")
				if c.noIDs {
					b68NoIDs(t, tag+"no_ids", err.Error(), b68IDs)
				}
			}
			assert.Equal(t, []CreatedMessage{{b68Chat, b68Reply}}, rt.CreatedMessages, tag+"tracked")
			if assert.NotNil(t, res, tag+"result") {
				assert.Equal(t, []int{b68Reply}, res.MessageIDs, tag+"message_ids")
				b68NoIDs(t, tag+"evidence_ids", fmt.Sprint(res.Evidence), append(b68IDs, b68Bot+1, b68Bot-1))
				// A failed check adds no evidence: the live checker reads it as the checks passed (A-C3-01).
				assert.Nil(t, res.Evidence, tag+"no_evidence")
			}
			assert.Same(t, src, rt.LastMessage, tag+"last_message")
		})
	}
}

// ==================== ExternalReplyStep ====================

func b68ExternalReply() *tg.Message {
	return &tg.Message{MessageID: b68Reply, ExternalReply: &tg.ExternalReplyInfo{
		Origin: *b68Origin(), Chat: &tg.Chat{ID: b68Chat, Type: "supergroup"}, MessageID: b68Src}}
}

func TestB68_External(t *testing.T) {
	t.Run("x-ok", func(t *testing.T) {
		f, rt := b68New(b68Chat, b68Admin, b68Source("supergroup"), fake96Reply{msg: b68ExternalReply()})
		src := rt.LastMessage
		res, err := (&ExternalReplyStep{}).Execute(context.Background(), rt)
		require.NoError(t, err, "[b68:x-ok] error")
		require.Len(t, f.messages, 1, "[b68:x-ok] request")
		assert.Equal(t, fake96Message{b68Admin, "galigo-testbot: external reply", SendOptions{
			ReplyParameters: &tg.ReplyParameters{ChatID: b68Chat, MessageID: b68Src},
		}}, f.messages[0], "[b68:x-ok] request")
		require.NotNil(t, res, "[b68:x-ok] result")
		assert.Equal(t, "sendMessage (external reply)", res.StepName, "[b68:x-ok] step_name")
		assert.Equal(t, "sendMessage", res.Method, "[b68:x-ok] method")
		assert.Equal(t, []int{b68Reply}, res.MessageIDs, "[b68:x-ok] message_ids")
		assert.Equal(t, []CreatedMessage{{b68Admin, b68Reply}}, rt.CreatedMessages, "[b68:x-ok] tracked")
		assert.Equal(t, map[string]any{"origin_type": "user", "reply_chat_set": true, "reply_message_id_set": true},
			res.Evidence, "[b68:x-ok] evidence")
		assert.Same(t, src, rt.LastMessage, "[b68:x-ok] last_message")
	})

	// A group source, or one with no chat, whose reply carries a chat and a message id: compared like a supergroup's,
	// so the flags are true (PLAN §18).
	for _, c := range []struct{ row, chatType string }{{"x-group-chat-set", "group"}, {"x-nil-chat-chat-set", ""}} {
		t.Run(c.row, func(t *testing.T) {
			tag := "[b68:" + c.row + "] "
			_, rt := b68New(b68Chat, b68Admin, b68Source(c.chatType), fake96Reply{msg: b68ExternalReply()})
			res, err := (&ExternalReplyStep{}).Execute(context.Background(), rt)
			require.NoError(t, err, tag+"error")
			require.NotNil(t, res, tag+"result")
			assert.Equal(t, map[string]any{"origin_type": "user", "reply_chat_set": true, "reply_message_id_set": true},
				res.Evidence, tag+"evidence")
		})
	}

	for _, c := range []struct {
		row      string
		chatType string
	}{{"x-ok-group", "group"}, {"x-ok-nil-chat", ""}} {
		t.Run(c.row, func(t *testing.T) {
			tag := "[b68:" + c.row + "] "
			reply := b68ExternalReply()
			reply.ExternalReply.Chat, reply.ExternalReply.MessageID = nil, 0
			_, rt := b68New(b68Chat, b68Admin, b68Source(c.chatType), fake96Reply{msg: reply})
			res, err := (&ExternalReplyStep{}).Execute(context.Background(), rt)
			require.NoError(t, err, tag+"error")
			require.NotNil(t, res, tag+"result")
			assert.Equal(t, map[string]any{"origin_type": "user", "reply_chat_set": false, "reply_message_id_set": false},
				res.Evidence, tag+"evidence")
		})
	}

	// A group source whose reply has a chat and no message id: the two flags are two facts (A-T3-03).
	t.Run("x-group-chat-only", func(t *testing.T) {
		reply := b68ExternalReply()
		reply.ExternalReply.MessageID = 0
		_, rt := b68New(b68Chat, b68Admin, b68Source("group"), fake96Reply{msg: reply})
		res, err := (&ExternalReplyStep{}).Execute(context.Background(), rt)
		require.NoError(t, err, "[b68:x-group-chat-only] error")
		require.NotNil(t, res, "[b68:x-group-chat-only] result")
		assert.Equal(t, map[string]any{"origin_type": "user", "reply_chat_set": true, "reply_message_id_set": false},
			res.Evidence, "[b68:x-group-chat-only] evidence")
	})

	for _, c := range []struct {
		row   string
		chat  int64
		admin int64
		src   *tg.Message
		skip  string // the exact skip reason, or "" for an error
		want  string
	}{
		{"x-no-source", b68Chat, b68Admin, nil, "", "sendMessage (external reply): no message to reply to"},
		{"x-no-source-admin-zero", b68Chat, 0, nil, "", "sendMessage (external reply): no message to reply to"},
		{"x-admin-zero", b68Chat, 0, b68Source("supergroup"), "", "sendMessage (external reply): no valid admin user (TESTBOT_ADMINS) for the private chat"},
		{"x-admin-negative", b68Chat, -b68Admin, b68Source("supergroup"), "", "sendMessage (external reply): no valid admin user (TESTBOT_ADMINS) for the private chat"},
		{"x-admin-zero-private", b68Private, 0, b68Source("private"), "", "sendMessage (external reply): no valid admin user (TESTBOT_ADMINS) for the private chat"},
		{"x-private-other", b68Private, b68Admin, b68Source("supergroup"), b68PrivateReason, ""},
		{"x-private-self", b68Admin, b68Admin, b68Source("private"), b68PrivateReason, ""},
		{"x-channel", b68Chat, b68Admin, b68Source("channel"), b68ChannelReason, ""},
	} {
		t.Run(c.row, func(t *testing.T) {
			tag := "[b68:" + c.row + "] "
			f, rt := b68New(c.chat, c.admin, c.src, fake96Reply{msg: b68ExternalReply()})
			_, err := (&ExternalReplyStep{}).Execute(context.Background(), rt)
			var skip SkipError
			if c.skip != "" {
				if assert.True(t, errors.As(err, &skip), tag+"skip") {
					assert.Equal(t, c.skip, skip.Reason, tag+"reason")
				}
			} else if assert.Error(t, err, tag+"error") {
				assert.False(t, errors.As(err, &skip), tag+"not_skip")
				assert.EqualError(t, err, c.want, tag+"error_text")
				b68NoIDs(t, tag+"no_ids", err.Error(), b68IDs)
			}
			assert.Empty(t, f.messages, tag+"sends")
		})
	}

	t.Run("x-send-error", func(t *testing.T) {
		_, rt := b68New(b68Chat, b68Admin, b68Source("supergroup"), fake96Reply{err: errB68})
		res, err := (&ExternalReplyStep{}).Execute(context.Background(), rt)
		assert.ErrorIs(t, err, errB68, "[b68:x-send-error] error")
		if assert.NotNil(t, res, "[b68:x-send-error] result") {
			assert.Equal(t, "sendMessage (external reply)", res.StepName, "[b68:x-send-error] step_name")
		}
		assert.Empty(t, rt.CreatedMessages, "[b68:x-send-error] tracked")
	})

	t.Run("x-nil-msg", func(t *testing.T) {
		_, rt := b68New(b68Chat, b68Admin, b68Source("supergroup"), fake96Reply{})
		res, err := (&ExternalReplyStep{}).Execute(context.Background(), rt)
		assert.EqualError(t, err, "sendMessage (external reply): no message in the reply", "[b68:x-nil-msg] error")
		assert.NotNil(t, res, "[b68:x-nil-msg] result")
		assert.Empty(t, rt.CreatedMessages, "[b68:x-nil-msg] tracked")
	})

	const x = "sendMessage (external reply): "
	for _, c := range []struct {
		row   string
		src   func(*tg.Message)
		reply func(*tg.Message)
		want  string
		noIDs bool
	}{
		{"x-no-from", func(m *tg.Message) { m.From = nil }, nil, x + "external_reply origin: the source message has no from", false},
		{"x-nil-external", nil, func(m *tg.Message) { m.ExternalReply = nil }, x + "no external_reply", false},
		{"x-type-chat", nil, func(m *tg.Message) { m.ExternalReply.Origin.Type = "chat" }, x + `external_reply origin: type "chat", want "user"`, false},
		{"x-nil-sender", nil, func(m *tg.Message) { m.ExternalReply.Origin.SenderUser = nil }, x + "external_reply origin: sender_user is missing", false},
		{"x-other-sender", nil, func(m *tg.Message) { m.ExternalReply.Origin.SenderUser.ID = b68Bot + 1 }, x + "external_reply origin: sender_user is not the source's sender", true},
		{"x-other-date", nil, func(m *tg.Message) { m.ExternalReply.Origin.Date = b68Date + 1 }, x + "external_reply origin: date is not the source's date", true},
		{"x-reply-to-set", nil, func(m *tg.Message) { m.ReplyToMessage = &tg.Message{MessageID: b68Src} }, x + "reply_to_message is set; want an external reply", false},
		{"x-sg-chat-nil", nil, func(m *tg.Message) { m.ExternalReply.Chat = nil }, x + "external_reply chat is not the source chat", false},
		{"x-sg-other-chat", nil, func(m *tg.Message) { m.ExternalReply.Chat.ID = b68Chat - 1 }, x + "external_reply chat is not the source chat", false},
		{"x-sg-msgid-zero", nil, func(m *tg.Message) { m.ExternalReply.MessageID = 0 }, x + "external_reply message_id is not the source message", false},
		{"x-sg-other-msgid", nil, func(m *tg.Message) { m.ExternalReply.MessageID = 8 }, x + "external_reply message_id is not the source message", false},
		{"x-group-other-chat", func(m *tg.Message) { m.Chat.Type = "group" }, func(m *tg.Message) { m.ExternalReply.Chat.ID = b68Chat - 1 }, x + "external_reply chat is not the source chat", false},
		{"x-group-other-msgid", func(m *tg.Message) { m.Chat.Type = "group" }, func(m *tg.Message) { m.ExternalReply.MessageID = 8 }, x + "external_reply message_id is not the source message", false},
		{"x-nil-chat-other-chat", func(m *tg.Message) { m.Chat = nil }, func(m *tg.Message) { m.ExternalReply.Chat.ID = b68Chat - 1 }, x + "external_reply chat is not the source chat", false},
		{"x-nil-chat-other-msgid", func(m *tg.Message) { m.Chat = nil }, func(m *tg.Message) { m.ExternalReply.MessageID = 8 }, x + "external_reply message_id is not the source message", false},
		{"x-group-other-sender", func(m *tg.Message) { m.Chat.Type = "group" }, func(m *tg.Message) { m.ExternalReply.Origin.SenderUser.ID = b68Bot + 1 }, x + "external_reply origin: sender_user is not the source's sender", true},
		{"x-nil-chat-other-sender", func(m *tg.Message) { m.Chat = nil }, func(m *tg.Message) { m.ExternalReply.Origin.SenderUser.ID = b68Bot + 1 }, x + "external_reply origin: sender_user is not the source's sender", true},
		{"x-sg-higher-chat", nil, func(m *tg.Message) { m.ExternalReply.Chat.ID = b68Chat + 1 }, x + "external_reply chat is not the source chat", false},
		{"x-sg-lower-msgid", nil, func(m *tg.Message) { m.ExternalReply.MessageID = 6 }, x + "external_reply message_id is not the source message", false},
	} {
		t.Run(c.row, func(t *testing.T) {
			tag := "[b68:" + c.row + "] "
			src := b68Source("supergroup")
			if c.src != nil {
				c.src(src)
			}
			reply := b68ExternalReply()
			if c.reply != nil {
				c.reply(reply)
			}
			_, rt := b68New(b68Chat, b68Admin, src, fake96Reply{msg: reply})
			res, err := (&ExternalReplyStep{}).Execute(context.Background(), rt)
			if assert.Error(t, err, tag+"error") {
				assert.EqualError(t, err, c.want, tag+"error_text")
				if c.noIDs {
					b68NoIDs(t, tag+"no_ids", err.Error(), append(b68IDs, b68Bot+1, b68Bot-1))
				}
			}
			assert.Equal(t, []CreatedMessage{{b68Admin, b68Reply}}, rt.CreatedMessages, tag+"tracked")
			if assert.NotNil(t, res, tag+"result") {
				assert.Equal(t, []int{b68Reply}, res.MessageIDs, tag+"message_ids")
				b68NoIDs(t, tag+"evidence_ids", fmt.Sprint(res.Evidence), append(b68IDs, b68Bot+1, b68Bot-1))
				// A failed check adds no evidence: the live checker reads it as the checks passed (A-C3-01).
				assert.Nil(t, res.Evidence, tag+"no_evidence")
			}
			assert.Same(t, src, rt.LastMessage, tag+"last_message")
		})
	}
}

// ==================== Privacy (E-0181, PLAN AC5) ====================

func TestB68_Privacy(t *testing.T) {
	// p-ok-evidence: the new evidence keys of the three ok paths are present and print no id.
	t.Run("p-ok-evidence", func(t *testing.T) {
		_, rt := b68New(b68Chat, b68Admin, b68Source("supergroup"), fake96Reply{msg: &tg.Message{MessageID: b68Reply, ForwardOrigin: b68Origin()}})
		fres, ferr := (&ForwardMessageStep{CheckOrigin: true}).Execute(context.Background(), rt)
		_, rt2 := b68New(b68Chat, b68Admin, b68Source("supergroup"), fake96Reply{msg: b68QuoteReply()})
		qres, qerr := b68QuoteStep().Execute(context.Background(), rt2)
		_, rt3 := b68New(b68Chat, b68Admin, b68Source("supergroup"), fake96Reply{msg: b68ExternalReply()})
		xres, xerr := (&ExternalReplyStep{}).Execute(context.Background(), rt3)
		require.NoError(t, errors.Join(ferr, qerr, xerr), "[b68:p-ok-evidence] error")
		for _, c := range []struct {
			res  *StepResult
			keys []string
		}{
			{fres, []string{"origin_type"}},
			{qres, []string{"quote_matches", "position", "is_manual"}},
			{xres, []string{"origin_type", "reply_chat_set", "reply_message_id_set"}},
		} {
			require.NotNil(t, c.res, "[b68:p-ok-evidence] result")
			for _, k := range c.keys {
				v, ok := b68Ev(c.res)[k]
				if assert.True(t, ok, "[b68:p-ok-evidence] present") {
					b68NoIDs(t, "[b68:p-ok-evidence] no_ids", fmt.Sprint(v), b68IDs)
				}
			}
		}
	})

	// p-bot-one: the sender id is 1, and the date differs; no error prints a whole "1".
	t.Run("p-bot-one", func(t *testing.T) {
		for _, run := range []func(src *tg.Message) error{
			func(src *tg.Message) error {
				o := b68Origin()
				o.SenderUser.ID, o.Date = 1, b68Date+1
				_, rt := b68New(b68Chat, b68Admin, src, fake96Reply{msg: &tg.Message{MessageID: b68Reply, ForwardOrigin: o}})
				_, err := (&ForwardMessageStep{CheckOrigin: true}).Execute(context.Background(), rt)
				return err
			},
			func(src *tg.Message) error {
				reply := b68ExternalReply()
				reply.ExternalReply.Origin.SenderUser.ID, reply.ExternalReply.Origin.Date = 1, b68Date+1
				_, rt := b68New(b68Chat, b68Admin, src, fake96Reply{msg: reply})
				_, err := (&ExternalReplyStep{}).Execute(context.Background(), rt)
				return err
			},
		} {
			src := b68Source("supergroup")
			src.From.ID = 1
			err := run(src)
			if assert.Error(t, err, "[b68:p-bot-one] error") {
				b68NoIDs(t, "[b68:p-bot-one] no_ids", err.Error(), []int64{1})
			}
		}
	})

	// p-equal-ids: the admin is the source's sender (E-0181: a private chat id is a user id); the sender differs.
	t.Run("p-equal-ids", func(t *testing.T) {
		reply := b68ExternalReply()
		reply.ExternalReply.Origin.SenderUser.ID = b68Bot + 1
		_, rt := b68New(b68Chat, b68Bot, b68Source("supergroup"), fake96Reply{msg: reply})
		_, err := (&ExternalReplyStep{}).Execute(context.Background(), rt)
		if assert.Error(t, err, "[b68:p-equal-ids] error") {
			b68NoIDs(t, "[b68:p-equal-ids] no_ids", err.Error(), []int64{b68Bot, b68Bot + 1})
		}
	})
}
