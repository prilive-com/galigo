package sender

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

// b209Hook is a caller's error with its own Is and As methods; it counts how often errors.Is and errors.As ask it.
type b209Hook struct {
	cause error
	calls *int
}

func (h b209Hook) Error() string { return "b209 hook: " + h.cause.Error() }
func (h b209Hook) Unwrap() error { return h.cause }
func (h b209Hook) Is(error) bool { *h.calls++; return false }
func (h b209Hook) As(any) bool   { *h.calls++; return false }

// b209Wrap is the build site's wrapper with an Unwrap method that counts its calls (errors.Unwrap of the marker
// calls it).
type b209Wrap struct {
	text  string
	cause error
	calls *int
}

func (w b209Wrap) Error() string { return w.text + w.cause.Error() }
func (w b209Wrap) Unwrap() error { *w.calls++; return w.cause }

// b209Tmo is a net.Error timeout.
type b209Tmo struct{}

func (b209Tmo) Error() string   { return "b209 timeout" }
func (b209Tmo) Timeout() bool   { return true }
func (b209Tmo) Temporary() bool { return true }

// isRetryable decides a request that was not built by its top-level type, first (B-209, PLAN AC1): not by the
// error's text, not below the top level, and before any other check looks into the chain (no caller Is, As or Unwrap
// method runs).
func TestB209IsRetryable(t *testing.T) {
	api503 := tg.NewAPIError("sendMessage", 503, "b209")
	api400 := tg.NewAPIError("sendMessage", 400, "b209")

	t.Run("marker503", func(t *testing.T) {
		err := &requestBuildError{fmt.Errorf("failed to build request: %w", api503)}
		assert.False(t, isRetryable(err), "a request that was not built is not retried")
	})
	t.Run("textonly503", func(t *testing.T) {
		// The same text without the marker type is not a build error: the API error in its chain decides.
		err := fmt.Errorf("failed to build request: %w", api503)
		assert.True(t, isRetryable(err), "the text does not decide, the type does")
	})
	t.Run("wrappedmarker503", func(t *testing.T) {
		// Top level only (AC1, AC3): a marker one wrapper down is not a build error of this call; the 503 decides.
		err := fmt.Errorf("x: %w", &requestBuildError{fmt.Errorf("failed to build request: %w", api503)})
		assert.True(t, isRetryable(err), "only the top-level type decides")
	})
	t.Run("markerhook", func(t *testing.T) {
		calls := 0
		err := &requestBuildError{b209Wrap{text: "failed to build request: ", cause: b209Hook{cause: api503, calls: &calls},
			calls: &calls}}
		assert.False(t, isRetryable(err), "a request that was not built is not retried")
		assert.Equal(t, 0, calls, "the build check is the first check: no other check looks into the chain")
	})
	t.Run("markerother", func(t *testing.T) {
		// The type is enough: a marker whose text has none of the build prefixes is not retried either.
		err := &requestBuildError{fmt.Errorf("other text: %w", api503)}
		assert.False(t, isRetryable(err), "a request that was not built is not retried")
	})
	// Guards (AC5 order, unchanged by B-209): a context error or ErrCircuitOpen in the chain is not retried, also when
	// the chain holds a retryable 503 or a timeout; a timeout is retried, also when the chain holds a 400.
	for _, row := range []struct {
		name  string
		err   error
		retry bool
	}{
		{"ctxjoined503", errors.Join(context.Canceled, api503), false},
		{"deadlinejoined503", errors.Join(context.DeadlineExceeded, api503), false},
		{"circuitjoined503", errors.Join(ErrCircuitOpen, api503), false},
		{"ctxjoinedtimeout", errors.Join(context.Canceled, b209Tmo{}), false},
		{"circuitjoinedtimeout", errors.Join(ErrCircuitOpen, b209Tmo{}), false},
		{"timeoutjoined400", errors.Join(b209Tmo{}, api400), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			assert.Equal(t, row.retry, isRetryable(row.err), "the AC5 rule order decides")
		})
	}
}

// b209Sleep counts backoff waits and does not wait.
type b209Sleep struct{ n int }

func (s *b209Sleep) Sleep(context.Context, time.Duration) error { s.n++; return nil }

// withRetry returns the build error value itself (B-209, AC1): the same *requestBuildError, not a copy, not its inner
// error, not a wrapper. first: the first attempt fails to build. middle: WithRetries(3), a 503 API error first (as a
// sent request would), then the marker. last: WithRetries(1), a 503 first, then the marker on the last attempt.
// zerosent (guard, unchanged): WithRetries(0) and a retryable 503 is wrapped in ErrMaxRetries after one attempt.
func TestB209WithRetry(t *testing.T) {
	marker := &requestBuildError{fmt.Errorf("failed to build request: %w", tg.NewAPIError("sendMessage", 503, "b209"))}
	api503 := tg.NewAPIError("sendMessage", 503, "b209")
	for _, row := range []struct {
		name               string
		retries, wantCalls int
		wantWaits          int
		first, then        error
	}{
		{"first", 3, 1, 0, nil, marker},
		{"middle", 3, 2, 1, api503, marker},
		{"last", 1, 2, 1, api503, marker},
		{"zerosent", 0, 1, 0, api503, api503},
	} {
		t.Run(row.name, func(t *testing.T) {
			sleep := &b209Sleep{}
			c, err := New("123456789:b209-fake-token", WithRetries(row.retries), WithSleeper(sleep))
			require.NoError(t, err)
			t.Cleanup(func() { _ = c.Close() })
			calls := 0
			_, err = withRetry(c, context.Background(), int64(1), func() (int, error) {
				calls++
				if calls == 1 && row.first != nil {
					return 0, row.first
				}
				return 0, row.then
			})
			require.Error(t, err)
			if row.then == error(marker) { //nolint:errorlint // identity is the point: the marker rows
				// Fails only when withRetry itself wrapped the marker (evidence that the retry rule ran for the build
				// error, not for the earlier 503: O-C1-02).
				assert.False(t, strings.HasPrefix(err.Error(), ErrMaxRetries.Error()+": "+marker.Error()),
					"not wrapped in ErrMaxRetries")
				assert.True(t, err == error(marker), "the same error value, not a copy or a wrapper: %v", err) //nolint:errorlint // identity is the point: no copy, no wrapper
				assert.Equal(t, row.wantCalls, calls, "the request was built once after the last sent attempt")
			} else {
				assert.ErrorIs(t, err, ErrMaxRetries, "a sent 503 with no retries left is wrapped, as before")
				assert.ErrorIs(t, err, api503, "the 503 is in the chain")
				assert.Equal(t, row.wantCalls, calls, "one attempt")
			}
			assert.Equal(t, row.wantWaits, sleep.n, "the waits of the sent attempts")
		})
	}
}
