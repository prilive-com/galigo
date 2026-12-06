package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/prilive-com/galigo/sender"
	"github.com/prilive-com/galigo/tg"
)

// GetMeStep verifies bot identity.
type GetMeStep struct{}

func (s *GetMeStep) Name() string { return "getMe" }

func (s *GetMeStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	user, err := rt.Sender.GetMe(ctx)
	if err != nil {
		return nil, err
	}

	if !user.IsBot {
		return nil, fmt.Errorf("expected bot, got user")
	}

	return &StepResult{
		Method: "getMe",
		Evidence: map[string]any{
			"username":   user.Username,
			"id":         user.ID,
			"first_name": user.FirstName,
		},
	}, nil
}

// SendMessageStep sends a text message.
type SendMessageStep struct {
	Text string
}

func (s *SendMessageStep) Name() string { return "sendMessage" }

func (s *SendMessageStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	msg, err := rt.Sender.SendMessage(ctx, rt.ChatID, s.Text)
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg
	rt.TrackMessage(rt.ChatID, msg.MessageID)

	return &StepResult{
		Method:     "sendMessage",
		MessageIDs: []int{msg.MessageID},
		Evidence: map[string]any{
			"message_id": msg.MessageID,
			"text":       s.Text,
		},
	}, nil
}

// SendFormattedMessageStep sends a text message with ParseMode.
// This validates that named string types (tg.ParseMode) serialize correctly.
// See: https://github.com/prilive-com/galigo/issues/5
type SendFormattedMessageStep struct {
	Text      string
	ParseMode string // "Markdown", "MarkdownV2", "HTML"
}

func (s *SendFormattedMessageStep) Name() string { return "sendMessage" }

func (s *SendFormattedMessageStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	msg, err := rt.Sender.SendMessage(ctx, rt.ChatID, s.Text, WithParseMode(s.ParseMode))
	if err != nil {
		return nil, fmt.Errorf("sendMessage with ParseMode %q: %w", s.ParseMode, err)
	}

	rt.LastMessage = msg
	rt.TrackMessage(rt.ChatID, msg.MessageID)

	return &StepResult{
		Method:     "sendMessage",
		MessageIDs: []int{msg.MessageID},
		Evidence: map[string]any{
			"message_id": msg.MessageID,
			"text":       s.Text,
			"parse_mode": s.ParseMode,
		},
	}, nil
}

// SendMessageWithLinkPreviewStep sends a message with LinkPreviewOptions.
// This validates that link_preview_options serializes correctly and is accepted by Telegram.
// NOTE: We do NOT assert on preview rendering (whether it shows up, size, position) since
// link_preview_options are rendering hints that Telegram may ignore.
// See: https://github.com/prilive-com/galigo/issues/6
type SendMessageWithLinkPreviewStep struct {
	Text               string
	LinkPreviewOptions *tg.LinkPreviewOptions
}

func (s *SendMessageWithLinkPreviewStep) Name() string { return "sendMessage (link_preview_options)" }

func (s *SendMessageWithLinkPreviewStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	msg, err := rt.Sender.SendMessage(ctx, rt.ChatID, s.Text, WithLinkPreviewOptions(s.LinkPreviewOptions))
	if err != nil {
		return nil, fmt.Errorf("sendMessage with LinkPreviewOptions: %w", err)
	}

	rt.LastMessage = msg
	rt.TrackMessage(rt.ChatID, msg.MessageID)

	return &StepResult{
		Method:     "sendMessage",
		MessageIDs: []int{msg.MessageID},
		Evidence: map[string]any{
			"message_id":           msg.MessageID,
			"text":                 s.Text,
			"link_preview_options": s.LinkPreviewOptions,
		},
	}, nil
}

// SendPhotoWithParseModeStep tests ParseMode in multipart requests.
// This catches the named-string-type serialization bug in BuildMultipartRequest.
// Uses tg.ParseMode for compile-time safety.
// See: https://github.com/prilive-com/galigo/issues/5
type SendPhotoWithParseModeStep struct {
	Photo     MediaInput // Required: pass via MediaFromBytes(fixtures.PhotoBytes(), ...)
	Caption   string
	ParseMode tg.ParseMode // Use actual type for compile-time safety
}

func (s *SendPhotoWithParseModeStep) Name() string { return "sendPhoto" }

func (s *SendPhotoWithParseModeStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	msg, err := rt.Sender.SendPhoto(ctx, rt.ChatID, s.Photo,
		WithCaption(s.Caption),
		WithParseMode(string(s.ParseMode)),
	)
	if err != nil {
		return nil, fmt.Errorf("sendPhoto with ParseMode %q: %w", s.ParseMode, err)
	}

	// Track first, so a failed check below still leaves the photo to the cleanup (B-30)
	rt.LastMessage = msg
	rt.TrackMessage(rt.ChatID, msg.MessageID)

	// Verify formatting was applied (caption entities exist)
	if len(msg.CaptionEntities) == 0 {
		return &StepResult{StepName: s.Name(), Method: "sendPhoto", MessageIDs: []int{msg.MessageID}},
			fmt.Errorf("sendPhoto: ParseMode %q accepted but no caption entities returned", s.ParseMode)
	}

	// Capture file_id for reuse
	var fileID string
	if len(msg.Photo) > 0 {
		fileID = msg.Photo[len(msg.Photo)-1].FileID
		rt.CapturedFileIDs["photo"] = fileID
	}

	return &StepResult{
		Method:     "sendPhoto",
		MessageIDs: []int{msg.MessageID},
		FileIDs:    []string{fileID},
		Evidence: map[string]any{
			"message_id":           msg.MessageID,
			"caption":              s.Caption,
			"parse_mode":           s.ParseMode,
			"caption_entity_count": len(msg.CaptionEntities),
			"file_id":              fileID,
		},
	}, nil
}

