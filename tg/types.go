package tg

import (
	"errors"
	"strconv"
)

// ChatID represents a Telegram chat identifier.
// Valid types: int64 (numeric ID) or string (channel username like "@channelusername")
type ChatID = any

// Editable represents anything that can be edited (message, callback, stored reference).
// Implement this interface to edit messages stored in your database.
type Editable interface {
	// MessageSig returns message identifier and chat ID.
	// For inline messages: return (inline_message_id, 0)
	// For regular messages: return (message_id as string, chat_id)
	MessageSig() (messageID string, chatID int64)
}

// Message represents a Telegram message.
type Message struct {
	MessageID             int                   `json:"message_id"`
	MessageThreadID       int                   `json:"message_thread_id,omitempty"`
	DirectMessagesTopic   *DirectMessagesTopic  `json:"direct_messages_topic,omitempty"` // 9.2: in a channel direct messages chat
	From                  *User                 `json:"from,omitempty"`
	SenderChat            *Chat                 `json:"sender_chat,omitempty"`
	ReceiverUser          *User                 `json:"receiver_user,omitempty"`        // 10.2: for ephemeral messages, the user who received the message
	EphemeralMessageID    int                   `json:"ephemeral_message_id,omitempty"` // 10.2: for ephemeral messages, its id in this chat (may be reused); MessageID is 0
	Date                  int64                 `json:"date"`
	Chat                  *Chat                 `json:"chat"`
	ForwardFrom           *User                 `json:"forward_from,omitempty"`      // replaced by forward_origin in the documented API (7.0); the server still sends it
	ForwardFromChat       *Chat                 `json:"forward_from_chat,omitempty"` // replaced by forward_origin in the documented API (7.0); the server still sends it
	ForwardDate           int64                 `json:"forward_date,omitempty"`      // replaced by forward_origin in the documented API (7.0); the server still sends it
	ForwardOrigin         *MessageOrigin        `json:"forward_origin,omitempty"`    // 7.0: for forwarded messages, the original message
	IsTopicMessage        bool                  `json:"is_topic_message,omitempty"`
	IsAutomaticForward    bool                  `json:"is_automatic_forward,omitempty"`
	ReplyToMessage        *Message              `json:"reply_to_message,omitempty"`
	ExternalReply         *ExternalReplyInfo    `json:"external_reply,omitempty"` // 7.0: the replied message, maybe from another chat or topic
	Quote                 *TextQuote            `json:"quote,omitempty"`          // 7.0: the quoted part of the replied message
	ViaBot                *User                 `json:"via_bot,omitempty"`
	EditDate              int64                 `json:"edit_date,omitempty"`
	HasProtectedContent   bool                  `json:"has_protected_content,omitempty"`
	IsPaidPost            bool                  `json:"is_paid_post,omitempty"` // a paid post: do not delete it for 24 hours or edit it (Bot API 9.2)
	MediaGroupID          string                `json:"media_group_id,omitempty"`
	AuthorSignature       string                `json:"author_signature,omitempty"`
	Text                  string                `json:"text,omitempty"`
	Entities              []MessageEntity       `json:"entities,omitempty"`
	SuggestedPostInfo     *SuggestedPostInfo    `json:"suggested_post_info,omitempty"`
	RichMessage           *RichMessage          `json:"rich_message,omitempty"` // 10.1
	Caption               string                `json:"caption,omitempty"`
	CaptionEntities       []MessageEntity       `json:"caption_entities,omitempty"`
	Photo                 []PhotoSize           `json:"photo,omitempty"`
	Document              *Document             `json:"document,omitempty"`
	PaidMedia             *PaidMediaInfo        `json:"paid_media,omitempty"` // 7.6
	Animation             *Animation            `json:"animation,omitempty"`
	Video                 *Video                `json:"video,omitempty"`
	LivePhoto             *LivePhoto            `json:"live_photo,omitempty"` // 10.0; Photo is also set (spec)
	Audio                 *Audio                `json:"audio,omitempty"`
	Voice                 *Voice                `json:"voice,omitempty"`
	Widget                *Widget               `json:"widget,omitempty"` // 10.4: an HTML widget; Caption may hold its caption
	Sticker               *Sticker              `json:"sticker,omitempty"`
	VideoNote             *VideoNote            `json:"video_note,omitempty"`
	Contact               *Contact              `json:"contact,omitempty"`
	Location              *Location             `json:"location,omitempty"`
	Venue                 *Venue                `json:"venue,omitempty"`
	Poll                  *Poll                 `json:"poll,omitempty"`
	NewChatMembers        []User                `json:"new_chat_members,omitempty"`
	LeftChatMember        *User                 `json:"left_chat_member,omitempty"`
	NewChatTitle          string                `json:"new_chat_title,omitempty"`
	NewChatPhoto          []PhotoSize           `json:"new_chat_photo,omitempty"`
	DeleteChatPhoto       bool                  `json:"delete_chat_photo,omitempty"`
	GroupChatCreated      bool                  `json:"group_chat_created,omitempty"`
	SupergroupChatCreated bool                  `json:"supergroup_chat_created,omitempty"`
	ChannelChatCreated    bool                  `json:"channel_chat_created,omitempty"`
	ChatOwnerLeft         *ChatOwnerLeft        `json:"chat_owner_left,omitempty"`         // 9.4
	ChatOwnerChanged      *ChatOwnerChanged     `json:"chat_owner_changed,omitempty"`      // 9.4
	WriteAccessAllowed    *WriteAccessAllowed   `json:"write_access_allowed,omitempty"`    // 10.5 inviter
	SenderTag             string                `json:"sender_tag,omitempty"`              // 9.5
	ManagedBotCreated     *ManagedBotCreated    `json:"managed_bot_created,omitempty"`     // 9.6
	PaidMessagesWaived    *PaidMessagesWaived   `json:"paid_messages_waived,omitempty"`    // 10.4
	PollOptionAdded       *PollOptionAdded      `json:"poll_option_added,omitempty"`       // 9.6
	PollOptionDeleted     *PollOptionDeleted    `json:"poll_option_deleted,omitempty"`     // 9.6
	ReplyToPollOptionID   string                `json:"reply_to_poll_option_id,omitempty"` // 9.6: persistent id of the option replied to
	GuestBotCallerUser    *User                 `json:"guest_bot_caller_user,omitempty"`   // 10.0: guest mode, the user who summoned the bot
	GuestBotCallerChat    *Chat                 `json:"guest_bot_caller_chat,omitempty"`   // 10.0: guest mode, the chat that summoned the bot
	CommunityChatAdded    *CommunityChatAdded   `json:"community_chat_added,omitempty"`    // 10.2
	CommunityChatJoined   *CommunityChatJoined  `json:"community_chat_joined,omitempty"`   // 10.3
	CommunityChatRemoved  *CommunityChatRemoved `json:"community_chat_removed,omitempty"`  // 10.2
	ReplyMarkup           *InlineKeyboardMarkup `json:"reply_markup,omitempty"`
	// GuestQueryID (Bot API 10.0) is set when the message belongs to the chat where this bot was summoned as a
	// guest. That chat may not coincide with other bot chats that share the same id. Answer it with
	// Client.AnswerGuestQuery; do not use its chat id as a normal chat, and do not edit the message through
	// Editable or MessageSig, because they would target that chat id.
	GuestQueryID string `json:"guest_query_id,omitempty"`

	// Suggested post service messages (Bot API 9.2), in a channel direct messages chat. SuggestedPostInfo (above)
	// is set on the suggested post itself.
	SuggestedPostApproved       *SuggestedPostApproved       `json:"suggested_post_approved,omitempty"`
	SuggestedPostApprovalFailed *SuggestedPostApprovalFailed `json:"suggested_post_approval_failed,omitempty"`
	SuggestedPostDeclined       *SuggestedPostDeclined       `json:"suggested_post_declined,omitempty"`
	SuggestedPostPaid           *SuggestedPostPaid           `json:"suggested_post_paid,omitempty"`
	SuggestedPostRefunded       *SuggestedPostRefunded       `json:"suggested_post_refunded,omitempty"`

	TonWalletTransfer *TonWalletTransfer `json:"ton_wallet_transfer,omitempty"` // 10.4: a TON transfer (service message)
}

