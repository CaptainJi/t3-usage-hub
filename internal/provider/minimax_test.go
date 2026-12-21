package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CaptainJi/t3-usage-hub/internal/quota"
)

func newTestMiniMax(baseURL string) *MiniMaxAdapter {
	return NewMiniMaxAdapter("minimax", "MiniMax M Plan", "", baseURL, "sk-mm", "5-hour window", "Weekly window", "t3-usage-hub/test", NewHTTPClient())
}

func TestMiniMaxAdapterOfficialExample(t *testing.T) {
	const payload = `{"model_remains":[{"model_name":"general","current_interval_used_percent":"8%","current_interval_total_percent":"100%","current_interval_status":1,"end_time":1796731215319,"remains_time":1553506,"current_weekly_used_percent":"19%","current_weekly_total_percent":"100%","current_weekly_status":1,"weekly_end_time":1797274352477,"weekly_remains_time":544690664}],"base_resp":{"status_code":0,"status_msg":"success"}}`
	reqCh := make(chan capturedRequest, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCh <- capturedRequest{Path: r.URL.Path, Auth: r.Header.Get("Authorization"), Accept: r.Header.Get("Accept"), UA: r.Header.Get("User-Agent")}
		_, _ = io.WriteString(w, payload)
	}))
	defer srv.Close()

	acct, err := newTestMiniMax(srv.URL).Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	req := <-reqCh
	if req.Path != "/backend/account/token_plan/remains_percent" || req.Auth != "Bearer sk-mm" || req.Accept != "application/json" || req.UA != "t3-usage-hub/test" {
		t.Errorf("unexpected upstream request: %+v", req)
	}
	if acct.ID != "minimax" || acct.Label != "MiniMax M Plan" {
		t.Errorf("account identity = %q / %q", acct.ID, acct.Label)
	}
	if len(acct.Windows) != 2 {
		t.Fatalf("windows = %d, want 2: %+v", len(acct.Windows), acct.Windows)
	}
	session, weekly := acct.Windows[0], acct.Windows[1]
	if session.ID != "session" || session.Kind != "session" || session.Label != "5-hour window" || session.UsedPercent != 8 {
		t.Errorf("session window = %+v", session)
	}
	if session.ResetsAt != time.UnixMilli(1796731215319).UTC().Format(time.RFC3339) {
		t.Errorf("session resetsAt = %q", session.ResetsAt)
	}
	if weekly.ID != "weekly" || weekly.Kind != "weekly" || weekly.Label != "Weekly window" || weekly.UsedPercent != 19 {
		t.Errorf("weekly window = %+v", weekly)
	}
	if weekly.ResetsAt != time.UnixMilli(1797274352477).UTC().Format(time.RFC3339) {
		t.Errorf("weekly resetsAt = %q", weekly.ResetsAt)
	}
	if err := quota.ValidateAccount(acct); err != nil {
		t.Errorf("account violates T3 contract: %v", err)
	}
}

