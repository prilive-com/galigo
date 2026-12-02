package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/tg"
)

// B-124 + B-125 (TEST-PLAN rev t4, rows R1-R11, R17): the testbot's evidence, labels and errors name no user id. The
// planted ids are 10-digit numbers found nowhere else in the repo; a private chat equals its admin (E-0181); a pair
// swaps only the planted ids, and its output must be byte-equal (E-0182).
const (
	b124A     int64 = 7700000001 // admin A, and private chat A
	b124B     int64 = 7700000002 // admin B, and private chat B
	b124T1    int64 = 7700000003 // test user 1
	b124T2    int64 = 7700000004 // test user 2
	b124N     int64 = 7700000099 // a non-admin user
	b124Group int64 = -1002000000077
	b124CbA         = "7700000101" // callback query id, pair A
	b124CbB         = "7700000102" // callback query id, pair B
)

// b124Forbidden lists every planted value that no evidence, label or error may print (never the group id, O-T3-09).
var b124Forbidden = []string{"7700000001", "7700000002", "7700000003", "7700000004", "7700000099", b124CbA, b124CbB}

// b124NoID asserts that s holds none of the planted user ids, private chat ids or callback ids as a whole number.
func b124NoID(t *testing.T, s string) {
	t.Helper()
	for _, id := range b124Forbidden {
		assert.NotRegexp(t, regexp.MustCompile(`\b`+id+`\b`), s, "a planted id is printed")
	}
}

var errB124 = errors.New("b124 fixed failure") // one fixed non-id error text for both members of a pair

type b124Call struct {
	method             string
	chatID, fromChatID int64
	userID             int64
	messageID          int
	callbackID         string
}

// fakeB124 records each call with its targets and answers with fixed values that hold no id.
type fakeB124 struct {
	SenderClient
	calls  []b124Call
	delErr error
	tagErr error
}

func (f *fakeB124) DeleteMessage(_ context.Context, chatID int64, messageID int) error {
	f.calls = append(f.calls, b124Call{method: "deleteMessage", chatID: chatID, messageID: messageID})
	return f.delErr
}

func (f *fakeB124) SetChatMemberTag(_ context.Context, chatID, userID int64, tag string) error {
	f.calls = append(f.calls, b124Call{method: "setChatMemberTag", chatID: chatID, userID: userID})
	if tag == "" {
		return f.tagErr
	}
	return nil
}

func (f *fakeB124) ForwardMessage(_ context.Context, chatID, fromChatID int64, messageID int) (*tg.Message, error) {
	f.calls = append(f.calls, b124Call{method: "forwardMessage", chatID: chatID, fromChatID: fromChatID, messageID: messageID})
	return &tg.Message{MessageID: 8}, nil
}

func (f *fakeB124) CopyMessage(_ context.Context, chatID, fromChatID int64, messageID int) (*tg.MessageID, error) {
	f.calls = append(f.calls, b124Call{method: "copyMessage", chatID: chatID, fromChatID: fromChatID, messageID: messageID})
	return &tg.MessageID{MessageID: 8}, nil
}

func (f *fakeB124) SendMessageDraft(_ context.Context, chatID int64, _ int, _ string) error {
	f.calls = append(f.calls, b124Call{method: "sendMessageDraft", chatID: chatID})
	return nil
}

// GetChat answers the requested chat: a positive id is a private chat, a negative id a supergroup.
func (f *fakeB124) GetChat(_ context.Context, chatID int64) (*tg.ChatFullInfo, error) {
	f.calls = append(f.calls, b124Call{method: "getChat", chatID: chatID})
	if chatID > 0 {
		return &tg.ChatFullInfo{ID: chatID, Type: "private"}, nil
	}
	return &tg.ChatFullInfo{ID: chatID, Type: "supergroup", Title: "G"}, nil
}

func (f *fakeB124) GetUserProfilePhotos(_ context.Context, userID int64) (*tg.UserProfilePhotos, error) {
	f.calls = append(f.calls, b124Call{method: "getUserProfilePhotos", userID: userID})
	return &tg.UserProfilePhotos{}, nil
}

func (f *fakeB124) GetUserProfileAudios(_ context.Context, userID int64) (*tg.UserProfileAudios, error) {
	f.calls = append(f.calls, b124Call{method: "getUserProfileAudios", userID: userID})
	return &tg.UserProfileAudios{}, nil
}

