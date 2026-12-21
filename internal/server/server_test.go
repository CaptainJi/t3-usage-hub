package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CaptainJi/t3-usage-hub/internal/provider"
	"github.com/CaptainJi/t3-usage-hub/internal/quota"
)

type stubAdapter struct {
	name    string
	typ     string
	account quota.Account
	err     error
}

func (s *stubAdapter) Name() string { return s.name }
func (s *stubAdapter) Type() string { return s.typ }
func (s *stubAdapter) Fetch(ctx context.Context) (quota.Account, error) {
	return s.account, s.err
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

func sampleAccount(id, label string, used float64) quota.Account {
	return quota.Account{
		ID:    id,
		Label: label,
		Windows: []quota.Window{
			{ID: "session", Kind: quota.KindSession, Label: "5-hour window", UsedPercent: used, ResetsAt: "2026-12-21T12:00:00Z"},
			{ID: "weekly", Kind: quota.KindWeekly, Label: "Weekly window", UsedPercent: 33.33},
		},
	}
}

func newTestServer(t *testing.T, token string, adapters ...provider.Adapter) *Server {
	t.Helper()
	mgr := provider.NewManager(adapters, time.Minute, 2*time.Second, 10*time.Minute, testLogger())
	mgr.RefreshOnce(context.Background())
	srv := New(mgr, token, testLogger(), BuildInfo{Version: "1.2.3", Commit: "abc1234", BuildDate: "2026-12-21T00:00:00Z"})
	return srv
}

func doRequest(t *testing.T, srv http.Handler, method, path, auth string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestQuotaEndpointAuthAndContract(t *testing.T) {
	srv := newTestServer(t, "s3cret-token", &stubAdapter{name: "mm", typ: "minimax", account: sampleAccount("ignored", "MiniMax M Plan", 42.5)})

	// Missing / wrong / non-Bearer credentials are rejected.
	for _, auth := range []string{"", "Bearer wrong", "Basic s3cret-token", "s3cret-token", "Bearer"} {
		rec := doRequest(t, srv, http.MethodGet, "/v1/quota", auth)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("auth %q: status = %d, want 401", auth, rec.Code)
			continue
		}
		if rec.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("auth %q: missing WWW-Authenticate header", auth)
		}
		if strings.Contains(rec.Body.String(), "MiniMax") {
			t.Errorf("auth %q: unauthorized response leaked quota data", auth)
		}
	}

	// Correct token, including case-insensitive scheme.
	for _, auth := range []string{"Bearer s3cret-token", "bearer s3cret-token"} {
		rec := doRequest(t, srv, http.MethodGet, "/v1/quota", auth)
		if rec.Code != http.StatusOK {
			t.Fatalf("auth %q: status = %d, body=%s", auth, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
			t.Errorf("content-type = %q", ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("cache-control = %q", cc)
		}
		var resp quota.Response
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("response is not JSON: %v", err)
		}
		if err := quota.ValidateResponse(resp); err != nil {
			t.Fatalf("response violates T3 HttpQuotaResponse contract: %v", err)
		}
		if resp.Version != 1 || len(resp.Accounts) != 1 {
			t.Fatalf("response = %+v", resp)
		}
		acct := resp.Accounts[0]
		if acct.ID != "mm" || acct.Label != "MiniMax M Plan" || len(acct.Windows) != 2 || acct.Windows[0].UsedPercent != 42.5 {
			t.Errorf("account = %+v", acct)
		}
	}

	// T3 Code sends GET with Accept: application/json.
	req := httptest.NewRequest(http.MethodGet, "/v1/quota", nil)
	req.Header.Set("Authorization", "Bearer s3cret-token")
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("T3-style request status = %d", rec.Code)
	}
}

func TestQuotaEndpointWithoutAuthConfigured(t *testing.T) {
	srv := newTestServer(t, "", &stubAdapter{name: "relay", typ: "newapi", account: sampleAccount("x", "Relay", 10)})
	rec := doRequest(t, srv, http.MethodGet, "/v1/quota", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp quota.Response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.Accounts) != 1 || resp.Accounts[0].ID != "relay" {
		t.Errorf("response = %+v", resp)
	}
}

func TestUnavailableQuotaReturns503(t *testing.T) {
	srv := newTestServer(t, "", &stubAdapter{name: "bad", typ: "newapi", err: errors.New("upstream HTTP 401")})
	rec := doRequest(t, srv, http.MethodGet, "/v1/quota", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "no quota data") {
		t.Errorf("body = %s", rec.Body.String())
	}
	if rec := doRequest(t, srv, http.MethodGet, "/readyz", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("/readyz status = %d, want 503", rec.Code)
	}
	if rec := doRequest(t, srv, http.MethodGet, "/healthz", ""); rec.Code != http.StatusOK {
		t.Errorf("/healthz status = %d, want 200", rec.Code)
	}
}

