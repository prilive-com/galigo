package receiver

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sony/gobreaker/v2"

	"github.com/prilive-com/galigo/internal/scrub"
	"github.com/prilive-com/galigo/tg"
)

const (
	telegramAPIBaseURL  = "https://api.telegram.org/bot"
	maxPollResponseSize = 50 << 20 // 50MB for updates
)

// PollingClient polls Telegram's getUpdates API for updates.
type PollingClient struct {
	token   tg.SecretToken
	baseURL string
	updates chan tg.Update // Changed to bidirectional for DropOldest policy
	logger  *slog.Logger

	// Configuration
	timeout              int
	limit                int
	maxErrors            int
	allowedUpdates       []string
	deleteWebhookOnStart bool

	// Retry configuration
	retryInitialDelay  time.Duration
	retryMaxDelay      time.Duration
	retryBackoffFactor float64

	// Update delivery policy
	deliveryPolicy  UpdateDeliveryPolicy
	deliveryTimeout time.Duration
	onUpdateDropped func(int, string)

	// HTTP client
	client *http.Client

	// Circuit breaker
	breaker        *gobreaker.CircuitBreaker[[]byte]
	defaultBreaker *gobreaker.CircuitBreaker[[]byte] // the breaker NewPollingClient made; only it gets the B-208 mark

	// State
	running           atomic.Bool
	offset            atomic.Int64 // P1.1: Use atomic for thread-safe access
	consecutiveErrors atomic.Int32
	stopCh            chan struct{} // closed by Stop; a new one is made by the next Start after a Stop
	stopped           bool          // a Stop ran since stopCh was made
	mu                sync.Mutex    // protects stopCh, stopped, done and stops
	done              chan struct{} // closed when the current loop has exited; nil before the first loop
	stops             uint64        // the number of Stop calls; a Start that sees it change starts no loop
}

// PollingOption configures the PollingClient.
type PollingOption func(*PollingClient)

// WithPollingHTTPClient sets a custom HTTP client.
func WithPollingHTTPClient(client *http.Client) PollingOption {
	return func(c *PollingClient) {
		c.client = client
	}
}

// WithPollingCircuitBreaker sets a custom circuit breaker. It keeps its own rules and gets the errors of the work
// inside the breaker (the HTTP request, the body read, the size and status checks) unchanged, as before B-208: the
// default breaker's rule that a transport error after the context given to Start ended is not counted is not applied
// to it. Apply the option before Start, or after Stop returns; never while the poll loop runs.
func WithPollingCircuitBreaker(breaker *gobreaker.CircuitBreaker[[]byte]) PollingOption {
	return func(c *PollingClient) {
		c.breaker = breaker
	}
}

// WithPollingMaxErrors sets maximum consecutive errors before stopping.
func WithPollingMaxErrors(max int) PollingOption {
	return func(c *PollingClient) {
		c.maxErrors = max
	}
}

// WithPollingAllowedUpdates sets the update types to receive. It overrides
// Config.AllowedUpdates, also when types is nil or empty: then getUpdates
// sends no allowed_updates, and Telegram keeps the filter it stored before.
func WithPollingAllowedUpdates(types []string) PollingOption {
	return func(c *PollingClient) {
		c.allowedUpdates = types
	}
}

// WithPollingDeleteWebhook sets whether Start deletes the webhook before the
// first getUpdates. It overrides Config.DeleteWebhookFirst, true or false.
func WithPollingDeleteWebhook(delete bool) PollingOption {
	return func(c *PollingClient) {
		c.deleteWebhookOnStart = delete
	}
}

// WithPollingRetryConfig sets exponential backoff parameters.
func WithPollingRetryConfig(initial, max time.Duration, factor float64) PollingOption {
	return func(c *PollingClient) {
		if initial > 0 {
			c.retryInitialDelay = initial
		}
		if max > 0 {
			c.retryMaxDelay = max
		}
		if factor > 1.0 {
			c.retryBackoffFactor = factor
		}
	}
}

// WithDeliveryPolicy sets the update delivery policy.
func WithDeliveryPolicy(policy UpdateDeliveryPolicy) PollingOption {
	return func(c *PollingClient) {
		c.deliveryPolicy = policy
	}
}

// WithDeliveryTimeout sets the timeout for blocking delivery policy.
func WithDeliveryTimeout(timeout time.Duration) PollingOption {
	return func(c *PollingClient) {
		c.deliveryTimeout = timeout
	}
}