// EditMessageTextStep edits the last message's text.
type EditMessageTextStep struct {
	Text string
}

func (s *EditMessageTextStep) Name() string { return "editMessageText" }

func (s *EditMessageTextStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	if rt.LastMessage == nil {
		return nil, fmt.Errorf("no message to edit")
	}

	msg, err := rt.Sender.EditMessageText(ctx, rt.ChatID, rt.LastMessage.MessageID, s.Text)
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg

	return &StepResult{
		Method: "editMessageText",
		Evidence: map[string]any{
			"message_id": msg.MessageID,
			"new_text":   s.Text,
		},
	}, nil
}

// DeleteLastMessageStep deletes the last sent message.
type DeleteLastMessageStep struct{}

func (s *DeleteLastMessageStep) Name() string { return "deleteMessage" }

func (s *DeleteLastMessageStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	if rt.LastMessage == nil {
		return nil, fmt.Errorf("no message to delete")
	}

	err := rt.Sender.DeleteMessage(ctx, rt.ChatID, rt.LastMessage.MessageID)
	if err != nil {
		return nil, err
	}

	// Remove from tracked messages since we deleted it
	for i, cm := range rt.CreatedMessages {
		if cm.MessageID == rt.LastMessage.MessageID && cm.ChatID == rt.ChatID {
			rt.CreatedMessages = append(rt.CreatedMessages[:i], rt.CreatedMessages[i+1:]...)
			break
		}
	}

	msgID := rt.LastMessage.MessageID
	rt.LastMessage = nil

	return &StepResult{
		Method: "deleteMessage",
		Evidence: map[string]any{
			"deleted_message_id": msgID,
		},
	}, nil
}

// ForwardMessageStep forwards rt.LastMessage from the run's chat to ToChatID (0 = the run's chat). With CheckOrigin
// (B-68) a channel source skips before the forward, and after the forward is tracked the step checks that its
// forward_origin is the source's user origin (type "user", the source's sender and date); a failed check returns the
// result with the error and no origin_type, and a passed check adds origin_type to the evidence. It never sets
// rt.LastMessage.
type ForwardMessageStep struct {
	ToChatID    int64 // If 0, uses rt.ChatID
	CheckOrigin bool
}

func (s *ForwardMessageStep) Name() string { return "forwardMessage" }

func (s *ForwardMessageStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	if rt.LastMessage == nil {
		return nil, fmt.Errorf("no message to forward")
	}
	src := rt.LastMessage
	if s.CheckOrigin && src.Chat != nil && src.Chat.Type == "channel" {
		return nil, Skip(channelSkipReason)
	}

	toChatID := s.ToChatID
	if toChatID == 0 {
		toChatID = rt.ChatID
	}

	msg, err := rt.Sender.ForwardMessage(ctx, toChatID, rt.ChatID, src.MessageID)
	if err != nil {
		return nil, err
	}

	rt.TrackMessage(toChatID, msg.MessageID)

	evidence := map[string]any{
		"original_message_id":  src.MessageID,
		"forwarded_message_id": msg.MessageID,
		"to_chat_id":           ChatRef(toChatID),
	}
	res := &StepResult{Method: "forwardMessage", MessageIDs: []int{msg.MessageID}, Evidence: evidence}
	if !s.CheckOrigin {
		return res, nil
	}
	if msg.ForwardOrigin == nil {
		return res, errors.New("forwardMessage: no forward_origin")
	}
	if err := checkUserOrigin(msg.ForwardOrigin, src); err != nil {
		return res, fmt.Errorf("forwardMessage: forward_origin: %w", err)
	}
	evidence["origin_type"] = msg.ForwardOrigin.Type
	return res, nil
}

// CopyMessageStep copies the last message.
type CopyMessageStep struct {
	ToChatID int64 // If 0, uses rt.ChatID
}

func (s *CopyMessageStep) Name() string { return "copyMessage" }

func (s *CopyMessageStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	if rt.LastMessage == nil {
		return nil, fmt.Errorf("no message to copy")
	}

	toChatID := s.ToChatID
	if toChatID == 0 {
		toChatID = rt.ChatID
	}

	msgID, err := rt.Sender.CopyMessage(ctx, toChatID, rt.ChatID, rt.LastMessage.MessageID)
	if err != nil {
		return nil, err
	}

	rt.LastMessageID = msgID
	rt.TrackMessage(toChatID, msgID.MessageID)

	return &StepResult{
		Method:     "copyMessage",
		MessageIDs: []int{msgID.MessageID},
		Evidence: map[string]any{
			"original_message_id": rt.LastMessage.MessageID,
			"copied_message_id":   msgID.MessageID,
			"to_chat_id":          ChatRef(toChatID),
		},
	}, nil
}

