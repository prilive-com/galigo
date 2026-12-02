package galigo_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo"
)

// B-158 R8: a bot in webhook mode (galigo.New uses the default webhook breaker) answers 400 to bad bodies and still
// delivers a good update after them. 8 requests stay inside the default rate limit burst (20).
func TestB158_R8_BotWebhook(t *testing.T) {
	const secret = "b158_secret"
	bot, err := galigo.New("123456:fake-token-b158", galigo.WithWebhook(8443, secret),
		galigo.WithLogger(slog.New(slog.DiscardHandler)))
	require.NoError(t, err)
	defer func() { _ = bot.Close() }()
	h := bot.WebhookHandler()
	require.NotNil(t, h)
	serve := func(body string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", secret)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	for i := range 7 {
		code, body := serve("not json")
		require.Equal(t, http.StatusBadRequest, code, "refusal %d: %s", i+1, body)
		require.Equal(t, "invalid JSON\n", body, "refusal %d", i+1)
	}
	code, body := serve(`{"update_id":1}`)
	require.Equal(t, http.StatusOK, code, "the good update: %s", body)
	select {
	case u := <-bot.Updates():
		assert.Equal(t, 1, u.UpdateID)
	default:
		t.Fatal("the good update was not delivered")
	}
}
