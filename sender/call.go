package sender

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/prilive-com/galigo/internal/scrub"
)

// callJSON is the unified internal helper for all API calls.
// It wraps executeRequest() and provides consistent JSON decoding.
// [Client.GetChat] is a typical caller.
func (c *Client) callJSON(ctx context.Context, method string, payload any, out any, chatIDs ...string) error {
	resp, err := c.executeRequest(ctx, method, payload, chatIDs...)
	if err != nil {
		return err
	}
	if out == nil {
		return nil // For methods that return bool/void
	}
	if err := json.Unmarshal(resp.Result, out); err != nil {
		return fmt.Errorf("galigo: %s: failed to parse response: %w", method, scrub.TokenFromError(err, c.config.Token))
	}
	return nil
}
