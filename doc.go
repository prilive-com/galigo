// Package galigo provides a unified Go library for Telegram Bot API.
//
// galigo combines receiving updates (webhook/long polling) and sending messages
// into a single, modern library with built-in resilience patterns.
//
// # Quick Start
//
// The package example shows a polling echo bot that uses [New], [Bot.Start]
// and [Bot.Updates]. In a terminal, run
// go doc github.com/prilive-com/galigo Example to see it.
//
// # Separate Receiver/Sender
//
// For microservices that only need one capability, use
// [github.com/prilive-com/galigo/receiver] or
// [github.com/prilive-com/galigo/sender] alone. Each has its own example.
//
// # Shared Types
//
// All Telegram types, such as [tg.Message] and [tg.User], are in the tg
// subpackage.
//
// # Features
//
//   - Dual mode: webhook or long polling
//   - Circuit breaker with sony/gobreaker
//   - Per-chat and global rate limiting
//   - Retry with exponential backoff and crypto jitter
//   - TLS 1.2+ enforcement
//   - Token and webhook secret redaction in fmt and slog, and redaction of the invoice requests' ProviderToken in fmt
//     and slog's text handler (JSON still sends it; limits: the tg.SecretToken doc); bot-token scrubbing in request
//     errors
//   - Structured logging with slog
//   - OpenTelemetry-ready
//   - Go 1.22+ features: integer range loops, improved generics
package galigo