// SendChatActionStep sends a chat action.
type SendChatActionStep struct {
	Action string // e.g., "typing"
}

func (s *SendChatActionStep) Name() string { return "sendChatAction" }

func (s *SendChatActionStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	action := s.Action
	if action == "" {
		action = "typing"
	}

	err := rt.Sender.SendChatAction(ctx, rt.ChatID, action)
	if err != nil {
		return nil, err
	}

	return &StepResult{
		Method: "sendChatAction",
		Evidence: map[string]any{
			"action": action,
		},
	}, nil
}

// CleanupStep deletes all tracked messages, sticker sets and ephemeral messages and clears recorded member tags.
type CleanupStep struct{}

func (s *CleanupStep) Name() string { return "cleanup" }

func (s *CleanupStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	ev, failed := deleteTracked(ctx, rt, false)
	// The runner repeats this step on a 429 and keeps only the last result; add what the failed attempts did, so
	// the counts stay complete (B-30 p2). Runner.Run clears the carry when a scenario starts.
	for k, n := range rt.cleanupCarry {
		if n > 0 {
			ev[k] = evCount(ev, k) + n
		}
	}
	rt.cleanupCarry = nil
	result := &StepResult{Method: "deleteMessage", Evidence: ev}
	if len(failed) > 0 {
		rt.cleanupCarry = map[string]int{}
		for _, k := range []string{"deleted_count", "sticker_sets_deleted", "tags_cleared", "ephemeral_deleted"} {
			rt.cleanupCarry[k] = evCount(ev, k)
		}
		// errors.Join keeps each *tg.APIError. The runner repeats a step only when the first *tg.APIError that
		// errors.As finds is a 429, so 429s go first, the longest RetryAfter first (B-30). Sorting in place is safe:
		// deleteTracked already wrote the evidence lines in item order.
		slices.SortStableFunc(failed, func(a, b error) int { return cmp.Compare(retryAfter429(b), retryAfter429(a)) })
		return result, fmt.Errorf("cleanup: %w", errors.Join(failed...))
	}
	return result, nil
}

// retryAfter429 returns a 429 error's RetryAfter, or -1 when err is not a 429.
func retryAfter429(err error) time.Duration {
	var apiErr *tg.APIError
	if errors.As(err, &apiErr) && apiErr.Code == 429 {
		return apiErr.RetryAfter
	}
	return -1
}

// evCount reads an int count from cleanup evidence (0 when absent).
func evCount(ev map[string]any, k string) int {
	n, _ := ev[k].(int)
	return n
}

// deleteTracked deletes every tracked message, sticker set and recorded ephemeral message and clears every recorded
// member tag, each call with its own 15 s bound (the sender's per-chat limiter waits about 3 s per call in a group).
// Done items leave the runtime's lists; failed items stay (in order), so a later call retries only them. With
// dropPermanent, an item whose error is a non-retryable *tg.APIError (for example 400 "message to delete not found")
// is dropped instead: a retry cannot help it, and it is still reported here. It returns the evidence (deleted_count
// counts messages only; sticker_sets_deleted, tags_cleared, ephemeral_deleted and failed only when non-zero) and one
// error per failed item, naming the item (never a user id: a positive chat id prints as "private" and a member tag
// names its member "user", B-124) and wrapping the sender's error (B-30, B-55, B-65 65a).
func deleteTracked(ctx context.Context, rt *Runtime, dropPermanent bool) (map[string]any, []error) {
	var failed []error
	try := func(label string, call func(context.Context) error) (done, keep bool) {
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		err := call(cctx)
		if err == nil {
			return true, false
		}
		failed = append(failed, fmt.Errorf("%s: %w", label, err))
		var apiErr *tg.APIError
		permanent := errors.As(err, &apiErr) && !apiErr.IsRetryable()
		return false, !dropPermanent || !permanent
	}

	msgs := 0
	keptMsgs := rt.CreatedMessages[:0:0]
	for _, cm := range rt.CreatedMessages {
		done, keep := try(fmt.Sprintf("message %v/%d", ChatRef(cm.ChatID), cm.MessageID), func(c context.Context) error {
			return rt.Sender.DeleteMessage(c, cm.ChatID, cm.MessageID)
		})
		if done {
			msgs++
		} else if keep {
			keptMsgs = append(keptMsgs, cm)
		}
	}
	rt.CreatedMessages = keptMsgs
	if lm := rt.LastMessage; lm != nil && !slices.ContainsFunc(keptMsgs, func(cm CreatedMessage) bool {
		return cm.MessageID == lm.MessageID && (lm.Chat == nil || cm.ChatID == lm.Chat.ID)
	}) {
		rt.LastMessage = nil // deleted, dropped or never tracked: no later step may use it
	}

	sets := 0
	keptSets := rt.CreatedStickerSets[:0:0]
	for _, name := range rt.CreatedStickerSets {
		done, keep := try("sticker set "+name, func(c context.Context) error { return rt.Sender.DeleteStickerSet(c, name) })
		if done {
			sets++
		} else if keep {
			keptSets = append(keptSets, name)
		}
	}
	rt.CreatedStickerSets = keptSets

	tags := 0
	keptTags := rt.taggedMembers[:0:0]
	for _, tm := range rt.taggedMembers {
		// The label names the chat, never the member (a user id); a private chat prints "private" (B-124).
		done, keep := try(fmt.Sprintf("member tag %v/user", ChatRef(tm.chatID)), func(c context.Context) error {
			return rt.Sender.SetChatMemberTag(c, tm.chatID, tm.userID, "")
		})
		if done {
			tags++
		} else if keep {
			keptTags = append(keptTags, tm)
		}
	}
	rt.taggedMembers = keptTags

	eph := 0
	keptEph := rt.ephemeralMessages[:0:0]
	for _, em := range rt.ephemeralMessages {
		// The label names the chat and the message, never the receiver (a user id). A positive chat id is a user's
		// private chat, so it is a user id too, and the label prints "private" (Bot API dialog ids, B-65 65a).
		done, keep := try(fmt.Sprintf("ephemeral message %v/%d", ChatRef(em.chatID), em.messageID), func(c context.Context) error {
			return rt.Sender.DeleteEphemeralMessage(c, sender.DeleteEphemeralMessageRequest{
				ChatID: em.chatID, ReceiverUserID: em.receiverUserID, EphemeralMessageID: em.messageID,
			})
		})
		if done {
			eph++
		} else if keep {
			keptEph = append(keptEph, em)
		}
	}
	rt.ephemeralMessages = keptEph

	ev := map[string]any{"deleted_count": msgs}
	if sets > 0 {
		ev["sticker_sets_deleted"] = sets
	}
	if tags > 0 {
		ev["tags_cleared"] = tags
	}
	if eph > 0 {
		ev["ephemeral_deleted"] = eph
	}
	if len(failed) > 0 {
		lines := make([]string, len(failed))
		for i, err := range failed {
			lines[i] = err.Error()
		}
		ev["failed"] = lines
	}
	return ev, failed
}

