package galigo_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo"
)

// b173Init is galigo.ErrBotClosed as it was when package galigo was initialised (B-173).
var b173Init = galigo.ErrBotClosed

// B-173 R4: a user outside the package checks a Start after Close with errors.Is. The context is cancelled before
// Start and the webhook delete is off, so no request can be sent even if the refusal were missing.
func TestB173StartAfterClose(t *testing.T) {
	bot, err := galigo.New("123456789:ABCdefGHIjklMNOpqrSTUvwxYZ", galigo.WithPolling(30, 100))
	require.NoError(t, err)
	require.NoError(t, bot.Close())
	defer bot.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = bot.Start(ctx)
	require.ErrorIs(t, err, galigo.ErrBotClosed)
	assert.Same(t, b173Init, err)
	assert.EqualError(t, galigo.ErrBotClosed, "galigo: Start after Close")
	assert.Equal(t, reflect.TypeFor[error](), reflect.TypeOf(&galigo.ErrBotClosed).Elem())
}

// B-173 R8: an open bot started with an already cancelled context keeps the receiver's result (nil: the loop starts
// and stops before its first request), never ErrBotClosed.
func TestB173OpenBotStartKeepsResult(t *testing.T) {
	bot, err := galigo.New("123456789:ABCdefGHIjklMNOpqrSTUvwxYZ", galigo.WithPolling(30, 100))
	require.NoError(t, err)
	defer func() { _ = bot.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = bot.Start(ctx)
	assert.NoError(t, err, "Start on an open bot")
	assert.NotErrorIs(t, err, galigo.ErrBotClosed, "Start on an open bot")
}
