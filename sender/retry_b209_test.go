package sender_test

import (
	"context"
	"errors"
	"math"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/internal/testutil"
	"github.com/prilive-com/galigo/sender"
	"github.com/prilive-com/galigo/tg"
)

// b209Timeout is a net.Error whose Timeout is true: isRetryable retries it when it is in the error chain.
type b209Timeout struct{}

func (b209Timeout) Error() string   { return "b209 timeout" }
func (b209Timeout) Timeout() bool   { return true }
func (b209Timeout) Temporary() bool { return true }

// b209Markup counts its MarshalJSON calls and fails call n with err when fail(n) is true; else it returns {}. One
// attempt calls it once at the field encoding, and once more at the whole-payload JSON marshal when the field encoding
// worked. failed counts the calls that returned err.
type b209Markup struct {
	err           error
	fail          func(n int32) bool
	calls, failed *atomic.Int32
}

func (m b209Markup) MarshalJSON() ([]byte, error) {
	if m.fail(m.calls.Add(1)) {
		m.failed.Add(1)
		return nil, m.err
	}
	return []byte("{}"), nil
}

// b209At fails every call from call number from on, at one build site only: with okFirst (the whole-payload marshal
// shapes) only the even calls fail, so the field encoding of each attempt works and every attempt that fails, also a
// retry, fails at the whole-payload marshal (O-C2-02). A JSON attempt that builds makes two calls.
func b209At(okFirst bool, from int32) func(int32) bool {
	return func(n int32) bool { return n >= from && (!okFirst || n%2 == 0) }
}

// b209Planned logs how many planned build failures happened; the leaf checker needs at least one in every red leaf of
// a build-error test, so a fixture that never fails to build cannot pass as red evidence (O-C2-01).
func b209Planned(t *testing.T, failed *atomic.Int32) {
	t.Helper()
	t.Logf("b209: planned build failures %d", failed.Load())
}

// b209Classes are the error classes isRetryable accepts (sender/client.go): a Telegram API error that
// APIError.IsRetryable accepts (code 429, or 500 to 504) and a net.Error timeout.
var b209Classes = []struct {
	name string
	err  func() error
	as   func(error) bool // the cause is still in the returned error's chain
}{
	{"api503", func() error { return tg.NewAPIError("sendMessage", 503, "b209") }, func(err error) bool {
		var apiErr *tg.APIError
		return errors.As(err, &apiErr) && apiErr.Code == 503
	}},
	{"api429", func() error { return tg.NewAPIErrorWithRetry("sendMessage", 429, "b209", 2*time.Second) },
		func(err error) bool {
			var apiErr *tg.APIError
			// errors.Is also matches: a caller's 429 matches tg.ErrTooManyRequests but is not retried (docs).
			return errors.As(err, &apiErr) && apiErr.Code == 429 && errors.Is(err, tg.ErrTooManyRequests)
		}},
	{"timeout", func() error { return b209Timeout{} }, func(err error) bool {
		var netErr net.Error
		return errors.As(err, &netErr) && netErr.Timeout()
	}},
}

// b209Sends are the two methods with a retry wrapper (withRetry), at both build sites that can hold a retryable cause:
// the field encoding of the request builder ("failed to build request"; JSON and multipart) and the whole-payload JSON
// marshal ("failed to marshal request"; okFirst). calls is the MarshalJSON count of one attempt that fails to build;
// sent is the count of one attempt that builds and is sent (the field encoding, and the whole-payload marshal of a
// JSON request; a multipart request has no whole-payload marshal).
var b209Sends = []struct {
	name, prefix string
	okFirst      bool
	calls, sent  int32
	send         func(*sender.Client, any) error
}{
	{"message", "failed to build request: ", false, 1, 2, b209Message},
	{"messagemarshal", "failed to marshal request: ", true, 2, 2, b209Message},
	{"photoid", "failed to build request: ", false, 1, 2, b209PhotoID},
	{"photoidmarshal", "failed to marshal request: ", true, 2, 2, b209PhotoID},
	{"photoupload", "failed to build request: ", false, 1, 1, func(c *sender.Client, markup any) error {
		_, err := c.SendPhoto(context.Background(), sender.SendPhotoRequest{ChatID: testutil.TestChatID,
			Photo: sender.FromBytes([]byte("b209"), "b209.jpg"), ReplyMarkup: markup})
		return err
	}},
}

