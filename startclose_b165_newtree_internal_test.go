package galigo

// B-165 white-box Bot row RB6w: a Start admitted before Close reaches the receiver only after Close's first Stop
// and starts a loop. Close must stop that loop (its second Stop) before it closes the updates channel.

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestB165RB6wCloseStopsLateLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		rt := newB165BotRT(0, 1)
		b := b165Bot(t, rt, &b162BotLog{}, false)
		defer func() { cancel(); _ = b.sender.Close() }()
		b.startMu.Lock()
		b.starts.Add(1)
		b.startMu.Unlock()
		var doneOnce sync.Once
		startDone := func() { doneOnce.Do(b.starts.Done) }
		defer startDone() // a failed check before startDone must not leave Close in starts.Wait
		closed := b162BotGo(func() { _ = b.Close() })
		synctest.Wait()
		require.NoError(t, b.receiver.Start(ctx), "the admitted Start reaches the receiver after Close's first Stop")
		b165BotEntered(t, rt.getEntered[0], "getUpdates call 1 did not begin")
		startDone()
		synctest.Wait()
		time.Sleep(time.Hour)
		synctest.Wait()
		assert.False(t, b162BotDone(closed), "Close returned while the late loop was in its request")
		assert.True(t, b162Open(b.updates), "updates channel closed while the late loop was in its request")
		rt.getRelease[0] <- "[]"
		require.True(t, b165Within(closed, time.Hour), "Close after the late loop exited")
		assert.False(t, b.receiver.Running(), "Running after Close")
		assert.True(t, b162Closed(b.updates), "updates channel after Close")
	})
}
