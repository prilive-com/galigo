# Error Handling Guide

galigo provides typed sentinel errors that you can check with `errors.Is()`. This guide explains what each error means and what action you should take.

## Sentinel Errors

The Telegram API and client errors below are defined in the `tg` package; `sender` keeps deprecated aliases of most of them. The `receiver` package has its own errors (for example `receiver.ErrAlreadyRunning`), and the root package has `galigo.ErrBotClosed` (Bot Errors below).

<!-- go-check: func(err error) -->
```go
import (
    "errors"

    "github.com/prilive-com/galigo/tg"
)

if errors.Is(err, tg.ErrBotBlocked) {
    // Handle blocked user
}
```

## Error Reference

### API Errors

| Error | Meaning | Recommended Action |
|-------|---------|-------------------|
| `ErrUnauthorized` | Invalid or revoked bot token (401) | **Critical alert** — rotate token immediately |
| `ErrForbidden` | Bot lacks required permissions (403) | Log, skip action, verify bot permissions in chat settings |
| `ErrNotFound` | Generic resource not found (404) | Log, investigate what resource is missing |
| `ErrTooManyRequests` | Telegram rate limit hit (429) | `SendMessage` and `SendPhoto` retry a 429 reply within `MaxRetries` (after its `retry_after`, else the backoff wait), other methods return it; track frequency for alerting |

### Chat/User Errors

| Error | Meaning | Recommended Action |
|-------|---------|-------------------|
| `ErrBotBlocked` | User blocked the bot | Mark user as inactive, stop messaging them |
| `ErrBotKicked` | Bot was kicked from group | Mark group as inactive, stop messaging |
| `ErrChatNotFound` | Chat doesn't exist or bot was never a member | Remove from active roster, log for investigation |
| `ErrUserNotFound` | User doesn't exist | Remove from active roster |
| `ErrUserDeactivated` | User account was deleted | Remove from active roster |
| `ErrNoRights` | Bot lacks specific permission for action | Check bot admin rights in chat |

### Message Errors

| Error | Meaning | Recommended Action |
|-------|---------|-------------------|
| `ErrMessageNotFound` | Message to edit/delete doesn't exist | Update local state, continue (message was already deleted) |
| `ErrMessageNotModified` | Edit would result in identical content | Swallow silently (no-op), debug log only |
| `ErrMessageCantBeEdited` | Message is too old or wrong type | Log, don't retry |
| `ErrMessageCantBeDeleted` | Message cannot be deleted | Log, don't retry |
| `ErrMessageTooOld` | Message is older than 48 hours | Cannot edit/delete — log and continue |

### Client Errors

| Error | Meaning | Recommended Action |
|-------|---------|-------------------|
| `ErrCircuitOpen` | The circuit breaker refused the request: it is open, or half-open and at its probe limit (probes that finished count too, except a request that was not built or that your context ended: see "Not counted" in configuration.md). Every method returns it, with gobreaker's `ErrOpenState` (open) or `ErrTooManyRequests` (half-open) in the chain. The refused attempt sends nothing; `SendMessage` and `SendPhoto` may have sent earlier attempts before a retry was refused. `SendMessage` and `SendPhoto` also return it when an attempt's error holds one of those two gobreaker errors (an older rule of these two methods); an error of your sleeper is returned as it is. galigo adds no `ErrCircuitOpen` to any other error, but an error of your own (for example from your `http.Client` transport or your `MarshalJSON`) that already matches it still matches | Service degraded — an open breaker lets probe requests through after its `Timeout` (30 s in `sender.DefaultCircuitBreakerSettings`; set it with `sender.WithCircuitBreakerSettings`); a half-open breaker at its probe limit closes after `MaxRequests` probes that the breaker counts as a success (a 4xx answer counts as a success: see "Does NOT trip on" in configuration.md), or opens again on the first probe that it counts as a failure |
| `ErrMaxRetries` | All retry attempts exhausted | Log failure, increment error counter, alert if sustained |
| `ErrRateLimited` | Defined for compatibility; the local limiter does not return it | A local limiter refusal returns the `rate` package's error or the context's error (`ctx.Err()`) |
| `ErrResponseTooLarge` | Response exceeded size limit | Log, investigate large response |

### Validation Errors

| Error | Meaning | Recommended Action |
|-------|---------|-------------------|
| `ErrInvalidToken` | Token format is invalid | Fix token configuration |
| `ErrPathTraversal` | File path contains path traversal | Security issue — reject request |

### Bot Errors