// ================= Phase C: Keyboard Steps =================

// SendMessageWithKeyboardStep sends a message with an inline keyboard.
type SendMessageWithKeyboardStep struct {
	Text    string
	Buttons []ButtonDef
}

// ButtonDef defines a button for inline keyboards.
type ButtonDef struct {
	Text              string
	CallbackData      string
	Style             string // 9.4: "danger", "success", "primary"
	IconCustomEmojiID string // 9.4: custom emoji ID for button icon
}

func (s *SendMessageWithKeyboardStep) Name() string { return "sendMessage (keyboard)" }

func (s *SendMessageWithKeyboardStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	markup := buildKeyboard(s.Buttons)
	msg, err := rt.Sender.SendMessage(ctx, rt.ChatID, s.Text, WithReplyMarkup(markup))
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg
	rt.TrackMessage(rt.ChatID, msg.MessageID)

	return &StepResult{
		Method:     "sendMessage",
		MessageIDs: []int{msg.MessageID},
		Evidence: map[string]any{
			"message_id":   msg.MessageID,
			"text":         s.Text,
			"has_keyboard": msg.ReplyMarkup != nil,
		},
	}, nil
}

// EditMessageReplyMarkupStep edits the reply markup of the last message.
type EditMessageReplyMarkupStep struct {
	Buttons []ButtonDef // nil = remove keyboard
}

func (s *EditMessageReplyMarkupStep) Name() string { return "editMessageReplyMarkup" }

func (s *EditMessageReplyMarkupStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	if rt.LastMessage == nil {
		return nil, fmt.Errorf("no message to edit")
	}

	var markup *tg.InlineKeyboardMarkup
	if len(s.Buttons) > 0 {
		markup = buildKeyboard(s.Buttons)
	} else {
		// Empty keyboard removes it
		markup = &tg.InlineKeyboardMarkup{
			InlineKeyboard: [][]tg.InlineKeyboardButton{},
		}
	}

	msg, err := rt.Sender.EditMessageReplyMarkup(ctx, rt.ChatID, rt.LastMessage.MessageID, markup)
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg

	return &StepResult{
		Method: "editMessageReplyMarkup",
		Evidence: map[string]any{
			"message_id":      msg.MessageID,
			"keyboard_remove": len(s.Buttons) == 0,
		},
	}, nil
}

func buildKeyboard(buttons []ButtonDef) *tg.InlineKeyboardMarkup {
	var row []tg.InlineKeyboardButton
	for _, b := range buttons {
		btn := tg.InlineKeyboardButton{
			Text:              b.Text,
			CallbackData:      b.CallbackData,
			Style:             b.Style,             // 9.4
			IconCustomEmojiID: b.IconCustomEmojiID, // 9.4
		}
		row = append(row, btn)
	}
	return &tg.InlineKeyboardMarkup{
		InlineKeyboard: [][]tg.InlineKeyboardButton{row},
	}
}

// ================= Phase B: Media Steps =================

// SendPhotoStep sends a photo.
type SendPhotoStep struct {
	Photo   MediaInput
	Caption string
}

func (s *SendPhotoStep) Name() string { return "sendPhoto" }

