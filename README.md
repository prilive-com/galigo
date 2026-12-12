# galigo

[![Go Reference](https://pkg.go.dev/badge/github.com/prilive-com/galigo.svg)](https://pkg.go.dev/github.com/prilive-com/galigo)
[![CI](https://github.com/prilive-com/galigo/actions/workflows/ci.yml/badge.svg)](https://github.com/prilive-com/galigo/actions/workflows/ci.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/prilive-com/galigo)](https://goreportcard.com/report/github.com/prilive-com/galigo)
[![codecov](https://codecov.io/gh/prilive-com/galigo/graph/badge.svg)](https://codecov.io/gh/prilive-com/galigo)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

A production-grade Go library for the Telegram Bot API with built-in resilience.

galigo is designed for high-load environments where reliability matters. Unlike libraries that treat errors as exceptional, galigo treats rate limits, network failures, and API instability as expected conditions — handling them automatically so you can focus on your bot's logic.

## Features

- **Resilient** — Circuit breakers prevent cascading failures; the sender's trips on its own timeouts but not on Telegram API errors with a 4xx code, on requests that were not built, or on requests that your context ended, the polling client's does not count a `getUpdates` transport error that comes back after the context given to `Start` ended, and the webhook handler's ignores bad requests
- **Respectful** — Smart rate limiting with per-chat and global limits; `SendMessage` and `SendPhoto` retry a 429, up to `MaxRetries` times, after its `retry_after` (or the backoff wait when it has none)
- **Secure** — fmt and slog redact the bot token, the webhook secret and the client and config types that hold them, and fmt and slog's text handler redact the payment `ProviderToken` of the invoice requests (JSON still sends it); errors from `http.NewRequestWithContext` and `http.Client.Do` are scrubbed of the token (some paths still print a secret: see [SECURITY.md](.github/SECURITY.md)); TLS 1.2+ enforced
- **Broad** — most of the Telegram Bot API up to 10.5, including Stars, Gifts, Business, and Forum Topics
- **Flexible** — Use the unified Bot type or import only `sender/` or `receiver/` packages
- **Modern** — Built for Go 1.27+ with generics, iterators, and structured logging

## Installation

```bash
go get github.com/prilive-com/galigo
```

**Requirements:** Go 1.27 or later

## Quick Start

<!-- go-check: file -->
```go
package main

import (
    "context"
    "log"
    "os"
    "os/signal"
    "syscall"

    "github.com/prilive-com/galigo"
)

func main() {
    bot, err := galigo.New(os.Getenv("TELEGRAM_BOT_TOKEN"),
        galigo.WithPolling(30, 100),
        galigo.WithRetries(3),
        galigo.WithRateLimit(30.0, 5),
    )
    if err != nil {
        log.Fatal(err)
    }
    defer bot.Close()

    ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
    defer cancel()

    if err := bot.Start(ctx); err != nil {
        log.Fatal(err)
    }

    for {
        select {
        case <-ctx.Done():
            return
        case update := <-bot.Updates():
            if update.Message != nil {
                bot.SendMessage(ctx, update.Message.Chat.ID,
                    "Echo: "+update.Message.Text)
            }
        }
    }
}
```

## Documentation

| Resource | Description |
|----------|-------------|
| [API Reference](https://pkg.go.dev/github.com/prilive-com/galigo) | Full type and method documentation |
| [Configuration Guide](./docs/configuration.md) | Circuit breaker, rate limiting, retry, and options |
| [Error Handling](./docs/errors.md) | Sentinel errors and recommended actions |
| [Architecture](./docs/architecture.md) | Goroutines, channels, and operational model |
| [Examples](./examples/) | Working code for common patterns |
| [Testing Guide](./docs/testing.md) | Integration testing with galigo-testbot |
| [Telegram Bot API](https://core.telegram.org/bots/api) | Official Telegram documentation |

### Examples

- [Echo Bot](./examples/echo/) — Basic message handling
- [Keyboards](./examples/keyboard/) — Inline keyboard interactions
- [Webhooks](./examples/webhook/) — Production webhook setup

## Compatibility

| Component | Version | Notes |
|-----------|---------|-------|
| **Go** | 1.27+ | Uses generics, iter.Seq, log/slog |
| **Telegram Bot API** | 8.0–10.5 | Stars, Gifts, Business, Checklists, Member Tags, Message Streaming, Managed Bots, Live Photos, Poll Media, Rich Messages (expandable quotations: the 10.5 shape), Bot settings (`setMySettings`, 10.5), Ephemeral Messages, Communities, Widgets, TON Wallet, Share Themes |
| **Platforms** | Linux, macOS, Windows | Pure Go, no CGO |

### Supported API Methods

galigo implements **150+ methods** covering:

- Messages, media, files, and albums
- Inline keyboards and callback queries
- Chat administration and moderation
- Member tags and date/time entities (Bot API 9.5)
- Message streaming via drafts (Bot API 9.5)
- Managed bots, prepared keyboard buttons and quizzes with several correct answers (Bot API 9.6)
- Guest mode, reaction deletion, live photos and polls with media (Bot API 10.0)
- Rich messages, poll option links and join request queries (Bot API 10.1)
- Rich message blocks and media, ephemeral messages and communities (Bot API 10.2)
- Rich message buttons, tables and quotations, disabled buttons and ephemeral message edits (Bot API 10.3)
- Widgets, rich quotes, TON transfers and wallet cards, share themes and unique gifts (Bot API 10.4)
- Bot API 10.5: expandable block quotations that hold blocks, `setMySettings` with the callback query mode, the service message `WriteAccessAllowed` (`Message.WriteAccessAllowed`, with the 10.5 `Inviter`), and `getMe` with `BotFullInfo` (the getMe-only fields left `User`)
- Forum topics and permissions
- Stickers and custom emoji
- Payments, Stars, and Gifts
- Polls, quizzes, and giveaways
- Webhooks and long polling

For the complete method list, see the [API Reference](https://pkg.go.dev/github.com/prilive-com/galigo/sender).

`galigo.Bot` has convenience methods for the most common calls only. Every other method is on its sender client, `bot.Sender()`:

<!-- go-check: func(ctx context.Context, bot *galigo.Bot, chatID int64) -->
```go
msg, err := bot.Sender().SendPoll(ctx, sender.SendPollRequest{ChatID: chatID, Question: "Lunch?", Options: []sender.InputPollOption{{Text: "Yes"}, {Text: "No"}}})
```

## Thread Safety

| Component | Safe | Notes |
|-----------|------|-------|
| `galigo.Bot` | ✅ | Safe for concurrent use, also `Start` with `Stop`/`Close`; `Close` is final (docs/architecture.md, Stopping the Bot) |
| `sender.Client` | ✅ | Designed for high-concurrency |
| `receiver.PollingClient` | ✅ | Single goroutine fetches, multiple can consume; `Stop`: see its doc |
| `tg.Update` | ✅ | Immutable after creation |

### Close() Idempotency

Both `Bot.Close()` and `sender.Client.Close()` are idempotent — safe to call multiple times or concurrently without panicking. `Stop()` and `Close()` may also run at the same time: both wait for the poller to exit. This is important for:

- `defer bot.Close()` combined with explicit shutdown paths
- Graceful shutdown handlers that may race with other cleanup code
- Error recovery scenarios

<!-- go-check: func(token string) -->
```go
bot, _ := galigo.New(token)
defer bot.Close()  // Safe even if Close() called elsewhere

// ... later in shutdown handler ...
bot.Close()  // No panic, just a no-op
```

**Webhook mode note:** In webhook mode, `Bot.Close()` does *not* close the updates channel because HTTP handlers may still be sending updates. Stop your HTTP server first, then call `Close()`.

## Error Handling

galigo provides typed errors for precise handling:

<!-- go-check: func(ctx context.Context, bot *galigo.Bot, chatID int64, text string) -->
```go
import (
    "errors"
    "log"

    "github.com/prilive-com/galigo/tg"
)

_, err := bot.SendMessage(ctx, chatID, text)
if err != nil {
    switch {
    case errors.Is(err, tg.ErrBotBlocked):
        // User blocked the bot — remove from database
    case errors.Is(err, tg.ErrTooManyRequests):
        // The error matches the sentinel: usually a 429 reply (a caller's own error can hold it too).
        // SendMessage retries a 429 reply within MaxRetries (see Retry Strategy); consider backing off
    case errors.Is(err, tg.ErrMessageNotFound):
        // Message was deleted — update local state
    case errors.Is(err, tg.ErrCircuitOpen):
        // The circuit breaker refused the request (open, or half-open at its probe limit): the refused
        // attempt sent nothing. It can also match in other cases (see docs/errors.md)
    default:
        var apiErr *tg.APIError
        if errors.As(err, &apiErr) {
            log.Printf("API error %d: %s", apiErr.Code, apiErr.Description)
        }
    }
}
```

### Error Reference

| Error | When |
|-------|------|
| `ErrBotBlocked` | User blocked the bot |
| `ErrBotKicked` | Bot removed from group |
| `ErrChatNotFound` | Chat doesn't exist |
| `ErrMessageNotFound` | Message was deleted |
| `ErrMessageNotModified` | Edit had no changes |
| `ErrTooManyRequests` | Rate limited (429) |
| `ErrUnauthorized` | Invalid bot token |
| `ErrForbidden` | Missing permissions |
| `ErrCircuitOpen` | The circuit breaker refused the request (open, or half-open at its probe limit); the refused attempt sent nothing (details: docs/errors.md) |
| `ErrMaxRetries` | All retry attempts failed |

## Configuration

### Bot Options

<!-- go-check: func(token string) -->
```go
bot, err := galigo.New(token,
    // Receiving mode (choose one)
    galigo.WithPolling(30, 100),          // Long polling
    galigo.WithWebhook(8443, "secret"),   // Webhook

    // Resilience
    galigo.WithRetries(3),                // Max retry attempts
    galigo.WithRateLimit(30.0, 5),        // Global: 30 req/s, burst 5

    // Behavior
    galigo.WithLogger(slog.Default()),    // Custom logger
    galigo.WithAllowedUpdates("message", "callback_query"),
)
```

### Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `TELEGRAM_BOT_TOKEN` | — | Bot token from @BotFather |

For advanced configuration, see the [sender](https://pkg.go.dev/github.com/prilive-com/galigo/sender#Config) and [receiver](https://pkg.go.dev/github.com/prilive-com/galigo/receiver#Config) package documentation.

## Modular Usage

Use only the packages you need:

<!-- go-check: func(ctx context.Context, token string, chatID int64) -->
```go
// Only sending messages
import "github.com/prilive-com/galigo/sender"

client, _ := sender.New(token, sender.WithRetries(3))
client.SendMessage(ctx, sender.SendMessageRequest{
    ChatID: chatID,
    Text:   "Hello!",
})
```

<!-- go-check: func(ctx context.Context, token string, logger *slog.Logger, cfg receiver.Config) -->
```go
// Only receiving updates
import (
    "github.com/prilive-com/galigo/receiver"
    "github.com/prilive-com/galigo/tg"
)

updates := make(chan tg.Update, 100)
poller := receiver.NewPollingClient(tg.SecretToken(token), updates, logger, cfg)
poller.Start(ctx)
```

## Resilience

### Circuit Breaker

Prevents cascading failures when Telegram is unavailable. The sender's breaker:

- Opens after 50% failure rate (minimum 3 requests, not counting requests that were not built or that your context ended, in a 60s window)
- Half-open state after 30s timeout
- A request that was not built (for example its payload does not encode, an upload reader is nil, or the request URL does not parse) is neither a success nor a failure, also when its error holds a context error or a Telegram API error. An error that comes back from the HTTP client, or from reading the response (for example an unknown URL scheme, or an upload reader that fails while the request body is sent), is not in this rule: the rules below decide it
- A request that your context ended (cancel or deadline, with or without a cause) is also neither a success nor a failure, also when its error or your cause holds a Telegram API error: the error from the HTTP client or from reading the response must hold your context's own error or cause, and your context must have ended when the error came back. galigo's own timeouts are not in this rule
- Then a Telegram API error in the error chain decides: any code that is not 4xx (for example 5xx) trips the breaker. Every other error trips it too: network errors, response envelope errors, and galigo's own timeouts (`RequestTimeout`, the default client's dial, TLS handshake and response-header timeouts), also when they match `context.DeadlineExceeded`. If your context's deadline ends before all of galigo's timeouts, a hanging Telegram ends your context first, so the breaker does not open. A deadline shorter than `RequestTimeout` alone is not enough for that: with the default client, its 10 s dial, TLS handshake and response-header timeouts can still fire first (a failure). To make galigo time out first with its built-in client, set its request timeout below the time your context still has when the HTTP call starts (the rate-limit waits come before that call, and so do earlier attempts and their backoff in `SendMessage` and `SendPhoto`): `galigo.WithRequestTimeout` for `galigo.New`, `sender.WithRequestTimeout` for `sender.New` and `sender.NewFromConfig`, or `Config.RequestTimeout` (`REQUEST_TIMEOUT` in `sender.LoadConfig`) for `sender.NewFromConfig`; the default is 30 s, and its 10 s dial, TLS handshake and response-header timeouts can still fire first. With `WithHTTPClient`, set your client's `Timeout` and its transport's timeouts (`sender.WithRequestTimeout` does not change that client). Limits are in [docs/configuration.md](docs/configuration.md)
- Telegram API errors with a 4xx code never trip — prevents self-inflicted outages

The polling client's breaker (`receiver.NewPollingClient`, settings from `receiver.Config`):

- Opens at 60% failures, minimum 3 counted requests in a `BreakerInterval` (2 min by default); half-open after `BreakerTimeout` (60 s)
- A `getUpdates` transport error (the HTTP client's error, or an error while the body is read) that comes back after the context you gave to `Start` ended (cancel or deadline) is neither a success nor a failure, whatever its cause, so these shutdown errors cannot open it
- Otherwise, an error whose first Telegram API error (`*receiver.APIError`) in its chain has a 4xx code counts as a success (only a custom HTTP client can return one, from its transport or its `CheckRedirect`)
- Every other error inside it counts as a failure: network errors, the HTTP client's own `Timeout`, a body over the size limit, and an HTTP status that is not 200 (a Telegram 4xx status too); an HTTP 200 reply with `ok: false` is read after the breaker, so it counts as a success
- A breaker passed with `receiver.WithPollingCircuitBreaker` gets the errors unchanged and keeps its own rules

### Rate Limiting

Respects Telegram's limits automatically:

- **Global:** 30 requests/second (configurable)
- **Per-chat:** 1 request/second per chat (configurable)
- **429 handling:** `SendMessage` and `SendPhoto` retry a 429 reply, up to `MaxRetries` times; the wait is its `retry_after`, or the backoff wait when it has none (see Retry Strategy); other methods return the error

### Retry Strategy

`SendMessage` and `SendPhoto` retry transient failures with exponential backoff, also when you call them through `Bot` (`Bot.SendMessage`, `Bot.SendPhoto`, `Bot.SendPhotoFile`); other methods do not retry:

- Default wait: 1s → 2s → 4s, capped at 30s, then ±20% cryptographic jitter (prevents thundering herd)
- When another attempt will run and the first Telegram API error in the error chain has a positive `retry_after` (any code; usually a 429), the wait is exactly that long: no cap, no jitter. With no positive `retry_after` the default wait above is used
- With the default sleeper a wait ends early when the context ends, and the call then returns the context's error. A sleeper set with `sender.WithSleeper` gets the same wait, and its error is returned as it is
- At most `MaxRetries` retries (default 3); then the last error is returned wrapped in `sender.ErrMaxRetries`
- The first rule that matches decides:
  1. A request that was not built (for example your `MarshalJSON` failed) is not retried, whatever its error holds. Once the request is handed to the HTTP client, the rules below decide its error, also when it did not reach Telegram (for example an unknown URL scheme, or an upload reader that fails while the request body is sent)
  2. An error that matches context cancel or deadline, or `tg.ErrCircuitOpen`: not retried. This includes your context's deadline, `RequestTimeout`, the default client's dial timeout, and its response-header timeout over HTTP/1.1 (their errors match `context.DeadlineExceeded`; over HTTP/2 that timeout does not match, so rule 3 retries it)
  3. If the first network error in the error chain is a timeout that rule 2 did not match (for example the default client's TLS handshake timeout, or its response-header timeout over HTTP/2): retried. Any other network error does not decide: the next rule does
  4. The first Telegram API error in the error chain decides: retried for the code 429 or 500 to 504
  5. Anything else: not retried

## Testing

```bash
# Unit tests
go test ./...

# With race detector
go test -race ./...

# With coverage
go test -coverprofile=coverage.out ./...
```

### Integration Tests

galigo includes a testbot for validating against the real Telegram API:

```bash
export TESTBOT_TOKEN="your-token"
export TESTBOT_CHAT_ID="your-chat-id"
export TESTBOT_ADMINS="your-user-id"

go run ./cmd/galigo-testbot --run all
```

See [docs/testing.md](./docs/testing.md) for complete testing documentation.

## Dependencies

| Package | Purpose |
|---------|---------|
| [`sony/gobreaker/v2`](https://github.com/sony/gobreaker) | Circuit breaker |
| [`golang.org/x/time`](https://pkg.go.dev/golang.org/x/time/rate) | Rate limiting |

Testing only: `stretchr/testify`

## Contributing

Contributions are welcome! Please:

1. Read the [Contributing Guide](CONTRIBUTING.md)
2. Ensure tests pass: `go test ./...`
3. Run linter: `golangci-lint run`
4. Follow existing code style

## Security

Found a vulnerability? Please report it privately:

- Use [GitHub's private vulnerability reporting](https://github.com/prilive-com/galigo/security)
- See [SECURITY.md](.github/SECURITY.md) for our security policy

**Do not** open public issues for security vulnerabilities.

## License

[MIT License](LICENSE) — use freely in personal and commercial projects.
