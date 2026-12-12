package galigo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/prilive-com/galigo/internal/scrub"
	"github.com/prilive-com/galigo/internal/validate"
	"github.com/prilive-com/galigo/receiver"
	"github.com/prilive-com/galigo/sender"
	"github.com/prilive-com/galigo/tg"
)

// Bot is the unified Telegram bot client combining receiver and sender.
type Bot struct {
	token    tg.SecretToken
	logger   *slog.Logger
	receiver *receiver.PollingClient
	webhook  *receiver.WebhookHandler
	sender   *sender.Client
	updates  chan tg.Update
	config   botConfig

	// P1 FIX: Ensure Close() is idempotent
	closeOnce sync.Once

	// Polling mode: Close sets closed and then waits for the Start calls it admitted (starts).
	startMu sync.Mutex
	closed  bool
	starts  sync.WaitGroup
}

// ErrBotClosed is returned by [Bot.Start] in polling mode after [Bot.Close] was called: Close is final, so make a
// new Bot to poll again. A Start that runs at the same time as Close may instead return what
// [receiver.PollingClient.Start] returns. Check it with errors.Is.
var ErrBotClosed = errors.New("galigo: Start after Close")

type botConfig struct {
	// Mode
	mode receiver.Mode

	// Polling settings
	pollingTimeout   int
	pollingLimit     int
	pollingMaxErrors int
	deleteWebhook    bool
	allowedUpdates   []string

	// Webhook settings
	webhookPort   int
	webhookSecret tg.SecretToken

	// Sender settings
	senderConfig sender.Config

	// Receiver settings
	receiverConfig receiver.Config

	// Buffer
	updateBufferSize int

	// Logger
	logger *slog.Logger
}

// Option configures the Bot.
type Option func(*botConfig)

// WithPolling configures long polling mode.
func WithPolling(timeout, limit int) Option {
	return func(c *botConfig) {
		c.mode = receiver.ModeLongPolling
		c.pollingTimeout = timeout
		c.pollingLimit = limit
	}
}

// WithWebhook configures webhook mode. If it is given more than once, the last one wins.
//
// New returns a *tg.ValidationError (field webhook_secret) when the secret left after all options is not empty and
// is outside Telegram's rule: 1-256 characters, only A-Z, a-z, 0-9, _ and -. It checks the secret in every mode,
// before it starts anything. An empty secret turns the check off.
func WithWebhook(port int, secret string) Option {
	return func(c *botConfig) {
		c.mode = receiver.ModeWebhook
		c.webhookPort = port
		c.webhookSecret = tg.SecretToken(secret)
	}
}

// WithLogger sets a custom logger.
func WithLogger(logger *slog.Logger) Option {
	return func(c *botConfig) {
		c.logger = logger
	}
}

// WithRetries sets max retry attempts.
func WithRetries(max int) Option {
	return func(c *botConfig) {
		c.senderConfig.MaxRetries = max
	}
}

// WithRequestTimeout sets the time limit of one HTTP call the Bot's sender makes (sender.WithRequestTimeout: from
// connecting and sending the request, an upload too, to reading the whole response). Use a positive value; 0 turns
// the limit off. The default is 30 s. The 10 s dial, TLS handshake and response-header timeouts still apply. An
// upload whose reader blocks can keep the call from returning until that reader returns. A request that hits the
// limit is not retried, and it counts as a breaker failure. It does not change the receiver.
func WithRequestTimeout(d time.Duration) Option {
	return func(c *botConfig) {
		// B-228 red stub: the body comes in the fix commit.
	}
}

// WithRateLimit sets rate limiting.
func WithRateLimit(globalRPS float64, burst int) Option {
	return func(c *botConfig) {
		c.senderConfig.GlobalRPS = globalRPS
		c.senderConfig.GlobalBurst = burst
	}
}

// WithPollingMaxErrors sets max consecutive errors.
func WithPollingMaxErrors(max int) Option {
	return func(c *botConfig) {
		c.pollingMaxErrors = max
	}
}

// WithAllowedUpdates filters update types.
func WithAllowedUpdates(types ...string) Option {
	return func(c *botConfig) {
		c.allowedUpdates = types
	}
}

// WithDeleteWebhook deletes existing webhook before polling.
func WithDeleteWebhook(delete bool) Option {
	return func(c *botConfig) {
		c.deleteWebhook = delete
	}
}