func (f *fakeB124) GetChatMember(_ context.Context, chatID, userID int64) (tg.ChatMember, error) {
	f.calls = append(f.calls, b124Call{method: "getChatMember", chatID: chatID, userID: userID})
	return tg.ChatMemberMember{Tag: "t"}, nil
}

func (f *fakeB124) AnswerCallbackQuery(_ context.Context, callbackQueryID string, _ string, _ bool) error {
	f.calls = append(f.calls, b124Call{method: "answerCallbackQuery", callbackID: callbackQueryID})
	return nil
}

func b124RT(f *fakeB124, chatID, adminID int64) *Runtime {
	return NewRuntime(f, chatID, adminID)
}

// R1: a positive id (a user, or a user's private chat) is "private", a string.
func TestB124_R1_ChatRefPositive(t *testing.T) {
	for _, id := range []int64{1, 0xffffffffff, b124A} {
		t.Run(strconv.FormatInt(id, 10), func(t *testing.T) {
			got := ChatRef(id)
			assert.Equal(t, "private", got)
			assert.IsType(t, "", got)
		})
	}
}

// R2 (guard): zero and negative ids stay the same int64, a JSON number.
func TestB124_R2_ChatRefOther(t *testing.T) {
	for _, id := range []int64{0, -1, b124Group, math.MinInt64} {
		t.Run(strconv.FormatInt(id, 10), func(t *testing.T) {
			got := ChatRef(id)
			assert.Equal(t, id, got)
			b, err := json.Marshal(got)
			require.NoError(t, err)
			assert.Equal(t, strconv.FormatInt(id, 10), string(b))
		})
	}
}

func b124Failed(t *testing.T, failed []error, ev map[string]any) []string {
	t.Helper()
	lines := make([]string, len(failed))
	for i, e := range failed {
		lines[i] = e.Error()
	}
	assert.Equal(t, lines, ev["failed"])
	return lines
}

// R3: S2, the label of a message whose delete failed.
func TestB124_R3_MessageLabel(t *testing.T) {
	run := func(t *testing.T, chatID int64, msgID int) string {
		f := &fakeB124{delErr: errB124}
		rt := b124RT(f, chatID, b124A)
		rt.TrackMessage(chatID, msgID)
		ev, failed := deleteTracked(context.Background(), rt, true)
		lines := b124Failed(t, failed, ev)
		require.Len(t, lines, 1)
		assert.Equal(t, []b124Call{{method: "deleteMessage", chatID: chatID, messageID: msgID}}, f.calls, "the delete keeps the real chat")
		return lines[0]
	}
	t.Run("pair", func(t *testing.T) {
		a, b := run(t, b124A, 42), run(t, b124B, 42)
		assert.Equal(t, "message private/42: b124 fixed failure", a)
		assert.Equal(t, a, b, "byte-equal across the pair")
		b124NoID(t, a+b)
	})
	t.Run("chat 1", func(t *testing.T) {
		assert.Equal(t, "message private/5: b124 fixed failure", run(t, 1, 5))
	})
	t.Run("group", func(t *testing.T) {
		assert.Equal(t, "message -1002000000077/42: b124 fixed failure", run(t, b124Group, 42))
	})
}

// R4: S3, the label of a member tag whose clear failed.
func TestB124_R4_MemberTagLabel(t *testing.T) {
	run := func(t *testing.T, chatID, userID int64) string {
		f := &fakeB124{tagErr: errB124}
		rt := b124RT(f, chatID, userID)
		rt.recordTag(chatID, userID, true)
		ev, failed := deleteTracked(context.Background(), rt, true)
		lines := b124Failed(t, failed, ev)
		require.Len(t, lines, 1)
		assert.Equal(t, []b124Call{{method: "setChatMemberTag", chatID: chatID, userID: userID}}, f.calls, "the clear keeps the real targets")
		return lines[0]
	}
	t.Run("pair", func(t *testing.T) {
		a, b := run(t, b124A, b124A), run(t, b124B, b124B)
		assert.Equal(t, "member tag private/user: b124 fixed failure", a)
		assert.Equal(t, a, b)
		b124NoID(t, a+b)
	})
	t.Run("group", func(t *testing.T) {
		got := run(t, b124Group, b124A)
		assert.Equal(t, "member tag -1002000000077/user: b124 fixed failure", got)
		b124NoID(t, got)
	})
}

