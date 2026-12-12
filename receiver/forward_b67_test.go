package receiver_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prilive-com/galigo/receiver"
	"github.com/prilive-com/galigo/tg"
)

// T-b67-6 (B-67, green control): the webhook delivers an update whose message still has the old forward keys beside
// forward_origin, and the delivered message carries the origin.
func TestB67_WebhookOldKeys(t *testing.T) {
	updates := make(chan tg.Update, 10)
	handler := receiver.NewWebhookHandler(testLogger(), updates, testConfig())

	body := `{"update_id":1,"message":{"message_id":1001,"date":1700000000,` +
		`"chat":{"id":-1001234567890,"type":"supergroup","title":"Test Chat"},` +
		`"forward_from":{"id":5000000001,"is_bot":true,"first_name":"Bot"},"forward_date":4102444800,` +
		`"forward_origin":{"type":"user","date":4102444800,"sender_user":{"id":5000000001,"is_bot":true,"first_name":"Bot"}}}}`
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "test-secret-token")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	select {
	case u := <-updates:
		assert.Equal(t, 1, u.UpdateID)
		require.NotNil(t, u.Message)
		require.NotNil(t, u.Message.ForwardOrigin)
		assert.Equal(t, "user", u.Message.ForwardOrigin.Type)
		require.NotNil(t, u.Message.ForwardOrigin.SenderUser)
		assert.Equal(t, int64(5000000001), u.Message.ForwardOrigin.SenderUser.ID)
	case <-time.After(time.Second):
		t.Fatal("no update delivered")
	}
}
