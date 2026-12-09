# galigo Testing Guide

This guide covers how to write tests for galigo and use the testing infrastructure.

## Quick Start

<!-- go-check: file -->
```go
package sender_test

import (
    "context"
    "net/http"
    "testing"

    "github.com/prilive-com/galigo/internal/testutil"
    "github.com/prilive-com/galigo/sender"
    "github.com/stretchr/testify/assert"
    "github.com/stretchr/testify/require"
)

func TestSendMessage_Success(t *testing.T) {
    // Create mock server
    server := testutil.NewMockServer(t)

    // Register handler
    server.On("/bot"+testutil.TestToken+"/sendMessage", func(w http.ResponseWriter, r *http.Request) {
        testutil.ReplyMessage(w, 123)
    })

    // Create client using test helper (automatically cleaned up)
    client := testutil.NewTestClient(t, server.BaseURL())

    // Test
    msg, err := client.SendMessage(context.Background(), sender.SendMessageRequest{
        ChatID: testutil.TestChatID,
        Text:   "Hello",
    })

    // Assert
    require.NoError(t, err)
    assert.Equal(t, 123, msg.MessageID)

    // Verify request
    cap := server.LastCapture()
    cap.AssertMethod(t, "POST")
    cap.AssertJSONField(t, "chat_id", float64(testutil.TestChatID))
    cap.AssertJSONField(t, "text", "Hello")
}
```

## Running Tests

```bash
# Run all tests
make test

# Run with verbose output
go test -v ./...

# Run specific package
go test -v ./sender/...

# Run specific test
go test -v -run TestSendMessage ./sender/...

# Run with race detector
make test-race

# Run with coverage
make test-coverage

# Run short tests only (skip slow tests)
make test-short
```

## Test Infrastructure

### MockTelegramServer

Creates a mock HTTP server that simulates the Telegram Bot API.

<!-- go-check: func(t *testing.T, token string, handler http.HandlerFunc) -->
```go
// Create server (automatically cleaned up after test)
server := testutil.NewMockServer(t)

// Register handlers
server.On("/bot"+token+"/sendMessage", handler)           // POST (most common)
server.OnMethod("GET", "/bot"+token+"/getMe", handler)    // Specific method

// Get base URL for client configuration
baseURL := server.BaseURL()  // e.g., "http://127.0.0.1:12345"
botURL := server.BotURL(token)  // e.g., "http://127.0.0.1:12345/bot123:ABC"
```

#### Request Capture

All requests are automatically captured:

<!-- go-check: func(server *testutil.MockTelegramServer) -->
```go
// Get captures
captures := server.Captures()      // All captures
cap := server.LastCapture()        // Most recent
first := server.CaptureAt(0)       // By index
count := server.CaptureCount()     // Total count

// Time between requests (for rate limit testing)
duration := server.TimeBetweenCaptures(0, 1)

// Reset
server.Reset()          // Clear captures and handlers
server.ResetCaptures()  // Clear captures only
```

#### Capture Assertions

<!-- go-check: func(t *testing.T, server *testutil.MockTelegramServer, myStruct any) -->
```go
cap := server.LastCapture()

// Basic assertions
cap.AssertMethod(t, "POST")
cap.AssertPath(t, "/bot123:ABC/sendMessage")
cap.AssertContentType(t, "application/json")
cap.AssertHeader(t, "Authorization", "Bearer token")

// Query parameters
cap.AssertQuery(t, "offset", "100")
cap.HasQuery("timeout")  // bool
cap.GetQuery("limit")    // string

// JSON body assertions
cap.AssertJSONField(t, "chat_id", float64(123))
cap.AssertJSONFieldExists(t, "text")
cap.AssertJSONFieldAbsent(t, "parse_mode")

// Get body as map or decode to struct
body := cap.BodyMap(t)
cap.BodyJSON(t, &myStruct)
raw := cap.BodyString()
```

### Telegram Reply Helpers

Pre-built response functions for common Telegram API responses:

<!-- go-check: func(w http.ResponseWriter, result any, messageID, msgID int, chatID int64, updates []map[string]any, url string, pendingCount, code int, description string, params *testutil.Parameters, retryAfterSeconds int) -->
```go
// Success responses
testutil.ReplyOK(w, result)                    // Generic success
testutil.ReplyMessage(w, messageID)            // Message sent
testutil.ReplyMessageWithChat(w, msgID, chatID)
testutil.ReplyBool(w, true)                    // For deleteMessage, etc.
testutil.ReplyMessageID(w, messageID)          // For copyMessage
testutil.ReplyUser(w)                          // For getMe
testutil.ReplyUpdates(w, updates)              // For getUpdates
testutil.ReplyEmptyUpdates(w)
testutil.ReplyWebhookInfo(w, url, pendingCount)

// Error responses
testutil.ReplyError(w, code, description, params)
testutil.ReplyBadRequest(w, "chat not found")
testutil.ReplyForbidden(w, "bot was blocked")
testutil.ReplyNotFound(w, "message not found")
testutil.ReplyServerError(w, 502, "Bad Gateway")
testutil.ReplyRateLimit(w, retryAfterSeconds)  // 429 with retry_after
```

### FakeSleeper

For deterministic retry testing without actual delays:

<!-- go-check: func(t *testing.T, server *testutil.MockTelegramServer, token string) -->
```go
// Create fake sleeper
sleeper := &testutil.FakeSleeper{}

// Pass to client (requires WithSleeper option)
client, _ := sender.New(token,
    sender.WithBaseURL(server.BaseURL()),
    sender.WithSleeper(sleeper),
)

// After test, verify sleep calls
assert.Equal(t, 2, sleeper.CallCount())
assert.Equal(t, 5*time.Second, sleeper.LastCall())
assert.Equal(t, 2*time.Second, sleeper.CallAt(0))
assert.Equal(t, 7*time.Second, sleeper.TotalDuration())

// Get all calls
calls := sleeper.Calls()  // []time.Duration

// Reset for next test
sleeper.Reset()
```

#### RealSleeper

For integration tests that need actual delays:

<!-- go-check: func(ctx context.Context) -->
```go
sleeper := testutil.RealSleeper{}
err := sleeper.Sleep(ctx, 100*time.Millisecond)
```

### Test Client Helpers

Pre-configured test clients for different testing scenarios:

<!-- go-check: func(t *testing.T, server *testutil.MockTelegramServer) -->
```go
// Standard test client (no retries, default circuit breaker)
client := testutil.NewTestClient(t, server.BaseURL())

// Retry test client (circuit breaker never trips, use with FakeSleeper)
sleeper := &testutil.FakeSleeper{}
retryClient := testutil.NewRetryTestClient(t, server.BaseURL(), sleeper,
    sender.WithRetries(3),
)

// Circuit breaker test client (aggressive tripping, no retries)
breakerClient := testutil.NewBreakerTestClient(t, server.BaseURL())
```

All test clients are automatically cleaned up when the test completes.

#### Circuit Breaker Settings

For tests that need custom circuit breaker behavior:

<!-- go-check: func(server *testutil.MockTelegramServer) -->
```go
// Never trip - for testing retry logic without breaker interference
settings := testutil.CircuitBreakerNeverTrip()

// Aggressive trip - for testing circuit breaker behavior
aggressive := testutil.CircuitBreakerAggressiveTrip()

// Use with manual client creation
client, _ := sender.New(testutil.TestToken,
    sender.WithBaseURL(server.BaseURL()),
    sender.WithCircuitBreakerSettings(settings),
)
```

### Test Fixtures

Pre-built test data for consistent tests:

<!-- go-check: func(id, chatID int64, messageID, updateID int) -->
```go
// Constants
_ = testutil.TestToken       // "123456789:ABCdefGHIjklMNOpqrsTUVwxyz"
_ = testutil.TestChatID      // int64(123456789)
_ = testutil.TestUserID      // int64(987654321)
_ = testutil.TestBotID       // int64(123456789)
_ = testutil.TestUsername    // "testuser"
_ = testutil.TestBotUsername // "testbot"

// User fixtures
user := testutil.TestUser()   // Regular user
bot := testutil.TestBot()     // Bot user

// Chat fixtures
chat := testutil.TestChat()                           // Private chat
group := testutil.TestGroupChat(id, "Group Name")
supergroup := testutil.TestSuperGroupChat(id, "Title", "username")
channel := testutil.TestChannelChat(id, "Title", "username")

// Message fixtures
msg := testutil.TestMessage(messageID, "text")
msgInChat := testutil.TestMessageInChat(messageID, chatID, "text")

// Update fixtures
update := testutil.TestUpdate(updateID, "text")
updateWithMsg := testutil.TestUpdateWithMessage(updateID, msg)
updateWithCallback := testutil.TestUpdateWithCallback(updateID, "cb_id", "data")

// Callback query fixtures
cb := testutil.TestCallbackQuery("id", "data")
cbWithMsg := testutil.TestCallbackQueryWithMessage("id", "data", msg)

// Keyboard fixtures
kb := testutil.TestInlineKeyboard(
    []tg.InlineKeyboardButton{
        testutil.TestInlineButton("Click", "callback_data"),
        testutil.TestURLButton("Open", "https://example.com"),
    },
)
```

