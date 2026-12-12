package sender

// B-228: WithRequestTimeout. The rows and their ids follow the slice's test plan (T1-T5, T8, T9).

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/tg"
)

const (
	b228Opt   = 1500 * time.Millisecond // the option's value in the field rows
	b228Cfg   = 7 * time.Second         // NewFromConfig's own, non-default RequestTimeout
	b228Short = 200 * time.Millisecond  // the option's value in the timing rows
	b228Fast  = 2 * time.Second         // a timing row must end before this
	b228Guard = 15 * time.Second        // the caller's deadline: longer than the 10 s transport limits
)

var b228Ctors = []string{"new", "config"}

// b228New builds a client with New, or with NewFromConfig from a config whose RequestTimeout is b228Cfg.
func b228New(t *testing.T, ctor, base string, opts ...Option) *Client {
	t.Helper()
	var c *Client
	var err error
	if ctor == "new" {
		c, err = New(b194Token, append([]Option{WithBaseURL(base)}, opts...)...)
	} else {
		cfg := DefaultConfig()
		cfg.Token = tg.SecretToken(b194Token)
		cfg.BaseURL = base
		cfg.RequestTimeout = b228Cfg
		c, err = NewFromConfig(cfg, opts...)
	}
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// b228Base is the timeout a constructor starts from.
func b228Base(ctor string) time.Duration {
	if ctor == "new" {
		return 30 * time.Second
	}
	return b228Cfg
}

// b228BuiltIn checks that c uses a built-in client (an *http.Transport, not a test client) with Timeout want.
func b228BuiltIn(t *testing.T, c *Client, want time.Duration) {
	t.Helper()
	require.NotNil(t, c.httpClient)
	_, ok := c.httpClient.Transport.(*http.Transport)
	assert.True(t, ok, "built-in transport")
	assert.Equal(t, want, c.httpClient.Timeout, "http.Client.Timeout")
}

// b228Guarded returns a caller context with the b228Guard deadline.
func b228Guarded(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), b228Guard)
	t.Cleanup(cancel)
	return ctx
}

// b228TotalTimeout checks that a call ended early on the client's total timeout, while the caller's context lived.
func b228TotalTimeout(t *testing.T, ctx context.Context, err error, elapsed time.Duration) {
	t.Helper()
	require.Error(t, err)
	assert.Less(t, elapsed, b228Fast, "ended on the option's limit, not a 10 s transport limit or the guard")
	assert.Contains(t, err.Error(), "Client.Timeout")
	var ne net.Error
	if assert.True(t, errors.As(err, &ne), "net.Error in %v", err) {
		assert.True(t, ne.Timeout())
	}
	assert.NoError(t, ctx.Err(), "the caller's context must still be live")
}

// --- T1: which client and which timeout ---