// R6: S4, to_chat_id of forward and copy; the request keeps the real target, source and message.
func TestB124_R6_ForwardCopyTarget(t *testing.T) {
	type tc struct {
		name          string
		chat, target  int64
		wantTo        any
		wantReqTo     int64
		pairWith      int64 // a second runtime chat for the pair; 0 = no pair
		pairWantReqTo int64
	}
	cases := []tc{
		{name: "fallback private pair", chat: b124A, target: 0, wantTo: "private", wantReqTo: b124A, pairWith: b124B, pairWantReqTo: b124B},
		{name: "explicit group from private", chat: b124A, target: b124Group, wantTo: b124Group, wantReqTo: b124Group},
		{name: "explicit private from group", chat: b124Group, target: b124A, wantTo: "private", wantReqTo: b124A},
	}
	for _, method := range []string{"forwardMessage", "copyMessage"} {
		for _, c := range cases {
			t.Run(method+" "+c.name, func(t *testing.T) {
				run := func(chat, wantReqTo int64) map[string]any {
					f := &fakeB124{}
					rt := b124RT(f, chat, b124A)
					rt.LastMessage = &tg.Message{MessageID: 5, Chat: &tg.Chat{ID: chat}}
					var res *StepResult
					var err error
					if method == "forwardMessage" {
						res, err = (&ForwardMessageStep{ToChatID: c.target}).Execute(context.Background(), rt)
					} else {
						res, err = (&CopyMessageStep{ToChatID: c.target}).Execute(context.Background(), rt)
					}
					require.NoError(t, err)
					assert.Equal(t, []b124Call{{method: method, chatID: wantReqTo, fromChatID: chat, messageID: 5}}, f.calls,
						"the request goes to the real target, from the runtime chat, with the original message (O-T3-04)")
					assert.Equal(t, []CreatedMessage{{ChatID: wantReqTo, MessageID: 8}}, rt.CreatedMessages, "tracked at the real target")
					ev, ok := res.Evidence.(map[string]any)
					require.True(t, ok)
					return ev
				}
				want := map[string]any{"original_message_id": 5, "to_chat_id": c.wantTo}
				if method == "forwardMessage" {
					want["forwarded_message_id"] = 8
				} else {
					want["copied_message_id"] = 8
				}
				a := run(c.chat, c.wantReqTo)
				assert.Equal(t, want, a)
				b124NoID(t, fmt.Sprint(a))
				if c.pairWith != 0 {
					b := run(c.pairWith, c.pairWantReqTo)
					assert.Equal(t, fmt.Sprint(a), fmt.Sprint(b), "byte-equal across the pair")
				}
			})
		}
	}
}

// R7: S5, from_first_admin; no from_user_id key; a nil From does not panic.
func TestB124_R7_FromFirstAdmin(t *testing.T) {
	user := func(id int64) *tg.User { return &tg.User{ID: id} }
	run := func(t *testing.T, chat, admin int64, from *tg.User, cbID string) (map[string]any, *Runtime) {
		t.Helper()
		f := &fakeB124{}
		rt := b124RT(f, chat, admin)
		rt.CallbackChan = make(chan *tg.CallbackQuery, 1)
		rt.CallbackChan <- &tg.CallbackQuery{ID: cbID, From: from, Data: "d"}
		var res *StepResult
		var err error
		require.NotPanics(t, func() {
			res, err = (&WaitForCallbackStep{Timeout: time.Second}).Execute(context.Background(), rt)
		})
		require.NoError(t, err)
		ev, ok := res.Evidence.(map[string]any)
		require.True(t, ok)
		assert.Equal(t, cbID, rt.CapturedFileIDs["callback_query_id"], "the id stays available for the answer request")
		b124NoID(t, fmt.Sprint(ev))
		return ev, rt
	}
	want := func(v bool) map[string]any { return map[string]any{"callback_data": "d", "from_first_admin": v} }
	t.Run("a private chat, the first admin, pair", func(t *testing.T) {
		a, _ := run(t, b124A, b124A, user(b124A), b124CbA)
		b, _ := run(t, b124B, b124B, user(b124B), b124CbB)
		assert.Equal(t, want(true), a)
		assert.Equal(t, fmt.Sprint(a), fmt.Sprint(b))
	})
	t.Run("b group chat, the first admin", func(t *testing.T) {
		ev, _ := run(t, b124Group, b124A, user(b124A), b124CbA)
		assert.Equal(t, want(true), ev)
	})
	t.Run("c private chat B, admin A", func(t *testing.T) {
		ev, _ := run(t, b124B, b124A, user(b124B), b124CbA)
		assert.Equal(t, want(false), ev)
	})
	t.Run("d a non-admin", func(t *testing.T) {
		ev, _ := run(t, b124A, b124A, user(b124N), b124CbA)
		assert.Equal(t, want(false), ev)
	})
	t.Run("e nil From", func(t *testing.T) {
		ev, _ := run(t, b124A, b124A, nil, b124CbA)
		assert.Equal(t, want(false), ev)
	})
	t.Run("f nil From, admin id 0", func(t *testing.T) { // O-T3-05
		ev, _ := run(t, b124A, 0, nil, b124CbA)
		assert.Equal(t, want(false), ev)
	})
}

