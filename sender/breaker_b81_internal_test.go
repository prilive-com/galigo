package sender

import (
	"context"
	"testing"
	"time"

	"github.com/sony/gobreaker/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// B-81: a request whose URL does not build (the two "failed to create request" sites) is counted by the breaker as an
// exclusion, not as a success and not as a failure. This client has one bad BaseURL, so no later call can reach the
// server and show the counts through ReadyToTrip: the test reads the breaker's own counts. (An internal test, because
// package testutil imports sender.)
func TestB81CreateCounts(t *testing.T) {
	const token = "123456789:b81-fake-token"
	// Opens at 2 consecutive failures; Interval 0, so the counts are not cleared while it is closed.
	s := CircuitBreakerSettings{MaxRequests: 1, Timeout: time.Minute,
		ReadyToTrip: func(c gobreaker.Counts) bool { return c.ConsecutiveFailures >= 2 }}
	calls := map[string]func(*Client) error{
		"url": func(c *Client) error {
			_, err := c.SendMessage(context.Background(), SendMessageRequest{ChatID: int64(1), Text: "x"})
			return err
		},
		"urlupload": func(c *Client) error {
			_, err := c.SendPhoto(context.Background(), SendPhotoRequest{ChatID: int64(1), Photo: FromBytes([]byte("x"), "a.jpg")})
			return err
		},
	}
	for _, kind := range []string{"url", "urlupload"} {
		for _, ctor := range []string{"new", "config"} {
			t.Run(kind+"/"+ctor, func(t *testing.T) {
				var c *Client
				var err error
				if ctor == "new" {
					c, err = New(token, WithBaseURL("http://[::1"), WithRetries(0), WithRateLimit(1000, 100),
						WithPerChatRateLimit(1000, 100), WithCircuitBreakerSettings(s))
				} else {
					cfg := DefaultConfig()
					cfg.Token = tg.SecretToken(token)
					cfg.BaseURL = "http://[::1"
					cfg.MaxRetries = 0
					cfg.GlobalRPS, cfg.GlobalBurst = 1000, 100
					cfg.PerChatRPS, cfg.PerChatBurst = 1000, 100
					c, err = NewFromConfig(cfg, WithCircuitBreakerSettings(s))
				}
				require.NoError(t, err)
				t.Cleanup(func() { _ = c.Close() })
				for i := 1; i <= 3; i++ {
					require.Error(t, calls[kind](c), "call %d", i)
				}
				assert.Equal(t, gobreaker.Counts{Requests: 3, TotalExclusions: 3}, c.breaker.Counts())
			})
		}
	}
}
