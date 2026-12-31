package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

type sendResult struct {
	status     int
	retryAfter time.Duration
	err        error
}

func newHTTPClient(cfg *Config, recv Receiver) *http.Client {
	transport := &http.Transport{
		Proxy: func(*http.Request) (*url.URL, error) { return nil, nil },
		DialContext: (&net.Dialer{
			Timeout: 10 * time.Second,
		}).DialContext,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}
	if cfg != nil && cfg.pool != nil {
		transport.TLSClientConfig.RootCAs = cfg.pool
	}
	if recv.ProxyURL != "" {
		if parsed, err := url.Parse(recv.ProxyURL); err == nil {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func postJSON(ctx context.Context, client *http.Client, rawURL string, headers map[string]string, body []byte) sendResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return sendResult{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return sendResult{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return sendResult{status: resp.StatusCode, retryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
}

func parseRetryAfter(value string) time.Duration {
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds < 0 {
			return 0
		}
		wait := time.Duration(seconds) * time.Second
		if wait > 5*time.Minute {
			return 5 * time.Minute
		}
		return wait
	}
	when, err := http.ParseTime(value)
	if err != nil {
		return 0
	}
	wait := time.Until(when)
	if wait < 0 {
		return 0
	}
	if wait > 5*time.Minute {
		return 5 * time.Minute
	}
	return wait
}

func webhookHeaders(event pendingEvent, token, hmacKey string, body []byte) map[string]string {
	headers := map[string]string{
		"X-Bookrunner-Event": event.kind,
		"X-Bookrunner-Id":    eventID(event),
	}
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	if hmacKey != "" {
		headers["X-Bookrunner-Signature"] = signBody(hmacKey, body)
	}
	return headers
}

func eventID(event pendingEvent) string {
	if event.exec != nil {
		return string(event.exec.UID) + "-" + event.kind
	}
	if event.runbook != nil {
		return string(event.runbook.UID) + "-" + event.kind + "-" + formatTime(event.eventTime)
	}
	return event.key
}

func slackBody(text string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"text":         text,
		"unfurl_links": false,
		"unfurl_media": false,
	})
	return raw
}

func receiverURL(secretDir string, recv Receiver) (string, error) {
	raw := recv.URL
	if raw == "" {
		raw = readSecret(secretDir, recv.Name)
	}
	if raw == "" {
		return "", fmt.Errorf("missing URL")
	}
	if err := checkURL(raw, recv.AllowHTTP, recv.Type == "slack"); err != nil {
		return "", err
	}
	return raw, nil
}
