// Package testutil provides testing utilities for galigo.
//
// This package is intended for internal testing only and should not be imported
// by external packages.
//
// # Mock Telegram Server
//
// [NewMockServer] starts a mock Telegram Bot API server for a test.
// [MockTelegramServer.OnMethod] registers a handler for a method and path, and
// [MockTelegramServer.BaseURL] is the API base URL to give the client.
//
// # Request Capture
//
// All requests are captured automatically. [MockTelegramServer.LastCapture]
// returns the last one; check it with [Capture.AssertMethod] and
// [Capture.AssertJSONField].
//
// # Fake Sleeper
//
// [FakeSleeper] records sleep calls without sleeping.
//
// # Test Fixtures
//
// Common test data: [TestToken], [TestChatID], [TestUser] and [TestMessage].
//
// The section "Test Infrastructure" of docs/testing.md has compiled examples
// of these helpers.
package testutil
