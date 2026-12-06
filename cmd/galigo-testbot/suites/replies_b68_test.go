package suites

import (
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/cmd/galigo-testbot/engine"
)

// B-68: S81 reply family (TEST-PLAN §3). The quote position is computed here in UTF-16 code units from the
// scenario's own source text, never copied from the scenario.

func b68Names(ss []engine.Scenario) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Name())
	}
	return out
}

func TestB68_S81(t *testing.T) {
	sc := S81_ReplyFamily()
	steps := sc.Steps()

	t.Run("s81", func(t *testing.T) {
		assert.Equal(t, "S81-ReplyFamily", sc.Name(), "[b68:s81] name")
		assert.Equal(t, []string{"sendMessage", "forwardMessage", "deleteMessage"}, sc.Covers(), "[b68:s81] covers")
		assert.Equal(t, 60*time.Second, sc.Timeout(), "[b68:s81] timeout")
		require.Len(t, steps, 5, "[b68:s81] steps")
		shape := make([]engine.Step, len(steps))
		copy(shape, steps)
		if q, ok := steps[2].(*engine.ReplyQuoteStep); ok {
			c := *q
			c.Position = 0 // checked by s81-position
			shape[2] = &c
		}
		assert.Equal(t, []engine.Step{
			&engine.SendMessageStep{Text: "😀 galigo-testbot S81: source for forward, quote-target and an external reply"},
			&engine.ForwardMessageStep{CheckOrigin: true},
			&engine.ReplyQuoteStep{Quote: "quote-target"},
			&engine.ExternalReplyStep{},
			&engine.CleanupStep{},
		}, shape, "[b68:s81] steps")
	})

	t.Run("s81-position", func(t *testing.T) {
		require.Len(t, steps, 5, "[b68:s81-position] steps:fixture")
		src, ok := steps[0].(*engine.SendMessageStep)
		require.True(t, ok, "[b68:s81-position] source:fixture")
		q, ok := steps[2].(*engine.ReplyQuoteStep)
		require.True(t, ok, "[b68:s81-position] quote:fixture")
		i := strings.Index(src.Text, q.Quote)
		require.True(t, i >= 0 && strings.Count(src.Text, q.Quote) == 1, "[b68:s81-position] once:fixture")
		assert.Equal(t, len(utf16.Encode([]rune(src.Text[:i]))), q.Position, "[b68:s81-position] position")
	})

	t.Run("s81-groups", func(t *testing.T) {
		assert.Equal(t, []string{"S81-ReplyFamily"}, b68Names(AllReplyScenarios()), "[b68:s81-groups] all_reply")
		assert.NotContains(t, b68Names(AllPhaseAScenarios()), "S81-ReplyFamily", "[b68:s81-groups] not_core")
	})
}
