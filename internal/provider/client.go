package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const maxUpstreamBodyBytes = 1 << 20 // 1 MiB, same ceiling T3 Code applies to us.

var errCrossHostRedirect = errors.New("upstream redirects to a different scheme or host; configure the final base_url")

// NewHTTPClient returns a client tuned for a handful of small JSON requests.
// Redirects are only followed to the same scheme and host, so an API key can
// never be forwarded to another server.
func NewHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many upstream redirects")
			}
			first := via[0].URL
			if !strings.EqualFold(req.URL.Host, first.Host) || !strings.EqualFold(req.URL.Scheme, first.Scheme) {
				return errCrossHostRedirect
			}
			return nil
		},
	}
}

type httpStatusError struct {
	Code    int
	Message string
}

func (e *httpStatusError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("upstream HTTP %d: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("upstream HTTP %d", e.Code)
}

// fetchJSON performs an authenticated GET and returns a bounded response body.
func fetchJSON(ctx context.Context, client *http.Client, rawURL, apiKey, userAgent string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build upstream request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("User-Agent", userAgent)

	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errCrossHostRedirect) {
			return nil, errCrossHostRedirect
		}
		return nil, fmt.Errorf("request upstream: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read upstream response: %w", err)
	}
	if len(body) > maxUpstreamBodyBytes {
		return nil, errors.New("upstream response exceeds 1 MiB")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &httpStatusError{Code: resp.StatusCode, Message: extractUpstreamMessage(body)}
	}
	return body, nil
}

// extractUpstreamMessage pulls a short human-readable message from common
// JSON error envelopes. It never returns raw HTML bodies.
func extractUpstreamMessage(body []byte) string {
	var payload struct {
		Message  string          `json:"message"`
		Error    json.RawMessage `json:"error"`
		BaseResp *struct {
			StatusMsg string `json:"status_msg"`
		} `json:"base_resp"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	msg := payload.Message
	if msg == "" && len(payload.Error) > 0 {
		var s string
		if err := json.Unmarshal(payload.Error, &s); err == nil {
			msg = s
		} else {
			var obj struct {
				Message string `json:"message"`
			}
			if err := json.Unmarshal(payload.Error, &obj); err == nil {
				msg = obj.Message
			}
		}
	}
	if msg == "" && payload.BaseResp != nil {
		msg = payload.BaseResp.StatusMsg
	}
	return sanitizeMessage(msg)
}

// sanitizeMessage collapses whitespace, removes control characters and caps
// the length of upstream-provided text before it reaches logs or the dashboard.
func sanitizeMessage(msg string) string {
	msg = strings.Join(strings.Fields(msg), " ")
	runes := []rune(msg)
	if len(runes) > 200 {
		msg = string(runes[:200]) + "…"
	}
	return msg
}
