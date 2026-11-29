// Package sender provides Telegram message sending with resilience features.
//
// # Features
//
//   - Circuit breaker for fault tolerance
//   - Per-chat and global rate limiting
//   - Retry with exponential backoff
//   - Edit, delete, forward, copy messages
//   - Callback query responses
//   - Inline keyboard support
//
// # Usage
//
// The example of [New] makes a client and sends one message. Run
// go doc github.com/prilive-com/galigo/sender ExampleNew to see it.
package sender
