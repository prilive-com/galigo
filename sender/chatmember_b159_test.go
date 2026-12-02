package sender_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/sender"
	"github.com/prilive-com/galigo/tg"
)

// B-159: GetChatMember and the admin lists return *tg.ChatMemberUnknown for a status this library does not know
// (TEST-PLAN §2.2).

// b159Serve answers method with the raw result bytes.
func b159Serve(t *testing.T, method, result string) *sender.Client {
	t.Helper()
	server := testutil.NewMockServer(t)
	server.On("/bot"+testutil.TestToken+"/"+method, func(w http.ResponseWriter, _ *http.Request) {
		api96ReplyRaw(w, `{"ok":true,"result":`+result+`}`)
	})
	return testutil.NewTestClient(t, server.BaseURL())
}

func TestB159_S1(t *testing.T) {
	const result = `{"status":"future_status","user":{"id":5,"is_bot":false,"first_name":"b"}}`
	m, err := b159Serve(t, "getChatMember", result).GetChatMember(context.Background(), api100Chat, 5)
	require.NoError(t, err)
	u, ok := m.(*tg.ChatMemberUnknown)
	require.True(t, ok, "type %T", m)
	require.NotNil(t, u)
	assert.Equal(t, "future_status", u.Status())
	require.NotNil(t, u.GetUser())
	assert.Equal(t, int64(5), u.GetUser().ID)
	assert.Equal(t, result, string(u.Raw))
}

func TestB159_S2(t *testing.T) {
	const result = `[{"status":"creator","user":{"id":1,"is_bot":false,"first_name":"o"}},` +
		`{"status":"future_status","user":{"id":2,"is_bot":false,"first_name":"f"}},` +
		`{"status":"administrator","user":{"id":3,"is_bot":false,"first_name":"d"}}]`
	calls := []struct {
		name string
		call func(*sender.Client) ([]tg.ChatMember, error)
	}{
		{"GetChatAdministrators", func(c *sender.Client) ([]tg.ChatMember, error) {
			return c.GetChatAdministrators(context.Background(), api100Chat)
		}},
		{"GetChatAdministratorsWithBots", func(c *sender.Client) ([]tg.ChatMember, error) {
			return c.GetChatAdministratorsWithBots(context.Background(), api100Chat)
		}},
	}
	for _, c := range calls {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.call(b159Serve(t, "getChatAdministrators", result))
			require.NoError(t, err)
			require.Len(t, got, 3)
			assert.IsType(t, tg.ChatMemberOwner{}, got[0])
			u, ok := got[1].(*tg.ChatMemberUnknown)
			require.True(t, ok, "type %T", got[1])
			require.NotNil(t, u)
			require.NotNil(t, u.GetUser())
			assert.Equal(t, int64(2), u.GetUser().ID)
			assert.IsType(t, tg.ChatMemberAdministrator{}, got[2])
		})
	}
}

func TestB159_S3(t *testing.T) {
	m, err := b159Serve(t, "getChatMember", `{"status":"zzz","user":7}`).GetChatMember(context.Background(), api100Chat, 5)
	require.Error(t, err)
	assert.True(t, m == nil, "the member is an untyped nil, got %T", m)
}