func TestMiniMaxAdapterWindowRules(t *testing.T) {
	a := newTestMiniMax("https://api.minimax.invalid")

	t.Run("scale tier only reports weekly", func(t *testing.T) {
		acct, err := a.parse([]byte(`{"model_remains":[{"model_name":"general","current_interval_used_percent":"0%","current_interval_total_percent":"100%","current_interval_status":3,"end_time":0,"current_weekly_used_percent":"42.5%","current_weekly_total_percent":"100%","current_weekly_status":1,"weekly_end_time":1797274352477}],"base_resp":{"status_code":0,"status_msg":"success"}}`))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if len(acct.Windows) != 1 || acct.Windows[0].ID != "weekly" || acct.Windows[0].UsedPercent != 42.5 {
			t.Errorf("windows = %+v", acct.Windows)
		}
	})

	t.Run("exhausted status forces 100 percent", func(t *testing.T) {
		acct, err := a.parse([]byte(`{"model_remains":[{"model_name":"general","current_interval_status":2,"end_time":1796731215319,"current_weekly_used_percent":"50%","current_weekly_status":1}],"base_resp":{"status_code":0}}`))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if len(acct.Windows) != 2 || acct.Windows[0].UsedPercent != 100 || acct.Windows[1].UsedPercent != 50 {
			t.Errorf("windows = %+v", acct.Windows)
		}
	})

	t.Run("missing end_time omits resetsAt", func(t *testing.T) {
		acct, err := a.parse([]byte(`{"model_remains":[{"model_name":"general","current_interval_used_percent":8,"current_interval_status":1,"current_weekly_used_percent":"","current_weekly_status":1}],"base_resp":{"status_code":0}}`))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if len(acct.Windows) != 1 || acct.Windows[0].UsedPercent != 8 || acct.Windows[0].ResetsAt != "" {
			t.Errorf("windows = %+v", acct.Windows)
		}
	})

	t.Run("relative to total percent when total is not 100", func(t *testing.T) {
		acct, err := a.parse([]byte(`{"model_remains":[{"model_name":"general","current_interval_used_percent":"10%","current_interval_total_percent":"50%","current_interval_status":1,"current_weekly_status":3}],"base_resp":{"status_code":0}}`))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if len(acct.Windows) != 1 || acct.Windows[0].UsedPercent != 20 {
			t.Errorf("windows = %+v", acct.Windows)
		}
	})

	t.Run("prefers general pool", func(t *testing.T) {
		acct, err := a.parse([]byte(`{"model_remains":[{"model_name":"video","current_weekly_used_percent":"99%","current_weekly_status":1},{"model_name":"general","current_weekly_used_percent":"12%","current_weekly_status":1}],"base_resp":{"status_code":0}}`))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if len(acct.Windows) != 1 || acct.Windows[0].UsedPercent != 12 {
			t.Errorf("windows = %+v", acct.Windows)
		}
	})

	t.Run("custom labels and provider instance", func(t *testing.T) {
		b := NewMiniMaxAdapter("mm-work", "MiniMax 工作", "claudeAgent", "https://x.invalid", "sk", "5 小时", "每周", "ua", NewHTTPClient())
		acct, err := b.parse([]byte(`{"model_remains":[{"model_name":"general","current_interval_used_percent":"1%","current_interval_status":1,"current_weekly_used_percent":"2%","current_weekly_status":1}],"base_resp":{"status_code":0}}`))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if acct.Label != "MiniMax 工作" || acct.ProviderInstanceID != "claudeAgent" || acct.Windows[0].Label != "5 小时" || acct.Windows[1].Label != "每周" {
			t.Errorf("account = %+v", acct)
		}
	})

	errorCases := []struct {
		name string
		body string
		want string
	}{
		{"api error", `{"base_resp":{"status_code":1016,"status_msg":"invalid api key"}}`, "minimax API error 1016: invalid api key"},
		{"api error no message", `{"base_resp":{"status_code":1003}}`, "minimax API error 1003"},
		{"no entries", `{"model_remains":[],"base_resp":{"status_code":0}}`, "no model_remains"},
		{"all unlimited", `{"model_remains":[{"model_name":"general","current_interval_status":3,"current_weekly_status":3}],"base_resp":{"status_code":0}}`, "no finite quota windows"},
		{"all missing", `{"model_remains":[{"model_name":"general"}],"base_resp":{"status_code":0}}`, "no finite quota windows"},
		{"invalid percent", `{"model_remains":[{"model_name":"general","current_interval_used_percent":"abc%","current_interval_status":1}],"base_resp":{"status_code":0}}`, "invalid percentage"},
		{"invalid json", `not json`, "invalid JSON"},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := a.parse([]byte(tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestMiniMaxAdapterHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"base_resp":{"status_code":1002,"status_msg":"rate limit"}}`)
	}))
	defer srv.Close()
	_, err := newTestMiniMax(srv.URL).Fetch(context.Background())
	if err == nil || !strings.Contains(err.Error(), "upstream HTTP 429: rate limit") {
		t.Fatalf("error = %v", err)
	}
}