func (s *SendPhotoStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	msg, err := rt.Sender.SendPhoto(ctx, rt.ChatID, s.Photo, WithCaption(s.Caption))
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg
	rt.TrackMessage(rt.ChatID, msg.MessageID)

	// Capture file_id for reuse
	var fileID string
	if len(msg.Photo) > 0 {
		fileID = msg.Photo[len(msg.Photo)-1].FileID
		rt.CapturedFileIDs["photo"] = fileID
	}

	return &StepResult{
		Method:     "sendPhoto",
		MessageIDs: []int{msg.MessageID},
		FileIDs:    []string{fileID},
		Evidence: map[string]any{
			"message_id": msg.MessageID,
			"caption":    s.Caption,
			"file_id":    fileID,
		},
	}, nil
}

// SendDocumentStep sends a document.
type SendDocumentStep struct {
	Document MediaInput
	Caption  string
	// StoreAs, when set, also stores the captured file_id under this key
	// (it is always stored under "document").
	StoreAs string
}

func (s *SendDocumentStep) Name() string { return "sendDocument" }

func (s *SendDocumentStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	msg, err := rt.Sender.SendDocument(ctx, rt.ChatID, s.Document, s.Caption)
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg
	rt.TrackMessage(rt.ChatID, msg.MessageID)

	// Capture file_id for reuse
	var fileID string
	if msg.Document != nil {
		fileID = msg.Document.FileID
		rt.CapturedFileIDs["document"] = fileID
		if s.StoreAs != "" {
			rt.CapturedFileIDs[s.StoreAs] = fileID
		}
	}

	return &StepResult{
		Method:     "sendDocument",
		MessageIDs: []int{msg.MessageID},
		FileIDs:    []string{fileID},
		Evidence: map[string]any{
			"message_id": msg.MessageID,
			"caption":    s.Caption,
			"file_id":    fileID,
		},
	}, nil
}

// SendAnimationStep sends an animation (GIF).
type SendAnimationStep struct {
	Animation MediaInput
	Caption   string
}

func (s *SendAnimationStep) Name() string { return "sendAnimation" }

func (s *SendAnimationStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	msg, err := rt.Sender.SendAnimation(ctx, rt.ChatID, s.Animation, s.Caption)
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg
	rt.TrackMessage(rt.ChatID, msg.MessageID)

	// Capture file_id for reuse
	var fileID string
	if msg.Animation != nil {
		fileID = msg.Animation.FileID
		rt.CapturedFileIDs["animation"] = fileID
	} else if msg.Document != nil {
		fileID = msg.Document.FileID
		rt.CapturedFileIDs["animation"] = fileID
	}

	return &StepResult{
		Method:     "sendAnimation",
		MessageIDs: []int{msg.MessageID},
		FileIDs:    []string{fileID},
		Evidence: map[string]any{
			"message_id": msg.MessageID,
			"caption":    s.Caption,
			"file_id":    fileID,
		},
	}, nil
}

// SendVideoStep sends a video.
type SendVideoStep struct {
	Video   MediaInput
	Caption string
}

func (s *SendVideoStep) Name() string { return "sendVideo" }

func (s *SendVideoStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	msg, err := rt.Sender.SendVideo(ctx, rt.ChatID, s.Video, s.Caption)
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg
	rt.TrackMessage(rt.ChatID, msg.MessageID)

	// Capture file_id for reuse
	var fileID string
	if msg.Video != nil {
		fileID = msg.Video.FileID
		rt.CapturedFileIDs["video"] = fileID
	}

	return &StepResult{
		Method:     "sendVideo",
		MessageIDs: []int{msg.MessageID},
		FileIDs:    []string{fileID},
		Evidence: map[string]any{
			"message_id": msg.MessageID,
			"caption":    s.Caption,
			"file_id":    fileID,
		},
	}, nil
}

// SendAudioStep sends an audio file.
type SendAudioStep struct {
	Audio   MediaInput
	Caption string
}

func (s *SendAudioStep) Name() string { return "sendAudio" }

func (s *SendAudioStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	msg, err := rt.Sender.SendAudio(ctx, rt.ChatID, s.Audio, s.Caption)
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg
	rt.TrackMessage(rt.ChatID, msg.MessageID)

	// Capture file_id for reuse
	var fileID string
	if msg.Audio != nil {
		fileID = msg.Audio.FileID
		rt.CapturedFileIDs["audio"] = fileID
	}

	return &StepResult{
		Method:     "sendAudio",
		MessageIDs: []int{msg.MessageID},
		FileIDs:    []string{fileID},
		Evidence: map[string]any{
			"message_id": msg.MessageID,
			"caption":    s.Caption,
			"file_id":    fileID,
		},
	}, nil
}

// SendVoiceStep sends a voice message.
type SendVoiceStep struct {
	Voice   MediaInput
	Caption string
}

func (s *SendVoiceStep) Name() string { return "sendVoice" }