// WithUpdateBufferSize sets the updates channel buffer size.
func WithUpdateBufferSize(size int) Option {
	return func(c *botConfig) {
		c.updateBufferSize = size
	}
}

// New creates a new unified Bot.
func New(token string, opts ...Option) (*Bot, error) {
	// P0.7 FIX: Use proper token validation instead of just empty check
	if err := validate.Token(token); err != nil {
		return nil, fmt.Errorf("%w: %w", tg.ErrInvalidToken, err)
	}

	cfg := botConfig{
		mode:             receiver.ModeLongPolling,
		pollingTimeout:   30,
		pollingLimit:     100,
		pollingMaxErrors: 10,
		updateBufferSize: 100,
		senderConfig:     sender.DefaultConfig(),
		receiverConfig:   receiver.DefaultConfig(),
	}

	for _, opt := range opts {
		opt(&cfg)
	}
	if !validate.WebhookSecretOK(cfg.webhookSecret.Value()) {
		return nil, tg.NewValidationError("webhook_secret", validate.WebhookSecretRule)
	}

	secretToken := tg.SecretToken(token)
	cfg.senderConfig.Token = secretToken
	cfg.receiverConfig.Token = secretToken
	cfg.receiverConfig.Mode = cfg.mode
	cfg.receiverConfig.PollingTimeout = cfg.pollingTimeout
	cfg.receiverConfig.PollingLimit = cfg.pollingLimit
	cfg.receiverConfig.PollingMaxErrors = cfg.pollingMaxErrors
	cfg.receiverConfig.DeleteWebhookFirst = cfg.deleteWebhook
	cfg.receiverConfig.AllowedUpdates = cfg.allowedUpdates
	cfg.receiverConfig.WebhookPort = cfg.webhookPort
	cfg.receiverConfig.WebhookSecret = cfg.webhookSecret

	// Use configured logger or default
	logger := cfg.logger
	if logger == nil {
		logger = slog.Default()
	}

	// Create sender
	senderClient, err := sender.NewFromConfig(cfg.senderConfig, sender.WithLogger(logger))
	if err != nil {
		return nil, err
	}

	// Create updates channel
	updates := make(chan tg.Update, cfg.updateBufferSize)

	bot := &Bot{
		token:   secretToken,
		logger:  logger,
		sender:  senderClient,
		updates: updates,
		config:  cfg,
	}

	// Create receiver based on mode
	if cfg.mode == receiver.ModeLongPolling {
		bot.receiver = receiver.NewPollingClient(
			secretToken,
			updates,
			logger,
			cfg.receiverConfig,
			receiver.WithPollingMaxErrors(cfg.pollingMaxErrors),
			receiver.WithPollingAllowedUpdates(cfg.allowedUpdates),
			receiver.WithPollingDeleteWebhook(cfg.deleteWebhook),
		)
	} else {
		bot.webhook = receiver.NewWebhookHandler(logger, updates, cfg.receiverConfig)
	}

	return bot, nil
}

// Start begins receiving updates. In polling mode it starts the poll loop (see receiver.PollingClient.Start): it may
// wait until a stopping loop has exited (only ctx ends that wait), and it starts no loop when a Stop or Close reaches
// the receiver after this Start did and before the loop started (it then returns nil, or ctx.Err() or the
// webhook-delete error, as receiver.PollingClient.Start says). A Start that reaches the receiver after a Stop may start
// a loop (Close stops such a loop before it returns). Start, Stop and Close may run at the same time. In polling mode,
// after Close was called, Start returns [ErrBotClosed] and starts nothing: Close is final; make a new Bot instead (a
// Start that runs at the same time as Close may return the receiver's result). In webhook mode Start does nothing and
// returns nil. Code that runs on the poll goroutine (for example a log handler) must not call or wait for Start, Stop
// or Close, and code that runs inside a Start call (its log handler, the HTTP client) must not call or wait for Close.
func (b *Bot) Start(ctx context.Context) error {
	if b.receiver != nil {
		b.startMu.Lock()
		if b.closed {
			b.startMu.Unlock()
			return ErrBotClosed
		}
		b.starts.Add(1)
		b.startMu.Unlock()
		defer b.starts.Done()
		return b.receiver.Start(ctx)
	}
	// Webhook mode: handler is used via WebhookHandler()
	return nil
}