## Test Patterns

### Testing Retry Logic

<!-- go-check: decls -->
```go
func TestRetry_429WithRetryAfter(t *testing.T) {
    var attempts atomic.Int32

    server := testutil.NewMockServer(t)
    server.On("/bot"+testutil.TestToken+"/sendMessage", func(w http.ResponseWriter, r *http.Request) {
        if attempts.Add(1) == 1 {
            testutil.ReplyRateLimit(w, 2)  // First: rate limit
            return
        }
        testutil.ReplyMessage(w, 123)  // Second: success
    })

    sleeper := &testutil.FakeSleeper{}
    client := testutil.NewRetryTestClient(t, server.BaseURL(), sleeper,
        sender.WithRetries(3),
    )

    _, err := client.SendMessage(context.Background(), sender.SendMessageRequest{
        ChatID: testutil.TestChatID,
        Text:   "Hello",
    })

    require.NoError(t, err)
    assert.Equal(t, int32(2), attempts.Load())
    assert.Equal(t, 2*time.Second, sleeper.LastCall())  // Used retry_after
}
```

### Testing Circuit Breaker

<!-- go-check: decls -->
```go
func TestCircuitBreaker_OpensOnFailures(t *testing.T) {
    server := testutil.NewMockServer(t)
    server.On("/bot"+testutil.TestToken+"/sendMessage", func(w http.ResponseWriter, r *http.Request) {
        testutil.ReplyServerError(w, 500, "Internal Server Error")
    })

    // Use breaker test client (trips after 2 consecutive failures)
    client := testutil.NewBreakerTestClient(t, server.BaseURL())

    // Make requests to trip breaker
    for i := 0; i < 3; i++ {
        client.SendMessage(context.Background(), sender.SendMessageRequest{
            ChatID: testutil.TestChatID,
            Text:   "Hello",
        })
    }

    // Next request should fail with circuit open
    _, err := client.SendMessage(context.Background(), sender.SendMessageRequest{
        ChatID: testutil.TestChatID,
        Text:   "Hello",
    })

    assert.ErrorIs(t, err, sender.ErrCircuitOpen)
}
```

### Testing Error Handling

<!-- go-check: decls -->
```go
func TestSendMessage_BotBlocked(t *testing.T) {
    server := testutil.NewMockServer(t)
    server.On("/bot"+testutil.TestToken+"/sendMessage", func(w http.ResponseWriter, r *http.Request) {
        testutil.ReplyForbidden(w, "bot was blocked by the user")
    })

    client := testutil.NewTestClient(t, server.BaseURL())

    _, err := client.SendMessage(context.Background(), sender.SendMessageRequest{
        ChatID: testutil.TestChatID,
        Text:   "Hello",
    })

    require.Error(t, err)
    assert.ErrorIs(t, err, sender.ErrBotBlocked)
}
```

### Testing Context Cancellation

<!-- go-check: decls -->
```go
func TestSendMessage_ContextCancel(t *testing.T) {
    server := testutil.NewMockServer(t)
    server.On("/bot"+testutil.TestToken+"/sendMessage", func(w http.ResponseWriter, r *http.Request) {
        time.Sleep(5 * time.Second)  // Slow response
        testutil.ReplyMessage(w, 123)
    })

    client := testutil.NewTestClient(t, server.BaseURL())

    ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
    defer cancel()

    _, err := client.SendMessage(ctx, sender.SendMessageRequest{
        ChatID: testutil.TestChatID,
        Text:   "Hello",
    })

    // Context errors are returned directly (not wrapped)
    assert.True(t, errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled))
}
```

### Table-Driven Tests

<!-- go-check: decls -->
```go
func TestSendMessage(t *testing.T) {
    tests := []struct {
        name     string
        request  sender.SendMessageRequest
        response func(http.ResponseWriter, *http.Request)
        wantErr  bool
        errCode  int
    }{
        {
            name:    "success",
            request: sender.SendMessageRequest{ChatID: 123, Text: "Hi"},
            response: func(w http.ResponseWriter, r *http.Request) {
                testutil.ReplyMessage(w, 1)
            },
            wantErr: false,
        },
        {
            name:    "chat not found",
            request: sender.SendMessageRequest{ChatID: 123, Text: "Hi"},
            response: func(w http.ResponseWriter, r *http.Request) {
                testutil.ReplyBadRequest(w, "chat not found")
            },
            wantErr: true,
            errCode: 400,
        },
    }

    for _, tt := range tests {
        t.Run(tt.name, func(t *testing.T) {
            server := testutil.NewMockServer(t)
            server.On("/bot"+testutil.TestToken+"/sendMessage", tt.response)

            client := testutil.NewTestClient(t, server.BaseURL())
            _, err := client.SendMessage(context.Background(), tt.request)

            if tt.wantErr {
                require.Error(t, err)
                var apiErr *sender.APIError
                if errors.As(err, &apiErr) {
                    assert.Equal(t, tt.errCode, apiErr.Code)
                }
            } else {
                require.NoError(t, err)
            }
        })
    }
}
```

## Go blocks in the docs

`TestDocGoBlocks` (`docs_snippets_b110_test.go`) builds every fenced `go` block in `README.md` and `docs/*.md`. Each block needs a directive on the line right before its fence, with the same indent as the fence (inside a list item, both are indented):

- `<!-- go-check: file -->`: a whole Go file. It is built as written; `package main` is built as a command.
- `<!-- go-check: decls -->`: top-level declarations. The test adds a package clause and the imports from a fixed list (galigo, tg, sender, receiver, engine, testutil and common standard packages).
- `<!-- go-check: func(PARAMS) RESULTS -->`: statements. The test builds them as the body of a function with these parameters and results. Give the real types (`ctx context.Context`, `client *sender.Client`); a small interface or func type is fine for an application name (`alerting interface{ SendPagerDuty(string, error) }`).
- `<!-- go-check: skip REASON -->`: not built. The reason is required. Use it only for code that cannot build here, for example an import that is not a galigo dependency.

Rules:

- A result that a `func` block declares at its top level and does not use is not reported (`msg, err := ...` is fine). A name declared deeper, for example inside an `if`, must be used.
- A block that shows its own imports must show all of them: the test then adds no import for the body.
- A line directive in a built block or in a `func` signature is an error, because it would move the compiler's messages. A line directive is a comment that starts with `//line ` in column 1 of the Markdown line, or `/*line ` anywhere, and holds a colon (the Go compiler's rule).
- No compiler message is ignored. A Go fence in a block quote, on a list-marker line (```` - ```go ````), in indented code, or in another form (`~~~go`, ```` ```Go ````), is an error. So is a fence closer that is less indented than its list item.
- A raw HTML block is an error: a line that starts with an HTML tag name (`<div`, `</p`, `<span>`), `<?`, `<!` and a letter, or `<![`, after any `>` and list markers. The check is wider than CommonMark: it also fires inside a paragraph, in indented code, and when text follows the tag. An HTML comment hides its lines, so a Go fence in a comment is neither built nor reported. A comment that spans lines is an error when it starts after a list marker on its line, is indented 4 or more columns past its container (its list item, or the page), is indented, but less than its list item, or sits in a block quote that is inside a list or has a list item earlier in it, or more than one space after its `>`. These are errors too: a `>` indented 4 or more columns past its container (outside a fenced code block), a quoted fence in a list item that ends with the item, a fence in a list item inside a block quote, an indented fence after a list item whose marker is indented, unless the fence is inside that item's text, a fence or a comment that spans lines in a list item whose end the check cannot see (the item is empty or has 5 or more spaces after its marker, or a less indented line holds only white space other than spaces, such as U+00A0), a byte order mark and a lone carriage return.
- Adding, removing or skipping a block changes the counts that `TestDocGoBlocks` pins (`block_counts`, `skips`, `build`): update them in the same change. The fixture tests compare exact compiler messages, checked with Go 1.27.x.

Run the check:

```bash
go test -count=1 -run TestDocGoBlocks .
```

Use `-count=1`: without it the result can be `(cached)`, because a change in a package that only the test's child build uses does not change the test itself.

Go code for a doc comment goes in a testable `Example` function in the package's `example_test.go`, with no output comment: `go test` then compiles it and `go vet` checks its name, but it never runs (an Example would call Telegram). `TestExamplesHaveNoOutput` (`doc_comments_b167_test.go`) fails if an Example gets an output comment. A doc comment has no indented block at all: `TestDocCommentsHaveNoCode` fails on one. Put Go code in an Example, and other text in prose or in a fenced block of a `docs/*.md` file. In a terminal, `go doc <pkg> Example<Name>` (for example `go doc github.com/prilive-com/galigo/sender ExampleNew`) prints an Example as a whole program. `go doc` in Go 1.27 can print a constructor's Example twice; copy one program.

## Coverage

### Running Coverage

```bash
# Generate coverage report
make test-coverage

# View HTML report
open coverage.html

# Check coverage threshold (80%)
make check-coverage
```

### Coverage Targets

| Package | Target | Priority |
|---------|--------|----------|
| `sender/` | 85% | Critical |
| `receiver/` | 85% | Critical |
| `tg/` | 90% | High |
| `internal/validate/` | 100% | High |
| `bot.go` | 80% | Medium |

