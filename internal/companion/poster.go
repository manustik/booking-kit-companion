package companion

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
)

// Poster performs one HTTP POST for webhooks or reminders. The companion only depends on this
// interface, which keeps delivery retries and DLQ transitions testable without sockets.
type Poster interface {
	Post(ctx context.Context, targetURL string, body []byte, headers map[string]string) (int, error)
}

// HTTPPoster posts JSON payloads with the standard library HTTP client.
type HTTPPoster struct {
	Client *http.Client
}

// Post sends body to targetURL, copies any extra headers and returns the HTTP status code.
func (p *HTTPPoster) Post(ctx context.Context, targetURL string, body []byte, headers map[string]string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "booking-kit-companion/0.1")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	client := p.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, nil
}

// Sign returns the `sha256=<hex>` HMAC-SHA256 signature of body with secret.
func Sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}