// MessageSig implements Editable.
func (m *Message) MessageSig() (string, int64) {
	if m == nil {
		return "", 0
	}
	var chatID int64
	if m.Chat != nil {
		chatID = m.Chat.ID
	}
	return strconv.Itoa(m.MessageID), chatID
}

var _ Editable = (*Message)(nil)

// User represents a Telegram user or bot.
type User struct {
	ID                         int64  `json:"id"`
	IsBot                      bool   `json:"is_bot"`
	FirstName                  string `json:"first_name"`
	LastName                   string `json:"last_name,omitempty"`
	Username                   string `json:"username,omitempty"`
	LanguageCode               string `json:"language_code,omitempty"`
	IsPremium                  bool   `json:"is_premium,omitempty"`
	AddedToAttachmentMenu      bool   `json:"added_to_attachment_menu,omitempty"`
	CanJoinGroups              bool   `json:"can_join_groups,omitempty"`
	CanReadAllGroupMessages    bool   `json:"can_read_all_group_messages,omitempty"`
	SupportsInlineQueries      bool   `json:"supports_inline_queries,omitempty"`
	AllowsUsersToCreateTopics  bool   `json:"allows_users_to_create_topics,omitempty"` // 9.4
	CanManageBots              bool   `json:"can_manage_bots,omitempty"`               // 9.6: getMe only
	SupportsGuestQueries       bool   `json:"supports_guest_queries,omitempty"`        // 10.0: getMe only
	SupportsJoinRequestQueries bool   `json:"supports_join_request_queries,omitempty"` // 10.1: getMe only
}

