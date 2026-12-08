# How galigo Works

galigo is not a passive library — it runs background goroutines and manages internal state. This document explains the operational model you need to understand for correct usage.

## Overview

```
┌─────────────────────────────────────────────────────────────────┐
│                         galigo.Bot                              │
│                                                                 │
│  ┌──────────────────────┐      ┌──────────────────────────┐    │
│  │receiver.PollingClient│      │     sender.Client        │    │
│  │  ┌────────────────┐  │      │  ┌────────────────────┐  │    │
│  │  │ Poll + breaker │  │      │  │ Circuit Breaker    │  │    │
│  │  └───────┬────────┘  │      │  └────────────────────┘  │    │
│  │          │           │      │  ┌────────────────────┐  │    │
│  │          ▼           │      │  │ Global Rate Limit  │  │    │
│  │  ┌────────────────┐  │      │  └────────────────────┘  │    │
│  │  │ Update Channel │  │      │  ┌────────────────────┐  │    │
│  │  │  (buffered)    │  │      │  │ Per-Chat Limiters  │  │    │
│  │  └───────┬────────┘  │      │  └────────────────────┘  │    │
│  └──────────┼───────────┘      │  ┌────────────────────┐  │    │
│             │                   │  │ Retry with Backoff │  │    │
│             ▼                   │  └────────────────────┘  │    │
│     bot.Updates() <──────      └──────────────────────────┘    │
│                                            │                    │
└────────────────────────────────────────────┼────────────────────┘
                                             │
                                             ▼
                                    Telegram Bot API
```

## Goroutine Lifecycle

galigo spawns background goroutines for:

1. **Polling loop** — Continuously fetches updates from Telegram
2. **Rate limiter timers** — Manages token bucket refills

The polling client and the sender each have their own circuit breaker. A breaker runs no goroutine: it changes state during calls.

### Starting the Bot

<!-- go-check: func(ctx context.Context, token string) -->
```go
bot, err := galigo.New(token, galigo.WithPolling(30, 100))
if err != nil {
    log.Fatal(err)
}

// Start MUST complete before consuming updates
if err := bot.Start(ctx); err != nil {
    log.Fatal(err)
}

// Now safe to consume
for update := range bot.Updates() {
    _ = update // handle the update
}
```

### Stopping the Bot

<!-- go-check: func(bot *galigo.Bot) -->
```go
// Close stops polling and waits for goroutines to finish
if err := bot.Close(); err != nil {
    slog.Error("close failed", "error", err)
}
```

