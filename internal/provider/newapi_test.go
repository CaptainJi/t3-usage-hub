package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CaptainJi/t3-usage-hub/internal/quota"
)

type capturedRequest struct {
	Path   string
	Auth   string
	Accept string
	UA     string
}

func newTestNewAPI(srvURL, apiKey string) *NewAPIAdapter {
	return NewNewAPIAdapter("relay", "", "", srvURL, apiKey, quota.KindOther, "Key quota", "t3-usage-hub/test", NewHTTPClient())
}

func TestNewAPIAdapterSuccess(t *testing.T) {
	const payload = `{"code":true,"message":"ok","data":{"object":"token_usage","name":"Default Token","total_granted":1000000,"total_used":123456,"total_available":876544,"unlimited_quota":false,"expires_at":0}}`
	reqCh := make(chan capturedRequest, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCh <- capturedRequest{Path: r.URL.Path, Auth: r.Header.Get("Authorization"), Accept: r.Header.Get("Accept"), UA: r.Header.Get("User-Agent")}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, payload)
	}))
	defer srv.Close()

	acct, err := newTestNewAPI(srv.URL+"/", "sk-test").Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	req := <-reqCh
	if req.Path != "/api/usage/token" || req.Auth != "Bearer sk-test" || req.Accept != "application/json" || req.UA != "t3-usage-hub/test" {
		t.Errorf("unexpected upstream request: %+v", req)
	}
	if acct.ID != "relay" || acct.Label != "Default Token" {
		t.Errorf("account identity = %q / %q", acct.ID, acct.Label)
	}
	if len(acct.Windows) != 1 {
		t.Fatalf("windows = %d, want 1", len(acct.Windows))
	}
	w := acct.Windows[0]
	if w.ID != "quota" || w.Kind != "other" || w.Label != "Key quota" || w.UsedPercent != 12.35 || w.ResetsAt != "" {
		t.Errorf("window = %+v", w)
	}
	if err := quota.ValidateAccount(acct); err != nil {
		t.Errorf("account violates T3 contract: %v", err)
	}
}