| Error | Meaning | Recommended Action |
|-------|---------|-------------------|
| `galigo.ErrBotClosed` | The bot refused a polling `Bot.Start` because `Close` was called (a `Start` at the same time as `Close` may return the receiver's result) | Make a new `Bot` to poll again (`Close` is final) |

## Error Handling Patterns

### Basic Pattern

<!-- go-check: func(ctx context.Context, client *sender.Client, req sender.SendMessageRequest, userID int64, userRepo interface{ SetInactive(context.Context, int64) }, metrics interface{ Increment(name string, tags ...string) }, ErrServiceDegraded error) error -->
```go
msg, err := client.SendMessage(ctx, req)
if err != nil {
    switch {
    case errors.Is(err, tg.ErrBotBlocked):
        // User blocked us — mark inactive
        userRepo.SetInactive(ctx, userID)
        return nil // Not an error from our perspective

    case errors.Is(err, tg.ErrTooManyRequests):
        // The error matches the sentinel: usually a 429 reply (a caller's own error can hold it too);
        // SendMessage/SendPhoto retry a 429 reply within MaxRetries
        // (see "Retry Strategy" in docs/configuration.md)
        metrics.Increment("telegram.rate_limited")
        return err

    case errors.Is(err, tg.ErrCircuitOpen):
        // The circuit breaker refused the request (recent failures opened it); see the table above for other matches
        metrics.Increment("telegram.circuit_open")
        return ErrServiceDegraded

    default:
        return fmt.Errorf("send message: %w", err)
    }
}
return nil
```

### Extracting APIError Details

<!-- go-check: func(err error) -->
```go
var apiErr *tg.APIError
if errors.As(err, &apiErr) {
    slog.Error("telegram API error",
        "code", apiErr.Code,
        "description", apiErr.Description,
        "method", apiErr.Method,
        "retry_after", apiErr.RetryAfter,
    )
}
```

### Checking Retryability

<!-- go-check: func(err error, queue interface{ Enqueue(any) }, message any) -->
```go
var apiErr *tg.APIError
if errors.As(err, &apiErr) && apiErr.IsRetryable() {
    // The error holds a retryable Telegram API error; SendMessage/SendPhoto may already have retried it
    // ("Retry Strategy" in docs/configuration.md); you could queue for later
    queue.Enqueue(message)
}
```

## Alert Severity Guide

| Error | Severity | Alert? |
|-------|----------|--------|
| `ErrBotBlocked` | Info | No — expected user behavior |
| `ErrBotKicked` | Info | No — expected group behavior |
| `ErrMessageNotModified` | Debug | No — benign race condition |
| `ErrTooManyRequests` | Warning | Yes, if > 100/min sustained |
| `ErrCircuitOpen` | Warning | Yes, if open > 1 minute |
| `ErrUnauthorized` | **Critical** | **Yes, immediately** — token compromised or revoked |
| `ErrMaxRetries` | Error | Yes, if > 5% of sends for 5 minutes |

## Common Mistakes

### Don't Wrap SendMessage in an Endless Retry Loop

<!-- go-check: func(ctx context.Context, client *sender.Client, req sender.SendMessageRequest) error -->
```go
// WRONG — infinite loop
for {
    _, err := client.SendMessage(ctx, req)
    if err == nil {
        break
    }
    time.Sleep(time.Second)
}

// RIGHT — SendMessage and SendPhoto already retry retryable replies (see Retry Strategy in the README)
msg, err := client.SendMessage(ctx, req)
if err != nil {
    // If we get here, the call failed: for example the error was not retryable, or the retries ran out
    // (errors.Is(err, sender.ErrMaxRetries); a caller's own error, for example from a MarshalJSON, can also hold
    // that sentinel)
    return err
}
return nil
```

### Don't Ignore ErrBotBlocked

<!-- go-check: func(ctx context.Context, client *sender.Client, req sender.SendMessageRequest, userID int64, userRepo interface{ SetBlocked(context.Context, int64) }) error -->
```go
// WRONG — keeps trying to message blocked users
_, err := client.SendMessage(ctx, req)
if err != nil {
    slog.Error("failed to send", "error", err)
}

// RIGHT — stop messaging blocked users
if errors.Is(err, tg.ErrBotBlocked) {
    userRepo.SetBlocked(ctx, userID)
    return nil
}
return err
```

### Don't Alert on Expected Errors

<!-- go-check: func(err error, alerting interface{ SendPagerDuty(string, error); SendSlack(string, error) }) -->
```go
// WRONG — alerts on normal user behavior
if err != nil {
    alerting.SendPagerDuty("telegram error", err)
}

// RIGHT — only alert on actionable errors
switch {
case errors.Is(err, tg.ErrUnauthorized):
    alerting.SendPagerDuty("TOKEN REVOKED", err)
case errors.Is(err, tg.ErrCircuitOpen):
    alerting.SendSlack("circuit breaker open", err)
case errors.Is(err, tg.ErrBotBlocked):
    // Normal — user blocked us, not an alert
}
```

## Error Wrapping

galigo errors support `errors.Is()` and `errors.As()` through the standard Go error chain:

<!-- go-check: func(apiErr *tg.APIError) -->
```go
// APIError wraps a sentinel for Is() checks
err := tg.NewAPIError("sendMessage", 403, "Forbidden: bot was blocked by the user")

// Both work:
errors.Is(err, tg.ErrBotBlocked)  // true
errors.As(err, &apiErr)           // true, extracts details
```
