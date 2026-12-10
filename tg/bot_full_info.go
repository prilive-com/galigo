package tg

// BotFullInfo contains full information about the bot itself (Bot API 10.5). It is the result of getMe
// (sender.Client.GetMe). Before 10.5 getMe returned a User, and the fields returned only by getMe were on User.
type BotFullInfo struct {
	ID                         int64    `json:"id"`
	IsBot                      bool     `json:"is_bot"` // always true
	FirstName                  string   `json:"first_name"`
	Username                   string   `json:"username,omitempty"`
	ActiveUsernames            []string `json:"active_usernames,omitempty"`
	CanJoinGroups              bool     `json:"can_join_groups"`
	CanReadAllGroupMessages    bool     `json:"can_read_all_group_messages"`
	SupportsGuestQueries       bool     `json:"supports_guest_queries"`
	SupportsInlineQueries      bool     `json:"supports_inline_queries"`
	InlineQueryPlaceholder     string   `json:"inline_query_placeholder,omitempty"` // empty: the default placeholder
	NeedsInlineQueryLocation   bool     `json:"needs_inline_query_location"`
	CanConnectToBusiness       bool     `json:"can_connect_to_business"`
	HasMainWebApp              bool     `json:"has_main_web_app"`
	HasTopicsEnabled           bool     `json:"has_topics_enabled"`
	AllowsUsersToCreateTopics  bool     `json:"allows_users_to_create_topics"`
	HasTopicSidebar            bool     `json:"has_topic_sidebar"`
	CanManageBots              bool     `json:"can_manage_bots"`
	SupportsJoinRequestQueries bool     `json:"supports_join_request_queries"`
}
