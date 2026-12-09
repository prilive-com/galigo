package suites

import (
	"time"

	"github.com/prilive-com/galigo/cmd/galigo-testbot/engine"
)

// AllAPI105Scenarios returns the Bot API 10.5 scenarios: S82 setMySettings with no parameters (B-143b). The 15
// setMySettings parameters and Message.write_access_allowed are proved by mock tests only (S82 changes no setting).
func AllAPI105Scenarios() []engine.Scenario {
	return []engine.Scenario{S82_SetMySettingsNoOp()}
}

// S82_SetMySettingsNoOp calls setMySettings with no parameters, which changes no setting of the test bot (Bot API
// 10.5). Runs in any chat (the method has no chat id); no message.
func S82_SetMySettingsNoOp() engine.Scenario {
	return &engine.BaseScenario{
		ScenarioName:        "S82-SetMySettingsNoOp",
		ScenarioDescription: "Call setMySettings with no parameters, which changes no setting (Bot API 10.5)",
		CoveredMethods:      []string{"setMySettings"},
		ScenarioSteps:       []engine.Step{&engine.SetMySettingsNoOpStep{}},
		ScenarioTimeout:     30 * time.Second,
	}
}