// Chat represents a Telegram chat.
type Chat struct {
	ID                                 int64      `json:"id"`
	Type                               string     `json:"type"`
	Title                              string     `json:"title,omitempty"`
	Username                           string     `json:"username,omitempty"`
	FirstName                          string     `json:"first_name,omitempty"`
	LastName                           string     `json:"last_name,omitempty"`
	IsForum                            bool       `json:"is_forum,omitempty"`
	IsDirectMessages                   bool       `json:"is_direct_messages,omitempty"` // 9.2: the direct messages chat of a channel
	Photo                              *ChatPhoto `json:"photo,omitempty"`
	ActiveUsernames                    []string   `json:"active_usernames,omitempty"`
	Bio                                string     `json:"bio,omitempty"`
	HasPrivateForwards                 bool       `json:"has_private_forwards,omitempty"`
	HasRestrictedVoiceAndVideoMessages bool       `json:"has_restricted_voice_and_video_messages,omitempty"`
	JoinToSendMessages                 bool       `json:"join_to_send_messages,omitempty"`
	JoinByRequest                      bool       `json:"join_by_request,omitempty"`
	Description                        string     `json:"description,omitempty"`
	InviteLink                         string     `json:"invite_link,omitempty"`
	PinnedMessage                      *Message   `json:"pinned_message,omitempty"`
	SlowModeDelay                      int        `json:"slow_mode_delay,omitempty"`
	MessageAutoDeleteTime              int        `json:"message_auto_delete_time,omitempty"`
	HasProtectedContent                bool       `json:"has_protected_content,omitempty"`
	StickerSetName                     string     `json:"sticker_set_name,omitempty"`
	CanSetStickerSet                   bool       `json:"can_set_sticker_set,omitempty"`
	LinkedChatID                       int64      `json:"linked_chat_id,omitempty"`
}

// ChatPhoto represents a chat photo.
type ChatPhoto struct {
	SmallFileID       string `json:"small_file_id"`
	SmallFileUniqueID string `json:"small_file_unique_id"`
	BigFileID         string `json:"big_file_id"`
	BigFileUniqueID   string `json:"big_file_unique_id"`
}

