# galigo Configuration Reference

This document covers the configuration options, built-in resilience features, and operational parameters for galigo.

## Bot Options

### Core Options

| Option | Example | Notes |
|--------|---------|-------|
| `WithPolling(timeout, limit)` | `WithPolling(30, 100)` | 30s long-poll timeout, 100 updates per batch |
| `WithWebhook(port, secret)` | `WithWebhook(8443, "secret")` | Requires TLS termination + ingress. A non-empty secret must be 1-256 characters, only `A-Z`, `a-z`, `0-9`, `_` and `-` (Telegram's rule); otherwise `New` returns a `*tg.ValidationError`. `""` turns the secret check off |
| `WithRetries(n)` | `WithRetries(3)` | Exponential backoff with jitter |
| `WithLogger(logger)` | `WithLogger(slog.Default())` | Structured logging with slog |
| `WithAllowedUpdates(types...)` | `WithAllowedUpdates("message", "callback_query")` | Only receive specified update types |

### Rate Limiting Options

| Option | Example | Notes |
|--------|---------|-------|
| `WithRateLimit(rps, burst)` | `WithRateLimit(30.0, 5)` | Global rate limiter. **RPS = requests per second** |
| `WithPerChatRateLimit(rps, burst)` | `WithPerChatRateLimit(1.0, 3)` | Per-chat rate limiter (private chats) |
| `WithGroupRateLimit(rps, burst)` | `WithGroupRateLimit(0.33, 2)` | Group-specific rate limiter (~20/min) |

**Important:** Rate limit options take **requests per second (RPS)**, not per minute. To convert: `rps = perMinute / 60.0`

### Advanced Options

| Option | Example | Notes |
|--------|---------|-------|
| `WithBaseURL(url)` | `WithBaseURL(ts.URL)` | Custom API base URL (for httptest mocking) |
| `WithHTTPClient(client)` | `WithHTTPClient(customClient)` | Custom HTTP client with custom timeouts |
| `WithRequestTimeout(d)` | `WithRequestTimeout(5 * time.Second)` | Time limit of one HTTP call with the built-in client, from connecting to reading the whole response (default 30 s; `sender.NewFromConfig` starts from `cfg.RequestTimeout`; 0 turns it off). In `sender` and in `galigo` (`galigo.WithRequestTimeout`, for the Bot's sender). `WithHTTPClient` is a `sender` option only: with it, set your client's `Timeout` |
| `WithCircuitBreakerSettings(s)` | See below | Override default circuit breaker configuration |
| `WithSleeper(s)` | `WithSleeper(mockSleeper)` | Custom sleeper for testing retry timing |

## Circuit Breaker

galigo uses [sony/gobreaker](https://github.com/sony/gobreaker) for circuit breaking. The sender's breaker (`sender.DefaultCircuitBreakerSettings`):

| Parameter | Value |
|-----------|-------|
| Failure threshold | 50% of the requests in a 60s window, not counting requests that were not built or that your context ended (minimum 3; a request still in progress counts) |
| Half-open state | Allows 5 probe requests |
| Refused request | The rate limiters are waited on first: a limiter error is returned before the breaker is asked. When the breaker then refuses the attempt (it is open, or half-open at its probe limit: probes that finished count too, except a request that was not built or that your context ended, see "Not counted"), every method returns `tg.ErrCircuitOpen` with gobreaker's `ErrOpenState` or `ErrTooManyRequests` in the chain. The refused attempt sends nothing |
| Recovery timeout | 30 seconds |
| Not counted | A request that was not built: `failed to build request` (for example a field that does not encode, an `InputFile` with no file, a nil upload reader), `failed to marshal request`, `failed to create request` (the request URL does not parse, for example a bad `BaseURL` or a bot token with a control character). It is neither a success nor a failure, once it returns it is not counted in the threshold above, and in the half-open state it does not use up a probe request once it returns (while it is being built, it holds a slot like any request). This rule wins over all others, also when the error holds a context error or a Telegram API error. An error that comes back from the HTTP client (for example an unknown URL scheme, or an upload reader that fails while the request body is sent) is not in this rule. Second, a request that your context ended (cancel or deadline, with or without a cause): the error from the HTTP client or from reading the response holds your context's own error value (`ctx.Err()`) or its cause (`context.Cause(ctx)`), compared with `==`, and your context had ended when the error came back. It is counted the same way as a request that was not built, also when the error or your cause holds a Telegram API error. galigo's own timeouts are not in this rule: a timeout that fired first stays a failure, also when you cancel a moment later. Limits: on HTTP/1.1, a cause that cannot be compared with `==` (for example a struct with a slice field) makes your context's end count as a failure; when your context ended but the request returned only after galigo's `RequestTimeout` fired, it counts as galigo's timeout (a failure); a galigo timeout whose error value is the same value as your cause (for example a timeout error that Go reuses, taken from an earlier request) is not counted; with your own transport wrapper, a `Client.Timeout` and your deadline that end at the same moment can go either way; galigo compares at most 1000 errors of the error tree (an `Unwrap` method must return), so your context's value found only beyond them is not excluded: the two rows below decide. The two rows below decide every other error |
| Trips on | Every other error returned inside the breaker: Telegram API errors with any code that is not 4xx (for example 5xx), network errors, response envelope errors (for example a body that is not JSON, whatever its HTTP status, or a body over the size limit), and galigo's own timeouts: `RequestTimeout` (the HTTP client's `Timeout`), the default client's 10 s dial timeout, its TLS handshake timeout and its 10 s response-header timeout (HTTP/1.1 and HTTP/2), also when their errors match `context.DeadlineExceeded`. A context error from your own transport or upload reader while your context is alive trips too. If your context's deadline ends before all of galigo's timeouts, a hanging Telegram ends your context first and the breaker stays closed. A deadline shorter than `RequestTimeout` alone is not enough for that: with the default client, its 10 s dial, TLS handshake and response-header timeouts can still fire first (a failure). To make galigo time out first with its built-in client, set its request timeout below the time your context still has when the HTTP call starts (the rate-limit waits come before that call, and so do earlier attempts and their backoff in `SendMessage` and `SendPhoto`): `galigo.WithRequestTimeout` for `galigo.New`, `sender.WithRequestTimeout` for `sender.New` and `sender.NewFromConfig`, or `Config.RequestTimeout` (`REQUEST_TIMEOUT` in `sender.LoadConfig`) for `sender.NewFromConfig`; the default is 30 s, and its 10 s dial, TLS handshake and response-header timeouts can still fire first. With `WithHTTPClient`, set your client's `Timeout` and its transport's timeouts (`sender.WithRequestTimeout` does not change that client) |
| Does NOT trip on | Telegram API errors with a 4xx code, including 429 (prevents self-inflicted outages): the first Telegram API error in the error chain decides. A method's `result` is decoded after the breaker, so its decode error does not count |

**Why Telegram API 4xx errors don't trip the breaker:** A 400 Bad Request or 403 Forbidden from the Bot API is a client error — your request was wrong, not the server. Tripping the breaker on 4xx would cause a self-inflicted outage when sending to blocked users or invalid chats.

**The webhook handler's breaker** (`receiver.NewWebhookHandler`) uses `Config.BreakerMaxRequests`, `Config.BreakerInterval` and `Config.BreakerTimeout`, and opens after more than 5 failures in a row; with a positive `Config.BreakerInterval` the counts are cleared at each interval, and in half-open one counted failure opens it again. A request refused while its body is read or decoded (`invalid JSON`, `payload too large`, `failed to read body`) counts as neither a success nor a failure, so bad requests do not lock out good updates. A panic while an update is decoded or delivered still counts. A breaker passed with `receiver.WithWebhookCircuitBreaker` keeps its own rules; `ExampleWithWebhookCircuitBreaker` shows how to set the same `IsExcluded` rule.

**The polling client's breaker** (`receiver.NewPollingClient`) uses `Config.BreakerMaxRequests`, `Config.BreakerInterval` and `Config.BreakerTimeout`, and opens when at least 3 counted requests in the interval have 60% or more failures. A `getUpdates` request whose transport error (the HTTP client's error, or an error while the body is read) comes after the context given to `Start` ended (cancel or deadline) is neither a success nor a failure, whatever caused it: it is not counted in the threshold, and in the half-open state it frees its probe slot. So these shutdown errors cannot open the breaker. The rules are asked in this order: that exclusion first; then an error whose first Telegram API error (`*receiver.APIError`) in its chain has a 4xx code counts as a success (only a custom HTTP client can return one, from its transport or its `CheckRedirect`: galigo's own status error is not an `*APIError`); every other error inside the breaker counts as a failure: network errors, the HTTP client's own `Timeout` while that context is alive, a body over the size limit, and an HTTP status that is not 200 (a Telegram 4xx such as 401 or 409 too). An HTTP 200 reply with `ok: false` is read after the breaker, so it counts as a success. A breaker passed with `receiver.WithPollingCircuitBreaker` gets the errors unchanged and keeps its own rules; set it before `Start`, or after `Stop` returns, never while the poller runs.

## Rate Limiter

galigo enforces Telegram's rate limits automatically.

| Limit | Default | Telegram's Limit |
|-------|---------|------------------|
| Global | 30 req/s, burst 5 | ~30 req/s |
| Per-chat (private) | 1 req/s, burst 3 | ~1 req/s (60/min) |
| Per-chat (group) | 0.33 req/s, burst 2 | ~20 req/min |
| 429 handling | `SendMessage` and `SendPhoto` retry, up to `MaxRetries` times; the wait is the reply's `retry_after`, or the backoff wait when it has none (other methods return the error) | — |

**Per-chat limiters** are created on-demand and cleaned up after 10 minutes of inactivity to prevent memory leaks.

**Which requests wait.** The global limiter applies to every request a `sender.Client` sends. The per-chat limiter applies only to requests with a chat id. The global limiter does not apply to `receiver` traffic (its `getUpdates` calls and webhook requests).

**A rate of 0 does not turn the limiter off.** With `WithRateLimit(0, burst)` the first `burst` requests pass. After that, a request waits until its context ends, or fails at once if its context has a deadline. With a burst of 0 every request fails at once. To raise or remove the limit, pass a high rate, for example `WithRateLimit(1000, 100)`.

## Retry Strategy

| Parameter | Value |
|-----------|-------|
| Base wait | 1 second |
| Backoff factor | 2x (exponential) |
| Sequence | 1s → 2s → 4s → ... |
| Maximum wait | 30 seconds before jitter; a `retry_after` wait (the first Telegram API error in the chain has a positive `retry_after`, any code) is not capped |
| Jitter | Cryptographic random, ±20% (prevents thundering herd); none on a `retry_after` wait. With the default sleeper a wait ends early when the context ends, and the call returns the context's error; a `WithSleeper` sleeper gets the same wait, and its error is returned as it is |
| Retries | Only `SendMessage` and `SendPhoto` (also through `Bot.SendMessage`, `Bot.SendPhoto` and `Bot.SendPhotoFile`), at most `MaxRetries` times (default 3, `WithRetries`); then the last error is returned wrapped in `sender.ErrMaxRetries`. Other methods return the first error |
| Does NOT retry | First, a request that was not built (for example your `MarshalJSON` failed), whatever its error holds; once the request is handed to the HTTP client, the rows below decide its error, also when it did not reach Telegram (for example an unknown URL scheme, or an upload reader that fails while the request body is sent). Then an error that matches context cancel or deadline, or `tg.ErrCircuitOpen`. This includes your context's deadline, `RequestTimeout`, the default client's dial timeout, and its response-header timeout over HTTP/1.1 (their errors match `context.DeadlineExceeded`; over HTTP/2 that timeout does not match, and the next row retries it) |
| Retries on | Else, if the first network error in the error chain is a timeout that the row above did not match (for example the default client's TLS handshake timeout, or its response-header timeout over HTTP/2), it is retried (any other network error does not decide). Else the first Telegram API error in the error chain decides: the code 429 or 500 to 504 is retried (a positive `retry_after` sets the wait), any other code is not. Anything else is not retried |

**retry_after parsing:** When Telegram returns an error (usually 429 Too Many Requests), galigo reads `retry_after` from:
1. JSON response body `parameters.retry_after` (primary), when it is positive
2. HTTP `Retry-After` header (fallback), only when it is a positive whole number of seconds; another form, such as an HTTP date, is ignored

When neither gives a value, the backoff wait is used. A value above 9223372036 seconds (the most a Go `time.Duration` holds) overflows: the wait it gives is wrong (a negative one means the backoff wait; it can also be a short positive wait), and a body value that large also hides the header.

## Thread Safety

| Component | Thread-safe | Notes |
|-----------|-------------|-------|
| `galigo.Bot` | Yes | Safe for concurrent use, also `Start` with `Stop`/`Close`; `Close` is final (docs/architecture.md, Stopping the Bot) |
| `sender.Client` | Yes | Designed for high-concurrency workloads |
| `receiver.PollingClient` | Yes | Single goroutine fetches; multiple can consume; `Stop`: see its doc |
| `receiver.WebhookHandler` | Yes | Safe for concurrent HTTP requests |
| `tg.Update` | Yes | Immutable after creation |

## Modular Usage

galigo can be used as a unified bot or as separate sender/receiver components.

| Mode | When to Use | Import |
|------|-------------|--------|
| **Unified Bot** | Most applications | `github.com/prilive-com/galigo` |
| **Sender only** | Notification/alert services | `github.com/prilive-com/galigo/sender` |
| **Receiver only** | Update processor services | `github.com/prilive-com/galigo/receiver` |

### Sender-Only Example

<!-- go-check: func(ctx context.Context, token string, chatID int64) -->
```go
import (
    "log"

    "github.com/prilive-com/galigo/sender"
    "github.com/prilive-com/galigo/tg"
)

client, err := sender.New(token,
    sender.WithRetries(3),
    sender.WithRateLimit(30.0, 5),
)
if err != nil {
    log.Fatal(err)
}
defer client.Close()

msg, err := client.SendMessage(ctx, sender.SendMessageRequest{
    ChatID:    tg.ChatID(chatID),
    Text:      "Hello!",
    ParseMode: tg.ParseModeMarkdown,
})
```

### File Upload Example

<!-- go-check: func(ctx context.Context, client *sender.Client, chatID int64) -->
```go
import (
    "os"

    "github.com/prilive-com/galigo/sender"
    "github.com/prilive-com/galigo/tg"
)

// From file ID (already on Telegram servers) — retry-safe
fromFileID := sender.FromFileID("AgACAgIAAxkBAAI...")

// From URL (Telegram downloads it) — retry-safe
fromURL := sender.FromURL("https://example.com/image.jpg")

// From bytes (in-memory data) — retry-safe
data, _ := os.ReadFile("photo.jpg")
fromBytes := sender.FromBytes(data, "photo.jpg")

// From io.Reader — NOT retry-safe, use only with WithRetries(0)
file, _ := os.Open("photo.jpg")
defer file.Close()
fromReader := sender.FromReader(file, "photo.jpg")

// Send one of them (fromBytes is retry-safe; fromReader needs WithRetries(0))
msg, err := client.SendPhoto(ctx, sender.SendPhotoRequest{
    ChatID:    tg.ChatID(chatID),
    Photo:     fromBytes,
    Caption:   "Hello!",
    ParseMode: tg.ParseModeMarkdown,
})
```

### InputFile Retry Safety

| Method | Retry-Safe | Use Case |
|--------|------------|----------|
| `FromFileID(id)` | Yes | Re-sending files already on Telegram |
| `FromURL(url)` | Yes | Remote images (Telegram downloads) |
| `FromBytes(data, name)` | Yes | Local files, in-memory data |
| `FromReader(r, name)` | **No** | Streaming only (use with `WithRetries(0)`) |

**Warning:** `FromReader` is consumed on first send attempt. If a retry occurs, the reader is at EOF and sends an empty file. Always use `FromBytes` for local files when retries are enabled (the default).

### Receiver-Only Example

<!-- go-check: func(ctx context.Context, token string, logger *slog.Logger, process func(tg.Update)) -->
```go
import (
    "log"

    "github.com/prilive-com/galigo/receiver"
    "github.com/prilive-com/galigo/tg"
)

cfg := receiver.DefaultConfig()
cfg.PollingTimeout = 30
cfg.PollingLimit = 100

// You make the channel; the receiver never closes it.
updates := make(chan tg.Update, 100)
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
        process(update) // your code
    }
}
```

`NewPollingClient` also uses `cfg.DeleteWebhookFirst` and `cfg.AllowedUpdates` (`LoadConfig` sets them from `POLLING_DELETE_WEBHOOK` and `ALLOWED_UPDATES`); the options `WithPollingDeleteWebhook` and `WithPollingAllowedUpdates` override them. Telegram keeps an `allowed_updates` filter it has stored until a request sends another one, so an empty `AllowedUpdates` keeps the old filter.

## Type Helpers

### ChatID

Use `tg.ChatID()` to wrap chat IDs in requests:

<!-- go-check: func(ctx context.Context, client *sender.Client) -->
```go
// From int64
msg, err := client.SendMessage(ctx, sender.SendMessageRequest{
    ChatID: tg.ChatID(123456789),
    Text:   "Hello!",
})

// Negative IDs for groups/channels
msg, err = client.SendMessage(ctx, sender.SendMessageRequest{
    ChatID: tg.ChatID(-100123456789),
    Text:   "Hello group!",
})
```

### ParseMode Constants

Use constants instead of raw strings:

<!-- go-check: func(ctx context.Context, client *sender.Client, chatID int64) -->
```go
import (
    "github.com/prilive-com/galigo/sender"
    "github.com/prilive-com/galigo/tg"
)

// Available parse modes
_ = tg.ParseModeMarkdown   // "Markdown"
_ = tg.ParseModeMarkdownV2 // "MarkdownV2"
_ = tg.ParseModeHTML       // "HTML"

// Usage
msg, err := client.SendMessage(ctx, sender.SendMessageRequest{
    ChatID:    tg.ChatID(chatID),
    Text:      "*bold* _italic_",
    ParseMode: tg.ParseModeMarkdown,
})
```

### LinkPreviewOptions

Control how link previews are displayed in messages:

<!-- go-check: func(ctx context.Context, client *sender.Client, chatID int64) -->
```go
import (
    "github.com/prilive-com/galigo/sender"
    "github.com/prilive-com/galigo/tg"
)

// News channel style: large preview above text
msg, err := client.SendMessage(ctx, sender.SendMessageRequest{
    ChatID: tg.ChatID(chatID),
    Text:   "Check out https://example.com",
    LinkPreviewOptions: &tg.LinkPreviewOptions{
        PreferLargeMedia: true,
        ShowAboveText:    true,
    },
})

// Disable link preview entirely
msg, err = client.SendMessage(ctx, sender.SendMessageRequest{
    ChatID: tg.ChatID(chatID),
    Text:   "https://example.com (no preview)",
    LinkPreviewOptions: &tg.LinkPreviewOptions{
        IsDisabled: true,
    },
})

// Force preview for a specific URL (even if multiple URLs in text)
msg, err = client.SendMessage(ctx, sender.SendMessageRequest{
    ChatID: tg.ChatID(chatID),
    Text:   "Visit https://a.com or https://b.com",
    LinkPreviewOptions: &tg.LinkPreviewOptions{
        URL:              "https://b.com",
        PreferSmallMedia: true,
    },
})
```

| Field | Type | Description |
|-------|------|-------------|
| `IsDisabled` | `bool` | Disable link preview entirely |
| `URL` | `string` | Force preview for this URL (when multiple URLs in text) |
| `PreferSmallMedia` | `bool` | Prefer smaller media in preview |
| `PreferLargeMedia` | `bool` | Prefer larger media in preview |
| `ShowAboveText` | `bool` | Show preview above message text (news channel style) |

**Validation:** `PreferSmallMedia` and `PreferLargeMedia` are mutually exclusive. Setting both returns an error before the API call is made.

**Important:** Link preview options are *rendering hints*. Telegram may ignore them based on URL availability, metadata, or user settings. Do not rely on exact preview appearance.

Also works with `EditMessageTextRequest` to update preview settings when editing messages.

## Security

| Feature | Details |
|---------|---------|
| Token and webhook secret redaction | fmt and slog print `[REDACTED]` for the bot token and the webhook secret (`tg.SecretToken`); fmt and slog's text handler print `sender.Client{[REDACTED]}` and the like for a `*sender.Client`, `*galigo.Bot`, `*receiver.PollingClient` or `*receiver.WebhookHandler`, and the fields of a `*sender.Config`, `*receiver.Config` or `*tg.Config` with the secrets redacted. fmt and slog's text handler print a non-empty `ProviderToken` of a `sender.SendInvoiceRequest`, `sender.CreateInvoiceLinkRequest` or `tg.InputInvoiceMessageContent` as `[REDACTED]` (the field stays a `string`; `encoding/json`, slog's JSON handler and `encoding/xml` print it: it is the request sent to Telegram). Errors from `http.NewRequestWithContext` and `http.Client.Do`, and errors built from the server's response (its `description`, and read and decode errors), pass through a token scrubber; the values of a successful response are returned as sent, and unwrapping past the scrubbed error reaches the original (limits in [SECURITY.md](../.github/SECURITY.md)). Some paths still print a secret, such as a `receiver.Config` value in an unexported field of your own type (see [SECURITY.md](../.github/SECURITY.md) and the `tg.SecretToken` doc) |
| TLS enforcement | TLS 1.2+ required for all API connections |
| Webhook validation | Constant-time secret comparison for webhook requests |
| HTTP timeouts | Response header timeout prevents hung connections |

## Dependencies

galigo has only 2 runtime dependencies:

| Dependency | Purpose |
|------------|---------|
| `github.com/sony/gobreaker/v2` | Circuit breaker |
| `golang.org/x/time` | Rate limiting |

Test dependencies (`stretchr/testify`) are not included in production builds.