func TestB228T1(t *testing.T) {
	for _, ctor := range b228Ctors {
		base := b228Base(ctor)
		none, set := "T1a", "T1b"
		if ctor == "config" {
			none, set = "T1c", "T1d"
		}
		t.Run(ctor, func(t *testing.T) {
			t.Run(none, func(t *testing.T) {
				c := b228New(t, ctor, "http://b228.invalid")
				assert.Equal(t, base, c.config.RequestTimeout)
				b228BuiltIn(t, c, base)
			})
			t.Run(set, func(t *testing.T) {
				c := b228New(t, ctor, "http://b228.invalid", WithRequestTimeout(b228Opt))
				assert.Equal(t, b228Opt, c.config.RequestTimeout)
				b228BuiltIn(t, c, b228Opt)
			})
			for _, row := range []struct {
				id string
				d  time.Duration
			}{{"T1e", 0}, {"T1f", -2 * time.Second}} {
				t.Run(row.id, func(t *testing.T) {
					c := b228New(t, ctor, "http://b228.invalid", WithRequestTimeout(row.d))
					assert.Equal(t, row.d, c.config.RequestTimeout, "the value is kept as given")
					b228BuiltIn(t, c, row.d)
				})
			}
			for _, row := range []struct {
				id          string
				customFirst bool
			}{{"T1g", true}, {"T1h", false}} {
				t.Run(row.id, func(t *testing.T) {
					custom := &http.Client{Timeout: 75 * time.Millisecond}
					opts := []Option{WithRequestTimeout(b228Opt), WithHTTPClient(custom)}
					if row.customFirst {
						opts = []Option{WithHTTPClient(custom), WithRequestTimeout(b228Opt)}
					}
					c := b228New(t, ctor, "http://b228.invalid", opts...)
					t.Run("client", func(t *testing.T) {
						assert.Same(t, custom, c.httpClient, "the custom client is used as given")
						assert.Equal(t, 75*time.Millisecond, custom.Timeout, "the custom client is not changed")
					})
					t.Run("config", func(t *testing.T) {
						assert.Equal(t, b228Opt, c.config.RequestTimeout)
					})
				})
			}
			t.Run("T1i", func(t *testing.T) {
				c := b228New(t, ctor, "http://b228.invalid", WithHTTPClient(nil), WithRequestTimeout(b228Opt))
				assert.Equal(t, b228Opt, c.config.RequestTimeout)
				b228BuiltIn(t, c, b228Opt)
			})
			if ctor == "new" {
				t.Run("T1j", func(t *testing.T) {
					c := b228New(t, ctor, "http://b228.invalid", WithRequestTimeout(b228Opt),
						WithRequestTimeout(2500*time.Millisecond))
					assert.Equal(t, 2500*time.Millisecond, c.config.RequestTimeout, "the last option wins")
					b228BuiltIn(t, c, 2500*time.Millisecond)
				})
			}
		})
	}
	// T1k: NewFromConfig keeps a cfg value <= 0 as given (no option).
	for _, row := range []struct {
		name string
		d    time.Duration
	}{{"0", 0}, {"-2s", -2 * time.Second}} {
		t.Run("T1k/"+row.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Token = tg.SecretToken(b194Token)
			cfg.BaseURL = "http://b228.invalid"
			cfg.RequestTimeout = row.d
			c, err := NewFromConfig(cfg)
			require.NoError(t, err)
			t.Cleanup(func() { _ = c.Close() })
			assert.Equal(t, row.d, c.config.RequestTimeout)
			b228BuiltIn(t, c, row.d)
		})
	}
}

// --- T2-T5: behaviour ---

func TestB228T2NoHeaders(t *testing.T) {
	for _, ctor := range b228Ctors {
		t.Run(ctor, func(t *testing.T) {
			s := newB194Srv(t, false, false, b194Stall)
			c := b228New(t, ctor, s.srv.URL, WithRequestTimeout(b228Short),
				WithCircuitBreakerSettings(b194NeverTrip()))
			ctx := b228Guarded(t)
			start := time.Now()
			err := b194Call(t, c, ctx)
			b228TotalTimeout(t, ctx, err, time.Since(start))
			b194Site(t, err, b194SiteDo)
			assert.Equal(t, int32(1), s.hits.Load())
			assert.Equal(t, b194F, c.breaker.Counts(), "the timeout is a breaker failure")
		})
	}
}

func TestB228T3StalledBody(t *testing.T) {
	s := newB194Srv(t, false, false, b194HeadersThenStall)
	// 1 s, not b228Short: the headers must arrive before the limit fires, also on a slow runner (c3 O-C3-01); the
	// 2 s bound still separates it from the 10 s limits and the guard.
	c := b228New(t, "new", s.srv.URL, WithRequestTimeout(time.Second), WithCircuitBreakerSettings(b194NeverTrip()))
	ctx := b228Guarded(t)
	start := time.Now()
	err := b194Call(t, c, ctx)
	b228TotalTimeout(t, ctx, err, time.Since(start))
	b194Site(t, err, b194SiteRead)
	assert.Equal(t, b194F, c.breaker.Counts())
}

// b228Zeros is a reader of zero bytes that never blocks and never ends.
type b228Zeros struct{}

