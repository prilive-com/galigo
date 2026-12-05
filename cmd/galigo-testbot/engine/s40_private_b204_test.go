package engine

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-204: the S40 (getChat) evidence holds no unique gift color and no paid message star count, only whether each is
// set. Each planted value below is found nowhere else in the repository. Every assertion message starts with its ID
// ([b204:<id>]).
const (
	b204Group   int64 = -1007700000204 // a supergroup
	b204Channel int64 = -1007700000205 // a channel
	b204Stars         = 7204123        // the planted star count (0x6DED1B)
)

// b204Colors returns the planted colors with every field set.
func b204Colors() *tg.UniqueGiftColors {
	return &tg.UniqueGiftColors{
		ModelCustomEmojiID:    "B204ModelEmoji",
		SymbolCustomEmojiID:   "B204SymbolEmoji",
		LightThemeMainColor:   0xB204A1,
		LightThemeOtherColors: []int{0xD204C3},
		DarkThemeMainColor:    0xC204B2,
		DarkThemeOtherColors:  []int{0xE204D4},
	}
}

// b204Result runs S40 on the fake for the target chatID and checks the whole result and the one request.
func b204Result(t *testing.T, chatID int64, chat *tg.ChatFullInfo, want map[string]any) {
	t.Helper()
	f := &fakeB189{chat: chat}
	res, err := (&VerifyChatInfo94Step{}).Execute(context.Background(), NewRuntime(f, chatID, b189Admin))
	require.NoError(t, err, "[b204:no-error] the step returns no error")
	assert.Equal(t, &StepResult{Method: "getChat", Evidence: want}, res, "[b204:exact] the whole step result")
	assert.Equal(t, []string{fmt.Sprintf("getChat %d", chatID)}, f.calls, "[b204:calls] the step makes one request to its target")
}

func TestB204_S40(t *testing.T) {
	want := func(chatID any, typ string, colors, stars bool) map[string]any {
		return map[string]any{"chat_id": chatID, "chat_type": typ, "has_first_profile_audio": false,
			"has_unique_gift_colors": colors, "has_paid_message_star_count": stars}
	}
	private := func(colors *tg.UniqueGiftColors, stars int) *tg.ChatFullInfo {
		return &tg.ChatFullInfo{ID: b189Chat, Type: "private", UniqueGiftColors: colors, PaidMessageStarCount: stars}
	}
	group := func(colors *tg.UniqueGiftColors, stars int) *tg.ChatFullInfo {
		return &tg.ChatFullInfo{ID: b204Group, Type: "supergroup", Title: "G", UniqueGiftColors: colors,
			PaidMessageStarCount: stars}
	}
	channel := func(colors *tg.UniqueGiftColors, stars int) *tg.ChatFullInfo {
		return &tg.ChatFullInfo{ID: b204Channel, Type: "channel", Title: "C", UniqueGiftColors: colors,
			PaidMessageStarCount: stars}
	}
	for _, c := range []struct {
		name   string
		chatID int64
		chat   *tg.ChatFullInfo
		want   map[string]any
	}{
		{"both_set", b189Chat, private(b204Colors(), b204Stars), want("private", "private", true, true)},
		{"colors_only", b189Chat, private(b204Colors(), 0), want("private", "private", true, false)},
		{"stars_only", b189Chat, private(nil, b204Stars), want("private", "private", false, true)},
		{"empty_colors", b189Chat, private(&tg.UniqueGiftColors{}, 0), want("private", "private", true, false)},
		{"negative_stars", b189Chat, private(nil, -41), want("private", "private", false, true)}, // a decoder boundary
		{"neither", b189Chat, private(nil, 0), want("private", "private", false, false)},
		{"group", b204Group, group(b204Colors(), b204Stars), want(b204Group, "supergroup", true, true)},
		{"channel_stars_only", b204Channel, channel(nil, b204Stars), want(b204Channel, "channel", false, true)},
		{"channel_colors_only", b204Channel, channel(b204Colors(), 0), want(b204Channel, "channel", true, false)},
		{"group_stars_only", b204Group, group(nil, b204Stars), want(b204Group, "supergroup", false, true)},
	} {
		t.Run(c.name, func(t *testing.T) { b204Result(t, c.chatID, c.chat, c.want) })
	}
}