func TestNewAPIAdapterTrailingSlashFallback(t *testing.T) {
	reqCh := make(chan capturedRequest, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCh <- capturedRequest{Path: r.URL.Path, Auth: r.Header.Get("Authorization")}
		switch strings.TrimPrefix(r.URL.Path, "/sub") {
		case "/api/usage/token/":
			_, _ = io.WriteString(w, `{"code":true,"data":{"name":"one-api","total_granted":100,"total_used":25,"total_available":75}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	acct, err := newTestNewAPI(srv.URL+"/sub", "sk-test").Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if got := acct.Windows[0].UsedPercent; got != 25 {
		t.Errorf("usedPercent = %v, want 25", got)
	}
	if acct.Label != "one-api" {
		t.Errorf("label = %q", acct.Label)
	}
	first, second := <-reqCh, <-reqCh
	if first.Path != "/sub/api/usage/token" || second.Path != "/sub/api/usage/token/" {
		t.Errorf("paths = %q, %q", first.Path, second.Path)
	}
	if second.Auth != "Bearer sk-test" {
		t.Errorf("second request auth = %q", second.Auth)
	}
}

func TestNewAPIAdapterParseCases(t *testing.T) {
	base := newTestNewAPI("https://relay.invalid", "sk-test")

	t.Run("unlimited quota", func(t *testing.T) {
		acct, err := base.parse([]byte(`{"code":true,"data":{"name":"Unlimited","total_granted":0,"total_used":500,"total_available":0,"unlimited_quota":true}}`))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		w := acct.Windows[0]
		if w.UsedPercent != 0 || w.Label != "Unlimited quota" || w.Kind != "other" {
			t.Errorf("unlimited window = %+v", w)
		}
	})

	t.Run("derive used from available and granted from parts", func(t *testing.T) {
		acct, err := base.parse([]byte(`{"code":true,"data":{"total_used":"25.5","total_available":"74.5"}}`))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if got := acct.Windows[0].UsedPercent; got != 25.5 {
			t.Errorf("usedPercent = %v, want 25.5", got)
		}
		if acct.Label != "relay" {
			t.Errorf("fallback label = %q, want source name", acct.Label)
		}
	})

	t.Run("clamps used above granted", func(t *testing.T) {
		acct, err := base.parse([]byte(`{"code":true,"data":{"total_granted":100,"total_used":150,"unlimited_quota":false}}`))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if got := acct.Windows[0].UsedPercent; got != 100 {
			t.Errorf("usedPercent = %v, want 100", got)
		}
	})

	t.Run("label override and provider instance", func(t *testing.T) {
		a := NewNewAPIAdapter("relay", "My Relay", "codex", "https://relay.invalid", "sk", quota.KindMonthly, "Monthly budget", "ua", NewHTTPClient())
		acct, err := a.parse([]byte(`{"code":true,"data":{"name":"ignored","total_granted":100,"total_used":40}}`))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if acct.Label != "My Relay" || acct.ProviderInstanceID != "codex" || acct.Windows[0].Kind != "monthly" || acct.Windows[0].Label != "Monthly budget" || acct.Windows[0].UsedPercent != 40 {
			t.Errorf("account = %+v", acct)
		}
	})

	errorCases := []struct {
		name string
		body string
		want string
	}{
		{"code false", `{"code":false,"message":"token not found"}`, "relay rejected the request: token not found"},
		{"success false", `{"success":false,"message":"Invalid Bearer token"}`, "relay rejected the request: Invalid Bearer token"},
		{"numeric failure code", `{"code":401,"message":"unauthorized"}`, "relay rejected the request: unauthorized"},
		{"no data", `{"code":true,"message":"ok"}`, "no data"},
		{"invalid json", `<html>oops</html>`, "invalid JSON"},
		{"no granted quota", `{"code":true,"data":{"total_granted":0,"total_used":0,"unlimited_quota":false}}`, "no granted quota"},
		{"negative values", `{"code":true,"data":{"total_granted":100,"total_used":-1}}`, "negative quota"},
		{"no usage fields", `{"code":true,"data":{"total_granted":100}}`, "neither total_used nor total_available"},
		{"bad number", `{"code":true,"data":{"total_granted":"lots","total_used":1}}`, "invalid number"},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := base.parse([]byte(tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestNewAPIAdapterHTTPFailures(t *testing.T) {
	t.Run("status error message", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"success":false,"message":"token not found"}`)
		}))
		defer srv.Close()
		_, err := newTestNewAPI(srv.URL, "sk-test").Fetch(context.Background())
		if err == nil || !strings.Contains(err.Error(), "upstream HTTP 401: token not found") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("html error body is not leaked", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "<html><body>secret gateway page</body></html>")
		}))
		defer srv.Close()
		_, err := newTestNewAPI(srv.URL, "sk-test").Fetch(context.Background())
		if err == nil || err.Error() != "upstream HTTP 502" {
			t.Fatalf("error = %v, want bare status", err)
		}
	})

	t.Run("oversized body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat(" ", maxUpstreamBodyBytes+10)))
		}))
		defer srv.Close()
		_, err := newTestNewAPI(srv.URL, "sk-test").Fetch(context.Background())
		if err == nil || !strings.Contains(err.Error(), "exceeds 1 MiB") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("refuses cross-host redirect without forwarding key", func(t *testing.T) {
		var leaked bool
		evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			leaked = true
			_, _ = io.WriteString(w, `{"code":true,"data":{"total_granted":1,"total_used":0}}`)
		}))
		defer evil.Close()
		redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, evil.URL+"/api/usage/token", http.StatusTemporaryRedirect)
		}))
		defer redirector.Close()
		_, err := newTestNewAPI(redirector.URL, "sk-test").Fetch(context.Background())
		if err == nil || !strings.Contains(err.Error(), "different scheme or host") {
			t.Fatalf("error = %v", err)
		}
		if leaked {
			t.Fatal("redirect target received a request; API key may have leaked")
		}
	})

	t.Run("context cancellation", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer srv.Close()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := newTestNewAPI(srv.URL, "sk-test").Fetch(ctx)
		if err == nil {
			t.Fatal("expected error from cancelled context")
		}
	})
}

func TestNewAPIAdapterJSONNumbersAsStrings(t *testing.T) {
	acct, err := newTestNewAPI("https://relay.invalid", "sk").parse([]byte(`{"code":200,"data":{"total_granted":"1000","total_used":"250.5","total_available":"749.5"}}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if acct.Windows[0].UsedPercent != 25.05 {
		t.Errorf("usedPercent = %v, want 25.05", acct.Windows[0].UsedPercent)
	}
	raw, _ := json.Marshal(acct)
	if !strings.Contains(string(raw), `"usedPercent":25.05`) {
		t.Errorf("unexpected JSON: %s", raw)
	}
}
