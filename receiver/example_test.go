package receiver_test

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"

	"github.com/sony/gobreaker/v2"

	"github.com/prilive-com/galigo/receiver"
	"github.com/prilive-com/galigo/tg"
)

// Serve the handler on your own HTTPS server; Telegram sends each update to
// it. Read the updates from the channel you made. The secret comes from
// WEBHOOK_SECRET; give Telegram the same secret when you set the webhook.
func ExampleNewWebhookHandler() {
	secret := os.Getenv("WEBHOOK_SECRET")
	if secret == "" {
		// An empty secret turns the check off: the handler would accept any request.
		log.Fatal("WEBHOOK_SECRET is not set")
	}
	logger := slog.Default()
	updates := make(chan tg.Update, 100)
	cfg := receiver.DefaultConfig()
	cfg.WebhookSecret = tg.SecretToken(secret)
	handler := receiver.NewWebhookHandler(logger, updates, cfg)
	http.Handle("/webhook", handler)
}

// Poll Telegram for updates and read them from the channel you made, until
// Ctrl+C. The bot token comes from TELEGRAM_BOT_TOKEN.
func ExampleNewPollingClient() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	token := os.Getenv("TELEGRAM_BOT_TOKEN")
	if token == "" {
		log.Fatal("TELEGRAM_BOT_TOKEN is not set")
	}
	logger := slog.Default()
	updates := make(chan tg.Update, 100)
	cfg := receiver.DefaultConfig()
	cfg.PollingTimeout = 30
	cfg.PollingLimit = 100
	// 0 = retry without a limit. With the default (10), the poller stops by
	// itself after 10 errors in a row, and this loop would wait for nothing.
	cfg.PollingMaxErrors = 0
	poller := receiver.NewPollingClient(tg.SecretToken(token), updates, logger, cfg)
	if err := poller.Start(ctx); err != nil {
		log.Fatal(err)
	}
	defer poller.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case update := <-updates:
			logger.Info("update received", "update_id", update.UpdateID)
		}
	}
}

// Use your own circuit breaker in the webhook handler. The handler uses it as
// it is, with your rules. This IsExcluded rule is the one the default breaker
// uses: a request refused while its body is read or decoded (invalid JSON,
// payload too large, failed to read body) counts as neither a success nor a
// failure, so bad requests do not lock out good updates.
func ExampleWithWebhookCircuitBreaker() {
	settings := gobreaker.Settings{
		Name: "my-webhook",
		IsExcluded: func(err error) bool {
			var we *receiver.WebhookError
			return errors.As(err, &we)
		},
	}
	breaker := gobreaker.NewCircuitBreaker[any](settings)
	secret := os.Getenv("WEBHOOK_SECRET")
	if secret == "" {
		log.Fatal("WEBHOOK_SECRET is not set")
	}
	updates := make(chan tg.Update, 100)
	cfg := receiver.DefaultConfig()
	cfg.WebhookSecret = tg.SecretToken(secret)
	handler := receiver.NewWebhookHandler(slog.Default(), updates, cfg,
		receiver.WithWebhookCircuitBreaker(breaker))
	http.Handle("/webhook", handler)
}