func (s *SendVoiceStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	msg, err := rt.Sender.SendVoice(ctx, rt.ChatID, s.Voice, s.Caption)
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg
	rt.TrackMessage(rt.ChatID, msg.MessageID)

	var fileID string
	if msg.Voice != nil {
		fileID = msg.Voice.FileID
		rt.CapturedFileIDs["voice"] = fileID
	}

	return &StepResult{
		Method:     "sendVoice",
		MessageIDs: []int{msg.MessageID},
		FileIDs:    []string{fileID},
		Evidence: map[string]any{
			"message_id": msg.MessageID,
			"caption":    s.Caption,
			"file_id":    fileID,
		},
	}, nil
}

// SendStickerStep sends a sticker.
type SendStickerStep struct {
	Sticker MediaInput
}

func (s *SendStickerStep) Name() string { return "sendSticker" }

func (s *SendStickerStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	msg, err := rt.Sender.SendSticker(ctx, rt.ChatID, s.Sticker)
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg
	rt.TrackMessage(rt.ChatID, msg.MessageID)

	var fileID string
	if msg.Sticker != nil {
		fileID = msg.Sticker.FileID
		rt.CapturedFileIDs["sticker"] = fileID
	}

	return &StepResult{
		Method:     "sendSticker",
		MessageIDs: []int{msg.MessageID},
		FileIDs:    []string{fileID},
		Evidence: map[string]any{
			"message_id": msg.MessageID,
			"file_id":    fileID,
		},
	}, nil
}

// SendVideoNoteStep sends a video note (round video).
type SendVideoNoteStep struct {
	VideoNote MediaInput
}

func (s *SendVideoNoteStep) Name() string { return "sendVideoNote" }

func (s *SendVideoNoteStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	msg, err := rt.Sender.SendVideoNote(ctx, rt.ChatID, s.VideoNote)
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg
	rt.TrackMessage(rt.ChatID, msg.MessageID)

	var fileID string
	if msg.VideoNote != nil {
		fileID = msg.VideoNote.FileID
		rt.CapturedFileIDs["video_note"] = fileID
	}

	return &StepResult{
		Method:     "sendVideoNote",
		MessageIDs: []int{msg.MessageID},
		FileIDs:    []string{fileID},
		Evidence: map[string]any{
			"message_id": msg.MessageID,
			"file_id":    fileID,
		},
	}, nil
}

// SendMediaGroupStep sends a media group (album).
type SendMediaGroupStep struct {
	Media []MediaInput
}

func (s *SendMediaGroupStep) Name() string { return "sendMediaGroup" }

func (s *SendMediaGroupStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	messages, err := rt.Sender.SendMediaGroup(ctx, rt.ChatID, s.Media)
	if err != nil {
		return nil, err
	}

	var msgIDs []int
	for _, msg := range messages {
		rt.TrackMessage(rt.ChatID, msg.MessageID)
		msgIDs = append(msgIDs, msg.MessageID)
	}

	if len(messages) > 0 {
		rt.LastMessage = messages[len(messages)-1]
	}

	return &StepResult{
		Method:     "sendMediaGroup",
		MessageIDs: msgIDs,
		Evidence: map[string]any{
			"message_count": len(messages),
			"message_ids":   msgIDs,
		},
	}, nil
}

// GetFileStep gets file info for a captured file.
type GetFileStep struct {
	FileKey string // Key in CapturedFileIDs (e.g., "photo", "document")
}

func (s *GetFileStep) Name() string { return "getFile" }

func (s *GetFileStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	fileID, ok := rt.CapturedFileIDs[s.FileKey]
	if !ok || fileID == "" {
		return nil, fmt.Errorf("no file_id captured for key %q", s.FileKey)
	}

	file, err := rt.Sender.GetFile(ctx, fileID)
	if err != nil {
		return nil, err
	}

	return &StepResult{
		Method:  "getFile",
		FileIDs: []string{fileID},
		Evidence: map[string]any{
			"file_id":        file.FileID,
			"file_unique_id": file.FileUniqueID,
			"file_size":      file.FileSize,
			"file_path":      file.FilePath,
		},
	}, nil
}

// EditMessageCaptionStep edits the caption of the last message.
type EditMessageCaptionStep struct {
	Caption string
}

func (s *EditMessageCaptionStep) Name() string { return "editMessageCaption" }

func (s *EditMessageCaptionStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	if rt.LastMessage == nil {
		return nil, fmt.Errorf("no message to edit")
	}

	msg, err := rt.Sender.EditMessageCaption(ctx, rt.ChatID, rt.LastMessage.MessageID, s.Caption)
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg

	return &StepResult{
		Method: "editMessageCaption",
		Evidence: map[string]any{
			"message_id":  msg.MessageID,
			"new_caption": s.Caption,
		},
	}, nil
}

// EditMessageMediaStep edits the media content of the last message.
type EditMessageMediaStep struct {
	Media sender.InputMedia
}

func (s *EditMessageMediaStep) Name() string { return "editMessageMedia" }

func (s *EditMessageMediaStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	if rt.LastMessage == nil {
		return nil, fmt.Errorf("no message to edit")
	}

	msg, err := rt.Sender.EditMessageMedia(ctx, rt.ChatID, rt.LastMessage.MessageID, s.Media)
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg

	return &StepResult{
		Method: "editMessageMedia",
		Evidence: map[string]any{
			"message_id": msg.MessageID,
			"media_type": s.Media.Type,
		},
	}, nil
}