// MessageEntity represents a special entity in a text message.
type MessageEntity struct {
	// Type is the entity type as the spec names it, for example "bold" or "url". Bot API 10.4 added "ton_address"
	// and "bank_card_number".
	Type           string `json:"type"`
	Offset         int    `json:"offset"`
	Length         int    `json:"length"`
	URL            string `json:"url,omitempty"`
	User           *User  `json:"user,omitempty"`
	Language       string `json:"language,omitempty"`
	CustomEmojiID  string `json:"custom_emoji_id,omitempty"`
	UnixTime       int64  `json:"unix_time,omitempty"`        // 9.5: date_time entity
	DateTimeFormat string `json:"date_time_format,omitempty"` // 9.5: date_time entity
}

// PhotoSize represents one size of a photo or thumbnail.
type PhotoSize struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// Document represents a general file.
type Document struct {
	FileID       string     `json:"file_id"`
	FileUniqueID string     `json:"file_unique_id"`
	Thumbnail    *PhotoSize `json:"thumbnail,omitempty"`
	FileName     string     `json:"file_name,omitempty"`
	MimeType     string     `json:"mime_type,omitempty"`
	FileSize     int64      `json:"file_size,omitempty"`
}

// Video represents a video file.
type Video struct {
	FileID       string         `json:"file_id"`
	FileUniqueID string         `json:"file_unique_id"`
	Width        int            `json:"width"`
	Height       int            `json:"height"`
	Duration     int            `json:"duration"`
	Thumbnail    *PhotoSize     `json:"thumbnail,omitempty"`
	FileName     string         `json:"file_name,omitempty"`
	MimeType     string         `json:"mime_type,omitempty"`
	FileSize     int64          `json:"file_size,omitempty"`
	Qualities    []VideoQuality `json:"qualities,omitempty"` // 9.4
}

// LivePhoto represents a live photo (Bot API 10.0): a short video with its static photo.
// FileID and FileUniqueID identify the video; Photo holds the sizes of the static photo.
type LivePhoto struct {
	Photo        []PhotoSize `json:"photo,omitempty"`
	FileID       string      `json:"file_id"`
	FileUniqueID string      `json:"file_unique_id"`
	Width        int         `json:"width"`
	Height       int         `json:"height"`
	Duration     int         `json:"duration"`
	MimeType     string      `json:"mime_type,omitempty"`
	FileSize     int64       `json:"file_size,omitempty"` // up to 52 bits (spec)
}

// Audio represents an audio file.
type Audio struct {
	FileID       string     `json:"file_id"`
	FileUniqueID string     `json:"file_unique_id"`
	Duration     int        `json:"duration"`
	Performer    string     `json:"performer,omitempty"`
	Title        string     `json:"title,omitempty"`
	FileName     string     `json:"file_name,omitempty"`
	MimeType     string     `json:"mime_type,omitempty"`
	FileSize     int64      `json:"file_size,omitempty"`
	Thumbnail    *PhotoSize `json:"thumbnail,omitempty"`
}

