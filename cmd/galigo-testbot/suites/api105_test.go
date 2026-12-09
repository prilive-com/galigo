package suites

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/prilive-com/galigo/cmd/galigo-testbot/engine"
)

// B-143b: S82 setMySettings with the empty request (TEST-PLAN section 4, B5). Every value is written out here.

func TestB143b_S82(t *testing.T) {
	assert.Equal(t, &engine.BaseScenario{
		ScenarioName:        "S82-SetMySettingsNoOp",
		ScenarioDescription: "Call setMySettings with no parameters, which changes no setting (Bot API 10.5)",
		CoveredMethods:      []string{"setMySettings"},
		ScenarioSteps:       []engine.Step{&engine.SetMySettingsNoOpStep{}},
		ScenarioTimeout:     30 * time.Second,
	}, S82_SetMySettingsNoOp())
}

func TestB143b_API105Names(t *testing.T) {
	var names []string
	for _, sc := range AllAPI105Scenarios() {
		names = append(names, sc.Name())
	}
	assert.Equal(t, []string{"S82-SetMySettingsNoOp"}, names)
}