func TestStatusEndpoint(t *testing.T) {
	adapter := &stubAdapter{name: "relay", typ: "newapi", account: sampleAccount("x", "Relay \"quoted\"", 75)}
	srv := newTestServer(t, "tok", adapter)
	if rec := doRequest(t, srv, http.MethodGet, "/api/status", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /api/status = %d, want 401", rec.Code)
	}
	rec := doRequest(t, srv, http.MethodGet, "/api/status", "Bearer tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Version                string                  `json:"version"`
		Commit                 string                  `json:"commit"`
		AuthEnabled            bool                    `json:"authEnabled"`
		GeneratedAt            time.Time               `json:"generatedAt"`
		RefreshIntervalSeconds int                     `json:"refreshIntervalSeconds"`
		MaxStaleSeconds        int                     `json:"maxStaleSeconds"`
		Sources                []provider.SourceStatus `json:"sources"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if body.Version != "1.2.3" || body.Commit != "abc1234" || !body.AuthEnabled {
		t.Errorf("build fields = %+v", body)
	}
	if body.RefreshIntervalSeconds != 60 || body.MaxStaleSeconds != 600 {
		t.Errorf("interval fields = %d / %d", body.RefreshIntervalSeconds, body.MaxStaleSeconds)
	}
	if len(body.Sources) != 1 {
		t.Fatalf("sources = %d", len(body.Sources))
	}
	src := body.Sources[0]
	if src.Name != "relay" || src.Type != "newapi" || !src.OK || src.Stale || len(src.Accounts) != 1 {
		t.Errorf("source = %+v", src)
	}
	if src.Accounts[0].Label != "Relay \"quoted\"" {
		t.Errorf("label = %q", src.Accounts[0].Label)
	}

	// Dashboard data must not be available without the token.
	if rec := doRequest(t, srv, http.MethodGet, "/api/status", "Bearer nope"); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong token /api/status = %d", rec.Code)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	srv := newTestServer(t, "tok", &stubAdapter{name: "mm", typ: "minimax", account: sampleAccount("ignored", "MM \"quoted\"\\label", 42.5)})
	rec := doRequest(t, srv, http.MethodGet, "/metrics", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
		t.Errorf("metrics content-type = %q", ct)
	}
	text := rec.Body.String()
	mustContain := []string{
		`t3_usage_hub_build_info{version="1.2.3",commit="abc1234"} 1`,
		`t3_usage_hub_accounts 1`,
		`t3_usage_hub_source_up{source="mm",type="minimax"} 1`,
		`t3_usage_hub_source_stale{source="mm",type="minimax"} 0`,
		`t3_usage_hub_source_consecutive_errors{source="mm",type="minimax"} 0`,
		`t3_usage_hub_window_used_percent{source="mm",account="mm",window="session",kind="session"} 42.5`,
		`t3_usage_hub_window_used_percent{source="mm",account="mm",window="weekly",kind="weekly"} 33.33`,
		`t3_usage_hub_window_resets_at_timestamp_seconds{source="mm",account="mm",window="session"} 1797854400.000`,
	}
	for _, want := range mustContain {
		if !strings.Contains(text, want) {
			t.Errorf("metrics output missing %q\n%s", want, text)
		}
	}
	if strings.Contains(text, `t3_usage_hub_window_resets_at_timestamp_seconds{source="mm",account="mm",window="weekly"}`) {
		t.Errorf("weekly window has no resetsAt and must not emit a reset timestamp\n%s", text)
	}
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if strings.HasPrefix(line, "#") || line == "" {
			continue
		}
		if !strings.Contains(line, " ") && !strings.Contains(line, "{") {
			t.Errorf("malformed metric line: %q", line)
		}
	}
}

func TestPromLabelValueEscaping(t *testing.T) {
	got := promLabelValue("a\"b\\c\nd")
	want := "a\\\"b\\\\c\\nd"
	if got != want {
		t.Errorf("promLabelValue = %q, want %q", got, want)
	}
}

func TestDashboardAndAssets(t *testing.T) {
	srv := newTestServer(t, "tok", &stubAdapter{name: "relay", typ: "newapi", account: sampleAccount("x", "Relay", 10)})

	rec := doRequest(t, srv, http.MethodGet, "/", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("index content-type = %q", ct)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("CSP = %q", csp)
	}
	if !strings.Contains(rec.Body.String(), "T3 Usage Hub") {
		t.Error("index page does not contain the app title")
	}
	if strings.Contains(rec.Body.String(), "<script>") || strings.Contains(rec.Body.String(), "onclick=") {
		t.Error("index page must not contain inline scripts or inline event handlers (CSP)")
	}

	for path, wantType := range map[string]string{
		"/assets/app.js":      "text/javascript",
		"/assets/style.css":   "text/css",
		"/assets/favicon.svg": "image/svg+xml",
	} {
		rec := doRequest(t, srv, http.MethodGet, path, "")
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d", path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, wantType) {
			t.Errorf("GET %s content-type = %q, want %q", path, ct, wantType)
		}
		if rec.Body.Len() == 0 {
			t.Errorf("GET %s returned empty body", path)
		}
	}

	if rec := doRequest(t, srv, http.MethodGet, "/does-not-exist", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown path = %d, want 404", rec.Code)
	}
	if rec := doRequest(t, srv, http.MethodPost, "/v1/quota", "Bearer tok"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /v1/quota = %d, want 405", rec.Code)
	}
	rec = doRequest(t, srv, http.MethodGet, "/healthz", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Errorf("/healthz = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, srv, http.MethodGet, "/readyz", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"ready"`) {
		t.Errorf("/readyz = %d %s", rec.Code, rec.Body.String())
	}
}