**Important:** Always call `Close()` when you are done: `Stop()` only stops the poller, and `Close()` also closes the
updates channel (polling mode) and the sender. `Start`, `Stop()` and `Close()` may run at the same time: `Stop()` and
`Close()` each wait until the poller has exited. A `Start` called while the poller is still exiting waits for it (only
its context ends that wait), so to restart, call `Start` again. They are ordered by when each reaches the receiver: a
`Start` starts no poller when a `Stop()` or `Close()` reaches the receiver after it and before it started the poller
(it returns nil, or its context error or the webhook-delete error). A `Start` that reaches the receiver after a
`Stop()` may start the poller; `Close()` stops such a poller before it returns. `Stop()` does not wait for a `Start`
call itself: before you switch to a webhook (`SetWebhook`), stop making new `Start` calls, wait until every `Start` call
has returned, then call `Stop()` again. In polling mode `Close()` is final: it makes later `Start` calls return
`galigo.ErrBotClosed` (a `Start` that runs at the same time as `Close` may return the receiver's result), waits for
every `Start` call already in progress, and then stops the poller; make a new bot to poll again.
Never call `Start`, `Stop()` or `Close()` from the poller's own goroutine (for example from a log handler), and do not
wait there for code that calls them: they wait for that goroutine and never return. Code that runs inside a `Start`
call (its log handler, the HTTP client) must not call or wait for `Close()`. In polling mode `Close()` stops the
poller and waits for it to exit. It does not cancel a `getUpdates` request in flight: cancel the context you passed to
`Start` to cancel that request. The default HTTP client timeout is the long-poll timeout plus 10 s; it limits the
request, not `Close()`: `Close()` has no total time bound. While the poller stops, it can still send an update when
the channel has space, with every policy, and the other policies can also drop updates then.
Such a send happens before `Stop()` and `Close()` return, so `Close()` never closes the channel under it.
With `DeliveryPolicyBlock` (the only policy `galigo.Bot` uses), when a stop or a cancelled `Start` context ends a wait
for channel space, the poller does not deliver or drop that update or the rest of the batch, and does not move its
offset for them (a delivery timeout that ends first still drops the update). Telegram confirms an update only when it
receives a `getUpdates` request with a higher offset, so after a restart, unconfirmed updates that Telegram still holds
can come again, also ones that galigo already delivered or dropped (Telegram keeps updates for at most 24 hours).
Updates already in the channel stay readable: in polling mode `Close()` closes the channel, so a
`for range bot.Updates()` loop reads them and then ends. In webhook mode, stop your HTTP server first, then call
`Close()`. It does not close the channel, so a `for range` loop does not end by itself: stop it with your own signal or
time limit.

## Channel-Based Delivery

Updates arrive via a buffered channel:

<!-- go-check: func(bot *galigo.Bot) -->
```go
updates := bot.Updates()  // <-chan tg.Update
```

### Backpressure

| Parameter | Default | Purpose |
|-----------|---------|---------|
| Channel buffer | 100 | Matches polling batch size |
| Polling limit | 100 | Updates per API request |

If your application consumes updates slower than they arrive, the channel will fill up. When full:

- **Polling mode**: the delivery policy decides (see [Delivery Policies](#delivery-policies)). With the default,
  `DeliveryPolicyBlock`, the poller waits up to `UpdateDeliveryTimeout` (default 5 s; 0 = no limit) for space. If the
  time runs out, it drops the update (reason `delivery_timeout`) and moves its local offset past it. Telegram confirms
  the update only when it receives a `getUpdates` request with a higher offset.
- **Webhook mode**: the same policies apply. When the handler drops an update, it writes 200; if Telegram receives
  that response, it does not send the update again. With `DeliveryPolicyBlock`, the handler waits for space until the
  timeout or until the request ends. With `DeliveryPolicyDropOldest` and an unbuffered channel, the handler waits until
  a reader takes the update or the request ends. If the end of the request ends the wait (for example, Telegram stops
  waiting), the update is not delivered and no drop is reported; Telegram may send it again.

### Recommended Consumer Pattern

<!-- go-check: func(ctx context.Context, bot *galigo.Bot, handleUpdate func(context.Context, tg.Update)) -->
```go
// Bounded worker pool — prevents goroutine explosion
workers := make(chan struct{}, 10)  // Max 10 concurrent handlers

for update := range bot.Updates() {
    workers <- struct{}{}  // Acquire slot
    go func(u tg.Update) {
        defer func() { <-workers }()  // Release slot
        handleUpdate(ctx, u)
    }(update)
}
```

## Delivery Policies

galigo supports three delivery policies when the update channel is full:

| Policy | Behavior |
|--------|----------|
| `DeliveryPolicyBlock` (default) | Wait for space up to `UpdateDeliveryTimeout` (default 5 s; 0 = no limit), then drop the update |
| `DeliveryPolicyDropNewest` | Drop incoming update, continue |
| `DeliveryPolicyDropOldest` | Drop oldest update in buffer, accept new; if the consumer empties the buffer first, deliver and drop nothing (with both free space and older updates, the oldest may still be dropped). Unbuffered channel: drop nothing, wait for a reader like Block with no time limit |

These settings are in `receiver.Config`. `galigo.Bot` has no option for them: it always uses `DeliveryPolicyBlock`,
the 5 s default and no drop callback. To choose them, use the `receiver` package directly:

<!-- go-check: func(metrics interface{ Increment(name string, tags ...string) }) -->
```go
cfg := receiver.DefaultConfig()
cfg.UpdateDeliveryPolicy = receiver.DeliveryPolicyDropOldest
cfg.OnUpdateDropped = func(updateID int, reason string) {
    metrics.Increment("updates_dropped", "reason", reason)
}
```

The reasons are listed in the doc of `Config.OnUpdateDropped`. An update that does not decode (for example, a field
with a type galigo does not expect) can be dropped instead of failing the request. The drop needs a usable
`update_id`: exactly one member whose name is `update_id` in any letter case, that member written `update_id`, and
an integer from 1 to the largest `int`, not math.MaxInt64. Webhook: such an update is dropped with the reason
`webhook_decode_error` and the handler answers 200; any other body that does not decode gets 400, as before. Long
polling: such an update is dropped with the reason `decode_error` only when the rest of the response decodes too:
`ok` is true, the other envelope fields (`error_code`, `description`) decode as usual, there is exactly one `result`
member (the same letter-case rule as `update_id`) and it is an array, every update in it that does not decode has a
usable `update_id`, and no update that decodes has the id math.MaxInt64. Otherwise the whole `getUpdates` call fails
as before: it counts as a polling error, and the client retries until `PollingMaxErrors` is reached (0 = no
limit). These rules apply only after a decode error: an update that decodes is delivered as before, also one with no
`update_id` (for example `{}`). The `Warn` record of a drop holds only the `update_id`, with no error text and no
value from the update.

## Single-Consumer Constraint (Polling Mode)

**Critical:** Only ONE active consumer per bot token when using long polling.

Running multiple replicas with the same token causes:
- Update loss (each replica gets different updates)
- Telegram 409 Conflict errors
- Unpredictable behavior

### Solutions for Multi-Replica Deployments

| Solution | Complexity | When to Use |
|----------|------------|-------------|
| Single replica | Low | Development, low-traffic bots |
| Leader election | Medium | Kubernetes with Lease API |
| Webhook mode | Medium | Production horizontal scaling |

### Leader Election Example (Kubernetes)

`RunOrDie` runs `OnStartedLeading` in its own goroutine and does not wait for it, so the callback may still be
running when `RunOrDie` returns. It may also never run (this replica never got the lease), or start just after
`RunOrDie` returned. The example below runs the bot inside `once.Do`, and calls `once.Do` again after `RunOrDie`:
that call returns only when no callback is running the bot and none can start it, so the bot is closed (or was never
made) and the process can exit. This needs `handleUpdate` to return when its ctx ends. Use a new `sync.Once` for each
`RunOrDie` call.

<!-- go-check: skip imports k8s.io/client-go, which is not a galigo dependency -->
```go
import "k8s.io/client-go/tools/leaderelection"

electionCtx, stopElection := context.WithCancel(ctx)
defer stopElection()

var once sync.Once // runs the bot at most once; the call after RunOrDie waits for it

leaderelection.RunOrDie(electionCtx, leaderelection.LeaderElectionConfig{
    Lock:          lock,
    LeaseDuration: 15 * time.Second,
    RenewDeadline: 10 * time.Second,
    RetryPeriod:   2 * time.Second,
    Callbacks: leaderelection.LeaderCallbacks{
        OnStartedLeading: func(ctx context.Context) {
            // This replica starts polling after it gets the lease; ctx ends when it loses the lease. client-go does not
            // promise that only one replica polls at a time. This callback owns the bot: it makes it, starts it and closes it.
            once.Do(func() {
                bot, err := galigo.New(token, galigo.WithPolling(30, 100))
                if err != nil {
                    log.Printf("bot: %v", err)
                    stopElection() // stop renewing the lease (it expires): this replica cannot poll
                    return
                }
                defer bot.Close() // runs after Start has returned
                if err := bot.Start(ctx); err != nil {
                    log.Printf("bot start: %v", err)
                    stopElection()
                    return
                }
                for {
                    select {
                    case <-ctx.Done(): // leadership ended
                        return
                    case update := <-bot.Updates():
                        handleUpdate(ctx, update) // must return when ctx ends
                    }
                }
            })
        },
        OnStoppedLeading: func() {
            // Required by client-go. OnStartedLeading closes the bot; do not use it here.
            log.Print("leadership lost")
        },
    },
})

// RunOrDie has returned, so the callback's ctx has ended. Wait until the callback has closed the bot; after this call
// returns, a callback that starts does nothing.
once.Do(func() {})
```

## Polling vs Webhook

| Aspect | Polling | Webhook |
|--------|---------|---------|
| Setup | Simple — no ingress needed | Requires TLS, public endpoint |
| Scaling | Single consumer only | Horizontal scaling |
| Latency | Up to 30s (poll timeout) | Near-instant (push) |
| Firewall | Outbound only | Inbound required |

### When to Use Polling

- Development and testing
- Single-instance deployments
- Firewalled environments (outbound-only)
- Low-latency not critical

### When to Use Webhook

- Production horizontal scaling
- Low-latency requirements
- Multiple replicas

## Graceful Shutdown

<!-- go-check: func(token string, handleUpdate func(context.Context, tg.Update)) -->
```go
ctx, cancel := signal.NotifyContext(context.Background(),
    syscall.SIGINT, syscall.SIGTERM)
defer cancel()

bot, _ := galigo.New(token, galigo.WithPolling(30, 100))
bot.Start(ctx)

done := make(chan struct{})
go func() {
    defer close(done)
    for update := range bot.Updates() {
        // A context the signal does not cancel, so updates left in the channel are still handled
        handleUpdate(context.Background(), update)
    }
}()

<-ctx.Done() // the signal cancels ctx, which also ends the getUpdates request in flight
cancel()     // a second Ctrl-C now ends the program at once

// Close takes no context: it stops the poller and closes the updates channel
if err := bot.Close(); err != nil {
    slog.Error("shutdown error", "error", err)
}

// Wait for the loop to handle the updates left in the channel, but not forever
select {
case <-done:
case <-time.After(10 * time.Second):
    slog.Warn("handlers did not finish in time")
}
```

## Thread Safety Summary

All galigo types are safe for concurrent use (for `Bot.Start`, `Stop` and `Close`, and `PollingClient.Start` and
`Stop`, see [Stopping the Bot](#stopping-the-bot)):

- Call `SendMessage()` from multiple goroutines simultaneously
- The update channel can be read by one consumer (but you can fan-out with a worker pool)
- Rate limiters and circuit breaker handle synchronization internally
