package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/cmd/galigo-testbot/engine"
	"github.com/prilive-com/galigo/internal/testutil"
)

// B-68: the reply-family suite route, its place in "all" and its /help lines (TEST-PLAN §3).

func b68ScenarioNames(ss []engine.Scenario) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Name())
	}
	return out
}

func TestB68_Routes(t *testing.T) {
	t.Run("route", func(t *testing.T) {
		ss, ok := suiteScenarios("reply-family")
		assert.True(t, ok, "[b68:route] route")
		assert.Equal(t, []string{"S81-ReplyFamily"}, b68ScenarioNames(ss), "[b68:route] names")
	})

	t.Run("all", func(t *testing.T) {
		ss, ok := suiteScenarios("all")
		require.True(t, ok, "[b68:all] route:fixture")
		names := b68ScenarioNames(ss)
		n := 0
		for _, s := range names {
			if s == "S81-ReplyFamily" {
				n++
			}
		}
		assert.Equal(t, 1, n, "[b68:all] once")
		if assert.NotEmpty(t, names, "[b68:all] names:fixture") {
			assert.Equal(t, "S81-ReplyFamily", names[len(names)-1], "[b68:all] last")
		}
	})

	t.Run("help", func(t *testing.T) {
		server := testutil.NewMockServer(t)
		server.On("/bot"+testutil.TestToken+"/sendMessage", func(w http.ResponseWriter, _ *http.Request) {
			testutil.ReplyMessage(w, 1)
		})
		adapter := engine.NewSenderAdapter(testutil.NewTestClient(t, server.BaseURL()))
		handleHelp(context.Background(), adapter, testutil.TestChatID)
		require.Equal(t, 1, server.CaptureCount(), "[b68:help] sent:fixture")
		var body struct {
			Text string `json:"text"`
		}
		require.NoError(t, json.Unmarshal(server.LastCapture().Body, &body), "[b68:help] body:fixture")
		lines := strings.Split(body.Text, "\n")
		const reply = "  reply-family      - Forward origin, plain-text quote, external reply (S81; sends one message to the first admin's private chat)"
		const all = "  all      - All non-interactive, non-webhook tests (some send messages to the first admin's private chat)"
		eph, rep := -1, -1
		for i, l := range lines {
			switch l {
			case "  ephemeral         - Ephemeral messages to the admin, sent and deleted (S73; bot must be admin)":
				eph = i
			case reply:
				rep = i
			}
		}
		assert.Equal(t, eph+1, rep, "[b68:help] reply_line")
		assert.Contains(t, lines, all, "[b68:help] all_line")
	})
}
