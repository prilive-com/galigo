package suites

import (
	"time"

	"github.com/prilive-com/galigo/cmd/galigo-testbot/engine"
)

// S81_ReplyFamily (B-68) proves three reply fields of a received Message on real messages: forward_origin (a
// forward of the bot's own message has a user origin with the bot as sender and the source's date), quote (a plain-text
// quote at a UTF-16 position comes back as sent, with is_manual) and external_reply (a reply in the first admin's
// private chat to the message in the run's chat). The quote "quote-target" starts at UTF-16 offset 43 of the source
// text: the emoji is two code units. The run's chat must be a group (a private run chat skips at the external reply);
// the external reply sends one message to the first admin's private chat, and the cleanup deletes it.
func S81_ReplyFamily() engine.Scenario {
	return &engine.BaseScenario{
		ScenarioName:        "S81-ReplyFamily",
		ScenarioDescription: "forward_origin of a forward, a plain-text quote, an external reply in the admin's private chat",
		CoveredMethods:      []string{"sendMessage", "forwardMessage", "deleteMessage"},
		ScenarioTimeout:     60 * time.Second,
		ScenarioSteps: []engine.Step{
			&engine.SendMessageStep{Text: "😀 galigo-testbot S81: source for forward, quote-target and an external reply"},
			&engine.ForwardMessageStep{CheckOrigin: true},
			&engine.ReplyQuoteStep{Quote: "quote-target", Position: 43},
			&engine.ExternalReplyStep{},
			&engine.CleanupStep{},
		},
	}
}

// AllReplyScenarios returns the reply family scenarios (B-68).
func AllReplyScenarios() []engine.Scenario {
	return []engine.Scenario{S81_ReplyFamily()}
}