// WithUpdateDroppedCallback sets the callback for dropped updates; it overrides Config.OnUpdateDropped. The
// polling client passes delivery_timeout, channel_full_drop_newest, channel_full_drop_oldest or decode_error (the
// update did not decode; the receiver keeps running). The webhook handler, which takes the callback only from
// Config.OnUpdateDropped, passes webhook_delivery_timeout, webhook_channel_full_drop_newest,
// webhook_channel_full_drop_oldest or webhook_decode_error. Do not call Start, Stop or Bot.Close from the callback,
// or wait there for code that calls them: the callback runs on the poll goroutine, and Stop (and so a Start that
// waits for a stopping loop, and Bot.Close) waits for that goroutine.
func WithUpdateDroppedCallback(fn func(updateID int, reason string)) PollingOption {
	return func(c *PollingClient) {
		c.onUpdateDropped = fn
	}
}

// NewPollingClient creates a new long polling client from cfg's polling
// fields, DeleteWebhookFirst and a copy of AllowedUpdates included. The
// options in opts run after that, so they override those fields. It sends no
// request; Start does.
// Note: The updates channel must be bidirectional (chan tg.Update) if using DeliveryPolicyDropOldest.
func NewPollingClient(
	token tg.SecretToken,
	updates chan tg.Update,
	logger *slog.Logger,
	cfg Config,
	opts ...PollingOption,
) *PollingClient {
	baseURL := cfg.BaseURL
	if baseURL == "" {
		baseURL = telegramAPIBaseURL
	}

	if logger == nil {
		logger = slog.Default()
	}

	c := &PollingClient{
		token:                token,
		baseURL:              baseURL,
		updates:              updates,
		logger:               logger,
		timeout:              cfg.PollingTimeout,
		limit:                cfg.PollingLimit,
		maxErrors:            cfg.PollingMaxErrors,
		retryInitialDelay:    cfg.RetryInitialDelay,
		retryMaxDelay:        cfg.RetryMaxDelay,
		retryBackoffFactor:   cfg.RetryBackoffFactor,
		deliveryPolicy:       cfg.UpdateDeliveryPolicy,
		deliveryTimeout:      cfg.UpdateDeliveryTimeout,
		onUpdateDropped:      cfg.OnUpdateDropped,
		allowedUpdates:       slices.Clone(cfg.AllowedUpdates),
		deleteWebhookOnStart: cfg.DeleteWebhookFirst,
		client:               defaultPollingHTTPClient(cfg.PollingTimeout),
		stopCh:               make(chan struct{}),
	}

	// Default circuit breaker
	c.breaker = gobreaker.NewCircuitBreaker[[]byte](gobreaker.Settings{
		Name:        "galigo-polling",
		MaxRequests: cfg.BreakerMaxRequests,
		Interval:    cfg.BreakerInterval,
		Timeout:     cfg.BreakerTimeout,
		ReadyToTrip: func(counts gobreaker.Counts) bool {
			// Only requests that are not excluded count (B-208); clamped as gobreaker's validRequests.
			n := counts.Requests - min(counts.TotalExclusions, counts.Requests)
			if n < 3 {
				return false
			}
			failureRatio := float64(counts.TotalFailures) / float64(n)
			return failureRatio >= 0.6
		},
		IsSuccessful: func(err error) bool {
			if err == nil {
				return true
			}
			// 4xx API errors are client issues, not server failures
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.Code >= 400 && apiErr.Code < 500 {
				return true
			}
			return false
		},
		IsExcluded: isPollStop,
		OnStateChange: func(name string, from, to gobreaker.State) {
			logger.Info("circuit breaker state changed",
				"name", name,
				"from", from.String(),
				"to", to.String(),
			)
		},
	})

	c.defaultBreaker = c.breaker
	for _, opt := range opts {
		opt(c)
	}

	return c
}

func defaultPollingHTTPClient(timeoutSeconds int) *http.Client {
	httpTimeout := time.Duration(timeoutSeconds+10) * time.Second
	return &http.Client{
		Timeout: httpTimeout,
		Transport: &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   10 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
			},
			TLSHandshakeTimeout:   10 * time.Second,
			MaxIdleConns:          10,
			MaxIdleConnsPerHost:   10,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: time.Duration(timeoutSeconds+5) * time.Second,
			ForceAttemptHTTP2:     true,
		},
	}
}

