package receiver

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-159: an update whose chat member has a status this library does not know is delivered, not dropped
// (TEST-PLAN §2.3).

const (
	b159Unknown = `{"status":"future_status","user":{"id":7,"is_bot":false,"first_name":"a"}}`
	b159Member  = `{"status":"member","user":{"id":8,"is_bot":false,"first_name":"c"}}`
)

// b159Slots is the two R1/R2 cases: the unknown member in the new or in the old slot.
var b159Slots = []struct{ name, old, new string }{
	{"new_slot", b159Member, b159Unknown},
	{"old_slot", b159Unknown, b159Member},
}

// b159Mine is a my_chat_member update with id 2 and the unknown member in the old slot.
const b159Mine = `{"update_id":2,"my_chat_member":{"chat":{"id":1,"type":"private"},"from":{"id":1,"is_bot":false,"first_name":"a"},"date":1,` +
	`"old_chat_member":` + b159Unknown + `,"new_chat_member":` + b159Member + `}}`

// b159Update is a chat_member update with id 2.
func b159Update(oldM, newM string) string {
	return `{"update_id":2,"chat_member":{"chat":{"id":1,"type":"private"},"from":{"id":1,"is_bot":false,"first_name":"a"},"date":1,` +
		`"old_chat_member":` + oldM + `,"new_chat_member":` + newM + `}}`
}

// b159Check checks that u is update 2 with the unknown member in the slot the case names.
func b159Check(t *testing.T, u tg.Update, slot string) {
	t.Helper()
	assert.Equal(t, 2, u.UpdateID)
	require.NotNil(t, u.ChatMember)
	unk, other := u.ChatMember.NewChatMember, u.ChatMember.OldChatMember
	if slot == "old_slot" {
		unk, other = other, unk
	}
	m, ok := unk.(*tg.ChatMemberUnknown)
	require.True(t, ok, "type %T", unk)
	require.NotNil(t, m)
	assert.Equal(t, "future_status", m.Status())
	require.NotNil(t, m.GetUser())
	assert.Equal(t, int64(7), m.GetUser().ID)
	assert.IsType(t, tg.ChatMemberMember{}, other)
}

func TestB159_R1(t *testing.T) {
	for _, c := range b159Slots {
		t.Run(c.name, func(t *testing.T) {
			s := b135Poll(t, b135PollOpts{bodies: []string{b135Batch(b135Good("1"), b159Update(c.old, c.new), b135Good("3"))}})
			require.Len(t, s.queue, 3)
			assert.Equal(t, 1, s.queue[0].UpdateID)
			b159Check(t, s.queue[1], c.name)
			assert.Equal(t, 3, s.queue[2].UpdateID)
			assert.Empty(t, s.args, "no drop")
			assert.Empty(t, b135Warns(s.recs), "no decode Warn")
			assert.Equal(t, int64(4), s.offset)
		})
	}
}

// R1 mixed_batch (O-T2-10): a bad update in the same batch sends the body through splitUpdates; the valid update
// with an unknown old member of a my_chat_member update is still delivered, and only the bad one is dropped.
func TestB159_R1Mixed(t *testing.T) {
	s := b135Poll(t, b135PollOpts{bodies: []string{b135Batch(b135Good("1"), b159Mine, b135Bad("3"), b135Good("4"))}})
	require.Len(t, s.queue, 3)
	assert.Equal(t, 1, s.queue[0].UpdateID)
	assert.Equal(t, 2, s.queue[1].UpdateID)
	require.NotNil(t, s.queue[1].MyChatMember)
	m, ok := s.queue[1].MyChatMember.OldChatMember.(*tg.ChatMemberUnknown)
	require.True(t, ok, "type %T", s.queue[1].MyChatMember.OldChatMember)
	require.NotNil(t, m)
	assert.Equal(t, "future_status", m.Status())
	assert.Equal(t, 4, s.queue[2].UpdateID)
	assert.Equal(t, []string{"3 decode_error"}, s.args)
	b135OneWarn(t, s.recs, 3)
	assert.Equal(t, int64(5), s.offset)
}

func TestB159_R2(t *testing.T) {
	for _, c := range b159Slots {
		t.Run(c.name, func(t *testing.T) {
			f := b135Hook(t, DeliveryPolicyBlock, 0, nil, true)
			code, _ := f.post(t, b159Update(c.old, c.new))
			assert.Equal(t, 200, code)
			_, recs, args, _ := f.rec.snapshot()
			assert.Empty(t, args, "no drop")
			assert.Empty(t, b135Warns(recs), "no decode Warn")
			got := b135Drain(f.ch)
			require.Len(t, got, 1)
			b159Check(t, got[0], c.name)
		})
	}
	// O-T3-11: a my_chat_member update with an unknown old member is delivered by the webhook too.
	t.Run("my_old_slot", func(t *testing.T) {
		f := b135Hook(t, DeliveryPolicyBlock, 0, nil, true)
		code, _ := f.post(t, b159Mine)
		assert.Equal(t, 200, code)
		_, recs, args, _ := f.rec.snapshot()
		assert.Empty(t, args, "no drop")
		assert.Empty(t, b135Warns(recs), "no decode Warn")
		got := b135Drain(f.ch)
		require.Len(t, got, 1)
		assert.Equal(t, 2, got[0].UpdateID)
		require.NotNil(t, got[0].MyChatMember)
		m, ok := got[0].MyChatMember.OldChatMember.(*tg.ChatMemberUnknown)
		require.True(t, ok, "type %T", got[0].MyChatMember.OldChatMember)
		require.NotNil(t, m)
		assert.Equal(t, "future_status", m.Status())
	})
}
