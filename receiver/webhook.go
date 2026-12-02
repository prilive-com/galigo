package receiver

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sony/gobreaker/v2"
	"golang.org/x/time/rate"

	"github.com/prilive-com/galigo/internal/scrub"
	"github.com/prilive-com/galigo/internal/validate"
	"github.com/prilive-com/galigo/tg"
)

var _ http.Handler = (*WebhookHandler)(nil)

// WebhookHandler implements http.Handler for Telegram webhook callbacks.
type WebhookHandler struct {
	logger        *slog.Logger
	webhookSecret tg.SecretToken
	allowedDomain string
	updates       chan<- tg.Update
	updatesBidi   chan tg.Update // bidirectional ref for DropOldest; may be nil

	deliveryPolicy  UpdateDeliveryPolicy
	deliveryTimeout time.Duration
	onUpdateDropped func(int, string)

	limiter     *rate.Limiter
	breaker     *gobreaker.CircuitBreaker[any]
	bufferPool  sync.Pool
	maxBodySize int64
}

// WebhookOption configures the WebhookHandler.
type WebhookOption func(*WebhookHandler)

// WithWebhookRateLimit sets rate limiting parameters.
func WithWebhookRateLimit(rps float64, burst int) WebhookOption {
	return func(h *WebhookHandler) {
		h.limiter = rate.NewLimiter(rate.Limit(rps), burst)
	}
}

// WithWebhookCircuitBreaker sets a custom circuit breaker. The handler uses it as it is, with its own IsSuccessful
// and IsExcluded rules, in place of the default breaker. To keep the default rule that a request refused while its
// body is read or decoded does not count, set IsExcluded as ExampleWithWebhookCircuitBreaker shows.
func WithWebhookCircuitBreaker(breaker *gobreaker.CircuitBreaker[any]) WebhookOption {
	return func(h *WebhookHandler) {
		h.breaker = breaker
	}
}

// WithWebhookMaxBodySize sets the maximum request body size.
func WithWebhookMaxBodySize(size int64) WebhookOption {
	return func(h *WebhookHandler) {
		h.maxBodySize = size
		h.bufferPool = sync.Pool{
			New: func() interface{} {
				b := make([]byte, size)
				return &b
			},
		}
	}
}

// NewWebhookHandler creates a new webhook handler.
// If cfg.WebhookSecret is not empty and is outside Telegram's rule (1-256 characters, only A-Z, a-z, 0-9, _ and -),
// it logs one warning without the secret and still builds the handler, which compares requests with that secret.
// The updates channel must be bidirectional (chan tg.Update) if using DeliveryPolicyDropOldest.
// The default circuit breaker uses cfg.BreakerMaxRequests, cfg.BreakerInterval and cfg.BreakerTimeout. It opens after
// more than 5 failures in a row; with a positive cfg.BreakerInterval the counts are cleared at each interval, and in
// half-open one counted failure opens it again. A request refused while its body is read or decoded (invalid JSON,
// payload too large, failed to read body) counts as neither a success nor a failure, so bad requests do not lock out
// good updates. A panic while an update is decoded or delivered still counts as a failure.
func NewWebhookHandler(
	logger *slog.Logger,
	updates chan tg.Update,
	cfg Config,
	opts ...WebhookOption,
) *WebhookHandler {
	if logger == nil {
		logger = slog.Default()
	}
	if !validate.WebhookSecretOK(cfg.WebhookSecret.Value()) {
		logger.Warn("webhook secret must be 1-256 characters, only A-Z, a-z, 0-9, _ and -; Telegram refuses it in setWebhook")
	}

	h := &WebhookHandler{
		logger:          logger,
		webhookSecret:   cfg.WebhookSecret,
		allowedDomain:   cfg.AllowedDomain,
		updates:         updates,
		updatesBidi:     updates,
		deliveryPolicy:  cfg.UpdateDeliveryPolicy,
		deliveryTimeout: cfg.UpdateDeliveryTimeout,
		onUpdateDropped: cfg.OnUpdateDropped,
		limiter:         rate.NewLimiter(rate.Limit(cfg.RateLimitRequests), cfg.RateLimitBurst),
		maxBodySize:     cfg.MaxBodySize,
		bufferPool: sync.Pool{
			New: func() interface{} {
				b := make([]byte, cfg.MaxBodySize)
				return &b
			},
		},
	}

	// Default circuit breaker
	h.breaker = gobreaker.NewCircuitBreaker[any](gobreaker.Settings{
		Name:        "galigo-webhook",
		MaxRequests: cfg.BreakerMaxRequests,
		Interval:    cfg.BreakerInterval,
		Timeout:     cfg.BreakerTimeout,
		IsExcluded:  isWebhookRequestError,
	})

	for _, opt := range opts {
		opt(h)
	}

	return h
}