// R8: S6, the empty draft goes to the admin; its evidence says "private".
func TestB124_R8_EmptyDraft(t *testing.T) {
	run := func(t *testing.T, admin int64) map[string]any {
		f := &fakeB124{}
		rt := b124RT(f, b124Group, admin)
		res, err := (&EmptyDraft100Step{}).Execute(context.Background(), rt)
		require.NoError(t, err)
		assert.Equal(t, []b124Call{{method: "sendMessageDraft", chatID: admin}}, f.calls)
		ev, ok := res.Evidence.(map[string]any)
		require.True(t, ok)
		return ev
	}
	a, b := run(t, b124A), run(t, b124B)
	assert.Equal(t, map[string]any{"chat_id": "private", "draft_id": 100}, a)
	assert.Equal(t, fmt.Sprint(a), fmt.Sprint(b))
	b124NoID(t, fmt.Sprint(a))
}

// R9: S7, getChat evidence of both steps.
func TestB124_R9_GetChat(t *testing.T) {
	stars := (&tg.ChatFullInfo{}).PaidMessageStarCount
	run := func(t *testing.T, step Step, chat int64) map[string]any {
		f := &fakeB124{}
		rt := b124RT(f, chat, b124A)
		res, err := step.Execute(context.Background(), rt)
		require.NoError(t, err)
		assert.Equal(t, []b124Call{{method: "getChat", chatID: chat}}, f.calls)
		ev, ok := res.Evidence.(map[string]any)
		require.True(t, ok)
		return ev
	}
	t.Run("GetChatStep", func(t *testing.T) {
		a, b := run(t, &GetChatStep{}, b124A), run(t, &GetChatStep{}, b124B)
		assert.Equal(t, map[string]any{"chat_id": "private", "type": "private", "title": ""}, a)
		assert.Equal(t, fmt.Sprint(a), fmt.Sprint(b))
		b124NoID(t, fmt.Sprint(a))
	})
	t.Run("GetChatStep group", func(t *testing.T) {
		g := run(t, &GetChatStep{}, b124Group)
		assert.Equal(t, map[string]any{"chat_id": b124Group, "type": "supergroup", "title": "G"}, g)
	})
	want94 := func(chat any, typ string) map[string]any {
		return map[string]any{"chat_id": chat, "chat_type": typ, "has_first_profile_audio": false,
			"has_unique_gift_colors": false, "paid_message_star_count": stars}
	}
	t.Run("VerifyChatInfo94Step", func(t *testing.T) {
		a, b := run(t, &VerifyChatInfo94Step{}, b124A), run(t, &VerifyChatInfo94Step{}, b124B)
		assert.Equal(t, want94("private", "private"), a)
		assert.Equal(t, fmt.Sprint(a), fmt.Sprint(b))
		b124NoID(t, fmt.Sprint(a))
	})
	t.Run("VerifyChatInfo94Step group", func(t *testing.T) {
		assert.Equal(t, want94(b124Group, "supergroup"), run(t, &VerifyChatInfo94Step{}, b124Group))
	})
}