### Cross-Package Coverage

Use `-coverpkg` to include coverage from other packages:

```bash
go test -coverpkg=./... -coverprofile=coverage.out ./...
```

## CI Integration

GitHub Actions runs `.github/workflows/ci.yml` on every push to `main` or `develop` and on every pull request to `main`. Its test jobs:

- `test`: `go test ./... -race -shuffle=on -count=1 -timeout=10m` on Linux. macOS and Windows run the same command without `-race`.
- `test-minimum`: build, vet and test on the oldest supported Go version, `go 1.27.0` in `go.mod`, with Go 1.27.0 and `GOTOOLCHAIN=local`.
- `coverage`: the coverage gate below.

`govulncheck ./...` runs in `.github/workflows/security.yml` (push and pull request to `main`, and weekly), not in `ci.yml`.

`workflow-lint` runs actionlint 1.7.12 with shellcheck 0.12.0 on `.github/workflows/*.yml` (the release binaries, pinned by sha256 in `ci.yml`); any finding fails it.

### Coverage Gate

CI fails if total coverage is below 45%, and also if it cannot read the total: `go tool cover` fails, or its output does not have exactly one `total:` line with a total from 0.0% to 100.0%. The number 45 is `COVERAGE_THRESHOLD` in `.github/workflows/ci.yml`. The `coverage` job runs these commands in two steps; the check step uses `shell: bash`, so a failing command in a pipe fails the step. Here they are one script for `bash`, with the 45 written in, `set -o pipefail`, and `|| exit 1` so that a failing command also stops the script:

```bash
set -o pipefail
go test -coverprofile=coverage.out -covermode=atomic -shuffle=on -count=1 -timeout=10m ./... || exit 1
COVERAGE=$(go tool cover -func=coverage.out | LC_ALL=C awk '$1 == "total:" {n++; ok = (NF == 3 && $2 == "(statements)" && $3 ~ /^[0-9]+\.[0-9]%$/ && $3 + 0 <= 100); v = $3} END {if (n == 1 && ok) print substr(v, 1, length(v) - 1)}') || exit 1
echo "Total coverage: ${COVERAGE}%"
if [ -z "$COVERAGE" ]; then
    exit 1
fi
BELOW=$(awk "BEGIN {print ($COVERAGE < 45)}") || exit 1
if [ "$BELOW" != 0 ]; then
    exit 1
fi
```

`make check-coverage` is a stricter local check: it fails below 80% (`COVERAGE_THRESHOLD` in the `Makefile`). It needs `bc`; without `bc` it prints a warning and does not fail. It reads `coverage.out` and does not create it: run `make test-coverage` first, which writes the profile with `-coverpkg=./...`, so its figure is not the same as the CI figure. `make ci` runs this 80% check too, so it can fail when CI passes.

## Error Semantics

Understanding which errors are returned in different scenarios:

| Scenario | Error | How to Check |
|----------|-------|--------------|
| Context cancelled during any wait | `context.Canceled` | `errors.Is(err, context.Canceled)` |
| Context timeout elapsed | `context.DeadlineExceeded` | `errors.Is(err, context.DeadlineExceeded)` |
| Telegram returned 429 | `sender.ErrTooManyRequests` | `errors.Is(err, sender.ErrTooManyRequests)` |
| Circuit breaker refused the request (open, or half-open at its probe limit) | `sender.ErrCircuitOpen` | `errors.Is(err, sender.ErrCircuitOpen)` |
| Max retries exhausted | `sender.ErrMaxRetries` | `errors.Is(err, sender.ErrMaxRetries)` |
| Bot blocked by user | `sender.ErrBotBlocked` | `errors.Is(err, sender.ErrBotBlocked)` |
| Chat not found | `sender.ErrChatNotFound` | `errors.Is(err, sender.ErrChatNotFound)` |

Note: Context errors (`context.Canceled`, `context.DeadlineExceeded`) are returned directly without wrapping, making them easy to check with `errors.Is()`.

## Best Practices

1. **Use table-driven tests** for testing multiple scenarios
2. **Always clean up** - use `t.Cleanup()` or `defer`
3. **Test error paths** - not just happy paths
4. **Use FakeSleeper** for retry tests to avoid slow tests
5. **Use NewRetryTestClient** for retry tests to prevent circuit breaker interference
6. **Verify request content** with capture assertions
7. **Use meaningful test names** that describe the scenario
8. **Keep tests independent** - each test should set up its own server
9. **Test edge cases** - empty responses, large payloads, timeouts

## Fuzzing

Fuzz tests are in `tg/fuzz_test.go`:

```bash
# Run fuzz tests
make test-fuzz

# Or manually
go test -fuzz=FuzzDecodeUpdate -fuzztime=30s ./tg/
```

## Troubleshooting

### Test Timeout

If a test hangs, it's usually due to:
- Missing mock handler (default handler returns success but may not match expected response)
- Infinite retry loop
- Deadlock in concurrent code

Add `-timeout` flag:
```bash
go test -timeout 30s ./...
```

### Race Conditions

Run with race detector:
```bash
go test -race ./...
```

### Flaky Tests

- Use `FakeSleeper` instead of real time
- Use atomic operations for counters in handlers
- Avoid `time.Sleep` in tests when possible

## Acceptance Tests (galigo-testbot)

