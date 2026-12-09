package main

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/cmd/galigo-testbot/engine"
	"github.com/prilive-com/galigo/internal/testutil"
)

// B7 (B-143b, TEST-PLAN section 4): the scenarios the api105 route returns run on the real runner and adapter against a
// mock server: one scenario, one passed setMySettings step, one POST with the body {}. A routed scenario without steps
// would also report success, so the step and the request are counted.
func TestB143b_API105RouteRuns(t *testing.T) {
	scenarios, ok := suiteScenarios("api105")
	require.True(t, ok, "the api105 route")
	require.Len(t, scenarios, 1)
	server := testutil.NewMockServer(t)
	server.On("/bot"+testutil.TestToken+"/setMySettings", func(w http.ResponseWriter, _ *http.Request) { testutil.ReplyOK(w, true) })
	rt := engine.NewRuntime(engine.NewSenderAdapter(testutil.NewTestClient(t, server.BaseURL())), testutil.TestChatID, 0)
	runner := engine.NewRunner(rt, engine.RunnerConfig{MaxMessages: 10}, slog.New(slog.DiscardHandler))
	res := runner.Run(context.Background(), scenarios[0])
	assert.Equal(t, "S82-SetMySettingsNoOp", res.ScenarioName)
	assert.True(t, res.Success, "error %q", res.Error)
	assert.False(t, res.Skipped)
	require.Len(t, res.Steps, 1)
	assert.True(t, res.Steps[0].Success)
	assert.Equal(t, "setMySettings", res.Steps[0].Method)
	require.Equal(t, 1, server.CaptureCount(), "one request")
	c := server.LastCapture()
	assert.Equal(t, http.MethodPost, c.Method)
	assert.Equal(t, "/bot"+testutil.TestToken+"/setMySettings", c.Path)
	assert.Equal(t, "{}", strings.TrimSpace(string(c.Body)))
}