// R10: S8, S9, S10, a role label instead of the user id; the requests keep the real user.
func TestB124_R10_UserRole(t *testing.T) {
	evOf := func(t *testing.T, res *StepResult) map[string]any {
		t.Helper()
		ev, ok := res.Evidence.(map[string]any)
		require.True(t, ok)
		b124NoID(t, fmt.Sprint(ev))
		return ev
	}
	t.Run("photos", func(t *testing.T) {
		run := func(admin int64) map[string]any {
			f := &fakeB124{}
			res, err := (&GetUserProfilePhotosStep{}).Execute(context.Background(), b124RT(f, b124Group, admin))
			require.NoError(t, err)
			assert.Equal(t, []b124Call{{method: "getUserProfilePhotos", userID: admin}}, f.calls, "the request targets the first admin")
			return evOf(t, res)
		}
		a, b := run(b124A), run(b124B)
		assert.Equal(t, map[string]any{"user": "first_admin", "total_count": 0, "photo_count": 0}, a)
		assert.Equal(t, fmt.Sprint(a), fmt.Sprint(b))
	})
	t.Run("audios", func(t *testing.T) {
		run := func(admin int64) map[string]any {
			f := &fakeB124{}
			res, err := (&GetUserProfileAudiosStep{}).Execute(context.Background(), b124RT(f, b124Group, admin))
			require.NoError(t, err)
			assert.Equal(t, []b124Call{{method: "getUserProfileAudios", userID: admin}}, f.calls, "the request targets the first admin")
			return evOf(t, res)
		}
		a, b := run(b124A), run(b124B)
		assert.Equal(t, map[string]any{"user": "first_admin", "total_count": 0, "audio_count": 0}, a)
		assert.Equal(t, fmt.Sprint(a), fmt.Sprint(b))
	})
	type pair struct {
		name            string
		admin, testUser [2]int64
		target          [2]int64
		who             string
	}
	pairs := []pair{
		{name: "test user override", admin: [2]int64{b124A, b124A}, testUser: [2]int64{b124T1, b124T2}, target: [2]int64{b124T1, b124T2}, who: "test_user"},
		{name: "first admin fallback", admin: [2]int64{b124A, b124B}, testUser: [2]int64{0, 0}, target: [2]int64{b124A, b124B}, who: "first_admin"},
	}
	for _, p := range pairs {
		t.Run("set "+p.name, func(t *testing.T) {
			var got [2]map[string]any
			for i := range 2 {
				f := &fakeB124{}
				rt := b124RT(f, b124Group, p.admin[i])
				rt.TestUserID = p.testUser[i]
				res, err := (&SetChatMemberTagStep{Tag: "t"}).Execute(context.Background(), rt)
				require.NoError(t, err)
				assert.Equal(t, []b124Call{{method: "setChatMemberTag", chatID: b124Group, userID: p.target[i]}}, f.calls)
				got[i] = evOf(t, res)
			}
			assert.Equal(t, map[string]any{"user": p.who, "tag": "t"}, got[0])
			assert.Equal(t, fmt.Sprint(got[0]), fmt.Sprint(got[1]))
		})
		t.Run("verify "+p.name, func(t *testing.T) {
			var got [2]map[string]any
			for i := range 2 {
				f := &fakeB124{}
				rt := b124RT(f, b124Group, p.admin[i])
				rt.TestUserID = p.testUser[i]
				res, err := (&VerifyChatMemberTagStep{ExpectedTag: "t"}).Execute(context.Background(), rt)
				require.NoError(t, err)
				assert.Equal(t, []b124Call{{method: "getChatMember", chatID: b124Group, userID: p.target[i]}}, f.calls)
				got[i] = evOf(t, res)
			}
			assert.Equal(t, map[string]any{"user": p.who, "expected_tag": "t", "actual_tag": "t", "tags_match": true}, got[0])
			assert.Equal(t, fmt.Sprint(got[0]), fmt.Sprint(got[1]))
		})
	}
}

func b124Mention(id int64) tg.RichText {
	return tg.RichText{Node: tg.RichTextTextMention{Type: "text_mention", Text: tg.RichText{Plain: "m"}, User: tg.User{ID: id}}}
}

