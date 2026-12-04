package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-189 (TEST-PLAN rows R1-R7, R9): the evidence of S39 (getUserProfileAudios) and S40 (getChat) holds no value of a
// profile audio, only whether the first audio has a title and whether a first profile audio is set. Each planted value
// below is found nowhere else in the repository. Every assertion message starts with its ID ([b189:<id>], TEST-PLAN §3).
const (
	b189Admin int64 = 7700000189 // the first admin
	b189Chat  int64 = 7700000289 // the test chat, distinct from the admin so a wrong target is seen (O-T1-03)
)

// b189Audio returns an audio with every field set from the planted set "Alpha" or "Bravo".
func b189Audio(set string) tg.Audio {
	n := map[string]int{"Alpha": 1, "Bravo": 2}[set]
	return tg.Audio{
		FileID:       "B189FileId" + set,
		FileUniqueID: "B189Uniq" + set,
		Duration:     4189000 + n,
		Performer:    "B189Perf" + set,
		Title:        "B189Song-" + set,
		FileName:     "B189" + set + ".mp3",
		MimeType:     "audio/b189" + map[string]string{"Alpha": "alpha", "Bravo": "bravo"}[set],
		FileSize:     int64(4189100 + n),
		Thumbnail: &tg.PhotoSize{FileID: "B189Thumb" + set, FileUniqueID: "B189ThumbU" + set,
			Width: 4189200 + n, Height: 4189300 + n, FileSize: int64(4189400 + n)},
	}
}

// b189Canary matches the 16 planted texts and the 10 planted numbers (whole numbers only).
var b189Canary = regexp.MustCompile(`B189(FileId|Uniq|Perf|Song-|ThumbU?)(Alpha|Bravo)|B189(Alpha|Bravo)\.mp3|` +
	`audio/b189(alpha|bravo)|\b4189[0-4]0[12]\b`)

// fakeB189 answers the two reads from its fields and records each call; any other method panics (nil SenderClient).
type fakeB189 struct {
	SenderClient
	audios *tg.UserProfileAudios
	chat   *tg.ChatFullInfo
	err    error
	calls  []string
}

func (f *fakeB189) GetUserProfileAudios(_ context.Context, userID int64) (*tg.UserProfileAudios, error) {
	f.calls = append(f.calls, fmt.Sprintf("getUserProfileAudios %d", userID))
	if f.err != nil {
		return nil, f.err
	}
	return f.audios, nil
}

func (f *fakeB189) GetChat(_ context.Context, chatID int64) (*tg.ChatFullInfo, error) {
	f.calls = append(f.calls, fmt.Sprintf("getChat %d", chatID))
	if f.err != nil {
		return nil, f.err
	}
	return f.chat, nil
}

var (
	b189S39Call = fmt.Sprintf("getUserProfileAudios %d", b189Admin)
	b189S40Call = fmt.Sprintf("getChat %d", b189Chat)
)

// b189Result runs one step on the fake and checks the whole result (A-T1-08), the one request (O-T1-03) and that no
// planted value is printed; it returns the two printed forms of the result.
func b189Result(t *testing.T, step Step, f *fakeB189, method, call string, want map[string]any) [2]string {
	t.Helper()
	res, err := step.Execute(context.Background(), NewRuntime(f, b189Chat, b189Admin))
	require.NoError(t, err, "[b189:no-error] the step returns no error")
	assert.Equal(t, &StepResult{Method: method, Evidence: want}, res, "[b189:exact] the whole step result")
	assert.Equal(t, []string{call}, f.calls, "[b189:calls] the step makes one request to its target")
	j, err := json.Marshal(res)
	require.NoError(t, err, "[b189:marshal] the result marshals")
	out := [2]string{fmt.Sprint(res, res.Evidence), string(j)}
	assert.NotRegexp(t, b189Canary, out[0]+"\n"+out[1], "[b189:canary] a planted profile audio value is printed")
	return out
}

