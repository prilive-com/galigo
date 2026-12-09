package tg

// BotFullInfo is the red stub of B-143c (Bot API 10.5): the 18 fields with the right names and types, every tag
// json:"-", so the new tests compile and every JSON row fails. The implementation replaces this file.
type BotFullInfo struct {
	ID                         int64    `json:"-"`
	IsBot                      bool     `json:"-"`
	FirstName                  string   `json:"-"`
	Username                   string   `json:"-"`
	ActiveUsernames            []string `json:"-"`
	CanJoinGroups              bool     `json:"-"`
	CanReadAllGroupMessages    bool     `json:"-"`
	SupportsGuestQueries       bool     `json:"-"`
	SupportsInlineQueries      bool     `json:"-"`
	InlineQueryPlaceholder     string   `json:"-"`
	NeedsInlineQueryLocation   bool     `json:"-"`
	CanConnectToBusiness       bool     `json:"-"`
	HasMainWebApp              bool     `json:"-"`
	HasTopicsEnabled           bool     `json:"-"`
	AllowsUsersToCreateTopics  bool     `json:"-"`
	HasTopicSidebar            bool     `json:"-"`
	CanManageBots              bool     `json:"-"`
	SupportsJoinRequestQueries bool     `json:"-"`
}