// SendMediaGroupByFileIDStep sends an album whose items are files captured by
// earlier steps, by file_id (no upload).
type SendMediaGroupByFileIDStep struct {
	FileKeys  []string // keys in CapturedFileIDs, one album item each
	MediaType string   // "document", "photo", ...
}

func (s *SendMediaGroupByFileIDStep) Name() string { return "sendMediaGroup" }

func (s *SendMediaGroupByFileIDStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	res := &StepResult{StepName: s.Name(), Method: "sendMediaGroup"} // returned on every path (B-123)
	media := make([]MediaInput, 0, len(s.FileKeys))
	fileIDs := make([]string, 0, len(s.FileKeys))
	for _, key := range s.FileKeys {
		fileID := rt.CapturedFileIDs[key]
		if fileID == "" {
			return res, fmt.Errorf("no file_id captured for key %q", key)
		}
		m := MediaFromFileID(fileID)
		m.Type = s.MediaType
		media = append(media, m)
		fileIDs = append(fileIDs, fileID)
	}

	messages, err := rt.Sender.SendMediaGroup(ctx, rt.ChatID, media)
	if err != nil {
		return res, err
	}

	for _, msg := range messages {
		rt.TrackMessage(rt.ChatID, msg.MessageID)
		res.MessageIDs = append(res.MessageIDs, msg.MessageID)
	}
	if len(messages) > 0 {
		rt.LastMessage = messages[len(messages)-1]
	}

	if len(messages) != len(s.FileKeys) {
		return res, fmt.Errorf("album has %d messages, want %d", len(messages), len(s.FileKeys))
	}
	for i, msg := range messages {
		if !hasMediaKind(msg, s.MediaType) {
			return res, fmt.Errorf("album message %d is not a %s", i+1, s.MediaType)
		}
	}

	res.FileIDs = fileIDs
	res.Evidence = map[string]any{
		"message_count": len(messages),
		"message_ids":   res.MessageIDs,
		"file_ids":      fileIDs,
	}
	return res, nil
}

// EditMessageMediaByFileIDStep replaces the media of the last message with a
// file captured by an earlier step, by file_id (no upload).
type EditMessageMediaByFileIDStep struct {
	FileKey   string // key in CapturedFileIDs
	MediaType string // "document", "photo", ...
	Caption   string
}

func (s *EditMessageMediaByFileIDStep) Name() string { return "editMessageMedia" }

func (s *EditMessageMediaByFileIDStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	if rt.LastMessage == nil {
		return nil, fmt.Errorf("no message to edit")
	}
	fileID := rt.CapturedFileIDs[s.FileKey]
	if fileID == "" {
		return nil, fmt.Errorf("no file_id captured for key %q", s.FileKey)
	}

	media := sender.InputMedia{Type: s.MediaType, Media: sender.FromFileID(fileID), Caption: s.Caption}
	msg, err := rt.Sender.EditMessageMedia(ctx, rt.ChatID, rt.LastMessage.MessageID, media)
	if err != nil {
		return nil, err
	}

	rt.LastMessage = msg

	if !hasMediaKind(msg, s.MediaType) {
		return nil, fmt.Errorf("edited message is not a %s", s.MediaType)
	}
	if msg.Caption != s.Caption {
		return nil, fmt.Errorf("edited caption %q, want %q", msg.Caption, s.Caption)
	}

	return &StepResult{
		Method:  "editMessageMedia",
		FileIDs: []string{fileID},
		Evidence: map[string]any{
			"message_id": msg.MessageID,
			"media_type": s.MediaType,
			"file_id":    fileID,
		},
	}, nil
}

// hasMediaKind reports whether msg carries media of the given kind.
func hasMediaKind(msg *tg.Message, kind string) bool {
	if msg == nil {
		return false
	}
	switch kind {
	case "document":
		return msg.Document != nil
	case "photo":
		return len(msg.Photo) > 0
	case "video":
		return msg.Video != nil
	case "audio":
		return msg.Audio != nil
	case "animation":
		return msg.Animation != nil
	case "live_photo": // 10.0: the video id, at least one static size, and the backward-compatible photo
		return msg.LivePhoto != nil && msg.LivePhoto.FileID != "" && len(msg.LivePhoto.Photo) > 0 && len(msg.Photo) > 0
	}
	return false
}

// ================= Interactive Steps (require user interaction) =================

// WaitForCallbackStep waits for a callback query on rt.CallbackChan.
type WaitForCallbackStep struct {
	Timeout time.Duration // Max wait time; defaults to 60s
}

func (s *WaitForCallbackStep) Name() string { return "waitForCallback" }