func (b228Zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// b228Hold starts a server whose handler runs h and then blocks until the test ends; the release runs before the
// server's Close (cleanups run last-in, first-out).
func b228Hold(t *testing.T, h func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if h != nil {
			h(w, r)
		}
		<-release
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv, &hits
}

func TestB228T4UnreadUpload(t *testing.T) {
	srv, hits := b228Hold(t, nil) // the handler never reads the body
	c := b228New(t, "new", srv.URL, WithRequestTimeout(b228Short))
	var mu sync.Mutex
	var wrote bool
	var wroteErr error
	ctx := httptrace.WithClientTrace(b228Guarded(t), &httptrace.ClientTrace{
		WroteRequest: func(i httptrace.WroteRequestInfo) {
			mu.Lock()
			defer mu.Unlock()
			wrote, wroteErr = true, i.Err
		},
	})
	start := time.Now()
	_, err := c.SendDocument(ctx, SendDocumentRequest{ChatID: int64(1),
		Document: FromReader(io.LimitReader(b228Zeros{}, 64<<20), "b228.bin")})
	b228TotalTimeout(t, ctx, err, time.Since(start))
	assert.Equal(t, int32(1), hits.Load(), "the request reached the server")
	mu.Lock()
	defer mu.Unlock()
	assert.True(t, wrote, "WroteRequest ran")
	assert.Error(t, wroteErr, "the 64 MiB body was not fully written")
}

// b228SlowReader returns a few bytes, then blocks for d, then ends. It records entering and leaving the slow read.
type b228SlowReader struct {
	step            int
	d               time.Duration
	entered, exited atomic.Bool
}

func (r *b228SlowReader) Read(p []byte) (int, error) {
	r.step++
	switch r.step {
	case 1:
		return copy(p, "b228"), nil
	case 2:
		r.entered.Store(true)
		time.Sleep(r.d)
		r.exited.Store(true)
	}
	return 0, io.EOF
}

func TestB228T4bBlockedReader(t *testing.T) {
	// Current behaviour (B-232): a blocked upload reader keeps the call from returning until the reader returns.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":1,"date":1,"chat":{"id":1,"type":"private"}}}`)
	}))
	t.Cleanup(srv.Close)
	// b228Opt leaves time for the connection to start before the limit fires; the reader blocks past the limit.
	c := b228New(t, "new", srv.URL, WithRequestTimeout(b228Opt))
	ctx := b228Guarded(t)
	start := time.Now()
	rd := &b228SlowReader{d: 3 * time.Second}
	_, err := c.SendDocument(ctx, SendDocumentRequest{ChatID: int64(1), Document: FromReader(rd, "b228.bin")})
	elapsed := time.Since(start)
	assert.True(t, rd.entered.Load(), "the reader entered the slow read")
	assert.True(t, rd.exited.Load(), "the call returned after the reader returned")
	assert.GreaterOrEqual(t, elapsed, 3*time.Second, "the call waited for the reader")
	assert.Less(t, elapsed, 8*time.Second)
	require.Error(t, err, "the option's limit ended the call")
	assert.Contains(t, err.Error(), "Client.Timeout")
}

// b228Sleeper counts the retry waits and does not wait.
type b228Sleeper struct{ n atomic.Int32 }

func (s *b228Sleeper) Sleep(context.Context, time.Duration) error {
	s.n.Add(1)
	return nil
}

func TestB228T5NotRetried(t *testing.T) {
	s := newB194Srv(t, false, false, b194Stall)
	sl := &b228Sleeper{}
	c := b228New(t, "new", s.srv.URL, WithRetries(3), WithSleeper(sl), WithRequestTimeout(b228Short),
		WithCircuitBreakerSettings(b194NeverTrip()))
	ctx := b228Guarded(t)
	start := time.Now()
	_, err := c.SendMessage(ctx, SendMessageRequest{ChatID: int64(1), Text: "b228"})
	b228TotalTimeout(t, ctx, err, time.Since(start))
	assert.Equal(t, int32(1), s.hits.Load(), "one request, no retry")
	assert.Equal(t, int32(0), sl.n.Load(), "no retry wait")
}

// --- T8: the 10 s transport limits stay ---

func TestB228T8TransportLimits(t *testing.T) {
	for _, ctor := range b228Ctors {
		for _, row := range []struct {
			name string
			d    time.Duration
		}{{"1500ms", b228Opt}, {"0", 0}} {
			t.Run(ctor+"/"+row.name, func(t *testing.T) {
				c := b228New(t, ctor, "http://b228.invalid", WithRequestTimeout(row.d))
				tr, ok := c.httpClient.Transport.(*http.Transport)
				require.True(t, ok)
				assert.Equal(t, 10*time.Second, tr.TLSHandshakeTimeout)
				assert.Equal(t, 10*time.Second, tr.ResponseHeaderTimeout)
			})
		}
	}
}

// --- T9a: the option changes one field only ---

func TestB228T9aOneField(t *testing.T) {
	for _, ctor := range b228Ctors {
		t.Run(ctor, func(t *testing.T) {
			c0 := b228New(t, ctor, "http://b228.invalid")
			c1 := b228New(t, ctor, "http://b228.invalid", WithRequestTimeout(b228Opt))
			got := c1.config
			got.RequestTimeout = c0.config.RequestTimeout
			assert.Equal(t, c0.config, got)
		})
	}
}