// Stop gracefully stops the bot. In polling mode it waits for the poll loop to exit. Start, Stop and Close may run at
// the same time, and Stop may be called more than once. Stop cancels a Start that reached the receiver before it and
// has not yet started its loop; it does not wait for a Start call itself, and a Start that reaches the receiver after
// it may start a loop. To restart, call Start: it waits for a stopping loop. Code that runs on the poll goroutine (for
// example a log handler) must not call or wait for Start, Stop or Close: Stop waits for that goroutine.
func (b *Bot) Stop() {
	if b.receiver != nil {
		b.receiver.Stop()
	}
}

// Format implements fmt.Formatter, so fmt and slog's text handler do not print the bot token and webhook secret
// that galigo.Bot holds in unexported fields: every verb fmt passes to it formats the text galigo.Bot{[REDACTED]}
// (<nil> for a nil pointer) like a string, with the verb's flags, width and precision, except that %#v writes it
// unquoted and an argument index just before the verb is not passed on (as in tg.SecretToken's Format). The paths
// that still print them are in the tg.SecretToken doc.
func (b *Bot) Format(f fmt.State, verb rune) {
	scrub.FormatHolder(f, verb, "galigo.Bot", b == nil)
}

// Close releases all resources.
// Close is idempotent; subsequent calls are no-ops.
//
// In polling mode, Close rejects new Start calls (they return [ErrBotClosed]; see [Bot.Start] for a Start that runs
// at the same time as Close),
// stops the poll loop, waits for every Start call already in progress,
// stops the loop again (one of those calls may have started it), and then
// closes the updates channel. It is safe to range over Updates() until it
// closes. Start, Stop and Close may run at the same time. Close is final: make
// a new Bot to poll again. Close has no total time bound: it waits as long
// as a Start call in progress runs (the HTTP client timeout limits a
// request, not Close). Code that runs on the poll goroutine (for example a
// log handler) must not call or wait for Close, and neither may code that
// runs inside a Start call. It also closes the sender.
//
// In webhook mode, the updates channel is NOT closed because the HTTP
// server may still be accepting connections. Stop your HTTP server first,
// then call Close(). If you need to drain the channel after stopping the
// server, use a timeout select loop.
func (b *Bot) Close() error {
	var err error
	b.closeOnce.Do(func() {
		// Only close updates channel in polling mode.
		// In webhook mode, concurrent HTTP handlers may still send updates.
		if b.receiver != nil {
			b.startMu.Lock()
			b.closed = true
			b.startMu.Unlock()
			b.receiver.Stop() // a Start that is waiting or has not started its loop starts none
			b.starts.Wait()
			b.Stop() // a Start that reached the receiver after the first Stop may have started a loop
			close(b.updates)
		}
		err = b.sender.Close()
	})
	return err
}

// Updates returns the updates channel.
func (b *Bot) Updates() <-chan tg.Update {
	return b.updates
}

// WebhookHandler returns the HTTP handler for webhook mode.
func (b *Bot) WebhookHandler() *receiver.WebhookHandler {
	return b.webhook
}

// IsHealthy returns health status for K8s probes.
func (b *Bot) IsHealthy() bool {
	if b.receiver != nil {
		return b.receiver.IsHealthy()
	}
	return true
}

// SendMessage sends a text message.
func (b *Bot) SendMessage(ctx context.Context, chatID tg.ChatID, text string, opts ...SendOption) (*tg.Message, error) {
	req := sender.SendMessageRequest{
		ChatID: chatID,
		Text:   text,
	}
	for _, opt := range opts {
		opt(&req)
	}
	return b.sender.SendMessage(ctx, req)
}

// SendPhoto sends a photo from URL or file_id.
// For uploading files, use SendPhotoFile.
func (b *Bot) SendPhoto(ctx context.Context, chatID tg.ChatID, photo string, opts ...PhotoOption) (*tg.Message, error) {
	req := sender.SendPhotoRequest{
		ChatID: chatID,
		Photo:  sender.FromURL(photo), // Auto-detect: works for both URL and file_id
	}
	// Override with file_id if it doesn't look like a URL
	if !isURL(photo) {
		req.Photo = sender.FromFileID(photo)
	}
	for _, opt := range opts {
		opt(&req)
	}
	return b.sender.SendPhoto(ctx, req)
}

