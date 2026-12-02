package engine

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-159: GetChatMemberStep writes the label "unknown" for a status the library does not know, so a status text
// received from the server never reaches the evidence (TEST-PLAN §2.4, AC10).

// fakeB159 answers GetChatMember with m.
type fakeB159 struct {
	SenderClient
	m tg.ChatMember
}

func (f fakeB159) GetChatMember(context.Context, int64, int64) (tg.ChatMember, error) {
	return f.m, nil
}

func b159Status(t *testing.T, m tg.ChatMember) (any, []byte) {
	t.Helper()
	res, err := (&GetChatMemberStep{UserID: 5}).Execute(context.Background(), NewRuntime(fakeB159{m: m}, -100, 1))
	require.NoError(t, err)
	require.NotNil(t, res)
	ev, ok := res.Evidence.(map[string]any)
	require.True(t, ok, "evidence type %T", res.Evidence)
	out, err := json.Marshal(ev)
	require.NoError(t, err)
	return ev["status"], out
}

func TestB159_T1(t *testing.T) {
	t.Run("unknown", func(t *testing.T) {
		status, out := b159Status(t, &tg.ChatMemberUnknown{RawStatus: "MARK/botFAKE"})
		assert.Equal(t, "unknown", status)
		assert.NotContains(t, string(out), "MARK")
	})
	// A-T3-03: a plain unknown word and a known word as the raw status also give the label "unknown".
	for name, raw := range map[string]string{"unknown_future": "future_status", "unknown_member": "member"} {
		t.Run(name, func(t *testing.T) {
			status, _ := b159Status(t, &tg.ChatMemberUnknown{RawStatus: raw})
			assert.Equal(t, "unknown", status)
		})
	}
	known := []struct {
		name string
		m    tg.ChatMember
	}{
		{"creator", tg.ChatMemberOwner{}},
		{"administrator", tg.ChatMemberAdministrator{}},
		{"member", tg.ChatMemberMember{}},
		{"restricted", tg.ChatMemberRestricted{}},
		{"left", tg.ChatMemberLeft{}},
		{"kicked", tg.ChatMemberBanned{}},
	}
	for _, k := range known {
		t.Run(k.name, func(t *testing.T) {
			status, _ := b159Status(t, k.m)
			assert.Equal(t, k.name, status)
		})
	}
}
