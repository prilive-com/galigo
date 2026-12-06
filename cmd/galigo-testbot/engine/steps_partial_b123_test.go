package engine

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-123: a step that fails after it sent reports what it sent, so the runner counts it for the message budget
// (runner.go: the budget adds a result's MessageIDs before it looks at the error, B-65 65a).

var errB123 = tg.NewAPIError("sendMessage", 400, "Bad Request: chat not found")

// b123Fake is the B-65 65a fake (scripted SendMessage, logged DeleteMessage) with a scripted SendMediaGroup.
type b123Fake struct {
	*b65aFake
	group    []*tg.Message
	groupErr error
	groups   int
}

func (f *b123Fake) SendMediaGroup(_ context.Context, _ int64, _ []MediaInput) ([]*tg.Message, error) {
	f.groups++
	return f.group, f.groupErr
}

func newB123Fake(sends ...b65aResp) *b123Fake {
	f := &b123Fake{b65aFake: newB65aFake()}
	f.sends = sends
	return f
}

func b123Runtime(f *b123Fake) *Runtime {
	rt := NewRuntime(f, b30Chat, b65aAdmin)
	rt.ChatCtx = &ChatContext{BotIsAdmin: true}
	rt.CapturedFileIDs["doc_a"] = "FA"
	rt.CapturedFileIDs["doc_b"] = "FB"
	return rt
}

func b123Msg(id int) b65aResp {
	return b65aResp{msg: &tg.Message{MessageID: id, Chat: &tg.Chat{ID: b30Chat}}}
}

func b123Err(err error) b65aResp { return b65aResp{err: err} }

func b123Tracked(ids ...int) []CreatedMessage {
	out := []CreatedMessage{}
	for _, id := range ids {
		out = append(out, CreatedMessage{ChatID: b30Chat, MessageID: id})
	}
	return out
}

func b123Album() *SendMediaGroupByFileIDStep {
	return &SendMediaGroupByFileIDStep{FileKeys: []string{"doc_a", "doc_b"}, MediaType: "document"}
}

func TestB123_Seed(t *testing.T) {
	t.Run("send-3-fails", func(t *testing.T) {
		f := newB123Fake(b123Msg(41), b123Msg(42), b123Err(errB123))
		rt := b123Runtime(f)
		rt.TrackMessage(b30Chat, 7) // a message an earlier step left tracked (A-T3-01)
		res, err := (&SeedMessagesStep{Count: 3}).Execute(context.Background(), rt)
		require.Error(t, err, "[b123:send-3-fails:fixture] error")
		assert.EqualError(t, err, "seedMessages 3/3: "+errB123.Error(), "[b123:send-3-fails] error")
		var apiErr *tg.APIError
		assert.True(t, errors.As(err, &apiErr) && apiErr.Code == 400, "[b123:send-3-fails] error as")
		assert.Equal(t, b123Tracked(7, 41, 42), append([]CreatedMessage{}, rt.CreatedMessages...), "[b123:send-3-fails] tracked")
		assert.Equal(t, []int{41, 42}, rt.BulkMessageIDs, "[b123:send-3-fails] bulk")
		require.NotNil(t, res, "[b123:send-3-fails] result")
		assert.Equal(t, []int{41, 42}, res.MessageIDs, "[b123:send-3-fails] message_ids")
		assert.Equal(t, "seedMessages", res.StepName, "[b123:send-3-fails] step_name")
		assert.Equal(t, "sendMessage", res.Method, "[b123:send-3-fails] method")
		assert.Nil(t, res.Evidence, "[b123:send-3-fails] evidence")
	})
	t.Run("send-1-fails", func(t *testing.T) {
		f := newB123Fake(b123Err(errB123))
		rt := b123Runtime(f)
		res, err := (&SeedMessagesStep{Count: 3}).Execute(context.Background(), rt)
		require.Error(t, err, "[b123:send-1-fails:fixture] error")
		assert.EqualError(t, err, "seedMessages 1/3: "+errB123.Error(), "[b123:send-1-fails] error")
		assert.Empty(t, rt.CreatedMessages, "[b123:send-1-fails] tracked")
		require.NotNil(t, res, "[b123:send-1-fails] result")
		assert.Empty(t, res.MessageIDs, "[b123:send-1-fails] message_ids")
		assert.Equal(t, "seedMessages", res.StepName, "[b123:send-1-fails] step_name")
		assert.Equal(t, "sendMessage", res.Method, "[b123:send-1-fails] method")
		assert.Nil(t, res.Evidence, "[b123:send-1-fails] evidence")
	})
	t.Run("seed-success", func(t *testing.T) {
		f := newB123Fake(b123Msg(41), b123Msg(42), b123Msg(43), b123Msg(44), b123Msg(45), b123Msg(46))
		rt := b123Runtime(f)
		res, err := (&SeedMessagesStep{Count: 3}).Execute(context.Background(), rt)
		require.NoError(t, err, "[b123:seed-success:fixture] error")
		require.NotNil(t, res, "[b123:seed-success:fixture] result")
		assert.Equal(t, []int{41, 42, 43}, res.MessageIDs, "[b123:seed-success] message_ids")
		assert.Equal(t, "sendMessage", res.Method, "[b123:seed-success] method")
		assert.Equal(t, map[string]any{"seeded_count": 3, "message_ids": []int{41, 42, 43}}, res.Evidence,
			"[b123:seed-success] evidence")
		assert.Equal(t, []int{41, 42, 43}, rt.BulkMessageIDs, "[b123:seed-success] bulk")
		assert.Equal(t, b123Tracked(41, 42, 43), rt.CreatedMessages, "[b123:seed-success] tracked")
		_, err = (&SeedMessagesStep{Count: 3}).Execute(context.Background(), rt) // a second seed (G-T3-04)
		require.NoError(t, err, "[b123:seed-success:fixture] second")
		assert.Equal(t, []int{41, 42, 43}, res.MessageIDs, "[b123:seed-success] kept")
		assert.Equal(t, "seedMessages", res.StepName, "[b123:seed-success] step_name")
	})
}