// Voice represents a voice note.
type Voice struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Duration     int    `json:"duration"`
	MimeType     string `json:"mime_type,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// VideoNote represents a video message.
type VideoNote struct {
	FileID       string     `json:"file_id"`
	FileUniqueID string     `json:"file_unique_id"`
	Length       int        `json:"length"`
	Duration     int        `json:"duration"`
	Thumbnail    *PhotoSize `json:"thumbnail,omitempty"`
	FileSize     int64      `json:"file_size,omitempty"`
}

// Contact represents a phone contact.
type Contact struct {
	PhoneNumber string `json:"phone_number"`
	FirstName   string `json:"first_name"`
	LastName    string `json:"last_name,omitempty"`
	UserID      int64  `json:"user_id,omitempty"`
	Vcard       string `json:"vcard,omitempty"`
}

// Location represents a point on the map.
type Location struct {
	Longitude            float64 `json:"longitude"`
	Latitude             float64 `json:"latitude"`
	HorizontalAccuracy   float64 `json:"horizontal_accuracy,omitempty"`
	LivePeriod           int     `json:"live_period,omitempty"`
	Heading              int     `json:"heading,omitempty"`
	ProximityAlertRadius int     `json:"proximity_alert_radius,omitempty"`
}

// Venue represents a venue.
type Venue struct {
	Location        Location `json:"location"`
	Title           string   `json:"title"`
	Address         string   `json:"address"`
	FoursquareID    string   `json:"foursquare_id,omitempty"`
	FoursquareType  string   `json:"foursquare_type,omitempty"`
	GooglePlaceID   string   `json:"google_place_id,omitempty"`
	GooglePlaceType string   `json:"google_place_type,omitempty"`
}

// Poll represents a poll.
type Poll struct {
	ID                    string       `json:"id"`
	Question              string       `json:"question"`
	Options               []PollOption `json:"options"`
	TotalVoterCount       int          `json:"total_voter_count"`
	IsClosed              bool         `json:"is_closed"`
	IsAnonymous           bool         `json:"is_anonymous"`
	Type                  string       `json:"type"`
	AllowsMultipleAnswers bool         `json:"allows_multiple_answers"`
	// Deprecated: Use CorrectOptionIDs (Bot API 9.6). Telegram leaves correct_option_id out for a quiz with
	// several correct answers, and then this field is 0, which reads like "option 0".
	CorrectOptionID     int             `json:"correct_option_id,omitempty"`
	Explanation         string          `json:"explanation,omitempty"`
	ExplanationEntities []MessageEntity `json:"explanation_entities,omitempty"`
	OpenPeriod          int             `json:"open_period,omitempty"`
	CloseDate           int64           `json:"close_date,omitempty"`
	CorrectOptionIDs    []int           `json:"correct_option_ids,omitempty"`   // 9.6: quiz only, when known to the bot
	AllowsRevoting      bool            `json:"allows_revoting"`                // 9.6
	MembersOnly         bool            `json:"members_only"`                   // 10.0: voting only for channel members
	CountryCodes        []string        `json:"country_codes,omitempty"`        // 10.0: two-letter country codes of allowed voters
	ExplanationMedia    *PollMedia      `json:"explanation_media,omitempty"`    // 10.0: quiz only
	Media               *PollMedia      `json:"media,omitempty"`                // 10.0: media of the poll description
	Description         string          `json:"description,omitempty"`          // 9.6
	DescriptionEntities []MessageEntity `json:"description_entities,omitempty"` // 9.6
}

// PollOption contains information about one answer option in a poll.
type PollOption struct {
	Text         string     `json:"text"`
	Media        *PollMedia `json:"media,omitempty"` // 10.0
	VoterCount   int        `json:"voter_count"`
	PersistentID string     `json:"persistent_id"`           // 9.6: stays the same when options are added or deleted
	AddedByUser  *User      `json:"added_by_user,omitempty"` // 9.6
	AddedByChat  *Chat      `json:"added_by_chat,omitempty"` // 9.6
	AdditionDate int64      `json:"addition_date,omitempty"` // 9.6
}

// PollMedia is a media in a poll, a poll option or a quiz explanation (Bot API 10.0; link 10.1). At most one
// field is set.
type PollMedia struct {
	Animation *Animation  `json:"animation,omitempty"`
	Audio     *Audio      `json:"audio,omitempty"`
	Document  *Document   `json:"document,omitempty"`
	Link      *Link       `json:"link,omitempty"` // 10.1: poll options only
	LivePhoto *LivePhoto  `json:"live_photo,omitempty"`
	Location  *Location   `json:"location,omitempty"`
	Photo     []PhotoSize `json:"photo,omitempty"`
	Sticker   *Sticker    `json:"sticker,omitempty"`
	Venue     *Venue      `json:"venue,omitempty"`
	Video     *Video      `json:"video,omitempty"`
}

// Link is an HTTP link (Bot API 10.1), the media of a poll option.
type Link struct {
	URL string `json:"url"`
}

// PollOptionAdded is a service message: an option was added to a poll. Added in Bot API 9.6.
// PollMessage is a MaybeInaccessibleMessage in the API: an inaccessible message has Date 0.
type PollOptionAdded struct {
	PollMessage        *Message        `json:"poll_message,omitempty"`
	OptionPersistentID string          `json:"option_persistent_id"`
	OptionText         string          `json:"option_text"`
	OptionTextEntities []MessageEntity `json:"option_text_entities,omitempty"`
}

// PollOptionDeleted is a service message: an option was deleted from a poll. Added in Bot API 9.6.
// PollMessage is a MaybeInaccessibleMessage in the API: an inaccessible message has Date 0.
type PollOptionDeleted struct {
	PollMessage        *Message        `json:"poll_message,omitempty"`
	OptionPersistentID string          `json:"option_persistent_id"`
	OptionText         string          `json:"option_text"`
	OptionTextEntities []MessageEntity `json:"option_text_entities,omitempty"`
}

// MessageID represents a message identifier (returned by copyMessage).
type MessageID struct {
	MessageID int `json:"message_id"`
}

// StoredMessage is a helper for implementing Editable with database-stored messages.
type StoredMessage struct {
	MsgID  int   `json:"message_id"`
	ChatID int64 `json:"chat_id"`
}

// MessageSig implements Editable.
func (m StoredMessage) MessageSig() (string, int64) {
	return strconv.Itoa(m.MsgID), m.ChatID
}

var _ Editable = StoredMessage{}

// InlineMessage represents an inline message reference.
type InlineMessage struct {
	InlineMessageID string `json:"inline_message_id"`
}

// MessageSig implements Editable for inline messages.
func (m InlineMessage) MessageSig() (string, int64) {
	return m.InlineMessageID, 0
}

var _ Editable = InlineMessage{}

// File represents a file ready to be downloaded.
type File struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	FileSize     int64  `json:"file_size,omitempty"`
	FilePath     string `json:"file_path,omitempty"`
}

// UserProfilePhotos represents a user's profile pictures.
type UserProfilePhotos struct {
	TotalCount int           `json:"total_count"`
	Photos     [][]PhotoSize `json:"photos"`
}

// UserProfileAudios contains a list of profile audios for a user.
// Added in Bot API 9.4.
type UserProfileAudios struct {
	TotalCount int     `json:"total_count"`
	Audios     []Audio `json:"audios"`
}

// VideoQuality represents an available quality version of a video.
// Added in Bot API 9.4.
type VideoQuality struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	Codec        string `json:"codec"` // "h264", "h265", "av01"
	FileSize     int64  `json:"file_size,omitempty"`
}

// ChatOwnerLeft is a service message: the chat owner left the chat.
// Added in Bot API 9.4.
type ChatOwnerLeft struct {
	NewOwner *User `json:"new_owner,omitempty"`
}

// ChatOwnerChanged is a service message: chat ownership has transferred.
// Added in Bot API 9.4.
type ChatOwnerChanged struct {
	NewOwner *User `json:"new_owner"`
}

// WriteAccessAllowed is a service message: a user allowed the bot to write messages after adding it to the attachment
// or side menu, launching a Web App from a link, or accepting an explicit request from a Web App sent by the method
// requestWriteAccess; or the bot's owner invited the user to the private chat with the bot (Inviter, Bot API 10.5).
type WriteAccessAllowed struct {
	FromRequest        bool   `json:"from_request,omitempty"`         // true if the user accepted a Web App's requestWriteAccess
	WebAppName         string `json:"web_app_name,omitempty"`         // the Web App launched from a link, if any
	FromAttachmentMenu bool   `json:"from_attachment_menu,omitempty"` // true if the bot was added to the attachment or side menu
	Inviter            *User  `json:"inviter,omitempty"`              // the bot's owner, if the owner invited the user (Bot API 10.5)
}

// Sticker represents a sticker.
type Sticker struct {
	FileID           string        `json:"file_id"`
	FileUniqueID     string        `json:"file_unique_id"`
	Type             string        `json:"type"` // "regular", "mask", "custom_emoji"
	Width            int           `json:"width"`
	Height           int           `json:"height"`
	IsAnimated       bool          `json:"is_animated"`
	IsVideo          bool          `json:"is_video"`
	Thumbnail        *PhotoSize    `json:"thumbnail,omitempty"`
	Emoji            string        `json:"emoji,omitempty"`
	SetName          string        `json:"set_name,omitempty"`
	PremiumAnimation *File         `json:"premium_animation,omitempty"`
	MaskPosition     *MaskPosition `json:"mask_position,omitempty"`
	CustomEmojiID    string        `json:"custom_emoji_id,omitempty"`
	NeedsRepainting  bool          `json:"needs_repainting,omitempty"`
	FileSize         int64         `json:"file_size,omitempty"`
}

// ReplyParameters describes reply behavior for a message.
type ReplyParameters struct {
	MessageID                int             `json:"message_id,omitempty"` // 10.2: optional; required if EphemeralMessageID is not set
	ChatID                   any             `json:"chat_id,omitempty"`
	EphemeralMessageID       int             `json:"ephemeral_message_id,omitempty"` // 10.2: incoming ephemeral message to reply to; required if MessageID is not set
	AllowSendingWithoutReply bool            `json:"allow_sending_without_reply,omitempty"`
	Quote                    string          `json:"quote,omitempty"`
	QuoteParseMode           string          `json:"quote_parse_mode,omitempty"`
	QuoteEntities            []MessageEntity `json:"quote_entities,omitempty"`
	// QuoteRichTexts (Bot API 10.4) are the quoted parts of a rich message to reply to: one element for each quoted
	// text of the message, in order of appearance. Only plain text, bold, italic, underline, strikethrough, spoiler,
	// subscript, superscript, date time, custom emoji, mathematical expression and arrays of them are kept in the
	// quote; other kinds are replaced with their text. Up to 32 quoted texts with a total length up to 1024
	// characters. galigo does not check them; the server does. If non-empty, then Quote, QuoteParseMode and
	// QuoteEntities are ignored.
	QuoteRichTexts []RichText `json:"quote_rich_texts,omitempty"`
	// QuotePosition is the position of the quote in the original message, in UTF-16 code units. For a quote from a
	// rich message it is the position in the text made by joining the plain texts of all quotable texts with line
	// feeds.
	QuotePosition int    `json:"quote_position,omitempty"`
	PollOptionID  string `json:"poll_option_id,omitempty"` // 9.6: persistent id of a poll option to reply to
}

// LinkPreviewOptions describes options for link preview generation.
// These are rendering hints - Telegram may ignore them based on URL
// availability, metadata, or user settings.
//
// https://core.telegram.org/bots/api#linkpreviewoptions
type LinkPreviewOptions struct {
	IsDisabled       bool   `json:"is_disabled,omitempty"`
	URL              string `json:"url,omitempty"`
	PreferSmallMedia bool   `json:"prefer_small_media,omitempty"`
	PreferLargeMedia bool   `json:"prefer_large_media,omitempty"`
	ShowAboveText    bool   `json:"show_above_text,omitempty"`
}

// Validate checks for invalid option combinations.
func (o *LinkPreviewOptions) Validate() error {
	if o == nil {
		return nil
	}
	if o.PreferSmallMedia && o.PreferLargeMedia {
		return errors.New("link_preview_options: PreferSmallMedia and PreferLargeMedia are mutually exclusive")
	}
	return nil
}

// MaskPosition describes the position of a mask on a face.
type MaskPosition struct {
	Point  string  `json:"point"` // "forehead", "eyes", "mouth", "chin"
	XShift float64 `json:"x_shift"`
	YShift float64 `json:"y_shift"`
	Scale  float64 `json:"scale"`
}

// Animation represents an animation file (GIF or H.264/MPEG-4 AVC video without sound).
type Animation struct {
	FileID       string     `json:"file_id"`
	FileUniqueID string     `json:"file_unique_id"`
	Width        int        `json:"width"`
	Height       int        `json:"height"`
	Duration     int        `json:"duration"`
	Thumbnail    *PhotoSize `json:"thumbnail,omitempty"`
	FileName     string     `json:"file_name,omitempty"`
	MimeType     string     `json:"mime_type,omitempty"`
	FileSize     int64      `json:"file_size,omitempty"`
}

// Dice represents an animated emoji that displays a random value.
type Dice struct {
	Emoji string `json:"emoji"`
	Value int    `json:"value"`
}
