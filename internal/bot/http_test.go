package bot

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("read tcp: connection reset")
}

func TestSafeClientRedactsTelegramRequestErrors(t *testing.T) {
	const token = "123456:secret-token"
	api := &tgbotapi.BotAPI{Token: token, Client: SafeClient{
		Client: &http.Client{Transport: failingTransport{}}, Token: token,
	}}
	api.SetAPIEndpoint(tgbotapi.APIEndpoint)
	_, err := api.GetUpdates(tgbotapi.NewUpdate(0))
	if err == nil {
		t.Fatal("expected request error")
	}
	message := err.Error()
	if strings.Contains(message, token) || !strings.Contains(message, "[REDACTED]") || !strings.Contains(message, "read tcp: connection reset") {
		t.Fatalf("unexpected error: %s", message)
	}
}

func TestSanitizeErrorEscapedToken(t *testing.T) {
	const token = "123:secret/value"
	err := SanitizeError(errors.New(url.PathEscape(token)+" "+url.QueryEscape(token)), token)
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("token was not redacted: %s", err)
	}
}