func TestB123_Album(t *testing.T) {
	for _, c := range []struct {
		row   string
		reply []*tg.Message
		err   string
		ids   []int
	}{
		{"fewer", []*tg.Message{docMessage(31, "x1")}, "album has 1 messages, want 2", []int{31}},
		{"wrong-kind", []*tg.Message{photoMessage(31, "x1"), photoMessage(32, "x2")}, "album message 1 is not a document",
			[]int{31, 32}},
		{"wrong-kind-second", []*tg.Message{docMessage(31, "x1"), photoMessage(32, "x2")},
			"album message 2 is not a document", []int{31, 32}},
		{"more", []*tg.Message{docMessage(31, "x1"), docMessage(32, "x2"), docMessage(33, "x3")},
			"album has 3 messages, want 2", []int{31, 32, 33}}, // A-T3-02
	} {
		t.Run(c.row, func(t *testing.T) {
			tag := "[b123:" + c.row + "] "
			f := newB123Fake()
			f.group = c.reply
			rt := b123Runtime(f)
			rt.TrackMessage(b30Chat, 7) // a message an earlier step left tracked (G-C1-01)
			res, err := b123Album().Execute(context.Background(), rt)
			require.Error(t, err, "[b123:"+c.row+":fixture] error")
			assert.EqualError(t, err, c.err, tag+"error")
			assert.Equal(t, b123Tracked(append([]int{7}, c.ids...)...), append([]CreatedMessage{}, rt.CreatedMessages...),
				tag+"tracked")
			assert.Same(t, c.reply[len(c.reply)-1], rt.LastMessage, tag+"last")
			require.NotNil(t, res, tag+"result")
			assert.Equal(t, c.ids, res.MessageIDs, tag+"message_ids")
			assert.Equal(t, "sendMediaGroup", res.StepName, tag+"step_name")
			assert.Equal(t, "sendMediaGroup", res.Method, tag+"method")
			assert.Nil(t, res.FileIDs, tag+"file_ids")
			assert.Nil(t, res.Evidence, tag+"evidence")
		})
	}
	t.Run("missing-key", func(t *testing.T) {
		f := newB123Fake()
		rt := b123Runtime(f)
		delete(rt.CapturedFileIDs, "doc_b")
		res, err := b123Album().Execute(context.Background(), rt)
		require.Error(t, err, "[b123:missing-key:fixture] error")
		assert.EqualError(t, err, `no file_id captured for key "doc_b"`, "[b123:missing-key] error")
		assert.Zero(t, f.groups, "[b123:missing-key] no-call")
		require.NotNil(t, res, "[b123:missing-key] result")
		assert.Empty(t, res.MessageIDs, "[b123:missing-key] message_ids")
		assert.Equal(t, "sendMediaGroup", res.StepName, "[b123:missing-key] step_name")
		assert.Equal(t, "sendMediaGroup", res.Method, "[b123:missing-key] method")
		assert.Nil(t, res.FileIDs, "[b123:missing-key] file_ids")
		assert.Nil(t, res.Evidence, "[b123:missing-key] evidence")
	})
	t.Run("send-error", func(t *testing.T) {
		f := newB123Fake()
		f.groupErr = errB123
		rt := b123Runtime(f)
		res, err := b123Album().Execute(context.Background(), rt)
		assert.Same(t, errB123, err, "[b123:send-error] error") // the send's own error, not wrapped
		assert.Empty(t, rt.CreatedMessages, "[b123:send-error] tracked")
		require.NotNil(t, res, "[b123:send-error] result")
		assert.Empty(t, res.MessageIDs, "[b123:send-error] message_ids")
		assert.Equal(t, "sendMediaGroup", res.StepName, "[b123:send-error] step_name")
		assert.Equal(t, "sendMediaGroup", res.Method, "[b123:send-error] method")
		assert.Nil(t, res.FileIDs, "[b123:send-error] file_ids")
		assert.Nil(t, res.Evidence, "[b123:send-error] evidence")
	})
	t.Run("album-success", func(t *testing.T) {
		f := newB123Fake()
		f.group = []*tg.Message{docMessage(31, "x1"), docMessage(32, "x2")}
		rt := b123Runtime(f)
		rt.TrackMessage(b30Chat, 7) // a message an earlier step left tracked (G-C1-01)
		res, err := b123Album().Execute(context.Background(), rt)
		require.NoError(t, err, "[b123:album-success:fixture] error")
		require.NotNil(t, res, "[b123:album-success:fixture] result")
		assert.Equal(t, []int{31, 32}, res.MessageIDs, "[b123:album-success] message_ids")
		assert.Equal(t, []string{"FA", "FB"}, res.FileIDs, "[b123:album-success] file_ids")
		assert.Equal(t, "sendMediaGroup", res.Method, "[b123:album-success] method")
		assert.Equal(t, map[string]any{"message_count": 2, "message_ids": []int{31, 32}, "file_ids": []string{"FA", "FB"}},
			res.Evidence, "[b123:album-success] evidence")
		assert.Equal(t, b123Tracked(7, 31, 32), rt.CreatedMessages, "[b123:album-success] tracked")
		assert.Same(t, f.group[1], rt.LastMessage, "[b123:album-success] last")
		assert.Equal(t, "sendMediaGroup", res.StepName, "[b123:album-success] step_name")
	})
}