// Format implements fmt.Formatter, so fmt and slog's text handler do not print the bot token that
// receiver.PollingClient holds in an unexported field: every verb fmt passes to it formats the text
// receiver.PollingClient{[REDACTED]} (<nil> for a nil pointer) like a string, with the verb's flags, width and
// precision, except that %#v writes it unquoted and an argument index just before the verb is not passed on (as in
// tg.SecretToken's Format). The paths that still print the token are in the tg.SecretToken doc.
func (c *PollingClient) Format(f fmt.State, verb rune) {
	scrub.FormatHolder(f, verb, "receiver.PollingClient", c == nil)
}

// Start begins polling for updates. It returns ErrAlreadyRunning if a poll loop runs or another Start has
// reserved one.
//
// Start and Stop may run at the same time; they are ordered by when each first takes the client's internal lock. If a
// poll loop is still exiting after a Stop, Start waits until it has exited (Running reports false meanwhile); only
// ctx ends that wait, and then Start returns ctx.Err(). A Stop ordered after this Start, before Start has started the
// loop, cancels it: Start then returns nil without a loop (or ctx.Err() if ctx ended during the wait, or the
// webhook-delete error). A Start ordered after a Stop is not cancelled by it and may start a loop. Code that runs on
// the poll goroutine (the OnUpdateDropped callback, a log handler, the HTTP client or a circuit breaker given with
// the options) must not call or wait for Start.
func (c *PollingClient) Start(ctx context.Context) error {
	c.mu.Lock()
	gen := c.stops
wait:
	for {
		if c.running.Load() {
			c.mu.Unlock()
			return ErrAlreadyRunning
		}
		d := c.done
		if d == nil {
			break
		}
		select {
		case <-d:
			break wait // the previous loop has exited
		default:
		}
		// The previous loop is still exiting: wait for it outside the lock. No ctx method runs under c.mu.
		c.mu.Unlock()
		dn := ctx.Done()
		select {
		case <-d:
		case <-dn:
			return ctx.Err()
		}
		c.mu.Lock()
		select {
		case <-dn: // an ended ctx wins over a Stop that came during the wait
			c.mu.Unlock()
			return ctx.Err()
		default:
		}
		if c.stops != gen {
			c.mu.Unlock()
			return nil
		}
	}
	c.running.Store(true)
	if c.stopped { // restart: the old loop has exited, so nothing reads stopCh now
		c.stopCh = make(chan struct{})
		c.stopped = false
	}
	c.mu.Unlock()

	if c.deleteWebhookOnStart {
		c.logger.Info("deleting existing webhook")
		if err := deleteWebhookAt(ctx, c.client, c.baseURL, c.token, false); err != nil {
			c.mu.Lock()
			if c.stops == gen { // after a Stop, running may belong to a newer Start
				c.running.Store(false)
			}
			c.mu.Unlock()
			return fmt.Errorf("failed to delete webhook: %w", err)
		}
	}

	c.mu.Lock()
	if c.stops != gen { // a Stop came after this Start began: start no loop
		c.mu.Unlock()
		return nil
	}
	d := make(chan struct{})
	c.done = d
	go func() {
		// As sync.WaitGroup.Go: a panicking loop does not close d, so no Stop or Start returns before the panic.
		defer func() {
			if x := recover(); x != nil {
				panic(x)
			}
			close(d)
		}()
		c.pollLoop(ctx)
	}()
	c.mu.Unlock()

	c.logger.Info("long polling started",
		"timeout", c.timeout,
		"limit", c.limit,
		"max_errors", c.maxErrors,
	)

	return nil
}

// Stop gracefully stops the polling client. It returns after the poll loop has exited, also when another Stop
// call is already stopping it or the loop has ended by itself.
//
// Stop may be called more than once and from several goroutines; each call returns after the poll loop it saw
// has exited. It may run at the same time as Start: it cancels a Start ordered before it (see Start) that has not
// yet started its loop. Stop does not wait for a Start call itself, and a Start ordered after it may start a new
// loop, so before switching to a webhook (SetWebhook), stop making new Start calls, wait until every Start call has
// returned, then call Stop again. Do not call Stop from code that runs on
// the poll goroutine (the OnUpdateDropped callback, a log handler, the HTTP client or a circuit breaker given with
// the options), and that code must not wait for it: Stop waits for that goroutine.
func (c *PollingClient) Stop() {
	c.mu.Lock()
	wasRunning := c.running.Swap(false)
	c.stops++
	if c.stopCh != nil { // a zero-value PollingClient has none
		select {
		case <-c.stopCh:
			// Already closed
		default:
			close(c.stopCh)
		}
	}
	c.stopped = true
	d := c.done
	c.mu.Unlock()

	if d != nil {
		<-d
	}
	if wasRunning {
		c.logger.Info("long polling stopped")
	}
}

