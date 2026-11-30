package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"adelson-backend/internal/config"
	"adelson-backend/internal/store"
)

func webhookTestHandler() http.Handler {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(config.Config{
		JWTSecret:             "test-secret",
		ServiceToken:          "service-secret",
		TelegramToken:         "tg-token",
		TelegramWebhookSecret: "tg-secret",
		AIProvider:            "echo",
	}, &store.Store{}, logger)
}

func TestChatWebhookInvalidSecret(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/telegram", strings.NewReader(`{"update_id":1}`))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "wrong")
	rec := httptest.NewRecorder()

	webhookTestHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestChatWebhookInvalidBody(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/telegram", strings.NewReader(`{"update_id":`))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "tg-secret")
	rec := httptest.NewRecorder()

	webhookTestHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestChatWebhookValidUpdateWithoutDatabaseReturns200(t *testing.T) {
	body := `{"update_id":1001,"message":{"message_id":7,"from":{"first_name":"María"},"chat":{"id":424242},"text":"hola","date":1700000000}}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/telegram", strings.NewReader(body))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "tg-secret")
	rec := httptest.NewRecorder()

	webhookTestHandler().ServeHTTP(rec, req)

	// Regresión clave: después de verificar el secret, un error de store
	// (o del responder) nunca debe convertirse en 5xx y hacer reintentar a
	// Telegram el mismo update.
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "received") {
		t.Errorf("expected received status, got %s", rec.Body.String())
	}
}

func TestAdelaiCommand(t *testing.T) {
	tests := []struct {
		text string
		want string
	}{
		{"/start", "/start"},
		{"/Ayuda@AdelsonBot", "/ayuda"},
		{"/humano", "/humano"},
		{"  /CANCELAR  ", "/cancelar"},
		{"hola, busco un departamento", ""},
		{"", ""},
	}
	for _, tt := range tests {
		if got := adelaiCommand(tt.text); got != tt.want {
			t.Errorf("adelaiCommand(%q) = %q, want %q", tt.text, got, tt.want)
		}
	}
}