The testbot validates API methods against the real Telegram Bot API. It sends actual messages, uploads files, and verifies responses. What a scenario creates is deleted by its own cleanup step, or by the runner when the scenario stops early (see [Cleanup](#cleanup)).

### Prerequisites

1. A Telegram bot token (from [@BotFather](https://t.me/BotFather))
2. A chat ID where the bot can send messages (send `/start` to your bot first)

### Configuration

Set environment variables or create a `.env` file in the project root:

```bash
# Required
TESTBOT_TOKEN=123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11
TESTBOT_CHAT_ID=123456789
TESTBOT_ADMINS=123456789          # Comma-separated human user IDs (required for sticker tests)

# Optional
TESTBOT_MODE=polling              # polling (default) or webhook
TESTBOT_SEND_INTERVAL=1s          # Delay between API calls (default: 1s)
TESTBOT_MAX_MESSAGES=100          # Max messages per run (default: 100)
TESTBOT_STORAGE_DIR=var/reports   # Report output directory
TESTBOT_LOG_LEVEL=info            # info or debug
```

### Running Acceptance Tests

```bash
# Run all scenarios (Phase A + B + C + D + E, excludes interactive/webhook/checklists; S81 in it sends one message to the first admin's private chat)
go run ./cmd/galigo-testbot --run all

# Run by phase
go run ./cmd/galigo-testbot --run core        # Phase A: core messaging (S0-S5)
go run ./cmd/galigo-testbot --run media       # Phase B: media (S6-S9, S11, S36, S55, S56)
go run ./cmd/galigo-testbot --run keyboards   # Phase C: keyboards (S10)
go run ./cmd/galigo-testbot --run chat-admin  # Phase D: chat administration (S15-S19)
go run ./cmd/galigo-testbot --run stickers    # Phase E: sticker lifecycle (S20)
go run ./cmd/galigo-testbot --run stars       # Phase E: star balance + transactions (S21-S22), paid media (S70)
go run ./cmd/galigo-testbot --run gifts       # Phase E: gift catalog (S23), owned gift lists (S80)
go run ./cmd/galigo-testbot --run checklists  # Phase E: checklist lifecycle (S24, requires Premium)
go run ./cmd/galigo-testbot --run bot-config  # Phase G: bot identity (S33-S35)

# Run individual scenarios
go run ./cmd/galigo-testbot --run smoke            # S0: Quick sanity check
go run ./cmd/galigo-testbot --run identity         # S1: Bot identity
go run ./cmd/galigo-testbot --run messages         # S2: Send, edit, delete
go run ./cmd/galigo-testbot --run forward          # S4: Forward and copy
go run ./cmd/galigo-testbot --run actions          # S5: Chat actions
go run ./cmd/galigo-testbot --run formatted        # S3: ParseMode in sendMessage (JSON)
go run ./cmd/galigo-testbot --run link-preview     # S37: Link preview options
go run ./cmd/galigo-testbot --run media-uploads    # S6: Photo, document, animation, audio, voice
go run ./cmd/galigo-testbot --run media-groups     # S7: Albums
go run ./cmd/galigo-testbot --run edit-media       # S8: Edit captions
go run ./cmd/galigo-testbot --run get-file             # S9: File download info
go run ./cmd/galigo-testbot --run edit-message-media   # S11: Edit message media
go run ./cmd/galigo-testbot --run multipart-parsemode  # S36: ParseMode in file uploads (multipart)
go run ./cmd/galigo-testbot --run media-file-id        # S55, S56: Album and edit by file_id
go run ./cmd/galigo-testbot --run inline-keyboard      # S10: Inline keyboard + edit markup
go run ./cmd/galigo-testbot --run chat-info            # S15: Chat info
go run ./cmd/galigo-testbot --run chat-settings        # S16: Chat title/description
go run ./cmd/galigo-testbot --run pin-messages         # S17: Pin/unpin
go run ./cmd/galigo-testbot --run polls                # S18: Polls
go run ./cmd/galigo-testbot --run forum-stickers       # S19: Forum stickers
go run ./cmd/galigo-testbot --run sticker-lifecycle    # S20: Full sticker lifecycle
go run ./cmd/galigo-testbot --run star-balance         # S21: Star balance
go run ./cmd/galigo-testbot --run invoice              # S22: Invoice
go run ./cmd/galigo-testbot --run paid-media           # S70: Paid media

# Interactive scenarios (requires user interaction, excluded from "all")
go run ./cmd/galigo-testbot --run interactive           # S12: Callback query (click button)

# Webhook scenarios (excluded from "all", may disrupt active webhooks)
go run ./cmd/galigo-testbot --run webhook               # S13+S14: All webhook tests
go run ./cmd/galigo-testbot --run webhook-lifecycle      # S13: Set, verify, delete webhook
go run ./cmd/galigo-testbot --run get-updates            # S14: Non-blocking getUpdates

# Extras scenarios (S25-S32)
go run ./cmd/galigo-testbot --run extras                 # All extras tests
go run ./cmd/galigo-testbot --run geo                    # S25: Location
go run ./cmd/galigo-testbot --run venue                  # S26: Venue
go run ./cmd/galigo-testbot --run contact-dice           # S27: Contact + Dice
go run ./cmd/galigo-testbot --run bulk                   # S28: Bulk operations
go run ./cmd/galigo-testbot --run reactions              # S29: Reactions
go run ./cmd/galigo-testbot --run user-info              # S30: User profile photos + boosts
go run ./cmd/galigo-testbot --run chat-photo             # S31: Chat photo lifecycle
go run ./cmd/galigo-testbot --run chat-permissions       # S32: Chat permissions lifecycle
go run ./cmd/galigo-testbot --run bot-config             # S33-S35: Bot identity
go run ./cmd/galigo-testbot --run bot-commands           # S33: Bot commands
go run ./cmd/galigo-testbot --run bot-profile            # S34: Bot profile
go run ./cmd/galigo-testbot --run bot-admin-defaults     # S35: Bot admin defaults

# Bot API 9.4 scenarios (S38-S42)
go run ./cmd/galigo-testbot --run api94                  # All 9.4 tests
go run ./cmd/galigo-testbot --run styled-buttons         # S38: Button styling
go run ./cmd/galigo-testbot --run profile-audios         # S39: Profile audios
go run ./cmd/galigo-testbot --run chat-info-94           # S40: ChatFullInfo 9.4 fields
go run ./cmd/galigo-testbot --run video-qualities        # S42: Video qualities

# Bot API 9.5 scenarios (S44-S46)
go run ./cmd/galigo-testbot --run api95                  # All 9.5 tests

# Bot API 9.6 scenarios (S47-S50)
go run ./cmd/galigo-testbot --run api96                  # All 9.6 tests

# Bot API 10.0 scenarios (S51-S54, S57-S65)
go run ./cmd/galigo-testbot --run api100                 # All 10.0 tests
go run ./cmd/galigo-testbot --run live-photos            # S57-S59: Live photos

# Bot API 10.1 scenarios (S66, S67)
go run ./cmd/galigo-testbot --run api101                 # All 10.1 tests

# Bot API 10.2 scenarios (S68, S69)
go run ./cmd/galigo-testbot --run api102                 # All 10.2 tests

# Bot API 10.3 (S74 rich messages, S75 reply markup; the 10.3 ephemeral changes are in ephemeral, S73)
go run ./cmd/galigo-testbot --run api103                 # Rich message buttons, button nodes, compact tables, expandable quotations, document blocks; reply markup

# Bot API 10.4 (S76 widgets, refusal only; S77 rich quotes; S78 share theme backdrops; S79 unique gifts; the 10.4 ephemeral changes are in ephemeral, S73)
go run ./cmd/galigo-testbot --run api104                 # sendWidget, sendSharedWidget, answerWidgetQuery, editMessageWidgetData, editSharedWidgetData (refusal only); replies with quote_rich_texts; getChatShareThemeBackdrops; getUniqueGift; deleteBusinessAccountGift (refusal only)

# Bot API 10.5 (S82 setMySettings with no parameters)
go run ./cmd/galigo-testbot --run api105                 # setMySettings with no parameters (changes no setting)

# Suggested posts (S71, S72; Bot API 9.2)
go run ./cmd/galigo-testbot --run suggested-posts        # suggested_post_parameters, approve and decline reach the server

# Ephemeral messages (S73; Bot API 10.3/10.4; the bot must be an administrator of the test chat)
go run ./cmd/galigo-testbot --run ephemeral              # ephemeral messages to the first admin, sent, edited and deleted

# Reply family (S81: forward origin, plain-text quote, external reply)
go run ./cmd/galigo-testbot --run reply-family           # sends one message to the first admin's private chat; the cleanup deletes it

# Show method coverage
go run ./cmd/galigo-testbot --status
```

### Interactive Mode

Run without `--run` to start interactive mode. The bot listens for Telegram commands:

```
/run <suite>  - Run a test suite
/status       - Show method coverage
/help         - Show available commands
```

### Test Phases

#### Phase A: Core Messaging (S0-S5)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S0-Smoke | getMe, sendMessage, deleteMessage | Quick sanity check |
| S1-Identity | getMe | Verify bot identity |
| S2-MessageLifecycle | sendMessage, editMessageText, deleteMessage | Full message lifecycle |
| S4-ForwardCopy | sendMessage, forwardMessage, copyMessage | Forward and copy operations |
| S5-ChatAction | sendChatAction | Typing indicators |
| S37-LinkPreview | sendMessage | Link preview options (rendering hints) |

#### Phase B: Media (S6-S11, S55-S56)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S6-MediaUploads | sendPhoto, sendDocument, sendAnimation, sendAudio, sendVoice, sendVideo, sendSticker, sendVideoNote | File upload via multipart |
| S7-MediaGroups | sendMediaGroup | Album with multiple documents |
| S8-EditMedia | sendPhoto, editMessageCaption | Caption editing |
| S9-GetFile | sendDocument, getFile | File metadata retrieval |
| S11-EditMessageMedia | sendPhoto, editMessageMedia | Replace media content (photo → document) |
| S55-MediaGroupByFileID | sendDocument, sendMediaGroup | Album of two documents by file_id (no upload) |
| S56-EditMessageMediaByFileID | sendDocument, sendPhoto, editMessageMedia | Replace a photo with an earlier document by file_id |

#### Phase C: Keyboards (S10+)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S10-InlineKeyboard | sendMessage (with markup), editMessageReplyMarkup | Send, edit, and remove inline keyboard |

#### Phase D: Chat Administration (S15-S19)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S15-ChatInfo | getChat, getChatAdministrators, getChatMemberCount, getChatMember | Chat info retrieval |
| S16-ChatSettings | setChatTitle, setChatDescription | Set and restore chat title/description |
| S17-PinMessages | pinChatMessage, unpinChatMessage, unpinAllChatMessages | Pin/unpin operations |
| S18-Polls | sendPoll, stopPoll | Simple poll, quiz poll, stop poll |
| S19-ForumStickers | getForumTopicIconStickers | Forum topic icon stickers |

Requires a supergroup chat. S16 uses `isNotModifiedErr` to handle idempotent "not modified" 400 errors.

#### Phase E: Extended (S20-S24, S70)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S20-StickerLifecycle | createNewStickerSet, getStickerSet, addStickerToSet, setStickerPositionInSet, setStickerEmojiList, setStickerSetTitle, deleteStickerFromSet, deleteStickerSet | Full sticker set lifecycle |
| S21-StarBalance | getMyStarBalance, getStarTransactions | Star balance and transactions |
| S22-Invoice | sendInvoice | Send a star invoice |
| S23-Gifts | getAvailableGifts | Gift catalog |
| S80-OwnedGifts | getBusinessAccountGifts, getUserGifts, getChatGifts | No message. `GetBusinessAccountGiftsStep` is refusal only (the test bot has no business connection): the fake id `zzNoSuchConnection` must be refused with exactly 400 `Bad Request: business connection not found` (evidence: the code and the description). `GetUserGiftsStep` reads one page (`limit` 1) of the first admin's gifts; skipped with no admin; its error texts write `[user]` for the user id. `GetChatGiftsStep` reads one page (`limit` 1) of the test chat's gifts, only in a group or a supergroup (the type comes from the chat context, else from one `getChat`), else skipped. A read page must be a list of at most one gift, each with a type, and `total_count` must not be below the gifts returned (evidence: `total_count`, `gifts_returned`, `next_offset_nonempty`). A skip ends the scenario, so the business row runs first. Not live-proved (mock tests only): a non-empty list, both `OwnedGift` variants (`regular`, `unique`), a successful business call, the behaviour in a private chat |
| S24-Checklists | sendChecklist, editMessageChecklist | Checklist lifecycle (requires Premium) |
| S70-PaidMedia | sendPaidMedia | Paid media (photo, video, live photo) for 1 Star; checks the reply's price, kinds and caption, then deletes the message |

S20 requires `TESTBOT_ADMINS` (human user_id for `createNewStickerSet`). S24 requires Telegram Premium and is excluded from `--run all`. S70 runs in `--run stars` and `--run all`, so both also post and delete a priced (1 Star) message.

#### Phase F: Extras (S25-S32)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S25-GeoLocation | sendLocation | GPS location |
| S26-GeoVenue | sendVenue | Venue with title and address |
| S27-ContactAndDice | sendContact, sendDice | Phone contact and animated dice (in a private chat the dice stays: Telegram deletes a private-chat dice only after 24 hours) |
| S28-BulkOps | forwardMessages, copyMessages, deleteMessages | Bulk message operations |
| S29-Reactions | setMessageReaction | Emoji reactions on messages |
| S30-UserInfo | getUserProfilePhotos, getUserChatBoosts | User profile and boost info |
| S31-ChatPhotoLifecycle | setChatPhoto, deleteChatPhoto | Chat photo save/restore with FromFileID |
| S32-ChatPermissionsLifecycle | setChatPermissions | Permissions save/restore using tg.AllPermissions() |

S31-S32 require admin with `can_change_info` / `can_restrict_members` permissions. Uses `SkipError` framework for graceful prerequisite handling.

#### Phase G: Bot Identity (S33-S35)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S33-BotCommands | setMyCommands, getMyCommands, deleteMyCommands | Bot command menu lifecycle |
| S34-BotProfile | setMyName, getMyName, setMyDescription, getMyDescription, setMyShortDescription, getMyShortDescription | Bot name and description management |
| S35-BotAdminDefaults | setMyDefaultAdministratorRights, getMyDefaultAdministratorRights | Default admin rights for groups/channels |

#### Phase H: Bot API 9.4 (S38-S42)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S38-StyledButtons | sendMessage | Button styling with `style` (danger/success/primary) and `icon_custom_emoji_id` fields |
| S39-ProfileAudios | getUserProfileAudios | Get the first admin's profile audios (9.4 method). The evidence holds `user` (`first_admin`), `total_count`, `audio_count` and, when there is an audio, `has_first_audio_title`; it holds no title or duration (B-189). An error is reported as before, except that a configured admin id or a private test chat id in its text prints `private` (B-188) |
| S40-ChatInfo94 | getChat | Verify 9.4 ChatFullInfo fields (first_profile_audio, unique_gift_colors, paid_message_star_count). The evidence holds `chat_id` (`private` for a private chat, B-124), `chat_type`, `has_first_profile_audio` (whether a first profile audio is set; no title or duration, B-189), `has_unique_gift_colors` (whether unique gift colors are set) and `has_paid_message_star_count` (whether the decoded star count is not 0); no color or star count value is kept (B-204). An error is reported as before, except that a configured admin id or a private test chat id in its text prints `private` (B-188) |
| S42-VideoQualities | sendVideo | Verify Video.Qualities field deserialization |

Note: S41 (setMyProfilePhoto/removeMyProfilePhoto) is excluded from automated tests as it's destructive.

#### Bot API 9.5 (S44-S46)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S44-DateTimeEntity | sendMessage | Send message with date_time entity |
| S45-MemberTags | setChatMemberTag, getChatMember | Set, verify, and remove member tags |
| S46-MessageStreaming | sendMessageDraft | Send streaming draft message |

#### Bot API 9.6 (S47-S50)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S47-QuizCorrectOptionIDs | sendPoll, stopPoll | Quiz with several correct answers, stopPoll, SendQuiz `correct_option_ids` |
| S48-PollOptions96 | sendPoll | Regular poll with the 9.6 options and a description |
| S49-ReplyToPollOption | sendPoll, sendMessage | Reply to a poll option with `reply_parameters.poll_option_id` |
| S50-PreparedKeyboardButton | savePreparedKeyboardButton | Save a prepared keyboard button for the first `TESTBOT_ADMINS` user |

#### Bot API 10.0 (S51-S54, S57-S65)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S51-DeleteReactions | deleteMessageReaction, deleteAllMessageReactions | Set the bot's reaction and remove it with each method (needs `can_delete_messages`; `deleteAllMessageReactions` removes the bot's reactions in the whole test chat) |
| S52-ChatPermissionsReact | getChat | The chat's permissions carry `can_react_to_messages` |
| S53-AdminsWithBots | getChatAdministrators | `return_bots` smoke check: at least one administrator is a bot (the effect of `return_bots` is proved by mock tests only) |
| S54-EmptyDraft | sendMessageDraft | Draft with an empty text to the first `TESTBOT_ADMINS` user |
| S57-SendLivePhoto | sendLivePhoto | Send a live photo by upload (video + still), then again by the returned `file_id`s |
| S58-LivePhotoAlbum | sendLivePhoto, sendMediaGroup | Album of two live photos by upload, then by `file_id` |
| S59-EditToLivePhoto | sendLivePhoto, sendPhoto, editMessageMedia | Replace a plain photo with a live photo through `editMessageMedia` |
| S60-PollOptionCount | sendPoll | Polls with 1 and with 12 options (Bot API 10.0 allows 1-12) |
| S61-PollMembersOnly | sendPoll | Poll with `members_only`: in the group test chat the server refuses it (channel chats only), and the step accepts that refusal as a smoke check; in a channel the reply's `members_only` is checked (the exact field on the wire is proved by mock tests) |
| S62-PollCountryCodes | sendPoll | Poll with `country_codes` `["DE","FT"]`: the same channel-only refusal or check as S61 |
| S63-PollMediaDescription | sendPoll | Poll with description media: a photo upload, then a location (multipart without files); the reply's `media` kind is checked |
| S64-PollOptionMedia | sendPoll | Poll whose options have media: location (with `horizontal_accuracy`), venue, sticker upload with `emoji`, photo upload, and a plain option; each option's media kind is checked (emoji, coordinates and venue fields are proved by mock tests, the server does not echo them all) |
| S65-QuizExplanationMedia | sendPoll | Quiz (not anonymous) with a photo option and a text document upload as `explanation_media`; the option and explanation media kinds are checked |

#### Bot API 10.1 (S66, S67)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S66-PollOptionLink | sendPoll | Poll whose options have links (`InputMediaLink`, multipart without files), then a poll with a link and a photo upload; each option's media kind and link URL is checked |
| S67-RichMessage | sendRichMessage, editMessageText, sendRichMessageDraft | Rich message from markdown (the reply has a rich message and no text), edited to HTML rich content with `editMessageText`, cleaned up, then a rich draft; the draft works in private chats only, so in a group the step is skipped |

#### Bot API 10.2 (S68, S69)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S68-RichBlocks | sendRichMessage, sendRichMessageDraft | Rich message made of blocks (`InputRichMessage.Blocks`): heading, paragraph, preformatted, divider, mathematical expression, anchor, list, block quotation, pull quotation, table, details, map and footer, with blocks nested in a list item, a quotation and details; the block kinds of the reply are checked; cleaned up, then a draft with a thinking block (private chats only, so in a group the step is skipped). Collage and slideshow are sent by S69: the server refuses them with text blocks only (`RICH_MESSAGE_BLOCK_UNEXPECTED`) |
| S69-RichMedia | sendRichMessage, editMessageText | Rich message from markdown whose `tg://` links name the media list (`InputRichMessage.Media`), with one upload of each kind (photo, video, audio, animation, voice note; multipart): the reply has a paragraph and the five media blocks; then the five media blocks (`InputRichBlockPhoto` … `InputRichBlockVoiceNote`, each with a caption), a collage and a slideshow of two photo blocks, by the file_ids of that reply; then that message is edited to markdown with a new photo upload; cleaned up. The server takes `tg://photo`, `tg://video` (also an animation) and `tg://audio` (also a voice note) links, and refuses `tg://animation`, `tg://voice_note`, `tg://voice` (in the 10.2 trial; 10.3 also takes `tg://document`: S74); S69's animation is the MP4 fixture (the GIF fixture was refused in the live trial). Not live-proved: a draft with media (private chats only), uploads in inline results and in media blocks (galigo refuses them locally: mock tests) |

#### Bot API 10.3 (S74 rich messages, S75 reply markup; the 10.3 ephemeral changes are in `ephemeral`, S73)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S74-RichAPI103 | sendRichMessage | Rich message of blocks with the 10.3 kinds: a `buttons` row aligned center (a callback button with style `primary`, a URL button, a `copy_text` button, a disabled button), a paragraph with a button node, a compact table and an expandable block quotation holding a paragraph (the Bot API 10.5 shape); the reply's block kinds and the decoded values are checked (`VerifyRichAPI103Step`); then a markdown rich message with a `tg://document` link and a document upload in the media list (the reply has a paragraph and a document block), then a `document` block by the file_id of that reply; cleaned up. A block that decodes as unknown fails the step (it is named `unknown:<type>`). Not live-proved: the `web_app`, `login_url` and switch-inline buttons (mock tests and the slice's probes) |
| S75-ReplyMarkupAPI103 | sendMessage | Inline keyboard with the 10.3 reply markup: a callback button, a disabled button (`disabled`) and `force_reply`; the server must return the same markup as a whole value (`SendReplyMarkupEchoStep`); on a difference the error gives a safe reason (for a differing button field: the row, button and field), never the server's text; cleaned up. A button with `callback_data` and `disabled` is kept by the server as a callback button (the slice's probe), so S75 does not send one. Not live-proved: `force_reply` on a reply keyboard, the `can_send_welcome_messages` right, the draft `can_stop` and `keep_on_stop` flags (a draft to a group is refused), the `stopped_message_generation` update and the `community_chat_joined` service message (mock tests) |

#### Bot API 10.4 (S76 widgets, refusal only; S77 rich quotes; S78 share theme backdrops; S79 unique gifts)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S76-Widgets | sendWidget, sendSharedWidget, answerWidgetQuery, editMessageWidgetData, editSharedWidgetData, sendMessage | Refusal only: the server refuses `sendWidget` for the test bot (`INPUT_MEDIA_WIDGET_NOT_ALLOWED`, measured 2026-11-21 in the test group and in a private chat), so no widget is sent. Each `WidgetRefusalStep` row must get its measured 400 text: `sendWidget` (an html), `sendSharedWidget` (a fake widget id: `invalid widget identifier specified`), `answerWidgetQuery` (a fake query id: `query is too old`), `editMessageWidgetData` on a plain target message with `chat_data` (`MESSAGE_ID_INVALID`), on a missing message (the target id + 1000000: `message with widget to edit not found`) and on a fake inline message id (`invalid inline message identifier specified`), `editSharedWidgetData` (a fake widget id); the target message is cleaned up. A refusal shows that the method reached the server and took that branch, not that every field was read (the same text comes without them): the request bodies are proved by mock tests (`sender/widgets_b65f_test.go`). The rows run only in a group or supergroup and skip elsewhere (a `/run` from a private chat makes no widget call). A call the server takes fails the step; a returned message is tracked and deleted |
| S77-RichQuote | sendRichMessage, sendMessage | Rich quotes: sends a rich message with two paragraphs (the first with a bold node) and replies to it three times with `reply_parameters.quote_rich_texts` (`ReplyRichQuoteStep`): plain text, a bold node, and two quoted texts that span both paragraphs (positions 7, 7, 18, UTF-16 indexes in the joined plain text). Each reply must point to the rich message, and its `quote` must hold the same rich texts as Go values (a kind that decodes as `RichTextUnknown` fails), the sent position and `is_manual`. A fourth reply quotes text that is not in the message and must get `400 QUOTE_TEXT_INVALID` (measured 2026-11-22 in the test group). The four messages are cleaned up. Runs in an ordinary chat (private, group, supergroup), not in a channel direct messages chat. Not live-proved: a run from a private chat (a mock bot-run test; the live runs use the test group), the `ton_address` rich text kind, `paid_messages_waived`, the verifyUser / verifyChat custom description fields (mock tests) |
| S78-ShareThemeBackdrops | getChatShareThemeBackdrops | Read only (no message, no cleanup): gets the backdrops a chat share theme can use (`GetChatShareThemeBackdropsStep`). The step fails on a duplicate id or on a color outside 0..0xFFFFFF; an empty list and an empty name are valid replies. Evidence: the count, the smallest and largest id (absent for an empty list) and the number of empty names. Measured 2026-11-22: 80 backdrops, ids 0..79, not sorted. Not live-proved (mock tests only): a chat with a share theme (`ChatFullInfo.share_theme`), a TON wallet card in a private chat (`ChatFullInfo.ton_wallet_card`), the `ton_wallet_transfer` service message |
| S79-UniqueGift | getUniqueGift, deleteBusinessAccountGift | No message, runs in any chat. `GetUniqueGiftStep` gets the public unique gift `PlushPepe-1`: the reply must have that name, a `gift_id`, a base name and a number of 1 or more (evidence: the name, the `gift_id` and the number); then `zzNoSuchGift-1` must be refused with a 400 that contains `gift not found`. `DeleteBusinessAccountGiftStep` is refusal only (the test bot has no business connection): a guard first calls `getBusinessConnection` with the fake id `zzNoSuchConnection`, which must be refused with exactly 400 `Bad Request: business connection not found` (else the delete is not sent); then the delete with that id and the fake owned gift id `zzNoSuchGift` must get the same refusal (measured 2026-11-23). The guard call is not a covered method. Not live-proved (mock tests only): a successful delete, the optional `UniqueGift` fields (`is_premium`, `is_from_blockchain`, `publisher_chat`, `colors`, `is_burned`) and `Gift.publisher_chat` |

#### Bot API 10.5 (S82 setMySettings with no parameters)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S82-SetMySettingsNoOp | setMySettings | No message, runs in any chat. `SetMySettingsNoOpStep` calls `setMySettings` once with no parameters, which changes no setting of the test bot; the step passes when the server answers with no error (the `result` value is not read). Not live-proved: the 15 parameters, the callback query mode and `Message.write_access_allowed` (with the 10.5 `inviter`) are proved by mock tests only (`sender/bot_settings_b143b_test.go`, `tg/write_access_b143b_test.go`), because a live run must not change the test bot's settings and the service message cannot be made on demand. |

#### Suggested posts (S71, S72)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S71-SuggestedPostParameters | sendMessage, sendPhoto | `suggested_post_parameters` (Bot API 9.2) on the JSON path (`sendMessage`) and the form path (`sendPhoto` upload), unpaid and with a price. The test chat is not a channel direct messages chat, so the server must refuse each call with 400 and a text that shows what it parsed (wrong chat; invalid Stars amount); a call the server takes fails the step, and the cleanup deletes the message |
| S72-DecideSuggestedPost | sendMessage, approveSuggestedPost, declineSuggestedPost | `approveSuggestedPost` (with `send_date`) and `declineSuggestedPost` (with `comment`) (Bot API 9.2) on a plain message the scenario sends, and on a message id after it that holds no message. The test chat is not a channel direct messages chat, so the server must refuse each call with 400: `message can't be used in the method` for the plain message, `suggested post not found` for the missing one. The two texts show that `message_id` reached the server; a call the server takes fails the step; the cleanup deletes the message |

S71 and S72 run in `--run suggested-posts` and `--run all`. A successful suggested post, approval or decline needs a channel direct messages chat, which the testbot does not have: approve and decline count as covered through S72's refusal-only run, and a successful call is proved by the mock tests only (`sender/suggested_post_b48c2_test.go`).

#### Ephemeral messages (S73)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S73-EphemeralMessages | sendMessage, sendPhoto, editEphemeralMessageText, editEphemeralMessageReplyMarkup, editEphemeralMessageCaption, editEphemeralMessageMedia, deleteEphemeralMessage | First an ephemeral reply to an unknown callback query without `chat_id` (Bot API 10.4) must be refused with 400 `query is too old and response timeout expired or query ID is invalid` (`tg.ErrCallbackExpired`). Then `ephemeral_message_parameters` (10.3) with `receiver_user_id` = the first admin (`TESTBOT_ADMINS`) on the JSON path (`sendMessage`) and the form path (`sendPhoto` upload): the reply must have `message_id` 0, an `ephemeral_message_id` and `receiver_user` = the admin. Each is then edited with the 10.3 changes: the text message to a rich message (`rich_message`, Markdown with an uploaded photo), then its inline keyboard; the photo's caption with `show_caption_above_media`, then its media (an upload). The cleanup deletes both with `deleteEphemeralMessage`. A message posted for everyone fails the step, and the cleanup deletes it |

S73 runs in `--run ephemeral` and `--run all`. The two sends need the bot to be an administrator of the test chat (an administrator bot can send an ephemeral message to any non-bot member at any time); otherwise the scenario is skipped after the reply step. S73 shows that Telegram accepts the sends for the named receiver, accepts the edits and the deletes and refuses the unknown callback query; it does not show what the admin's app displays. The server gives the same refusal when `chat_id` is set, so only the mock tests check that galigo leaves `chat_id` out. In the same way the server answers True to an edit even when a value has the wrong type (it accepts a `show_caption_above_media` that is not a Boolean), so only the mock tests prove what galigo sends: `rich_message`, `show_caption_above_media` and the rich upload in `sender/ephemeral_edit_b65b_test.go`, the media upload in `sender/api102c_test.go`. A successful ephemeral reply to a callback query needs a real button press (interactive): the mock tests check galigo's request and its handling of a fake success only.

#### Reply family (S81)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S81-ReplyFamily | sendMessage, forwardMessage, deleteMessage | A source message in the test chat (it starts with an emoji). Its forward to the same chat must have a `forward_origin` of type `user` with the bot as `sender_user` and the source's date. A reply with a plain-text quote (`quote` "quote-target", `quote_position` 43, the UTF-16 offset) must come back with the same quote text and position and `is_manual`. An external reply in the first admin's private chat to the source must have an `external_reply` whose origin is the same user origin; its `chat` and `message_id`, when present, must name the source (on a supergroup they must be present). Errors and evidence name no user id; the evidence keys are `origin_type`, `quote_matches`, `position`, `is_manual`, `reply_chat_set` and `reply_message_id_set` |

S81 runs in `--run reply-family` and `--run all`; it is not in `core`. The external reply sends one message to the first admin's private chat (`TESTBOT_ADMINS`), and the cleanup deletes it. The run's chat must be a group or a supergroup (only a supergroup is proved live): a private run chat skips S81 at the external reply, and a channel skips S81 at the forward (a skip ends the scenario).

#### Interactive (opt-in, excluded from `--run all`)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S12-CallbackQuery | sendMessage, answerCallbackQuery | Send inline keyboard, wait for user click, answer callback |

Interactive scenarios require a human to click buttons in the chat. They are excluded from `--run all` to keep CI pipelines non-interactive. Run explicitly with `--run interactive`.

#### Webhook (opt-in, excluded from `--run all`)

| Scenario | Methods | Description |
|----------|---------|-------------|
| S13-WebhookLifecycle | setWebhook, getWebhookInfo, deleteWebhook | Backup → set → verify → delete → verify → restore |
| S14-GetUpdates | getUpdates | Non-blocking getUpdates call (timeout=0) |

Webhook scenarios are excluded from `--run all` to avoid disrupting production webhooks. Run explicitly with `--run webhook`.

### Method Coverage

Current registry: **113 target methods** across 4 categories (messaging, chat-admin, extended, legacy).

`--status` reports 104 covered methods and 10 missing. 103 of the 113 registry methods have a scenario (the five widget methods of S76, `approveSuggestedPost` and `declineSuggestedPost` of S72, `deleteBusinessAccountGift` of S79 and `getBusinessAccountGifts` of S80 are refusal-only); the 104th covered method, `getUserProfileAudios` (S39), is not in the registry. The 10 missing methods have no live scenario, and mock tests cover them: `getManagedBotToken`, `replaceManagedBotToken`, `getManagedBotAccessSettings` and `setManagedBotAccessSettings` need a managed bot (`sender/managed_bots_test.go`); `answerGuestQuery` needs a guest summon (`sender/guest_test.go`); `getUserPersonalChatMessages` needs a user with a personal channel (`sender/methods_test.go`); `answerChatJoinRequestQuery` and `sendChatJoinRequestWebApp` need a join request query, which only a chat's guard bot receives (`sender/joinreq101b_test.go`); `approveChatJoinRequest` and `declineChatJoinRequest` need a pending join request, which needs a second user account (`sender/joinreq_b50_test.go`). Checklists (S24) require Premium and are excluded from `--run all` but available via `--run checklists`.

### Test Fixtures

All media fixtures are embedded via `go:embed` in `cmd/galigo-testbot/fixtures/`. Generated with pure Go standard library (no external dependencies like ffmpeg):

| File | Format | Size | Description |
|------|--------|------|-------------|
| `photo.jpg` | JPEG | 791B | 100x100 red square (`image/jpeg`) |
| `animation.gif` | GIF | 317B | 100x100 2-frame red/blue (`image/gif`) |
| `sticker.png` | PNG | 1.9KB | 512x512 color gradient (`image/png`) |
| `audio.mp3` | MP3 | 2.1KB | 5 silent MPEG1 Layer3 frames (raw bytes) |
| `voice.ogg` | OGG Opus | 124B | 3 OGG pages with 1 silent Opus frame (raw bytes) |
| `video.mp4` | MP4/H.264 | 663B | 320x240 single black frame (minimal ftyp+moov+mdat) |
| `videonote.mp4` | MP4/H.264 | 663B | 240x240 square single black frame (for video notes) |

### Cleanup

Steps track what they create: messages (`TrackMessage`), sticker sets (`TrackStickerSet`), member tags (`SetChatMemberTagStep`) and ephemeral messages (`SendEphemeralStep`, S73). A scenario's `CleanupStep` deletes the messages, sticker sets and ephemeral messages (`deleteEphemeralMessage`) and clears the tags. It keeps every item whose delete fails and then fails, naming each item; a 429 makes the runner repeat the step. An item's name holds no user id: a positive chat id (a user, or a user's private chat with the bot) prints `private`, and a member tag names its member `user` (`member tag private/user`) (B-124).

When a scenario stops before all its steps succeed (a failed step, a skip, the message budget, the scenario timeout, a cancelled context) or a step panics, the runner deletes everything still tracked. After an early stop it also adds the step `cleanup after stop` to the report. A panic still ends the run and no report is written, so the log is the only record of that cleanup. If an item cannot be deleted, the scenario fails and the step names the item. An item that failed with a permanent Telegram error (not 429 and not 500–504, see `APIError.IsRetryable`) is then no longer tracked; other failures stay tracked for a later cleanup, except ephemeral messages: an ephemeral message id may be reused, so the runner drops every ephemeral message still tracked when the next scenario starts, and does not delete it then.

The message budget (`TESTBOT_MAX_MESSAGES_PER_RUN`) counts every message and ephemeral message a step reports, also when the step then fails. A step that fails after it sent reports every message id it got back. After a 429 repeat the report lists only the last attempt, but the budget counts every attempt. One step can send more than the budget has left. A step that gets a 429 is not repeated once the budget is used. A scenario that reaches the budget before its `CleanupStep` stops, and the runner deletes what it left tracked.

Ctrl-C (SIGINT) and SIGTERM during `--run` (also `--run interactive`):

- During a scenario's step or its pace: the scenario stops, and the runner tries once to delete what it tracked (a failed delete is named in the report, and the item may stay in the chat). No further scenario starts. The report is saved as failed, and the exit code is 1. This is also true when the step reports the cancelled call as a skip.
- After the handler is registered and before the first scenario: an empty report is saved as failed, and the exit code is 1.
- Between two scenarios, before the next one is admitted: no further scenario starts, the report is saved as failed, and the exit code is 1. What earlier passed scenarios still track stays, with no report line. A signal just after a scenario is admitted fails that scenario, and its cleanup after stop deletes those items (ephemeral messages excepted).
- After the last scenario's last step and its pace, until the report is finalized: no work is left to stop, but the report is saved as failed, and the exit code is 1.
- During the report save or the summary: the report and the exit code do not change.
- A further signal, after the earlier signal handling is restored (this happens asynchronously): it ends the testbot when that handling ends the process, so the cleanup and the report can be cut short.
- If SIGINT was ignored when the testbot started, the first SIGINT still stops the run as above; a later SIGINT is ignored again.
- SIGHUP (a closed terminal) still ends `--run` with no cleanup.

Limits: a scenario whose steps all succeed but leaves something tracked keeps it for a later `CleanupStep` (an ephemeral message is dropped without a report when the next scenario starts); restore steps (webhook, chat title, photo, permissions) are not run after an early stop.

### Evidence Reports

Each test run generates a JSON report in `var/reports/`:

```json
{
  "run_id": "20260127-153819",
  "start_time": "2026-01-27T15:38:19Z",
  "success": true,
  "scenarios": [
    {
      "scenario_name": "S0-Smoke",
      "covers": ["getMe", "sendMessage", "deleteMessage"],
      "success": true,
      "duration": "3.755s",
      "steps": [
        {
          "step_name": "getMe",
          "method": "getMe",
          "success": true,
          "duration": "83ms",
          "evidence": {"username": "my_bot", "id": 123456789}
        }
      ]
    }
  ]
}
```

The report, the summary, the `/run` reply and the testbot log print `private` in place of a user id: each configured admin id (`TESTBOT_ADMINS`), the test chat id (`TESTBOT_CHAT_ID`) when it is positive, and the run's own chat, admin and test user ids, wherever one appears as a whole ASCII number in an error, a skip reason or a string of the step evidence (B-188). A step still gets the original error, so a step that checks the server's text is not changed. A different number that equals such an id prints `private` too. In the `getUserGifts` error (S80) the first admin id already reads `[user]` (B-145); that earlier scrub matches a part of a number, so the whole-number rule holds for the text after it.

The same outputs print `[REDACTED]` for each piece of the bot token (B-116): the report, the summary, both `/run` replies (an unknown suite name and the summary) and the testbot's slog log lines, also in `file_ids` and a webhook URL in the step evidence. It is the rule of the library's token scrub (B-71): every run of 4 or more bytes that is a piece of the token, or of its escaped or decoded forms, is replaced. The ids are replaced first, then the token: a token byte next to a replaced id can stay visible (at most 3 bytes on each side of `private`), and `private` can be partly replaced when a token piece matches it. Other text that shares 4 bytes with the token is replaced too, for example a number, a file id, the report path or the `Test Run:` id in the `/run` summary reply. The run id is not changed in the saved report (`run_id`) and in the `--run` summary on stdout (`Test Run:`). Go's standard `log` output of `net/http` is not changed. A step still gets the original values. In the evidence only a string, `map[string]any`, `[]any`, `[]string` and `[]map[string]any` are walked: a struct's string fields and the values of a `map[string]string` are not changed, so a step must not put the token in them. A number is not changed either: getMe's `id` is the bot id (the token's part before `:`) and prints as it is. The log and the `/run` summary reply scrub text that is already scrubbed, so there `[REDACTED]` or `private` can be partly replaced again (for example `[RED[REDACTED]D]`). The marker is fixed text: when the token itself holds a piece of `[REDACTED]`, that piece is in the output.

### Testbot Architecture

```
cmd/galigo-testbot/
├── main.go         # CLI entry, flag parsing, suite dispatch
├── engine/
│   ├── scenario.go      # Scenario, Step, Runtime (AdminUserID, ChatCtx), SenderClient interface
│   ├── steps.go         # Core step implementations (GetMeStep, SendPhotoStep, etc.)
│   ├── steps_chat_admin.go # Chat admin steps (GetChat, SetChatTitle, Pin, Polls, Forum)
│   ├── steps_extended.go   # Extended steps (Stickers, Stars, Gifts, Checklists)
│   ├── steps_geo.go        # Geo steps (SendLocation, SendVenue, SendContact)
│   ├── steps_misc.go       # Misc steps (SendDice, SetMessageReaction, GetUserProfilePhotos, GetUserChatBoosts)
│   ├── steps_bulk.go       # Bulk steps (SeedMessages, ForwardMessages, CopyMessages, DeleteMessages)
│   ├── steps_chat_settings.go # Chat settings (SetChatPhoto, SetChatPermissions with save/restore)
│   ├── steps_bot_config.go    # Bot identity steps (commands, profile, admin rights)
│   ├── steps_api94.go         # Bot API 9.4 steps (styled buttons, profile audios, video qualities)
│   ├── steps_api95.go         # Bot API 9.5 steps (date_time entity, member tags, message streaming)
│   ├── steps_api96.go         # Bot API 9.6 steps (polls, quizzes, poll option replies, prepared buttons)
│   ├── steps_api100.go        # Bot API 10.0 steps (reaction deletes, can_react_to_messages, admins with bots, empty draft, live photos, polls)
│   ├── steps_api101.go        # Bot API 10.1 rich message steps (SendRichMessageStep, EditMessageRichStep, SendRichMessageDraftStep)
│   ├── steps_api102.go        # Bot API 10.2 rich media blocks step (SendRichMediaBlocksStep)
│   ├── steps_api103.go        # Bot API 10.3 steps (VerifyRichAPI103Step, SendRichDocumentBlockStep; S74; SendReplyMarkupEchoStep; S75)
│   ├── steps_paid_media.go    # Paid media step (sendPaidMedia, S70)
│   ├── steps_suggested_post.go # Suggested post steps: parameters (sendMessage, sendPhoto; S71), approve and decline (S72)
│   ├── steps_ephemeral.go # Ephemeral message steps: send to the admin (sendMessage, sendPhoto), edit (the four edit methods), reply without chat_id (S73)
│   ├── steps_widgets.go   # Bot API 10.4 widget refusal step (WidgetRefusalStep; S76)
│   ├── steps_quote104.go  # Bot API 10.4 rich quote reply step (ReplyRichQuoteStep; S77)
│   ├── steps_share104.go  # Bot API 10.4 share theme backdrops step (GetChatShareThemeBackdropsStep; S78)
│   ├── steps_gift104.go   # Bot API 10.4 unique gift steps (GetUniqueGiftStep, DeleteBusinessAccountGiftStep; S79)
│   ├── steps_owned_gifts.go # Owned gift list steps (GetBusinessAccountGiftsStep, GetUserGiftsStep, GetChatGiftsStep; S80)
│   ├── steps_api105.go    # Bot API 10.5 setMySettings step (SetMySettingsNoOpStep; S82)
│   ├── steps_replies.go   # Reply family steps (ReplyQuoteStep, ExternalReplyStep; ForwardMessageStep.CheckOrigin is in steps.go; S81)
│   ├── errors.go        # SkipError for graceful prerequisite handling
│   ├── require.go       # RequireAdmin, RequireCanChangeInfo, RequireCanRestrict, etc.
│   ├── fixtures.go      # MinimalPNG inline fixture for chat photo tests
│   ├── runner.go        # Scenario executor with timing, error handling, skip support
│   └── adapter.go       # SenderAdapter: wraps sender.Client to SenderClient interface
├── suites/
│   ├── core.go        # Core scenarios (S0-S5, incl. S3 ParseMode)
│   ├── media.go       # Media scenarios (S6-S11, S36 multipart ParseMode, S55-S56 by file_id)
│   ├── keyboards.go   # Phase C scenarios (S10+)
│   ├── chat_admin.go  # Phase D scenarios (S15-S19)
│   ├── stickers.go    # Phase E: Sticker lifecycle (S20)
│   ├── stars.go       # Phase E: Stars + Invoice (S21-S22), Paid media (S70)
│   ├── gifts.go       # Phase E: Gifts (S23, S80)
│   ├── checklists.go  # Phase E: Checklists (S24, Premium)
│   ├── extras.go      # Phase F: Extras (S25-S32: geo, bulk, reactions, user info, chat settings)
│   ├── bot_config.go  # Phase G: Bot identity (S33-S35: commands, profile, admin defaults)
│   ├── api94.go       # Phase H: Bot API 9.4 (S38-S42: styled buttons, profile audios, video qualities)
│   ├── api95.go       # Bot API 9.5 (S44-S46: date_time entity, member tags, message streaming)
│   ├── api96.go       # Bot API 9.6 (S47-S50: polls, quizzes, poll option replies, prepared buttons)
│   ├── api100.go      # Bot API 10.0 (S51-S54, S57-S65: reaction deletes, can_react_to_messages, admins with bots, empty draft, live photos, polls)
│   ├── api101.go      # Bot API 10.1 (S66: poll option links, S67: rich messages)
│   ├── api102.go      # Bot API 10.2 (S68: rich message blocks, S69: rich message media)
│   ├── api103.go      # Bot API 10.3 (S74: rich message buttons, button nodes, compact tables, expandable quotations, document blocks; S75: reply markup)
│   ├── api104.go      # Bot API 10.4 (S76: the five widget methods, refusal only; S77: rich quotes; S78: share theme backdrops; S79: unique gifts)
│   ├── api105.go      # Bot API 10.5 (S82: setMySettings with no parameters)
│   ├── suggested_post.go # Suggested posts, Bot API 9.2 (S71, S72)
│   ├── ephemeral.go   # Ephemeral messages, Bot API 10.3/10.4 (S73)
│   ├── replies.go     # Reply family: forward origin, plain-text quote, external reply (S81)
│   ├── interactive.go # Interactive scenarios (S12, opt-in)
│   └── webhook.go     # Webhook scenarios (S13-S14, opt-in)
├── fixtures/
│   ├── fixtures.go # go:embed declarations and accessor functions
│   ├── photo.jpg, animation.gif, sticker.png, audio.mp3, voice.ogg
├── config/         # Environment variable loading + .env parser
├── evidence/       # JSON report generation and formatting
├── registry/       # Target method list and coverage checking (113 methods)
└── cleanup/        # Message cleanup utilities
```

### Adding a New Acceptance Test Scenario

1. **Add step** in `engine/steps.go`:
   <!-- go-check: skip a sketch of a type in package engine; the real one is cmd/galigo-testbot/engine/steps_geo.go -->
   ```go
   type SendLocationStep struct {
       Latitude, Longitude float64
   }
   func (s *SendLocationStep) Name() string { return "sendLocation" }
   func (s *SendLocationStep) Execute(ctx context.Context, rt *Runtime) (*StepResult, error) {
       // Call rt.Sender, track message, return evidence
       // on an error after a send, return the result with the ids sent
   }
   ```

2. **Add interface method** in `engine/scenario.go` `SenderClient` interface

3. **Add adapter** in `engine/adapter.go`

4. **Create scenario** in `suites/`:
   <!-- go-check: decls -->
   ```go
   import "github.com/prilive-com/galigo/cmd/galigo-testbot/engine"

   func S10_Location() engine.Scenario {
       return &engine.BaseScenario{
           ScenarioName:   "S10_Location",
           CoveredMethods: []string{"sendLocation"},
           ScenarioSteps:  []engine.Step{&engine.SendLocationStep{Latitude: 51.5007, Longitude: -0.1246}, &engine.CleanupStep{}},
       }
   }
   ```

5. **Register suite** in `suiteScenarios` (`main.go`; both `--run` and `/run` use it), add its row to `b49Routes` in `main_suites_b49_test.go`, and add every new label (and every new name `isInteractiveSuite` accepts) to `availableSuites` and `b49SuiteList`: the `-run` flag help and the `/run` usage reply print `availableSuites`, and `TestB126_AvailableSuitesIsEveryRoute` fails if a name is missing. Add it to `/help` and to the run commands above, with a description, if operators should see it there. A suite that `--run all` runs also goes into `showCoverageStatus` and `handleStatus` (`main.go`; `TestB48C1_StatusListsCoverAll` checks them)

6. **Add target method** in `registry/registry.go` if not already listed

### Adding a New Test Fixture

For formats with Go stdlib support (image/jpeg, image/gif, image/png):
1. Write a generator script (see project history for examples)
2. Run it to generate the binary file
3. Place in `cmd/galigo-testbot/fixtures/`
4. Add `//go:embed` directive and accessor functions in `fixtures.go`

For binary formats without Go stdlib support (MP3, OGG), construct minimal valid files using raw byte sequences by studying the format specification to find the smallest valid structure.