func b209Message(c *sender.Client, markup any) error {
	_, err := c.SendMessage(context.Background(), sender.SendMessageRequest{ChatID: testutil.TestChatID, Text: "b209",
		ReplyMarkup: markup})
	return err
}

func b209PhotoID(c *sender.Client, markup any) error {
	_, err := c.SendPhoto(context.Background(), sender.SendPhotoRequest{ChatID: testutil.TestChatID,
		Photo: sender.FromFileID("b209"), ReplyMarkup: markup})
	return err
}

// b209Client is the retry test client with rate limits high enough that no limiter wait slows a test: the tests count
// builds, backoff waits and server hits, not limiter waits (one build is one attempt, and one attempt takes one token
// from each limiter).
func b209Client(t *testing.T, baseURL string, sleeper *testutil.FakeSleeper, opts ...sender.Option) *sender.Client {
	t.Helper()
	return testutil.NewRetryTestClient(t, baseURL, sleeper,
		append([]sender.Option{sender.WithRateLimit(1e6, 1000), sender.WithPerChatRateLimit(1e6, 1000)}, opts...)...)
}

// b209Server counts every request that reaches it; a request that does not build never does.
func b209Server(t *testing.T, reply func(n int32, w http.ResponseWriter)) (*testutil.MockTelegramServer, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := testutil.NewMockServer(t)
	for _, method := range []string{"sendMessage", "sendPhoto"} {
		srv.On("/bot"+testutil.TestToken+"/"+method, func(w http.ResponseWriter, _ *http.Request) {
			reply(hits.Add(1), w)
		})
	}
	return srv, &hits
}

// A request that does not build is not retried (B-209): withRetry returns its error after one attempt, with no
// backoff wait and not wrapped in ErrMaxRetries, for every class isRetryable accepts, also when that class is in the
// error chain of the build error. Before B-209, each of these was built MaxRetries+1 times with a wait between.
func TestB209BuildErrorNotRetried(t *testing.T) {
	for _, send := range b209Sends {
		for _, class := range b209Classes {
			t.Run(send.name+"/"+class.name, func(t *testing.T) {
				srv, hits := b209Server(t, func(_ int32, w http.ResponseWriter) { testutil.ReplyMessage(w, 1) })
				sleeper := &testutil.FakeSleeper{}
				c := b209Client(t, srv.BaseURL(), sleeper, sender.WithRetries(3))
				var calls, failed atomic.Int32

				err := send.send(c, b209Markup{err: class.err(), fail: b209At(send.okFirst, send.calls), calls: &calls,
					failed: &failed})
				b209Planned(t, &failed)

				require.Error(t, err)
				assert.True(t, strings.HasPrefix(err.Error(), send.prefix), "a build error: %v", err)
				b209NotWrapped(t, err, send.prefix)
				assert.Equal(t, send.calls, calls.Load(), "the request was built once")
				assert.Equal(t, 0, sleeper.CallCount(), "no backoff wait")
				assert.True(t, class.as(err), "the cause is still in the chain: %v", err)
				b209SameError(t, err, send.prefix)
				assert.Equal(t, int32(0), hits.Load(), "nothing reached the server")
				assert.Equal(t, 0, srv.CaptureCount(), "no request of any kind reached the server")
			})
		}
	}
}

// b209SameError checks that err is the build error itself, not a new wrapper around it: its first Unwrap is the cause
// that the build site wrapped, so its text is err's text without the site's prefix.
func b209SameError(t *testing.T, err error, prefix string) {
	t.Helper()
	inner := errors.Unwrap(err)
	if assert.NotNil(t, inner, "the build error wraps its cause") {
		assert.Equal(t, strings.TrimPrefix(err.Error(), prefix), inner.Error(), "the build error itself, not a wrapper")
	}
}

// b209MaxPrefix starts the text of withRetry's own wrapper ("%w: %w" of ErrMaxRetries and the last error).
var b209MaxPrefix = sender.ErrMaxRetries.Error() + ": "

