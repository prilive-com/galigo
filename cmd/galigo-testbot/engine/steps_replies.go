package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/prilive-com/galigo/tg"
)

// channelSkipReason is the skip reason of the forward origin check and the external reply when the source chat is a
// channel: their checks expect a user origin, and a channel message has no sender (B-68).
const channelSkipReason = "the source chat is a channel; this step checks user origins only"

// checkUserOrigin checks that o is the origin of src as a user's message: type "user", the source's sender and date.
// Its errors name the field, never a value: the ids are user ids (B-68 AC5).
func checkUserOrigin(o *tg.MessageOrigin, src *tg.Message) error {
	switch {
	case src.From == nil:
		return errors.New("the source message has no from")
	case o.Type != "user":
		return fmt.Errorf("type %q, want \"user\"", o.Type)
	case o.SenderUser == nil:
		return errors.New("sender_user is missing")
	case o.SenderUser.ID != src.From.ID:
		return errors.New("sender_user is not the source's sender")
	case o.Date != src.Date:
		return errors.New("date is not the source's date")
	}
	return nil
}

// ReplyQuoteStep replies to rt.LastMessage in the same chat with ReplyParameters.Quote = Quote at QuotePosition =
// Position (UTF-16 code units). The reply must point to the source and carry the quote as sent, with is_manual true.
// A returned message is tracked before any check, and the result is returned with every error. It never sets
// rt.LastMessage. The evidence and the errors never hold the server's quote text (B-124).
type ReplyQuoteStep struct {
	Quote    string
	Position int
}

func (s *ReplyQuoteStep) Name() string { return "sendMessage (plain-text quote)" }

func (s *ReplyQuoteStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	const p = "sendMessage (plain-text quote): "
	src := rt.LastMessage
	if src == nil {
		return nil, errors.New(p + "no message to reply to")
	}
	msg, err := rt.Sender.SendMessage(ctx, rt.ChatID, "galigo-testbot: plain-text quote reply",
		WithReplyParameters(&tg.ReplyParameters{MessageID: src.MessageID, Quote: s.Quote, QuotePosition: s.Position}))
	res := &StepResult{StepName: s.Name(), Method: "sendMessage"}
	if msg != nil {
		rt.TrackMessage(rt.ChatID, msg.MessageID)
		res.MessageIDs = []int{msg.MessageID}
	}
	if err != nil {
		return res, fmt.Errorf(p+"%w", err)
	}
	switch {
	case msg == nil:
		return res, errors.New(p + "no message in the reply")
	case msg.ReplyToMessage == nil || msg.ReplyToMessage.MessageID != src.MessageID:
		return res, errors.New(p + "reply_to_message is not the source")
	case msg.Quote == nil:
		return res, errors.New(p + "no quote")
	case msg.Quote.Text != s.Quote:
		return res, errors.New(p + "quote text differs from the sent quote")
	case msg.Quote.Position != s.Position:
		return res, fmt.Errorf(p+"quote position %d, want %d", msg.Quote.Position, s.Position)
	case !msg.Quote.IsManual:
		return res, errors.New(p + "quote is_manual is false")
	}
	res.Evidence = map[string]any{"quote_matches": true, "position": msg.Quote.Position, "is_manual": true}
	return res, nil
}

// ExternalReplyStep replies, in the first admin's private chat, to rt.LastMessage in the run's chat (an external
// reply: ReplyParameters.ChatID = the run's chat). The reply must carry external_reply with the source's user origin and
// no reply_to_message. Telegram sends external_reply.chat and message_id only when the original chat is a supergroup or
// a channel: for a supergroup source both must be present; when present (any source) they must be the source's. A
// private run chat and a channel source skip before the send. A returned message is tracked (in the admin chat) before
// any check, and the result is returned with every error. It never sets rt.LastMessage. The errors and the evidence
// hold no id (B-68 AC5).
type ExternalReplyStep struct{}

func (s *ExternalReplyStep) Name() string { return "sendMessage (external reply)" }

func (s *ExternalReplyStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	const p = "sendMessage (external reply): "
	src := rt.LastMessage
	switch {
	case src == nil:
		return nil, errors.New(p + "no message to reply to")
	case rt.AdminUserID <= 0:
		return nil, errors.New(p + "no valid admin user (TESTBOT_ADMINS) for the private chat")
	case rt.ChatID > 0:
		return nil, Skip("the run's chat is a private chat; an external reply needs a group source")
	case src.Chat != nil && src.Chat.Type == "channel":
		return nil, Skip(channelSkipReason)
	}
	msg, err := rt.Sender.SendMessage(ctx, rt.AdminUserID, "galigo-testbot: external reply",
		WithReplyParameters(&tg.ReplyParameters{ChatID: rt.ChatID, MessageID: src.MessageID}))
	res := &StepResult{StepName: s.Name(), Method: "sendMessage"}
	if msg != nil {
		rt.TrackMessage(rt.AdminUserID, msg.MessageID)
		res.MessageIDs = []int{msg.MessageID}
	}
	if err != nil {
		return res, fmt.Errorf(p+"%w", err)
	}
	if msg == nil {
		return res, errors.New(p + "no message in the reply")
	}
	x := msg.ExternalReply
	if x == nil {
		return res, errors.New(p + "no external_reply")
	}
	if err := checkUserOrigin(&x.Origin, src); err != nil {
		return res, fmt.Errorf(p+"external_reply origin: %w", err)
	}
	if msg.ReplyToMessage != nil {
		return res, errors.New(p + "reply_to_message is set; want an external reply")
	}
	supergroup := src.Chat != nil && src.Chat.Type == "supergroup"
	if (supergroup || x.Chat != nil) && (x.Chat == nil || x.Chat.ID != rt.ChatID) {
		return res, errors.New(p + "external_reply chat is not the source chat")
	}
	if (supergroup || x.MessageID != 0) && x.MessageID != src.MessageID {
		return res, errors.New(p + "external_reply message_id is not the source message")
	}
	res.Evidence = map[string]any{"origin_type": x.Origin.Type, "reply_chat_set": x.Chat != nil,
		"reply_message_id_set": x.MessageID != 0}
	return res, nil
}
