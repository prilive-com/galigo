package tg

import (
	"encoding/json"
	"fmt"
)

// Update represents an incoming update from Telegram.
type Update struct {
	UpdateID           int                 `json:"update_id"`
	Message            *Message            `json:"message,omitempty"`
	EditedMessage      *Message            `json:"edited_message,omitempty"`
	ChannelPost        *Message            `json:"channel_post,omitempty"`
	EditedChannelPost  *Message            `json:"edited_channel_post,omitempty"`
	CallbackQuery      *CallbackQuery      `json:"callback_query,omitempty"`
	WidgetQuery        *WidgetQuery        `json:"widget_query,omitempty"`        // 10.4: a query from a widget in a message sent by or via the bot
	SharedWidgetQuery  *SharedWidgetQuery  `json:"shared_widget_query,omitempty"` // 10.4: a query from a forwarded message with the bot's shared widget
	InlineQuery        *InlineQuery        `json:"inline_query,omitempty"`
	ChosenInlineResult *ChosenInlineResult `json:"chosen_inline_result,omitempty"`
	ShippingQuery      *ShippingQuery      `json:"shipping_query,omitempty"`
	PreCheckoutQuery   *PreCheckoutQuery   `json:"pre_checkout_query,omitempty"`
	PurchasedPaidMedia *PaidMediaPurchased `json:"purchased_paid_media,omitempty"` // 7.10
	Poll               *Poll               `json:"poll,omitempty"`
	PollAnswer         *PollAnswer         `json:"poll_answer,omitempty"`
	MyChatMember       *ChatMemberUpdated  `json:"my_chat_member,omitempty"`
	ChatMember         *ChatMemberUpdated  `json:"chat_member,omitempty"`
	ChatJoinRequest    *ChatJoinRequest    `json:"chat_join_request,omitempty"`
	ManagedBot         *ManagedBotUpdated  `json:"managed_bot,omitempty"` // 9.6
	// GuestMessage (Bot API 10.0) is a message in a chat where this bot was summoned as a guest. Its chat may
	// not coincide with other bot chats that share the same id. Answer it with Client.AnswerGuestQuery and
	// Message.GuestQueryID; do not use its chat id as a normal chat, and do not edit it through Editable or
	// MessageSig.
	GuestMessage *Message                `json:"guest_message,omitempty"`
	Subscription *BotSubscriptionUpdated `json:"subscription,omitempty"` // 10.2
	// StoppedMessageGeneration (Bot API 10.3): a user stopped the generation of a message draft sent with can_stop.
	StoppedMessageGeneration *MessageGenerationStopped `json:"stopped_message_generation,omitempty"`
}

// MessageGenerationStopped is an update: a user pressed the stop button of a message draft sent with can_stop.
// Added in Bot API 10.3.
type MessageGenerationStopped struct {
	Chat            *Chat `json:"chat"`                        // the chat in which the message is generated
	MessageThreadID int   `json:"message_thread_id,omitempty"` // the message thread, if any
	DraftID         int   `json:"draft_id"`                    // the draft that was stopped
}

// CallbackQuery represents an incoming callback query from an inline keyboard.
//
// For a button on a message sent by the bot, the field that identifies the message depends on the bot's callback
// query mode (sender.SetMySettingsRequest.CallbackQueryMode, Bot API 10.5):
//   - "default": Message is always set; it holds an inaccessible message if the message is inaccessible to the bot.
//   - "auto": InlineMessageID is set instead of Message if the message is inaccessible to the bot; Message can still
//     hold an inaccessible message if the message has just been deleted.
//   - "inline": InlineMessageID is always set instead of Message.
//
// For a message sent via the bot in inline mode, InlineMessageID is set.
type CallbackQuery struct {
	ID      string   `json:"id"`
	From    *User    `json:"from"`
	Message *Message `json:"message,omitempty"`
	// Identifier of the message sent via the bot in inline mode, that originated the query. Can also be present for
	// messages sent by the bot, depending on the parameter callback_query_mode of the method setMySettings
	// (sender.SetMySettingsRequest.CallbackQueryMode).
	InlineMessageID string `json:"inline_message_id,omitempty"`
	ChatInstance    string `json:"chat_instance"`
	Data            string `json:"data,omitempty"`
	GameShortName   string `json:"game_short_name,omitempty"`
}

// MessageSig implements Editable.
func (c *CallbackQuery) MessageSig() (string, int64) {
	if c == nil {
		return "", 0
	}
	if c.InlineMessageID != "" {
		return c.InlineMessageID, 0
	}
	if c.Message != nil {
		return c.Message.MessageSig()
	}
	return "", 0
}

var _ Editable = (*CallbackQuery)(nil)

// InlineQuery represents an incoming inline query.
type InlineQuery struct {
	ID       string    `json:"id"`
	From     *User     `json:"from"`
	Query    string    `json:"query"`
	Offset   string    `json:"offset"`
	ChatType string    `json:"chat_type,omitempty"`
	Location *Location `json:"location,omitempty"`
}