// b209NotWrapped checks that withRetry did not wrap err in ErrMaxRetries. The first check fails ONLY when withRetry
// itself wrapped a build error of this shape (prefix: the build site), so the leaf checker counts it as evidence that
// the retry rule ran for the build error, not for an earlier sent attempt (O-C1-02); the second also covers a caller's
// error that holds the sentinel.
func b209NotWrapped(t *testing.T, err error, prefix string) {
	t.Helper()
	assert.False(t, strings.HasPrefix(err.Error(), b209MaxPrefix+prefix), "not wrapped in ErrMaxRetries")
	assert.NotErrorIs(t, err, sender.ErrMaxRetries, "no ErrMaxRetries in the chain")
}

// b209Has503 reports whether the caller's 503 cause is in the error chain.
func b209Has503(err error) bool {
	var apiErr *tg.APIError
	return errors.As(err, &apiErr) && apiErr.Code == 503
}

// A later attempt that does not build ends the call too (B-209): the first attempt is sent and gets a 503, the
// rebuilt request fails with a retryable cause of each class. The first wait stays; the build error is returned after
// the second attempt, not built again and not wrapped in ErrMaxRetries. A fix that looks only at the first attempt, or
// only at some classes on a later attempt (A-C1-01), fails here.
func TestB209BuildErrorAfterSent(t *testing.T) {
	for _, send := range b209Sends {
		for _, class := range b209Classes {
			t.Run(send.name+"/"+class.name, func(t *testing.T) {
				srv, hits := b209Server(t, func(n int32, w http.ResponseWriter) {
					if n == 1 {
						testutil.ReplyServerError(w, 503, "Service Unavailable")
						return
					}
					testutil.ReplyMessage(w, 1)
				})
				sleeper := &testutil.FakeSleeper{}
				c := b209Client(t, srv.BaseURL(), sleeper, sender.WithRetries(3))
				var calls, failed atomic.Int32
				// The first attempt builds and is sent; the second fails at the shape's site (its calls-th call).
				fail := b209At(send.okFirst, send.sent+send.calls)

				err := send.send(c, b209Markup{err: class.err(), fail: fail, calls: &calls, failed: &failed})
				b209Planned(t, &failed)

				require.Error(t, err, "the build error of the second attempt is returned")
				assert.True(t, strings.HasPrefix(err.Error(), send.prefix), "a build error: %v", err)
				b209NotWrapped(t, err, send.prefix)
				assert.Equal(t, send.sent+send.calls, calls.Load(), "not built again after the failed build")
				assert.Equal(t, 1, sleeper.CallCount(), "one wait, for the sent attempt")
				assert.Equal(t, int32(1), hits.Load(), "only the first attempt reached the server")
				assert.Equal(t, 1, srv.CaptureCount(), "one request of any kind reached the server")
				assert.True(t, class.as(err), "the caller's cause is in the chain: %v", err)
				b209SameError(t, err, send.prefix)
			})
		}
	}
}

// A build that fails once is not tried again (B-209): before B-209 the second build worked and the call succeeded
// after a wait; now the first build error is returned (PLAN §5, the upgrade note).
func TestB209BuildErrorOnce(t *testing.T) {
	for _, send := range b209Sends {
		t.Run(send.name, func(t *testing.T) {
			srv, hits := b209Server(t, func(_ int32, w http.ResponseWriter) { testutil.ReplyMessage(w, 1) })
			sleeper := &testutil.FakeSleeper{}
			c := b209Client(t, srv.BaseURL(), sleeper, sender.WithRetries(3))
			var calls, failed atomic.Int32
			k := send.calls
			fail := func(n int32) bool { return n == k }

			err := send.send(c, b209Markup{err: tg.NewAPIError("sendMessage", 503, "b209"), fail: fail, calls: &calls,
				failed: &failed})
			b209Planned(t, &failed)

			// assert, not require: on the baseline the call succeeds, and the counts below show the retry (O-T2-06).
			if assert.Error(t, err, "the first build error is returned, not tried again") {
				assert.True(t, strings.HasPrefix(err.Error(), send.prefix), "a build error: %v", err)
				assert.True(t, b209Has503(err), "the caller's cause is in the chain: %v", err)
				b209SameError(t, err, send.prefix)
			}
			assert.Equal(t, k, calls.Load(), "the request was built once")
			assert.Equal(t, 0, sleeper.CallCount(), "no backoff wait")
			assert.Equal(t, int32(0), hits.Load(), "nothing reached the server")
			assert.Equal(t, 0, srv.CaptureCount(), "no request of any kind reached the server")
		})
	}
}