// Running returns true if polling is active.
func (c *PollingClient) Running() bool {
	return c.running.Load()
}

// IsHealthy returns health status for K8s probes.
func (c *PollingClient) IsHealthy() bool {
	if c.maxErrors == 0 {
		return c.running.Load()
	}
	return c.running.Load() && int(c.consecutiveErrors.Load()) < c.maxErrors
}

// ConsecutiveErrors returns the current error count.
func (c *PollingClient) ConsecutiveErrors() int32 {
	return c.consecutiveErrors.Load()
}

// Offset returns the current update offset.
func (c *PollingClient) Offset() int64 {
	return c.offset.Load()
}

func (c *PollingClient) pollLoop(ctx context.Context) {
	// Runs before the loop goroutine closes done; a new Start sets running only after done is closed.
	defer c.running.Store(false)

	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				c.logger.Info("polling stopped: context deadline exceeded")
			} else {
				c.logger.Info("polling stopped: context cancelled")
			}
			return
		case <-c.stopCh:
			c.logger.Info("polling stopped: stop signal")
			return
		default:
		}

		updates, err := c.fetchUpdates(ctx)
		if err != nil {
			select {
			case <-ctx.Done():
				// The context has ended (it may have ended the request): not a fetch error. The select at the top of
				// the loop logs why the loop stopped.
				continue
			default:
			}
			errCount := c.consecutiveErrors.Add(1)
			backoff := c.calculateBackoff(errCount)
			c.logger.Error("fetch updates failed",
				"error", err,
				"consecutive_errors", errCount,
				"retry_delay", backoff,
			)

			if c.maxErrors > 0 && int(errCount) >= c.maxErrors {
				c.logger.Error("max consecutive errors exceeded", "max_errors", c.maxErrors)
				return
			}

			// A stop during the wait goes back to the select at the top of the loop, which logs why the loop stopped.
			select {
			case <-ctx.Done():
			case <-c.stopCh:
			case <-time.After(backoff):
			}
			continue
		}

		c.consecutiveErrors.Store(0)

		// Deliver updates using configured policy
		if err := c.deliverUpdates(ctx, updates); err != nil {
			switch {
			case errors.Is(err, context.Canceled):
				c.logger.Info("stopping update delivery: context cancelled")
			case errors.Is(err, context.DeadlineExceeded):
				c.logger.Info("stopping update delivery: context deadline exceeded")
			default:
				c.logger.Info("stopping update delivery: stop signal")
			}
			return
		}
	}
}

