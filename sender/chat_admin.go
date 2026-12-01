package sender

import (
	"context"
	"unicode/utf8"

	"github.com/prilive-com/galigo/tg"
)

// ================== Admin Promotion Requests ==================

// PromoteChatMemberRequest represents a promoteChatMember request.
type PromoteChatMemberRequest struct {
	ChatID              tg.ChatID `json:"chat_id"`
	UserID              int64     `json:"user_id"`
	IsAnonymous         *bool     `json:"is_anonymous,omitempty"`
	CanManageChat       *bool     `json:"can_manage_chat,omitempty"`
	CanDeleteMessages   *bool     `json:"can_delete_messages,omitempty"`
	CanManageVideoChats *bool     `json:"can_manage_video_chats,omitempty"`
	CanRestrictMembers  *bool     `json:"can_restrict_members,omitempty"`
	CanPromoteMembers   *bool     `json:"can_promote_members,omitempty"`
	CanChangeInfo       *bool     `json:"can_change_info,omitempty"`
	CanInviteUsers      *bool     `json:"can_invite_users,omitempty"`
	CanPostMessages     *bool     `json:"can_post_messages,omitempty"`
	CanEditMessages     *bool     `json:"can_edit_messages,omitempty"`
	CanPinMessages      *bool     `json:"can_pin_messages,omitempty"`
	CanPostStories      *bool     `json:"can_post_stories,omitempty"`
	CanEditStories      *bool     `json:"can_edit_stories,omitempty"`
	CanDeleteStories    *bool     `json:"can_delete_stories,omitempty"`
	CanManageTopics     *bool     `json:"can_manage_topics,omitempty"`
	CanManageTags       *bool     `json:"can_manage_tags,omitempty"` // 9.5

	// Bot API 9.2; for channels only. In a supergroup, setting only this right may demote an administrator; see
	// WithCanManageDirectMessages.
	CanManageDirectMessages *bool `json:"can_manage_direct_messages,omitempty"`

	// Bot API 10.3: manage the chat's welcome messages (a bot sends them directly).
	CanSendWelcomeMessages *bool `json:"can_send_welcome_messages,omitempty"`
}

// SetChatAdministratorCustomTitleRequest represents a setChatAdministratorCustomTitle request.
type SetChatAdministratorCustomTitleRequest struct {
	ChatID      tg.ChatID `json:"chat_id"`
	UserID      int64     `json:"user_id"`
	CustomTitle string    `json:"custom_title"`
}

// ================== Admin Methods ==================

// PromoteChatMember promotes or demotes a user in a supergroup or channel.
// Pass all boolean parameters as false to demote a user.
func (c *Client) PromoteChatMember(ctx context.Context, chatID tg.ChatID, userID int64, opts ...PromoteOption) error {
	if err := validateChatID(chatID); err != nil {
		return err
	}
	if err := validateUserID(userID); err != nil {
		return err
	}

	req := PromoteChatMemberRequest{
		ChatID: chatID,
		UserID: userID,
	}
	for _, opt := range opts {
		opt(&req)
	}

	return c.callJSON(ctx, "promoteChatMember", req, nil, extractChatID(chatID))
}

// PromoteChatMemberWithRights promotes a user with the given rights.
// This is a convenience method that applies ChatAdministratorRights.
// If CanManageDirectMessages is the only right set to true (and IsAnonymous is false), the call in a supergroup
// may demote an administrator; see WithCanManageDirectMessages.
func (c *Client) PromoteChatMemberWithRights(ctx context.Context, chatID tg.ChatID, userID int64, rights tg.ChatAdministratorRights) error {
	if err := validateChatID(chatID); err != nil {
		return err
	}
	if err := validateUserID(userID); err != nil {
		return err
	}

	req := PromoteChatMemberRequest{
		ChatID:              chatID,
		UserID:              userID,
		IsAnonymous:         &rights.IsAnonymous,
		CanManageChat:       &rights.CanManageChat,
		CanDeleteMessages:   &rights.CanDeleteMessages,
		CanManageVideoChats: &rights.CanManageVideoChats,
		CanRestrictMembers:  &rights.CanRestrictMembers,
		CanPromoteMembers:   &rights.CanPromoteMembers,
		CanChangeInfo:       &rights.CanChangeInfo,
		CanInviteUsers:      &rights.CanInviteUsers,
		CanPostMessages:     rights.CanPostMessages,
		CanEditMessages:     rights.CanEditMessages,
		CanPinMessages:      rights.CanPinMessages,
		CanPostStories:      rights.CanPostStories,
		CanEditStories:      rights.CanEditStories,
		CanDeleteStories:    rights.CanDeleteStories,
		CanManageTopics:     rights.CanManageTopics,
		CanManageTags:       rights.CanManageTags,

		CanManageDirectMessages: rights.CanManageDirectMessages,
		CanSendWelcomeMessages:  &rights.CanSendWelcomeMessages,
	}

	return c.callJSON(ctx, "promoteChatMember", req, nil, extractChatID(chatID))
}

