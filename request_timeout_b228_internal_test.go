package galigo

// B-228: galigo.WithRequestTimeout. The rows and their ids follow the slice's test plan (T6, T9b).

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const b228Token = "123456:b228-token-not-real"

// b228BaseURL points the Bot's sender at a test server (test only: galigo has no base-URL option).
func b228BaseURL(u string) Option {
	return func(c *botConfig) {
		c.senderConfig.BaseURL = u
	}
}

func b228Bot(t *testing.T, opts ...Option) *Bot {
	t.Helper()
	b, err := New(b228Token, opts...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = b.Close() })
	return b
}

// b228Foreign is the panic value of the dial guard.
type b228Foreign string

// b228Guard returns a caller context (15 s deadline) whose trace stops any connection to a host other than the test
// server's: GetConn runs on the caller's goroutine before a dial is queued, so the panic stops the dial.
func b228Guard(t *testing.T, srvURL string) context.Context {
	t.Helper()
	host := strings.TrimPrefix(srvURL, "http://")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(hostPort string) {
			if hostPort != host {
				panic(b228Foreign(hostPort))
			}
		},
	})
}

// b228GetMe calls GetMe through the Bot's sender and turns a dial-guard panic into a failed row.
func b228GetMe(t *testing.T, b *Bot, ctx context.Context) (err error) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("the request left the test server: %v", p)
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	_, err = b.Sender().GetMe(ctx)
	return err
}

// --- T6a: the option sets the sender's field only ---

func TestB228T6a(t *testing.T) {
	none := b228Bot(t)
	t.Run("none", func(t *testing.T) {
		assert.Equal(t, 30*time.Second, none.config.senderConfig.RequestTimeout)
	})
	for _, row := range []struct {
		name string
		d    time.Duration
	}{{"1500ms", 1500 * time.Millisecond}, {"0", 0}, {"-2s", -2 * time.Second}} {
		t.Run(row.name, func(t *testing.T) {
			b := b228Bot(t, WithRequestTimeout(row.d))
			assert.Equal(t, row.d, b.config.senderConfig.RequestTimeout, "the value is kept as given")
		})
	}
	t.Run("receiver", func(t *testing.T) {
		b := b228Bot(t, WithRequestTimeout(1500*time.Millisecond))
		assert.Equal(t, none.config.receiverConfig, b.config.receiverConfig)
		assert.Equal(t, none.config.mode, b.config.mode)
		assert.Equal(t, none.config.pollingTimeout, b.config.pollingTimeout)
		assert.Equal(t, none.config.pollingLimit, b.config.pollingLimit)
		assert.Equal(t, none.config.pollingMaxErrors, b.config.pollingMaxErrors)
	})
}

// --- T6b: the value reaches the Bot's real sender ---

func TestB228T6b(t *testing.T) {
	var hits atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits.Add(1)
		<-release
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // runs before srv.Close
	b := b228Bot(t, b228BaseURL(srv.URL), WithRequestTimeout(200*time.Millisecond))
	ctx := b228Guard(t, srv.URL)
	start := time.Now()
	err := b228GetMe(t, b, ctx)
	elapsed := time.Since(start)
	require.Error(t, err)
	assert.Less(t, elapsed, 2*time.Second, "ended on the option's limit, not the 10 s header timeout")
	assert.Contains(t, err.Error(), "Client.Timeout")
	var ne net.Error
	if assert.ErrorAs(t, err, &ne) {
		assert.True(t, ne.Timeout())
	}
	assert.NoError(t, ctx.Err(), "the caller's context must still be live")
	assert.Equal(t, int32(1), hits.Load(), "the request reached the test server")
}

// --- T9b: the option changes one field only ---

func TestB228T9bOneField(t *testing.T) {
	b0 := b228Bot(t)
	b1 := b228Bot(t, WithRequestTimeout(1500*time.Millisecond))
	got := b1.config
	got.senderConfig.RequestTimeout = b0.config.senderConfig.RequestTimeout
	assert.Equal(t, b0.config, got)
}