func TestB189_S39(t *testing.T) {
	want := func(total, count int, hasTitle any) map[string]any {
		m := map[string]any{"user": "first_admin", "total_count": total, "audio_count": count}
		if hasTitle != nil {
			m["has_first_audio_title"] = hasTitle
		}
		return m
	}
	s39 := func(t *testing.T, w map[string]any, total int, audios ...tg.Audio) [2]string {
		t.Helper()
		f := &fakeB189{audios: &tg.UserProfileAudios{TotalCount: total, Audios: audios}}
		return b189Result(t, &GetUserProfileAudiosStep{}, f, "getUserProfileAudios", b189S39Call, w)
	}

	// R1: a title, an empty performer and file name; total_count differs from the list length; a pair A/B.
	t.Run("title_set", func(t *testing.T) {
		var out [2][2]string
		for i, set := range []string{"Alpha", "Bravo"} {
			a := b189Audio(set)
			a.Performer, a.FileName = "", ""
			out[i] = s39(t, want(3, 1, true), 3, a)
		}
		assert.Equal(t, out[0], out[1], "[b189:pair] the A and B outputs differ only in the planted values")
	})

	// R2: an empty title with a performer and a file name set.
	t.Run("title_empty", func(t *testing.T) {
		a := b189Audio("Alpha")
		a.Title = ""
		s39(t, want(1, 1, false), 1, a)
	})

	// R2b: a title of one space is a title (PLAN §5: Title != ""), on an audio with only the required fields and
	// duration 0 (no thumbnail, performer or file name; O-T2-07, A-T2-04, O-T3-08).
	t.Run("title_space", func(t *testing.T) {
		s39(t, want(1, 1, true), 1, tg.Audio{FileID: "B189FileIdAlpha", FileUniqueID: "B189UniqAlpha", Title: " "})
	})

	// R3a, R3b: only the first audio decides.
	t.Run("first_has_title", func(t *testing.T) {
		second := b189Audio("Bravo")
		second.Title = ""
		s39(t, want(2, 2, true), 2, b189Audio("Alpha"), second)
	})
	t.Run("second_has_title", func(t *testing.T) {
		first := b189Audio("Alpha")
		first.Title = ""
		s39(t, want(2, 2, false), 2, first, b189Audio("Bravo"))
	})

	// R6, R6b: no audio, today's map with no boolean key; the server's total is kept when the list is empty. R6 has a
	// nil list; R6b a non-nil empty list, as a decoded `"audios": []` gives (O-C1-03).
	t.Run("no_audio", func(t *testing.T) { s39(t, want(0, 0, nil), 0) })
	t.Run("empty_list_total", func(t *testing.T) { s39(t, want(3, 0, nil), 3, []tg.Audio{}...) })

	// R9: no first admin: the step skips before any request (O-T2-08).
	t.Run("no_admin", func(t *testing.T) {
		f := &fakeB189{audios: &tg.UserProfileAudios{TotalCount: 1, Audios: []tg.Audio{b189Audio("Alpha")}}}
		res, err := (&GetUserProfileAudiosStep{}).Execute(context.Background(), NewRuntime(f, b189Chat, 0))
		assert.Nil(t, res, "[b189:nil-result] no result")
		assert.Equal(t, Skip("no AdminUserID available for getUserProfileAudios"), err, "[b189:skip] the step skips")
		assert.Empty(t, f.calls, "[b189:calls] no request")
	})
}

func TestB189_S40(t *testing.T) {
	want := func(has bool) map[string]any {
		return map[string]any{"chat_id": "private", "chat_type": "private", "has_first_profile_audio": has,
			"has_unique_gift_colors": true, "unique_gift_colors_light_main": 0x123456,
			"unique_gift_colors_dark_main": 0x654321, "paid_message_star_count": 77}
	}
	s40 := func(t *testing.T, w map[string]any, audio *tg.Audio, colors *tg.UniqueGiftColors, stars int) [2]string {
		t.Helper()
		f := &fakeB189{chat: &tg.ChatFullInfo{ID: b189Chat, Type: "private", FirstProfileAudio: audio,
			UniqueGiftColors: colors, PaidMessageStarCount: stars}}
		return b189Result(t, &VerifyChatInfo94Step{}, f, "getChat", b189S40Call, w)
	}
	colors := &tg.UniqueGiftColors{LightThemeMainColor: 0x123456, DarkThemeMainColor: 0x654321}

	// R4: a first profile audio with every field planted; a pair A/B.
	t.Run("with_audio", func(t *testing.T) {
		var out [2][2]string
		for i, set := range []string{"Alpha", "Bravo"} {
			a := b189Audio(set)
			out[i] = s40(t, want(true), &a, colors, 77)
		}
		assert.Equal(t, out[0], out[1], "[b189:pair] the A and B outputs differ only in the planted values")
	})

	// R5: no first profile audio.
	t.Run("without_audio", func(t *testing.T) { s40(t, want(false), nil, colors, 77) })

	// R5b: a minimal first profile audio (file ids only, no title, duration 0) is still "set", also with no gift colors
	// and a star count of 0 (O-T2-09, O-T3-09).
	t.Run("minimal_audio", func(t *testing.T) {
		w := map[string]any{"chat_id": "private", "chat_type": "private", "has_first_profile_audio": true,
			"has_unique_gift_colors": false, "paid_message_star_count": 0}
		s40(t, w, &tg.Audio{FileID: "B189FileIdAlpha", FileUniqueID: "B189UniqAlpha"}, nil, 0)
	})
}

// R7: each step returns the fake's error itself (not wrapped, not a copy), no result, after exactly one request.
func TestB189_Errors(t *testing.T) {
	for _, c := range []struct {
		name, call string
		step       Step
	}{{"s39", b189S39Call, &GetUserProfileAudiosStep{}}, {"s40", b189S40Call, &VerifyChatInfo94Step{}}} {
		t.Run(c.name, func(t *testing.T) {
			want := errors.New("b189 fixed failure")
			f := &fakeB189{err: want}
			res, err := c.step.Execute(context.Background(), NewRuntime(f, b189Chat, b189Admin))
			assert.Nil(t, res, "[b189:nil-result] no result")
			assert.True(t, err == want, "[b189:identity] the step returns the sender's error itself, got %v", err) //nolint:errorlint // identity is the point (R7)
			assert.Equal(t, []string{c.call}, f.calls, "[b189:calls] the step makes one request to its target")
		})
	}
}