func TestB123_Runner(t *testing.T) {
	run := func(f *b123Fake, cfg RunnerConfig, step Step) (*Runner, *ScenarioResult) {
		r := NewRunner(b123Runtime(f), cfg, slog.New(slog.DiscardHandler))
		res := r.Run(context.Background(), b30Scenario(0, step))
		return r, res
	}
	t.Run("seed", func(t *testing.T) {
		f := newB123Fake(b123Msg(41), b123Msg(42), b123Err(errB123))
		r, res := run(f, RunnerConfig{MaxMessages: 10}, &SeedMessagesStep{Count: 3})
		assert.False(t, res.Success, "[b123:seed] failed")
		assert.Equal(t, msgKeys(41, 42), f.keys(), "[b123:seed] cleanup")
		assert.Equal(t, 2, r.messageCount, "[b123:seed] budget")
		require.Len(t, res.Steps, 2, "[b123:seed:fixture] steps") // the step and "cleanup after stop"
		assert.Equal(t, []int{41, 42}, res.Steps[0].MessageIDs, "[b123:seed] report")
		// The report writer (evidence/report.go) indents its JSON; this compact check proves the field's json tag only.
		js, err := json.Marshal(res)
		require.NoError(t, err, "[b123:seed:fixture] json")
		assert.Contains(t, string(js), `"message_ids":[41,42]`, "[b123:seed] json")
	})
	t.Run("album", func(t *testing.T) {
		f := newB123Fake()
		f.group = []*tg.Message{photoMessage(31, "x1"), photoMessage(32, "x2")}
		r, res := run(f, RunnerConfig{MaxMessages: 10}, b123Album())
		assert.False(t, res.Success, "[b123:album] failed")
		assert.Equal(t, msgKeys(31, 32), f.keys(), "[b123:album] cleanup")
		assert.Equal(t, 2, r.messageCount, "[b123:album] budget")
		require.Len(t, res.Steps, 2, "[b123:album:fixture] steps")
		assert.Equal(t, []int{31, 32}, res.Steps[0].MessageIDs, "[b123:album] report")
	})
	t.Run("seed-429-under", func(t *testing.T) {
		f := newB123Fake(b123Msg(41), b123Err(b65a429(time.Millisecond)), b123Msg(51), b123Msg(52), b123Msg(53))
		r, res := run(f, RunnerConfig{MaxMessages: 10, RetryOn429: true, Max429Retries: 1}, &SeedMessagesStep{Count: 3})
		assert.True(t, res.Success, "[b123:seed-429-under] passed")
		assert.Len(t, f.sent, 5, "[b123:seed-429-under] sends")
		require.Len(t, res.Steps, 1, "[b123:seed-429-under:fixture] steps")
		assert.Equal(t, []int{51, 52, 53}, res.Steps[0].MessageIDs, "[b123:seed-429-under] report") // only the last attempt
		assert.Equal(t, 4, r.messageCount, "[b123:seed-429-under] budget")
		assert.Equal(t, b123Tracked(41, 51, 52, 53), r.Runtime().CreatedMessages, "[b123:seed-429-under] tracked")
	})
	t.Run("seed-429-at-budget", func(t *testing.T) {
		f := newB123Fake(b123Msg(41), b123Err(b65a429(time.Millisecond)), b123Msg(51), b123Msg(52), b123Msg(53))
		r, res := run(f, RunnerConfig{MaxMessages: 1, RetryOn429: true, Max429Retries: 1}, &SeedMessagesStep{Count: 3})
		assert.Len(t, f.sent, 2, "[b123:seed-429-at-budget] sends")
		assert.Equal(t, 1, r.messageCount, "[b123:seed-429-at-budget] budget")
		assert.False(t, res.Success, "[b123:seed-429-at-budget] failed")
		assert.Contains(t, res.Error, "429", "[b123:seed-429-at-budget] error")
		assert.Equal(t, msgKeys(41), f.keys(), "[b123:seed-429-at-budget] cleanup")
	})
}