// deliverUpdates delivers the decoded updates using the configured delivery policy, in order. An update that did
// not decode is dropped at its place: a Warn record, the callback with "decode_error", and the offset moves past it.
// A stop (ctx first, then the stop channel) before a drop returns without it.
func (c *PollingClient) deliverUpdates(ctx context.Context, batch pollBatch) error {
	for i, update := range batch.updates {
		if i >= len(batch.errs) || batch.errs[i] == nil {
			if err := c.deliverUpdate(ctx, update); err != nil {
				return err
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case <-c.stopCh:
			return errors.New("stop signal received")
		default:
		}
		// The record holds only the id: the decode error can quote values from the update.
		c.logger.Warn("update decode failed, dropping", "update_id", update.UpdateID)
		if c.onUpdateDropped != nil {
			c.onUpdateDropped(update.UpdateID, "decode_error")
		}
		c.advanceOffset(update.UpdateID)
	}
	return nil
}

// deliverUpdate delivers a single update using the configured policy.
func (c *PollingClient) deliverUpdate(ctx context.Context, update tg.Update) error {
	switch c.deliveryPolicy {
	case DeliveryPolicyBlock:
		return c.deliverBlocking(ctx, update)
	case DeliveryPolicyDropNewest:
		return c.deliverDropNewest(ctx, update)
	case DeliveryPolicyDropOldest:
		return c.deliverDropOldest(ctx, update)
	default:
		return c.deliverBlocking(ctx, update)
	}
}

// deliverBlocking waits for channel space with optional timeout.
func (c *PollingClient) deliverBlocking(ctx context.Context, update tg.Update) error {
	// Create delivery context with timeout (if configured)
	deliveryCtx := ctx
	var cancel context.CancelFunc

	if c.deliveryTimeout > 0 {
		deliveryCtx, cancel = context.WithTimeout(ctx, c.deliveryTimeout)
		defer cancel()
	}

	select {
	case c.updates <- update:
		// Only advance offset after successful delivery
		c.advanceOffset(update.UpdateID)
		c.logger.Debug("update sent", "update_id", update.UpdateID)
		return nil

	case <-deliveryCtx.Done():
		if ctx.Err() != nil {
			// Parent context cancelled - normal shutdown
			return ctx.Err()
		}

		// Delivery timeout - drop update, advance offset, continue
		c.logger.Warn("update delivery timeout, dropping",
			"update_id", update.UpdateID,
			"timeout", c.deliveryTimeout,
		)

		if c.onUpdateDropped != nil {
			c.onUpdateDropped(update.UpdateID, "delivery_timeout")
		}

		// Advance offset to prevent infinite retry loop
		c.advanceOffset(update.UpdateID)
		return nil

	case <-c.stopCh:
		// Don't advance offset - updates will be redelivered on restart
		return errors.New("stop signal received")
	}
}

// deliverDropNewest drops the current update if channel is full.
func (c *PollingClient) deliverDropNewest(ctx context.Context, update tg.Update) error {
	select {
	case c.updates <- update:
		c.advanceOffset(update.UpdateID)
		c.logger.Debug("update sent", "update_id", update.UpdateID)
		return nil

	default:
		// Channel full - drop this update
		c.logger.Warn("channel full, dropping newest update",
			"update_id", update.UpdateID,
		)

		if c.onUpdateDropped != nil {
			c.onUpdateDropped(update.UpdateID, "channel_full_drop_newest")
		}

		// Advance offset - intentionally dropping
		c.advanceOffset(update.UpdateID)
		return nil
	}
}

// deliverDropOldest drops the oldest buffered update to make room for the new one. If the consumer empties the
// buffer first, the new update is sent and nothing is dropped; with both free space and older updates, the select
// may still drop the oldest. With an unbuffered channel nothing is dropped: it waits for a reader (or ctx/stop),
// without UpdateDeliveryTimeout.
func (c *PollingClient) deliverDropOldest(ctx context.Context, update tg.Update) error {
	// Drop only from a buffer: a receive on an unbuffered channel would take another sender's update.
	drain := c.updates
	if cap(drain) == 0 {
		drain = nil // a nil channel case never proceeds
	}
	for {
		select {
		case c.updates <- update:
			c.advanceOffset(update.UpdateID)
			c.logger.Debug("update sent", "update_id", update.UpdateID)
			return nil

		default:
			// Channel full: send as soon as there is room, or drop the oldest buffered update
			select {
			case c.updates <- update:
				c.advanceOffset(update.UpdateID)
				c.logger.Debug("update sent", "update_id", update.UpdateID)
				return nil

			case dropped := <-drain:
				c.logger.Warn("channel full, dropping oldest update",
					"dropped_id", dropped.UpdateID,
					"new_id", update.UpdateID,
				)
				if c.onUpdateDropped != nil {
					c.onUpdateDropped(dropped.UpdateID, "channel_full_drop_oldest")
				}
				// Loop and try to send again

			case <-ctx.Done():
				return ctx.Err()

			case <-c.stopCh:
				return errors.New("stop signal received")
			}
		}
	}
}

// advanceOffset updates the offset if the update ID is >= current offset.
func (c *PollingClient) advanceOffset(updateID int) {
	if int64(updateID) >= c.offset.Load() {
		c.offset.Store(int64(updateID) + 1)
	}
}

type getUpdatesResponse struct {
	OK          bool        `json:"ok"`
	Result      []tg.Update `json:"result,omitempty"`
	ErrorCode   int         `json:"error_code,omitempty"`
	Description string      `json:"description,omitempty"`
}

func (c *PollingClient) fetchUpdates(ctx context.Context) (pollBatch, error) {
	// P0.2 FIX: Use url.Values for proper URL encoding
	params := url.Values{}
	params.Set("timeout", strconv.Itoa(c.timeout))
	params.Set("limit", strconv.Itoa(c.limit))
	params.Set("offset", strconv.FormatInt(c.offset.Load(), 10))

	if len(c.allowedUpdates) > 0 {
		encoded, err := json.Marshal(c.allowedUpdates)
		if err == nil {
			params.Set("allowed_updates", string(encoded))
		}
	}

	apiURL := fmt.Sprintf("%s%s/getUpdates?%s",
		c.baseURL,
		c.token.Value(),
		params.Encode(),
	)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return pollBatch{}, &APIError{Description: "failed to create request", Err: scrub.TokenFromError(err, c.token)}
	}

	// A breaker given with WithPollingCircuitBreaker, also after NewPollingClient (while no loop runs), gets the errors
	// unmarked (B-208). Read once, so the breaker that decides on the mark is the one that gets the error.
	breaker := c.breaker
	markStops := breaker == c.defaultBreaker
	respBody, err := breaker.Execute(func() ([]byte, error) {
		resp, doErr := c.client.Do(req)
		if doErr != nil {
			ended := markStops && ctxDone(ctx)
			return nil, stopMark(ended, scrub.TokenFromError(doErr, c.token))
		}
		defer func() {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}()

		// P0.9 FIX: Add response size limit to prevent memory exhaustion
		limitedReader := io.LimitReader(resp.Body, maxPollResponseSize+1)
		body, readErr := io.ReadAll(limitedReader)
		if readErr != nil {
			ended := markStops && ctxDone(ctx)
			return nil, stopMark(ended, scrub.TokenFromError(readErr, c.token))
		}

		if int64(len(body)) > maxPollResponseSize {
			return nil, errors.New("response too large")
		}

		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("unexpected status code: %d", resp.StatusCode)
		}

		return body, nil
	})

	if err != nil {
		return pollBatch{}, &APIError{Description: "request failed", Err: err}
	}

	var response getUpdatesResponse
	if err := json.Unmarshal(respBody, &response); err != nil {
		// One update that does not decode is dropped, not the whole batch (B-135), when splitUpdates can confirm it.
		if batch, ok := splitUpdates(respBody); ok {
			return batch, nil
		}
		return pollBatch{}, &APIError{Description: "failed to parse response", Err: scrub.TokenFromError(err, c.token)}
	}

	if !response.OK {
		return pollBatch{}, &APIError{
			Code:        response.ErrorCode,
			Description: scrub.TokenFromText(response.Description, c.token),
		}
	}

	return pollBatch{updates: response.Result}, nil
}