// The MaxRetries boundary (B-209): a build error on the last allowed attempt is returned as it is, not wrapped in
// ErrMaxRetries, for every class isRetryable accepts (O-C2-03). zero/<S>/<class>: WithRetries(0), the only attempt
// fails to build. last/<S>/<class>: WithRetries(1), the first attempt is sent and gets a 503, the second (the last)
// fails to build. Before B-209 both were wrapped in ErrMaxRetries.
func TestB209BuildErrorBoundary(t *testing.T) {
	rows := []struct {
		name    string
		retries int
		sent503 bool
	}{{"zero", 0, false}, {"last", 1, true}}
	for _, row := range rows {
		for _, send := range b209Sends {
			for _, class := range b209Classes {
				t.Run(row.name+"/"+send.name+"/"+class.name, func(t *testing.T) {
					srv, hits := b209Server(t, func(n int32, w http.ResponseWriter) {
						if row.sent503 && n == 1 {
							testutil.ReplyServerError(w, 503, "Service Unavailable")
							return
						}
						testutil.ReplyMessage(w, 1)
					})
					sleeper := &testutil.FakeSleeper{}
					c := b209Client(t, srv.BaseURL(), sleeper, sender.WithRetries(row.retries))
					var calls, failed atomic.Int32
					fail, wantCalls, wantSent := b209At(send.okFirst, send.calls), send.calls, 0
					if row.sent503 {
						fail = b209At(send.okFirst, send.sent+send.calls)
						wantCalls, wantSent = send.sent+send.calls, 1
					}

					err := send.send(c, b209Markup{err: class.err(), fail: fail, calls: &calls, failed: &failed})
					b209Planned(t, &failed)

					require.Error(t, err)
					b209NotWrapped(t, err, send.prefix)
					assert.True(t, strings.HasPrefix(err.Error(), send.prefix), "a build error: %v", err)
					assert.True(t, class.as(err), "the caller's cause is in the chain: %v", err)
					b209SameError(t, err, send.prefix)
					assert.Equal(t, wantCalls, calls.Load(), "the build count of the attempts")
					assert.Equal(t, wantSent, sleeper.CallCount(), "the waits of the attempts")
					assert.Equal(t, int32(wantSent), hits.Load(), "the server hits of the attempts")
					assert.Equal(t, wantSent, srv.CaptureCount(), "the requests of any kind")
				})
			}
		}
	}
}

