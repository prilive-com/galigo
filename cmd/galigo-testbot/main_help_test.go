package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/cmd/galigo-testbot/engine"
	"github.com/prilive-com/galigo/internal/testutil"
)

// T-tb-11 (B-25 slice 2c, TEST-PLAN §4): the help text that handleHelp really sends names the Bot
// API 10.0 range with the poll scenarios, the polls in the api100 line, and keeps the live-photos range.
func TestHandleHelp_Text(t *testing.T) {
	server := testutil.NewMockServer(t)
	server.On("/bot"+testutil.TestToken+"/sendMessage", func(w http.ResponseWriter, _ *http.Request) {
		testutil.ReplyMessage(w, 1)
	})
	adapter := engine.NewSenderAdapter(testutil.NewTestClient(t, server.BaseURL()))
	handleHelp(context.Background(), adapter, testutil.TestChatID)

	require.Equal(t, 1, server.CaptureCount())
	var body struct {
		Text string `json:"text"`
	}
	require.NoError(t, json.Unmarshal(server.LastCapture().Body, &body))
	lines := strings.Split(body.Text, "\n")
	assert.Contains(t, lines, "Bot API 10.0 (S51-S54, S57-S65):") // API100D T-tb-9
	assert.NotContains(t, body.Text, "S57-S62")
	assert.Contains(t, lines, "  live-photos - Live photos (S57-S59)")
	var api100 []string
	for _, l := range lines {
		if strings.HasPrefix(l, "  api100 ") {
			api100 = append(api100, l)
		}
	}
	require.Len(t, api100, 1)
	assert.Contains(t, api100[0], "polls")
	assert.Contains(t, lines, "Bot API 10.1 (S66, S67):") // API101A T-tb-9, API101D T-tb-6
	var api101 []string                                   // exactly one api101 line
	for _, l := range lines {
		if strings.HasPrefix(l, "  api101 ") {
			api101 = append(api101, l)
		}
	}
	assert.Equal(t, []string{"  api101 - All 10.1 tests (poll option links, rich messages)"}, api101) // API101A T-tb-9, API101D T-tb-6
	assert.Contains(t, lines, "Bot API 10.2 (S68, S69):")                                             // API102D T-tb-4, API102E
	var api102 []string
	for _, l := range lines {
		if strings.HasPrefix(l, "  api102 ") {
			api102 = append(api102, l)
		}
	}
	assert.Equal(t, []string{"  api102 - All 10.2 tests (rich message blocks and media)"}, api102) // API102D T-tb-4, API102E
	// B-65 65c T-routes: one api103 line under its heading.
	assert.Contains(t, lines, "Bot API 10.3 (S74 rich messages, S75 reply markup; the 10.3 ephemeral changes are in ephemeral, S73):")
	var api103 []string
	for _, l := range lines {
		if strings.HasPrefix(l, "  api103 ") {
			api103 = append(api103, l)
		}
	}
	assert.Equal(t, []string{"  api103 - Rich message buttons, button nodes, compact tables, expandable quotations, document blocks; reply markup"}, api103)
	// B-65 65f: one api104 line under its heading, after the 10.3 lines.
	h103 := slices.Index(lines, "Bot API 10.3 (S74 rich messages, S75 reply markup; the 10.3 ephemeral changes are in ephemeral, S73):")
	h104 := slices.Index(lines, "Bot API 10.4 (S76 widgets, refusal only; S77 rich quotes; S78 share theme backdrops; S79 unique gifts):")
	require.GreaterOrEqual(t, h104, 0, "no 10.4 heading")
	assert.Greater(t, h104, h103, "the 10.4 heading comes after the 10.3 heading")
	var api104 []string
	for _, l := range lines {
		if strings.HasPrefix(l, "  api104 ") {
			api104 = append(api104, l)
		}
	}
	require.Equal(t, []string{"  api104 - Widget methods: sendWidget, sendSharedWidget, answerWidgetQuery, editMessageWidgetData, editSharedWidgetData (refusal only); rich quotes (quote_rich_texts); share theme backdrops (getChatShareThemeBackdrops); unique gifts (getUniqueGift; deleteBusinessAccountGift refusal only)"}, api104)
	require.Greater(t, len(lines), h104+1)
	assert.Equal(t, api104[0], lines[h104+1], "the api104 line is under its heading")
	// B-143b B3b: one api105 line under its heading, after the 10.4 lines.
	h105 := slices.Index(lines, "Bot API 10.5 (S82 setMySettings with no parameters):")
	require.GreaterOrEqual(t, h105, 0, "no 10.5 heading")
	assert.Greater(t, h105, h104, "the 10.5 heading comes after the 10.4 heading")
	var api105 []string
	for _, l := range lines {
		if strings.HasPrefix(l, "  api105 ") {
			api105 = append(api105, l)
		}
	}
	require.Equal(t, []string{"  api105 - setMySettings with no parameters (changes no setting)"}, api105)
	require.Greater(t, len(lines), h105+1)
	assert.Equal(t, api105[0], lines[h105+1], "the api105 line is under its heading")

	// B-145 C3: the gifts line names S80 and its three methods (the business one refusal only).
	var giftsLine []string
	for _, l := range lines {
		if strings.HasPrefix(l, "  gifts ") {
			giftsLine = append(giftsLine, l)
		}
	}
	assert.Equal(t, []string{"  gifts             - Gift catalog (S23), owned gift lists (S80: getUserGifts, getChatGifts; getBusinessAccountGifts refusal only)"}, giftsLine)

	// B-48b2 T-help: the stars and paid-media lines.
	assert.Contains(t, lines, "  stars             - Star balance + transactions, invoice, paid media (S21, S22, S70)")
	assert.Contains(t, lines, "  paid-media        - Send paid media: photo, video, live photo (S70)")
	// B-48c1 T-help, B-48c2: the suggested-posts line.
	assert.Contains(t, lines, "  suggested-posts   - Suggested post parameters, approve and decline reach the server (S71, S72)")
	// B-65 65a T-help: the ephemeral line.
	assert.Contains(t, lines, "  ephemeral         - Ephemeral messages to the admin, sent and deleted (S73; bot must be admin)")
}
