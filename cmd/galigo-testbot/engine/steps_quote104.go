package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/prilive-com/galigo/tg"
)

// ReplyRichQuoteStep (Bot API 10.4) replies to rt.LastMessage, which must be a rich message, with
// ReplyParameters.QuoteRichTexts = Texts and QuotePosition = Position. It never sets rt.LastMessage, so every row
// quotes the same source. A returned message is tracked before any check.
//
// Without WantError the reply must point to the source and its Quote must hold the same RichTexts as Go values (so a
// kind that decodes as RichTextUnknown fails), the sent position and IsManual true. The evidence and the errors hold
// counts, never the server's quote (B-124). With WantError the call must return
// no message and a 400 *tg.APIError whose description contains WantError.
type ReplyRichQuoteStep struct {
	Label     string
	Texts     []tg.RichText
	Position  int
	WantError string
}

func (s *ReplyRichQuoteStep) Name() string { return "sendMessage (rich quote " + s.Label + ")" }

func (s *ReplyRichQuoteStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	src := rt.LastMessage
	if src == nil || src.RichMessage == nil {
		return nil, errors.New("sendMessage (rich quote): the last message is not a rich message")
	}
	msg, err := rt.Sender.SendMessage(ctx, rt.ChatID, "galigo 10.4 rich quote "+s.Label,
		WithReplyParameters(&tg.ReplyParameters{MessageID: src.MessageID, QuoteRichTexts: s.Texts, QuotePosition: s.Position}))
	res := &StepResult{StepName: s.Name(), Method: "sendMessage"}
	if msg != nil {
		rt.TrackMessage(rt.ChatID, msg.MessageID)
		res.MessageIDs = []int{msg.MessageID}
	}
	if s.WantError != "" {
		if err == nil {
			return res, fmt.Errorf("sendMessage: the server took the quote; want no message and a 400 error containing %q", s.WantError)
		}
		if msg != nil {
			return res, fmt.Errorf("sendMessage: a message came with the error; want no message and a 400 error containing %q: %w", s.WantError, err)
		}
		var apiErr *tg.APIError
		if !errors.As(err, &apiErr) || apiErr.Code != 400 || !strings.Contains(apiErr.Description, s.WantError) {
			return res, fmt.Errorf("sendMessage: want a 400 error containing %q, got: %w", s.WantError, err)
		}
		res.Evidence = map[string]any{"label": s.Label, "error_code": apiErr.Code, "description": apiErr.Description}
		return res, nil
	}
	if err != nil {
		return res, fmt.Errorf("sendMessage: %w", err)
	}
	if msg == nil {
		return res, errors.New("sendMessage: no message in the reply")
	}
	if msg.ReplyToMessage == nil || msg.ReplyToMessage.MessageID != src.MessageID {
		return res, fmt.Errorf("sendMessage: the reply does not point to message %d", src.MessageID)
	}
	q := msg.Quote
	if q == nil {
		return res, errors.New("sendMessage: the reply has no quote")
	}
	// The evidence and the error hold counts and an index, never the server's quote: it can hold a user (B-124).
	res.Evidence = map[string]any{"label": s.Label, "quote_text_count": len(q.RichTexts), "position": q.Position, "is_manual": q.IsManual}
	if !reflect.DeepEqual(q.RichTexts, s.Texts) {
		i := min(len(q.RichTexts), len(s.Texts)) // the first index where the texts differ, else the shorter length
		for j := range i {
			if !reflect.DeepEqual(q.RichTexts[j], s.Texts[j]) {
				i = j
				break
			}
		}
		return res, fmt.Errorf("sendMessage: quote rich_texts differ from the sent value at index %d (%d texts, want %d)", i, len(q.RichTexts), len(s.Texts))
	}
	if q.Position != s.Position {
		return res, fmt.Errorf("sendMessage: quote position %d, want %d", q.Position, s.Position)
	}
	if !q.IsManual {
		return res, errors.New("sendMessage: quote is_manual is false")
	}
	return res, nil
}