// DemoteChatMember removes all admin privileges from a user.
// The Bot API asks a demote to pass false for all boolean parameters. DemoteChatMember sends false for all of them
// except is_anonymous, can_post_stories, can_edit_stories, can_delete_stories and can_manage_topics, which it
// omits. The open-source Bot API server reads each of these five, when omitted, as false, so the request is a full
// demote there.
func (c *Client) DemoteChatMember(ctx context.Context, chatID tg.ChatID, userID int64) error {
	if err := validateChatID(chatID); err != nil {
		return err
	}
	if err := validateUserID(userID); err != nil {
		return err
	}

	f := false
	req := PromoteChatMemberRequest{
		ChatID:              chatID,
		UserID:              userID,
		CanManageChat:       &f,
		CanDeleteMessages:   &f,
		CanManageVideoChats: &f,
		CanRestrictMembers:  &f,
		CanPromoteMembers:   &f,
		CanChangeInfo:       &f,
		CanInviteUsers:      &f,
		CanPostMessages:     &f,
		CanEditMessages:     &f,
		CanPinMessages:      &f,
		CanManageTags:       &f,

		CanManageDirectMessages: &f,
		CanSendWelcomeMessages:  &f,
	}

	return c.callJSON(ctx, "promoteChatMember", req, nil, extractChatID(chatID))
}

// SetChatAdministratorCustomTitle sets a custom title for an administrator.
// Max length: 16 characters, emoji are not allowed.
func (c *Client) SetChatAdministratorCustomTitle(ctx context.Context, chatID tg.ChatID, userID int64, customTitle string) error {
	if err := validateChatID(chatID); err != nil {
		return err
	}
	if err := validateUserID(userID); err != nil {
		return err
	}
	if utf8.RuneCountInString(customTitle) > 16 {
		return tg.NewValidationError("custom_title", "must be at most 16 characters")
	}

	return c.callJSON(ctx, "setChatAdministratorCustomTitle", SetChatAdministratorCustomTitleRequest{
		ChatID:      chatID,
		UserID:      userID,
		CustomTitle: customTitle,
	}, nil, extractChatID(chatID))
}

// ================== Options ==================

// PromoteOption configures PromoteChatMember.
type PromoteOption func(*PromoteChatMemberRequest)

// WithAnonymous sets whether the admin's presence is hidden.
func WithAnonymous(anonymous bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.IsAnonymous = &anonymous
	}
}

// WithCanManageChat grants ability to access chat settings.
func WithCanManageChat(can bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.CanManageChat = &can
	}
}

// WithCanDeleteMessages grants ability to delete messages.
func WithCanDeleteMessages(can bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.CanDeleteMessages = &can
	}
}

// WithCanManageVideoChats grants ability to manage video chats.
func WithCanManageVideoChats(can bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.CanManageVideoChats = &can
	}
}

// WithCanRestrictMembers grants ability to restrict members.
func WithCanRestrictMembers(can bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.CanRestrictMembers = &can
	}
}

// WithCanPromoteMembers grants ability to add new admins.
func WithCanPromoteMembers(can bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.CanPromoteMembers = &can
	}
}

// WithCanChangeInfo grants ability to change chat info.
func WithCanChangeInfo(can bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.CanChangeInfo = &can
	}
}

// WithCanInviteUsers grants ability to invite users.
func WithCanInviteUsers(can bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.CanInviteUsers = &can
	}
}

// WithCanPostMessages grants ability to post in channels.
func WithCanPostMessages(can bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.CanPostMessages = &can
	}
}

// WithCanEditMessages grants ability to edit messages in channels.
func WithCanEditMessages(can bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.CanEditMessages = &can
	}
}

// WithCanPinMessages grants ability to pin messages.
func WithCanPinMessages(can bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.CanPinMessages = &can
	}
}

// WithCanManageTopics grants ability to manage forum topics.
func WithCanManageTopics(can bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.CanManageTopics = &can
	}
}

// WithCanManageDirectMessages grants ability to manage the channel direct messages chat and decline suggested posts.
// Added in Bot API 9.2; for channels only. In a supergroup the open-source Bot API server drops this right, so a
// promote there that sets no other right and no is_anonymous asks for regular member status. If the bot has the
// needed rights (can_promote_members, can_restrict_members), it may demote an administrator, lift a member's
// restrictions, or lift a ban and then return an error (a bot cannot add a member).
func WithCanManageDirectMessages(can bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.CanManageDirectMessages = &can
	}
}

// WithCanManageTags grants ability to manage member tags.
// Added in Bot API 9.5.
func WithCanManageTags(can bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.CanManageTags = &can
	}
}

// WithCanSendWelcomeMessages grants the right to manage the chat's welcome messages (a bot sends them directly).
// Added in Bot API 10.3.
func WithCanSendWelcomeMessages(can bool) PromoteOption {
	return func(r *PromoteChatMemberRequest) {
		r.CanSendWelcomeMessages = &can
	}
}