// Guards (old behaviour, unchanged by B-209): a request that was sent is still retried by the same client on a 5xx
// reply, on a 429 reply, and on a transport timeout, also when the transport's error joins a timeout and an earlier
// build error (the top-level error comes from the HTTP client, so it is not a build error), and on a transport error
// that is not a timeout but holds a 5xx Telegram API error; a transport error that is not a timeout and holds only a
// timeout is not retried; a build error whose cause is not retryable is returned after one attempt. The guards with
// nil markup run on message, photoid and photoupload only: a whole-payload marshal shape with nil markup sends the same
// request as its field-encoding shape (O-C2-07).
func TestB209SentRequestRetried(t *testing.T) {
	buildErr := b209BuildErr(t)
	rows := []struct {
		name  string
		reply func(n int32, w http.ResponseWriter)
		rt    func(next http.RoundTripper, n *atomic.Int32) http.RoundTripper
		sleep time.Duration // the wait before the second attempt; 0: any
	}{
		{"reply503", func(n int32, w http.ResponseWriter) {
			if n == 1 {
				testutil.ReplyServerError(w, 503, "Service Unavailable")
				return
			}
			testutil.ReplyMessage(w, 1)
		}, nil, 0},
		{"reply429", func(n int32, w http.ResponseWriter) {
			if n == 1 {
				testutil.ReplyRateLimit(w, 2)
				return
			}
			testutil.ReplyMessage(w, 1)
		}, nil, 2 * time.Second},
		// A retry_after wait is not capped by RetryMaxWait (30 s) and has no jitter (docs: Retry Strategy).
		{"reply429long", func(n int32, w http.ResponseWriter) {
			if n == 1 {
				testutil.ReplyRateLimit(w, 60)
				return
			}
			testutil.ReplyMessage(w, 1)
		}, nil, 60 * time.Second},
		// The body's retry_after wins over the Retry-After header (docs: retry_after parsing).
		{"reply429bodyheader", func(n int32, w http.ResponseWriter) {
			if n == 1 {
				w.Header().Set("Retry-After", "60")
				testutil.ReplyError(w, 429, "Too Many Requests: retry after 2", &testutil.Parameters{RetryAfter: 2})
				return
			}
			testutil.ReplyMessage(w, 1)
		}, nil, 2 * time.Second},
		// A positive retry_after decides the wait for any retried API error, not only a 429 (calculateBackoff).
		{"reply503retryafter", func(n int32, w http.ResponseWriter) {
			if n == 1 {
				w.Header().Set("Retry-After", "60")
				testutil.ReplyServerError(w, 503, "Service Unavailable")
				return
			}
			testutil.ReplyMessage(w, 1)
		}, nil, 60 * time.Second},
		{"dotimeout", func(_ int32, w http.ResponseWriter) { testutil.ReplyMessage(w, 1) },
			func(next http.RoundTripper, n *atomic.Int32) http.RoundTripper {
				return b209RT(func(r *http.Request) (*http.Response, error) {
					if n.Add(1) == 1 {
						return b209Refuse(r, b209Timeout{})
					}
					return next.RoundTrip(r)
				})
			}, 0},
		{"dojoined", func(_ int32, w http.ResponseWriter) { testutil.ReplyMessage(w, 1) },
			func(next http.RoundTripper, n *atomic.Int32) http.RoundTripper {
				return b209RT(func(r *http.Request) (*http.Response, error) {
					if n.Add(1) == 1 {
						return b209Refuse(r, b209TimeoutOf{buildErr})
					}
					return next.RoundTrip(r)
				})
			}, 0},
		// The first net.Error in the chain (Do's *url.Error) is not a timeout, so it does not decide; the Telegram API
		// error after it does (README "Retry Strategy", rules 3 and 4).
		{"dononnet503", func(_ int32, w http.ResponseWriter) { testutil.ReplyMessage(w, 1) },
			func(next http.RoundTripper, n *atomic.Int32) http.RoundTripper {
				return b209RT(func(r *http.Request) (*http.Response, error) {
					if n.Add(1) == 1 {
						return b209Refuse(r, b209NetOf{tg.NewAPIError("sendMessage", 503, "b209")})
					}
					return next.RoundTrip(r)
				})
			}, 0},
	}
	for _, send := range b209Sends {
		if send.okFirst {
			b209PlainBuild(t, send.name, send.prefix, send.okFirst, send.calls, send.send)
			continue
		}
		for _, row := range rows {
			t.Run(send.name+"/"+row.name, func(t *testing.T) {
				srv, hits := b209Server(t, row.reply)
				sleeper := &testutil.FakeSleeper{}
				var trips atomic.Int32
				opts := []sender.Option{sender.WithRetries(3)}
				if row.rt != nil {
					opts = append(opts, sender.WithHTTPClient(&http.Client{Transport: row.rt(http.DefaultTransport, &trips)}))
				}
				c := b209Client(t, srv.BaseURL(), sleeper, opts...)

				err := send.send(c, nil)

				require.NoError(t, err, "the second attempt succeeds")
				assert.Equal(t, 1, sleeper.CallCount(), "one backoff wait")
				if row.sleep > 0 {
					assert.Equal(t, row.sleep, sleeper.LastCall())
				}
				if row.rt != nil {
					assert.Equal(t, int32(2), trips.Load(), "two round trips")
					assert.Equal(t, int32(1), hits.Load(), "the second one reached the server")
				} else {
					assert.Equal(t, int32(2), hits.Load(), "two requests reached the server")
				}
			})
		}
		// The first net.Error is not a timeout and no Telegram API error follows: a later timeout in the chain does not
		// decide, so the call is not retried (rule 3 looks only at the first net.Error).
		t.Run(send.name+"/dononnettimeout", func(t *testing.T) {
			srv, hits := b209Server(t, func(_ int32, w http.ResponseWriter) { testutil.ReplyMessage(w, 1) })
			sleeper := &testutil.FakeSleeper{}
			var trips atomic.Int32
			rt := b209RT(func(r *http.Request) (*http.Response, error) {
				trips.Add(1)
				return b209Refuse(r, b209NetOf{b209Timeout{}})
			})
			c := b209Client(t, srv.BaseURL(), sleeper, sender.WithRetries(3),
				sender.WithHTTPClient(&http.Client{Transport: rt}))

			err := send.send(c, nil)

			require.Error(t, err)
			assert.NotErrorIs(t, err, sender.ErrMaxRetries)
			assert.Equal(t, int32(1), trips.Load(), "one round trip")
			assert.Equal(t, 0, sleeper.CallCount())
			assert.Equal(t, int32(0), hits.Load())
		})
		b209PlainBuild(t, send.name, send.prefix, send.okFirst, send.calls, send.send)
	}
}