// pollStopError marks a getUpdates error that came after the context given to Start ended (B-208): a shutdown, not a
// failure of Telegram. The default polling breaker excludes it; its text and chain are those of err.
type pollStopError struct{ err error }

func (e *pollStopError) Error() string { return e.err.Error() }
func (e *pollStopError) Unwrap() error { return e.err }

// isPollStop is the default polling breaker's IsExcluded rule. Only the top level counts: the request closure in
// fetchUpdates returns the mark itself.
func isPollStop(err error) bool {
	_, ok := err.(*pollStopError) //nolint:errorlint // only the top level: the request closure returns the mark itself
	return ok
}

// ctxDone reports whether ctx's Done channel is closed: the same check as pollLoop's (B-208).
func ctxDone(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

// stopMark returns err marked as a pollStopError when ended, else err.
func stopMark(ended bool, err error) error {
	if ended {
		return &pollStopError{err: err}
	}
	return err
}

func (c *PollingClient) calculateBackoff(attempt int32) time.Duration {
	baseDelay := float64(c.retryInitialDelay) * math.Pow(c.retryBackoffFactor, float64(attempt-1))

	if baseDelay > float64(c.retryMaxDelay) {
		baseDelay = float64(c.retryMaxDelay)
	}

	// Add cryptographic jitter (0-25%)
	jitterRange := int64(baseDelay * 0.25)
	if jitterRange > 0 {
		jitterBig, err := rand.Int(rand.Reader, big.NewInt(jitterRange))
		if err == nil {
			baseDelay += float64(jitterBig.Int64())
		}
	}

	return time.Duration(baseDelay)
}