// R11: S12, the quote evidence keeps counts, and the mismatch error names the first differing index; no quote JSON.
func TestB124_R11_Quote(t *testing.T) {
	sent := []tg.RichText{{Plain: "one"}, {Plain: "two"}}
	run := func(t *testing.T, sentTexts, returned []tg.RichText) (map[string]any, error) {
		t.Helper()
		reply := &tg.Message{MessageID: 42, ReplyToMessage: &tg.Message{MessageID: 7},
			Quote: &tg.TextQuote{RichTexts: returned, Position: 3, IsManual: true}}
		f := &fake96{replies: []fake96Reply{{msg: reply}}}
		rt := NewRuntime(f, testutil.TestChatID, 0)
		rt.LastMessage = b65gSource()
		var res *StepResult
		var err error
		require.NotPanics(t, func() { // A-T2-01: a wrong loop bound must fail here, not crash the binary
			res, err = (&ReplyRichQuoteStep{Label: "L", Texts: sentTexts, Position: 3}).Execute(context.Background(), rt)
		})
		require.NotNil(t, res)
		ev, _ := res.Evidence.(map[string]any)
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		b124NoID(t, fmt.Sprint(ev)+msg)
		return ev, err
	}
	evWant := func(n int) map[string]any {
		return map[string]any{"label": "L", "quote_text_count": n, "position": 3, "is_manual": true}
	}
	errWant := func(i, n, m int) string {
		return fmt.Sprintf("sendMessage: quote rich_texts differ from the sent value at index %d (%d texts, want %d)", i, n, m)
	}
	t.Run("a equal", func(t *testing.T) {
		ev, err := run(t, sent, []tg.RichText{{Plain: "one"}, {Plain: "two"}})
		require.NoError(t, err)
		assert.Equal(t, evWant(2), ev)
	})
	t.Run("b second differs, mention pair", func(t *testing.T) {
		evA, errA := run(t, sent, []tg.RichText{{Plain: "one"}, b124Mention(b124A)})
		evB, errB := run(t, sent, []tg.RichText{{Plain: "one"}, b124Mention(b124B)})
		require.Error(t, errA)
		require.Error(t, errB)
		assert.Equal(t, errWant(1, 2, 2), errA.Error())
		assert.Equal(t, errA.Error(), errB.Error())
		assert.Equal(t, evWant(2), evA)
		assert.Equal(t, fmt.Sprint(evA), fmt.Sprint(evB))
	})
	for _, c := range []struct {
		name     string
		sent     []tg.RichText
		returned []tg.RichText
		want     string
		count    int
	}{
		{"c shorter, prefix equal", sent, []tg.RichText{{Plain: "one"}}, errWant(1, 1, 2), 1},
		{"d longer, prefix equal", sent, []tg.RichText{{Plain: "one"}, {Plain: "two"}, b124Mention(b124A)}, errWant(2, 3, 2), 3},
		{"e longer, both shared differ", sent, []tg.RichText{b124Mention(b124A), {Plain: "y"}, {Plain: "z"}}, errWant(0, 3, 2), 3},
		{"f shorter, differs at 0", sent, []tg.RichText{b124Mention(b124A)}, errWant(0, 1, 2), 1},
		{"g nil returned, empty sent", []tg.RichText{}, nil, errWant(0, 0, 0), 0}, // O-T3-07
	} {
		t.Run(c.name, func(t *testing.T) {
			ev, err := run(t, c.sent, c.returned)
			require.Error(t, err)
			assert.Equal(t, c.want, err.Error())
			assert.Equal(t, evWant(c.count), ev)
		})
	}
}

// R17: S15, no callback query id in the evidence of either step; the answer request keeps the real id.
func TestB124_R17_CallbackID(t *testing.T) {
	run := func(t *testing.T, cbID string, admin int64) (map[string]any, map[string]any) {
		t.Helper()
		f := &fakeB124{}
		rt := b124RT(f, admin, admin)
		rt.CallbackChan = make(chan *tg.CallbackQuery, 1)
		rt.CallbackChan <- &tg.CallbackQuery{ID: cbID, From: &tg.User{ID: admin}, Data: "d"}
		w, err := (&WaitForCallbackStep{Timeout: time.Second}).Execute(context.Background(), rt)
		require.NoError(t, err)
		a, err := (&AnswerCallbackQueryStep{Text: "ok"}).Execute(context.Background(), rt)
		require.NoError(t, err)
		assert.Equal(t, []b124Call{{method: "answerCallbackQuery", callbackID: cbID}}, f.calls, "the request carries the captured id")
		wev, ok := w.Evidence.(map[string]any)
		require.True(t, ok)
		aev, ok := a.Evidence.(map[string]any)
		require.True(t, ok)
		b124NoID(t, fmt.Sprint(wev)+fmt.Sprint(aev))
		return wev, aev
	}
	wA, aA := run(t, b124CbA, b124A)
	wB, aB := run(t, b124CbB, b124B)
	assert.Equal(t, map[string]any{"callback_data": "d", "from_first_admin": true}, wA)
	assert.Equal(t, map[string]any{"text": "ok", "show_alert": false}, aA)
	assert.Equal(t, fmt.Sprint(wA)+fmt.Sprint(aA), fmt.Sprint(wB)+fmt.Sprint(aB))
}
