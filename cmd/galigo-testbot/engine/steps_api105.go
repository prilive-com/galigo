package engine

import (
	"context"

	"github.com/prilive-com/galigo/sender"
)

// ================= Bot API 10.5: setMySettings (B-143b) =================

// SetMySettingsNoOpStep calls setMySettings once with the zero request (no parameter), which changes no setting: the
// live run proves the method is accepted without changing the test bot. The sender's error is returned as it is, so
// the runner's 429 handling sees the *tg.APIError. No evidence.
type SetMySettingsNoOpStep struct{}

func (s *SetMySettingsNoOpStep) Name() string { return "setMySettings" }

func (s *SetMySettingsNoOpStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
	if err := rt.Sender.SetMySettings(ctx, sender.SetMySettingsRequest{}); err != nil {
		return nil, err
	}
	return &StepResult{StepName: s.Name(), Method: "setMySettings"}, nil
}
