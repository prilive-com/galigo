package engine

import (
	"context"
	"errors"
)

var errB143bStub = errors.New("B-143b stub")

// SetMySettingsNoOpStep: B-143b red stub.
type SetMySettingsNoOpStep struct{}

func (s *SetMySettingsNoOpStep) Name() string { return "" }

func (s *SetMySettingsNoOpStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	return nil, errB143bStub
}