// Format implements fmt.Formatter, so fmt and slog's text handler do not print the webhook secret that
// receiver.WebhookHandler holds in an unexported field: every verb fmt passes to it formats the text
// receiver.WebhookHandler{[REDACTED]} (<nil> for a nil pointer) like a string, with the verb's flags, width and
// precision, except that %#v writes it unquoted and an argument index just before the verb is not passed on (as in
// tg.SecretToken's Format). The paths that still print the secret are in the tg.SecretToken doc.
func (h *WebhookHandler) Format(f fmt.State, verb rune) {
	scrub.FormatHolder(f, verb, "receiver.WebhookHandler", h == nil)
}

// ServeHTTP implements http.Handler.
func (h *WebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Rate limit check (outside breaker)
	if !h.limiter.Allow() {
		h.fail(w, "rate limit exceeded", http.StatusTooManyRequests)
		return
	}

	// P0.6 FIX: Authentication checks OUTSIDE circuit breaker
	// This prevents attackers from tripping the breaker with bad credentials

	// Domain validation
	if h.allowedDomain != "" {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if host != h.allowedDomain {
			h.fail(w, "forbidden", http.StatusForbidden)
			return
		}
	}

	// Secret validation (constant-time comparison)
	if h.webhookSecret != "" {
		secret := r.Header.Get("X-Telegram-Bot-Api-Secret-Token")
		if subtle.ConstantTimeCompare([]byte(secret), []byte(h.webhookSecret.Value())) != 1 {
			h.fail(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}

	// Method validation
	if r.Method != http.MethodPost {
		h.fail(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Only downstream processing inside circuit breaker
	_, err := h.breaker.Execute(func() (interface{}, error) {
		return nil, h.processUpdate(w, r)
	})

	if err != nil {
		var webhookErr *WebhookError
		if errors.As(err, &webhookErr) {
			h.fail(w, webhookErr.Message, webhookErr.Code)
		} else if errors.Is(err, ErrChannelBlocked) {
			h.fail(w, "service unavailable", http.StatusServiceUnavailable)
		} else {
			h.fail(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}

	w.WriteHeader(http.StatusOK)
}

// isWebhookRequestError is the default breaker's IsExcluded rule (B-158). processUpdate returns a *WebhookError only
// when it refuses one request while it reads or decodes the body (invalid JSON, payload too large, failed to read
// body). That tells nothing about whether other requests can be served, so the breaker counts such a result as
// neither a success nor a failure. Any other error, and a panic inside the breaker, still counts as a failure.
func isWebhookRequestError(err error) bool {
	var we *WebhookError
	return errors.As(err, &we)
}

// processUpdate handles the actual update processing (inside circuit breaker)
func (h *WebhookHandler) processUpdate(w http.ResponseWriter, r *http.Request) error {
	// Get pooled buffer
	bufPtr, ok := h.bufferPool.Get().(*[]byte)
	if !ok {
		return errors.New("invalid buffer from pool")
	}
	buffer := *bufPtr
	defer h.bufferPool.Put(bufPtr)

	// Read body with size limit
	r.Body = http.MaxBytesReader(w, r.Body, h.maxBodySize)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		// P0.5 FIX: Return 413 for oversized body
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return &WebhookError{Code: http.StatusRequestEntityTooLarge, Message: "payload too large", Err: err}
		}
		return &WebhookError{Code: http.StatusInternalServerError, Message: "failed to read body", Err: err}
	}
	defer r.Body.Close()

	// Copy to buffer for potential reuse
	n := copy(buffer, body)

	// Parse update. An update with a usable update_id that does not decode is dropped with 200 (B-135).
	update, id, ok, err := decodeUpdate(buffer[:n])
	if !ok {
		return &WebhookError{Code: http.StatusBadRequest, Message: "invalid JSON", Err: err}
	}
	if err != nil {
		// The record holds only the id: the decode error can quote values from the update.
		h.logger.Warn("update decode failed, dropping", "update_id", id)
		if h.onUpdateDropped != nil {
			h.onUpdateDropped(id, "webhook_decode_error")
		}
		return nil
	}

	// Deliver using configured policy.
	// Unlike polling, webhook ALWAYS returns nil (200 OK) to Telegram,
	// even when dropping updates — returning non-200 causes Telegram retry storms.
	return h.deliverUpdate(r.Context(), update)
}

// deliverUpdate delivers a single update using the configured policy.
// Always returns nil to ensure Telegram gets 200 OK (prevents retry storms).
// Errors are only returned for actual processing failures (bad JSON, oversized body).
func (h *WebhookHandler) deliverUpdate(ctx context.Context, update tg.Update) error {
	switch h.deliveryPolicy {
	case DeliveryPolicyBlock:
		return h.webhookDeliverBlocking(ctx, update)
	case DeliveryPolicyDropNewest:
		return h.webhookDeliverDropNewest(update)
	case DeliveryPolicyDropOldest:
		return h.webhookDeliverDropOldest(ctx, update)
	default:
		return h.webhookDeliverBlocking(ctx, update)
	}
}

// webhookDeliverBlocking waits for channel space with optional timeout.
func (h *WebhookHandler) webhookDeliverBlocking(ctx context.Context, update tg.Update) error {
	deliveryCtx := ctx
	var cancel context.CancelFunc

	if h.deliveryTimeout > 0 {
		deliveryCtx, cancel = context.WithTimeout(ctx, h.deliveryTimeout)
		defer cancel()
	}

	select {
	case h.updates <- update:
		h.logger.Debug("update forwarded", "update_id", update.UpdateID)
		return nil
	case <-deliveryCtx.Done():
		if ctx.Err() != nil {
			// Client disconnected — Telegram will retry, that's fine
			return nil
		}
		// Delivery timeout — drop and return 200 OK to prevent retry storm
		h.logger.Warn("webhook delivery timeout, dropping",
			"update_id", update.UpdateID,
			"timeout", h.deliveryTimeout,
		)
		if h.onUpdateDropped != nil {
			h.onUpdateDropped(update.UpdateID, "webhook_delivery_timeout")
		}
		return nil
	}
}

// webhookDeliverDropNewest drops the current update if channel is full.
func (h *WebhookHandler) webhookDeliverDropNewest(update tg.Update) error {
	select {
	case h.updates <- update:
		h.logger.Debug("update forwarded", "update_id", update.UpdateID)
	default:
		h.logger.Warn("webhook channel full, dropping newest",
			"update_id", update.UpdateID,
		)
		if h.onUpdateDropped != nil {
			h.onUpdateDropped(update.UpdateID, "webhook_channel_full_drop_newest")
		}
	}
	return nil
}

// webhookDeliverDropOldest drops the oldest buffered update to make room. If the consumer empties the buffer first,
// the update is forwarded and nothing is dropped; with both free space and older updates, the select may still
// drop the oldest. With an unbuffered channel nothing is dropped: it waits for a reader or the request end, without
// UpdateDeliveryTimeout.
func (h *WebhookHandler) webhookDeliverDropOldest(ctx context.Context, update tg.Update) error {
	if h.updatesBidi == nil {
		// Fallback: can't drain from send-only channel
		return h.webhookDeliverDropNewest(update)
	}
	// Drop only from a buffer: a receive on an unbuffered channel would take another handler's update.
	drain := h.updatesBidi
	if cap(drain) == 0 {
		drain = nil // a nil channel case never proceeds
	}
	for {
		select {
		case h.updates <- update:
			h.logger.Debug("update forwarded", "update_id", update.UpdateID)
			return nil
		default:
			// Channel full: forward as soon as there is room, or drop the oldest buffered update
			select {
			case h.updates <- update:
				h.logger.Debug("update forwarded", "update_id", update.UpdateID)
				return nil
			case dropped := <-drain:
				h.logger.Warn("webhook channel full, dropping oldest",
					"dropped_id", dropped.UpdateID,
					"new_id", update.UpdateID,
				)
				if h.onUpdateDropped != nil {
					h.onUpdateDropped(dropped.UpdateID, "webhook_channel_full_drop_oldest")
				}
			case <-ctx.Done():
				return nil
			}
		}
	}
}

func (h *WebhookHandler) fail(w http.ResponseWriter, msg string, code int) {
	h.logger.Error(msg, "code", code)
	http.Error(w, msg, code)
}

// HealthHandler returns HTTP handlers for health checks.
type HealthHandler struct {
	ready *readinessState
}

type readinessState struct {
	ready atomic.Bool
}

// NewHealthHandler creates health check handlers.
func NewHealthHandler() *HealthHandler {
	return &HealthHandler{
		ready: &readinessState{},
	}
}

// SetReady marks the service as ready.
func (h *HealthHandler) SetReady(ready bool) {
	h.ready.ready.Store(ready)
}

// LivenessHandler returns the liveness probe handler.
func (h *HealthHandler) LivenessHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	}
}

// ReadinessHandler returns the readiness probe handler.
func (h *HealthHandler) ReadinessHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.ready.ready.Load() {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("Ready"))
		} else {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte("Not Ready"))
		}
	}
}
