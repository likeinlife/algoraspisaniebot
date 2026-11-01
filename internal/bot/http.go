package bot

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// SafeClient removes the bot token from HTTP errors before the Telegram library logs them.
type SafeClient struct {
	Client *http.Client
	Token  string
}

func (c SafeClient) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.Client.Do(req)
	return resp, SanitizeError(err, c.Token)
}

// SanitizeError removes both raw and URL-escaped forms of the token.
func SanitizeError(err error, token string) error {
	if err == nil || token == "" {
		return err
	}
	message := err.Error()
	for _, secret := range []string{token, url.PathEscape(token), url.QueryEscape(token)} {
		message = strings.ReplaceAll(message, secret, "[REDACTED]")
	}
	if message == err.Error() {
		return err
	}
	return errors.New(message)
}