// ChosenInlineResult represents a result chosen by a user.
type ChosenInlineResult struct {
	ResultID        string    `json:"result_id"`
	From            *User     `json:"from"`
	Location        *Location `json:"location,omitempty"`
	InlineMessageID string    `json:"inline_message_id,omitempty"`
	Query           string    `json:"query"`
}

// ShippingQuery represents an incoming shipping query.
type ShippingQuery struct {
	ID              string          `json:"id"`
	From            *User           `json:"from"`
	InvoicePayload  string          `json:"invoice_payload"`
	ShippingAddress ShippingAddress `json:"shipping_address"`
}

// ShippingAddress represents a shipping address.
type ShippingAddress struct {
	CountryCode string `json:"country_code"`
	State       string `json:"state"`
	City        string `json:"city"`
	StreetLine1 string `json:"street_line1"`
	StreetLine2 string `json:"street_line2"`
	PostCode    string `json:"post_code"`
}

// PreCheckoutQuery represents an incoming pre-checkout query.
type PreCheckoutQuery struct {
	ID               string     `json:"id"`
	From             *User      `json:"from"`
	Currency         string     `json:"currency"`
	TotalAmount      int        `json:"total_amount"`
	InvoicePayload   string     `json:"invoice_payload"`
	ShippingOptionID string     `json:"shipping_option_id,omitempty"`
	OrderInfo        *OrderInfo `json:"order_info,omitempty"`
}

// OrderInfo represents information about an order.
type OrderInfo struct {
	Name            string          `json:"name,omitempty"`
	PhoneNumber     string          `json:"phone_number,omitempty"`
	Email           string          `json:"email,omitempty"`
	ShippingAddress ShippingAddress `json:"shipping_address,omitempty"`
}

// PollAnswer represents an answer of a user in a non-anonymous poll.
type PollAnswer struct {
	PollID              string   `json:"poll_id"`
	VoterChat           *Chat    `json:"voter_chat,omitempty"`
	User                *User    `json:"user,omitempty"`
	OptionIDs           []int    `json:"option_ids"`
	OptionPersistentIDs []string `json:"option_persistent_ids"` // 9.6
}

// ChatMemberUpdated represents changes in the status of a chat member.
type ChatMemberUpdated struct {
	Chat                    *Chat           `json:"chat"`
	From                    *User           `json:"from"`
	Date                    int64           `json:"date"`
	OldChatMember           ChatMember      `json:"-"`
	NewChatMember           ChatMember      `json:"-"`
	InviteLink              *ChatInviteLink `json:"invite_link,omitempty"`
	ViaChatFolderInviteLink bool            `json:"via_chat_folder_invite_link,omitempty"`
}

// UnmarshalJSON implements custom unmarshaling for ChatMemberUpdated.
// The OldChatMember and NewChatMember fields are ChatMember interfaces
// that require discriminated union parsing.
func (u *ChatMemberUpdated) UnmarshalJSON(data []byte) error {
	// Alias to avoid infinite recursion
	type Alias ChatMemberUpdated
	var raw struct {
		Alias
		OldChatMember json.RawMessage `json:"old_chat_member"`
		NewChatMember json.RawMessage `json:"new_chat_member"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*u = ChatMemberUpdated(raw.Alias)

	if len(raw.OldChatMember) > 0 {
		m, err := UnmarshalChatMember(raw.OldChatMember)
		if err != nil {
			return fmt.Errorf("old_chat_member: %w", err)
		}
		u.OldChatMember = m
	}
	if len(raw.NewChatMember) > 0 {
		m, err := UnmarshalChatMember(raw.NewChatMember)
		if err != nil {
			return fmt.Errorf("new_chat_member: %w", err)
		}
		u.NewChatMember = m
	}
	return nil
}

// ChatInviteLink represents an invite link for a chat.
type ChatInviteLink struct {
	InviteLink              string `json:"invite_link"`
	Creator                 *User  `json:"creator"`
	CreatesJoinRequest      bool   `json:"creates_join_request"`
	IsPrimary               bool   `json:"is_primary"`
	IsRevoked               bool   `json:"is_revoked"`
	Name                    string `json:"name,omitempty"`
	ExpireDate              int64  `json:"expire_date,omitempty"`
	MemberLimit             int    `json:"member_limit,omitempty"`
	PendingJoinRequestCount int    `json:"pending_join_request_count,omitempty"`
}

// ChatJoinRequest represents a join request sent to a chat. Without a QueryID, a bot that is an administrator in
// the chat with the can_invite_users right decides it with Client.ApproveChatJoinRequest or
// Client.DeclineChatJoinRequest (package sender); with a QueryID, see QueryID.
type ChatJoinRequest struct {
	Chat       *Chat           `json:"chat"`
	From       *User           `json:"from"`
	UserChatID int64           `json:"user_chat_id"`
	Date       int64           `json:"date"`
	Bio        string          `json:"bio,omitempty"`
	InviteLink *ChatInviteLink `json:"invite_link,omitempty"`
	// QueryID is the join request query id (Bot API 10.1). It is set only for a bot assigned to process join
	// requests; then the bot must call Client.SendChatJoinRequestWebApp or Client.AnswerChatJoinRequestQuery
	// (package sender) within 10 seconds.
	QueryID string `json:"query_id,omitempty"`
}