// b209PlainBuild is the plainbuild guard of one send shape: a build error whose cause is not retryable is returned
// after one attempt (before and after B-209).
func b209PlainBuild(t *testing.T, name, prefix string, okFirst bool, want int32, send func(*sender.Client, any) error) {
	t.Run(name+"/plainbuild", func(t *testing.T) {
		srv, hits := b209Server(t, func(_ int32, w http.ResponseWriter) { testutil.ReplyMessage(w, 1) })
		sleeper := &testutil.FakeSleeper{}
		c := b209Client(t, srv.BaseURL(), sleeper, sender.WithRetries(3))
		var calls, failed atomic.Int32

		err := send(c, b209Markup{err: errors.New("b209 plain"), fail: b209At(okFirst, want), calls: &calls,
			failed: &failed})

		require.Error(t, err)
		assert.True(t, strings.HasPrefix(err.Error(), prefix), "a build error: %v", err)
		assert.NotErrorIs(t, err, sender.ErrMaxRetries)
		assert.Equal(t, want, calls.Load())
		assert.Equal(t, int32(1), failed.Load())
		assert.Equal(t, 0, sleeper.CallCount())
		assert.Equal(t, int32(0), hits.Load())
	})
}

// b209BuildErr returns a real build error (a NaN latitude does not marshal): the "dojoined" guard puts it in the
// chain of a transport error.
func b209BuildErr(t *testing.T) error {
	t.Helper()
	c := testutil.NewRetryTestClient(t, testutil.NewMockServer(t).BaseURL(), nil, sender.WithRetries(0))
	_, err := c.SendLocation(context.Background(), sender.SendLocationRequest{ChatID: int64(1), Latitude: math.NaN()})
	require.Error(t, err)
	require.True(t, strings.HasPrefix(err.Error(), "failed to marshal request: "), "%v", err)
	return err
}

// b209TimeoutOf is a transport timeout whose chain holds an earlier build error (its Unwrap returns it).
type b209TimeoutOf struct{ err error }

func (e b209TimeoutOf) Error() string { return "b209 timeout: " + e.err.Error() }
func (b209TimeoutOf) Timeout() bool   { return true }
func (b209TimeoutOf) Temporary() bool { return true }
func (e b209TimeoutOf) Unwrap() error { return e.err }

// b209NetOf is a transport error that is a net.Error but not a timeout; its Unwrap returns err.
type b209NetOf struct{ err error }

func (e b209NetOf) Error() string { return "b209 net: " + e.err.Error() }
func (b209NetOf) Timeout() bool   { return false }
func (b209NetOf) Temporary() bool { return false }
func (e b209NetOf) Unwrap() error { return e.err }

type b209RT func(*http.Request) (*http.Response, error)

// b209Refuse closes the request body and returns err: a RoundTripper must close the body on an error too
// (net/http.RoundTripper), or an upload's multipart writer stays blocked (O-C1-01).
func b209Refuse(r *http.Request, err error) (*http.Response, error) {
	if r.Body != nil {
		_ = r.Body.Close()
	}
	return nil, err
}

func (f b209RT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
