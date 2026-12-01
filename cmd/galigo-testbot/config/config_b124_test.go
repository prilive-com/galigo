package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// B-124 (TEST-PLAN rev t4, R12, R13). Fake values only; t.Setenv restores the environment.
func b124Env(t *testing.T, chatID, admins string) {
	t.Helper()
	t.Setenv("TESTBOT_TOKEN", "123456789:B124fakeFAKEfakeFAKEfakeFAKEfake")
	t.Setenv("TESTBOT_CHAT_ID", chatID)
	t.Setenv("TESTBOT_ADMINS", admins)
}

// R12: S11, a bad TESTBOT_CHAT_ID gives a fixed error that does not repeat the input.
func TestB124_R12_BadChatID(t *testing.T) {
	for _, in := range []string{"12345x", "99999999999999999999"} {
		t.Run(in, func(t *testing.T) {
			b124Env(t, in, "7700000002")
			cfg, err := Load()
			require.Error(t, err)
			assert.Nil(t, cfg)
			assert.Equal(t, "invalid TESTBOT_CHAT_ID: not a base-10 int64", err.Error())
			assert.NotContains(t, err.Error(), in)
		})
	}
}

// R13 (guard, B-190 is out of scope): the admin list is parsed as before, in order, with no filter.
func TestB124_R13_AdminsUnchanged(t *testing.T) {
	b124Env(t, "-1002000000077", "0,-5,7700000002")
	cfg, err := Load()
	require.NoError(t, err)
	assert.Equal(t, []int64{0, -5, 7700000002}, cfg.Admins)
}
