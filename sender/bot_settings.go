package sender

import (
	"context"
	"errors"
)

// B-143b red stub: replaced by the implementation.

const (
	CallbackQueryModeDefault = ""
	CallbackQueryModeAuto    = ""
	CallbackQueryModeInline  = ""
)

type SetMySettingsRequest struct {
	SupportsInlineQueries          *bool   `json:"-"`
	InlineQueryPlaceholder         *string `json:"-"`
	NeedsInlineQueryLocation       *bool   `json:"-"`
	InlineFeedbackShareDenominator *int    `json:"-"`
	CanJoinGroups                  *bool   `json:"-"`
	CanReadAllGroupMessages        *bool   `json:"-"`
	CanConnectToBusiness           *bool   `json:"-"`
	CanManageBots                  *bool   `json:"-"`
	SupportsGuestQueries           *bool   `json:"-"`
	SupportsJoinRequestQueries     *bool   `json:"-"`
	HasTopicsEnabled               *bool   `json:"-"`
	AllowsUsersToCreateTopics      *bool   `json:"-"`
	HasTopicSidebar                *bool   `json:"-"`
	CanCommunicateWithBots         *bool   `json:"-"`
	CallbackQueryMode              string  `json:"-"`
}

func (c *Client) SetMySettings(ctx context.Context, req SetMySettingsRequest) error {
	return errors.New("B-143b stub")
}