// SendPhotoFile sends a photo from InputFile (supports upload).
func (b *Bot) SendPhotoFile(ctx context.Context, chatID tg.ChatID, photo sender.InputFile, opts ...PhotoOption) (*tg.Message, error) {
	req := sender.SendPhotoRequest{
		ChatID: chatID,
		Photo:  photo,
	}
	for _, opt := range opts {
		opt(&req)
	}
	return b.sender.SendPhoto(ctx, req)
}

// isURL checks if a string looks like a URL.
func isURL(s string) bool {
	return len(s) > 8 && (s[:7] == "http://" || s[:8] == "https://")
}

// Edit edits a message text.
// For an inline message the Bot API returns True; Edit then returns a nil
// Message and a nil error.
func (b *Bot) Edit(ctx context.Context, e tg.Editable, text string, opts ...sender.EditOption) (*tg.Message, error) {
	return b.sender.Edit(ctx, e, text, opts...)
}

// Delete deletes a message.
func (b *Bot) Delete(ctx context.Context, e tg.Editable) error {
	return b.sender.Delete(ctx, e)
}

// Forward forwards a message.
func (b *Bot) Forward(ctx context.Context, e tg.Editable, toChatID tg.ChatID, opts ...sender.ForwardOption) (*tg.Message, error) {
	return b.sender.Forward(ctx, e, toChatID, opts...)
}

// Copy copies a message. A widget message (Bot API 10.4) can't be copied (see sender.Client.CopyMessage).
func (b *Bot) Copy(ctx context.Context, e tg.Editable, toChatID tg.ChatID, opts ...sender.CopyOption) (*tg.MessageID, error) {
	return b.sender.Copy(ctx, e, toChatID, opts...)
}

// Answer answers a callback query.
func (b *Bot) Answer(ctx context.Context, cb *tg.CallbackQuery, opts ...sender.AnswerOption) error {
	return b.sender.Answer(ctx, cb, opts...)
}

// Acknowledge silently acknowledges a callback query.
func (b *Bot) Acknowledge(ctx context.Context, cb *tg.CallbackQuery) error {
	return b.sender.Acknowledge(ctx, cb)
}

// Sender returns the underlying sender client for advanced usage.
func (b *Bot) Sender() *sender.Client {
	return b.sender
}

// SendOption configures send message requests.
type SendOption func(*sender.SendMessageRequest)

// WithParseMode sets the parse mode.
func WithParseMode(mode tg.ParseMode) SendOption {
	return func(r *sender.SendMessageRequest) {
		r.ParseMode = mode
	}
}

// WithKeyboard sets the reply keyboard.
func WithKeyboard(kb *tg.InlineKeyboardMarkup) SendOption {
	return func(r *sender.SendMessageRequest) {
		r.ReplyMarkup = kb
	}
}

// WithReplyTo sets the reply-to message ID.
func WithReplyTo(messageID int) SendOption {
	return func(r *sender.SendMessageRequest) {
		r.ReplyToMessageID = messageID
	}
}

// Silent disables notification.
func Silent() SendOption {
	return func(r *sender.SendMessageRequest) {
		r.DisableNotification = true
	}
}

// PhotoOption configures send photo requests.
type PhotoOption func(*sender.SendPhotoRequest)

// WithPhotoCaption sets the photo caption.
func WithPhotoCaption(caption string) PhotoOption {
	return func(r *sender.SendPhotoRequest) {
		r.Caption = caption
	}
}

// WithPhotoParseMode sets parse mode for caption.
func WithPhotoParseMode(mode tg.ParseMode) PhotoOption {
	return func(r *sender.SendPhotoRequest) {
		r.ParseMode = mode
	}
}

// WithPhotoKeyboard sets the reply keyboard.
func WithPhotoKeyboard(kb *tg.InlineKeyboardMarkup) PhotoOption {
	return func(r *sender.SendPhotoRequest) {
		r.ReplyMarkup = kb
	}
}

// PhotoSilent disables notification for photo.
func PhotoSilent() PhotoOption {
	return func(r *sender.SendPhotoRequest) {
		r.DisableNotification = true
	}
}
