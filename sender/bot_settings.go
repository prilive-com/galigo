package sender

import "context"

// Callback query modes (Bot API 10.5), for SetMySettingsRequest.CallbackQueryMode. A mode applies to callback queries
// from buttons on messages sent by the bot; for a message sent via the bot in inline mode, CallbackQuery.InlineMessageID
// is set in every mode. galigo does not check the value locally: a value the server does not accept comes back as a
// *tg.APIError.
const (
	CallbackQueryModeDefault = "default" // CallbackQuery.Message is always set
	CallbackQueryModeAuto    = "auto"    // CallbackQuery.InlineMessageID if the message is inaccessible to the bot
	CallbackQueryModeInline  = "inline"  // CallbackQuery.InlineMessageID is always set
)

// SetMySettingsRequest represents a setMySettings request (Bot API 10.5). Every field is optional: a nil pointer or an
// empty CallbackQueryMode is not sent, and settings that are not sent remain unchanged. The pointers let a caller send
// false, "" or 0, which change a setting.
type SetMySettingsRequest struct {
	// Pass True to enable inline mode for the bot or False to disable it
	SupportsInlineQueries *bool `json:"supports_inline_queries,omitempty"`
	// New placeholder for inline queries, which is shown in the input field after the bot's username. Pass an empty
	// string to use the default placeholder.
	InlineQueryPlaceholder *string `json:"inline_query_placeholder,omitempty"`
	// Pass True to request the location of the user with every inline query to the bot or False to stop requesting it
	NeedsInlineQueryLocation *bool `json:"needs_inline_query_location,omitempty"`
	// Denominator of the share of chosen inline results received by the bot; the bot receives 1 out of
	// inline_feedback_share_denominator chosen results. Must be one of 1, 10, 100, or 1000. Pass 0 to stop receiving
	// chosen inline results.
	InlineFeedbackShareDenominator *int `json:"inline_feedback_share_denominator,omitempty"`
	// Pass True to allow adding the bot to groups or False to disallow it
	CanJoinGroups *bool `json:"can_join_groups,omitempty"`
	// Pass True to disable privacy mode for the bot or False to enable it
	CanReadAllGroupMessages *bool `json:"can_read_all_group_messages,omitempty"`
	// Pass True to allow connecting the bot to user accounts to manage them or False to disallow it
	CanConnectToBusiness *bool `json:"can_connect_to_business,omitempty"`
	// Pass True to allow creating other bots that will be controlled by the bot or False to disallow it
	CanManageBots *bool `json:"can_manage_bots,omitempty"`
	// Pass True to allow guest queries to the bot from chats it isn't a member of or False to disallow them
	SupportsGuestQueries *bool `json:"supports_guest_queries,omitempty"`
	// Pass True to allow assigning the bot to process join request queries or False to disallow it
	SupportsJoinRequestQueries *bool `json:"supports_join_request_queries,omitempty"`
	// Pass True to enable forum topic mode in private chats with the bot or False to disable it
	HasTopicsEnabled *bool `json:"has_topics_enabled,omitempty"`
	// Pass True to allow users to create and delete topics in private chats with the bot or False to disallow it
	AllowsUsersToCreateTopics *bool `json:"allows_users_to_create_topics,omitempty"`
	// Pass True to show topics in private chats with the bot in a sidebar or False to stop showing them in a sidebar
	HasTopicSidebar *bool `json:"has_topic_sidebar,omitempty"`
	// Pass True to allow the bot to communicate with other bots in groups, private chats, and through business accounts
	// or False to disallow it
	CanCommunicateWithBots *bool `json:"can_communicate_with_bots,omitempty"`
	// Mode in which the bot receives callback queries from buttons in messages sent by the bot. Must be one of
	// "default" (the field message is always used and contains an InaccessibleMessage if the message is inaccessible
	// to the bot), "auto" (the field inline_message_id is used instead of the field message if the message is
	// inaccessible to the bot; the field message can still contain an inaccessible message if the message has just
	// been deleted), or "inline" (the field inline_message_id is always used instead of the field message).
	// See CallbackQueryModeDefault, CallbackQueryModeAuto and CallbackQueryModeInline; in galigo the fields are
	// tg.CallbackQuery.Message and tg.CallbackQuery.InlineMessageID.
	CallbackQueryMode string `json:"callback_query_mode,omitempty"`
}

// SetMySettings changes the bot's settings (setMySettings, Bot API 10.5). Settings that aren't specified remain
// unchanged; the zero request changes nothing. Returns a *tg.APIError if the server refuses a value.
func (c *Client) SetMySettings(ctx context.Context, req SetMySettingsRequest) error {
	return c.callJSON(ctx, "setMySettings", req, nil)
}