func (s *WaitForCallbackStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	if rt.CallbackChan == nil {
		return nil, fmt.Errorf("CallbackChan not set — interactive scenarios require polling mode")
	}

	timeout := s.Timeout
	if timeout == 0 {
		timeout = 60 * time.Second
	}

	select {
	case cb := <-rt.CallbackChan:
		rt.CapturedFileIDs["callback_query_id"] = cb.ID
		return &StepResult{
			Method: "waitForCallback",
			// No callback query id and no user id (B-124): the id can hold part of the user id; the request keeps it.
			Evidence: map[string]any{
				"callback_data":    cb.Data,
				"from_first_admin": cb.From != nil && cb.From.ID == rt.AdminUserID,
			},
		}, nil
	case <-time.After(timeout):
		return nil, fmt.Errorf("timeout waiting for callback query (%s) — please click a button in the chat", timeout)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// AnswerCallbackQueryStep answers the last received callback query.
type AnswerCallbackQueryStep struct {
	Text      string
	ShowAlert bool
}

func (s *AnswerCallbackQueryStep) Name() string { return "answerCallbackQuery" }

func (s *AnswerCallbackQueryStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	cbID, ok := rt.CapturedFileIDs["callback_query_id"]
	if !ok || cbID == "" {
		return nil, fmt.Errorf("no callback_query_id captured — run WaitForCallbackStep first")
	}

	err := rt.Sender.AnswerCallbackQuery(ctx, cbID, s.Text, s.ShowAlert)
	if err != nil {
		return nil, err
	}

	return &StepResult{
		Method: "answerCallbackQuery",
		Evidence: map[string]any{
			"text":       s.Text,
			"show_alert": s.ShowAlert,
		},
	}, nil
}

// ================= Webhook & Polling Steps =================

// GetWebhookInfoStep retrieves webhook info and optionally stores the URL for restore.
type GetWebhookInfoStep struct {
	StoreAs string // If set, stores the webhook URL in CapturedFileIDs[StoreAs]
}

func (s *GetWebhookInfoStep) Name() string { return "getWebhookInfo" }

func (s *GetWebhookInfoStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	info, err := rt.Sender.GetWebhookInfo(ctx)
	if err != nil {
		return nil, err
	}

	if s.StoreAs != "" {
		rt.CapturedFileIDs[s.StoreAs] = info.URL
	}

	return &StepResult{
		Method: "getWebhookInfo",
		Evidence: map[string]any{
			"url":                  info.URL,
			"pending_update_count": info.PendingUpdateCount,
			"has_custom_cert":      info.HasCustomCert,
		},
	}, nil
}

// SetWebhookStep sets a webhook URL.
type SetWebhookStep struct {
	URL string
}

func (s *SetWebhookStep) Name() string { return "setWebhook" }

func (s *SetWebhookStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	err := rt.Sender.SetWebhook(ctx, s.URL)
	if err != nil {
		return nil, err
	}

	return &StepResult{
		Method: "setWebhook",
		Evidence: map[string]any{
			"url": s.URL,
		},
	}, nil
}

// DeleteWebhookStep removes the webhook.
type DeleteWebhookStep struct{}

func (s *DeleteWebhookStep) Name() string { return "deleteWebhook" }

func (s *DeleteWebhookStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	err := rt.Sender.DeleteWebhook(ctx)
	if err != nil {
		return nil, err
	}

	return &StepResult{
		Method: "deleteWebhook",
	}, nil
}

// VerifyWebhookURLStep checks that the current webhook URL matches the expected value.
type VerifyWebhookURLStep struct {
	ExpectedURL string
}

func (s *VerifyWebhookURLStep) Name() string { return "getWebhookInfo (verify)" }

func (s *VerifyWebhookURLStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	info, err := rt.Sender.GetWebhookInfo(ctx)
	if err != nil {
		return nil, err
	}

	if info.URL != s.ExpectedURL {
		return nil, fmt.Errorf("expected webhook URL %q, got %q", s.ExpectedURL, info.URL)
	}

	return &StepResult{
		Method: "getWebhookInfo",
		Evidence: map[string]any{
			"url":      info.URL,
			"expected": s.ExpectedURL,
			"match":    true,
		},
	}, nil
}

// RestoreWebhookStep restores a previously saved webhook URL.
// If the stored URL is empty, it deletes the webhook instead.
type RestoreWebhookStep struct {
	StoredKey string // Key in CapturedFileIDs to read the original URL from
}

func (s *RestoreWebhookStep) Name() string { return "restoreWebhook" }

func (s *RestoreWebhookStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	originalURL := rt.CapturedFileIDs[s.StoredKey]

	if originalURL == "" {
		// No webhook was set before — just delete
		err := rt.Sender.DeleteWebhook(ctx)
		if err != nil {
			return nil, err
		}
		return &StepResult{
			Method: "deleteWebhook",
			Evidence: map[string]any{
				"action": "deleted (no previous webhook)",
			},
		}, nil
	}

	// Restore the original webhook
	err := rt.Sender.SetWebhook(ctx, originalURL)
	if err != nil {
		return nil, err
	}

	return &StepResult{
		Method: "setWebhook",
		Evidence: map[string]any{
			"action":       "restored",
			"restored_url": originalURL,
		},
	}, nil
}

// GetUpdatesStep calls getUpdates with timeout=0 (non-blocking).
type GetUpdatesStep struct{}

func (s *GetUpdatesStep) Name() string { return "getUpdates" }

func (s *GetUpdatesStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	updates, err := rt.Sender.GetUpdates(ctx, -1, 1, 0)
	if err != nil {
		return nil, err
	}

	return &StepResult{
		Method: "getUpdates",
		Evidence: map[string]any{
			"update_count": len(updates),
		},
	}, nil
}
