package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

func envLookup(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := values[name]
		return v, ok
	}
}

const minimalConfig = `
server:
  token: "${HUB_TOKEN}"
sources:
  - name: relay
    type: newapi
    base_url: https://relay.example.com/v1/
    api_key: "${RELAY_KEY}"
  - name: minimax
    type: minimax
    label: "MiniMax 国内"
    api_key: "${MINIMAX_KEY}"
    region: cn
`

func TestParseDefaultsAndEnv(t *testing.T) {
	cfg, err := Parse([]byte(minimalConfig), envLookup(map[string]string{
		"HUB_TOKEN":   "tok",
		"RELAY_KEY":   "sk-relay",
		"MINIMAX_KEY": "sk-minimax",
	}))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Server.Listen != "0.0.0.0:8318" {
		t.Errorf("listen = %q", cfg.Server.Listen)
	}
	if cfg.Server.RefreshInterval.Duration != 60*time.Second {
		t.Errorf("refresh = %s", cfg.Server.RefreshInterval.Duration)
	}
	if cfg.Server.RequestTimeout.Duration != 8*time.Second {
		t.Errorf("timeout = %s", cfg.Server.RequestTimeout.Duration)
	}
	if cfg.Server.MaxStale.Duration != 15*time.Minute {
		t.Errorf("max_stale = %s", cfg.Server.MaxStale.Duration)
	}
	relay := cfg.Sources[0]
	if relay.BaseURL != "https://relay.example.com" {
		t.Errorf("relay base_url = %q, want trailing /v1/ stripped", relay.BaseURL)
	}
	if relay.WindowKind != "other" || relay.WindowLabel != "Key quota" {
		t.Errorf("relay defaults = %q/%q", relay.WindowKind, relay.WindowLabel)
	}
	mm := cfg.Sources[1]
	if mm.Region != "cn" || mm.SessionLabel != "5-hour window" || mm.WeeklyLabel != "Weekly window" {
		t.Errorf("minimax defaults = %q/%q/%q", mm.Region, mm.SessionLabel, mm.WeeklyLabel)
	}
	if !relay.IsEnabled() || !mm.IsEnabled() {
		t.Error("sources should be enabled by default")
	}
}

func TestParseEnvRules(t *testing.T) {
	lookup := envLookup(map[string]string{"PRESENT": "yes", "EMPTY": "", "DEFAULTED": ""})
	got, err := expandEnv("${PRESENT}-${EMPTY:-${NOPE:fallback}}-${DEFAULTED:-dflt}-${UNSET:-x}", lookup)
	if err != nil {
		t.Fatalf("expandEnv: %v", err)
	}
	if got != "yes-${NOPE:fallback}-dflt-x" {
		t.Errorf("expandEnv = %q", got)
	}
	if _, err := expandEnv("${MISSING}", lookup); err == nil || !strings.Contains(err.Error(), "MISSING") {
		t.Errorf("expected missing env error, got %v", err)
	}
	if _, err := expandEnv("${EMPTY}", lookup); err == nil {
		t.Error("expected empty required env to fail")
	}
}

func TestParseDoesNotExpandCommentsOrReinterpretSecrets(t *testing.T) {
	cfgText := "# comment with ${NOT_A_VAR}\n" +
		"server:\n  token: '${TOKEN}'\n" +
		"sources:\n  - name: relay\n    type: newapi\n    base_url: https://relay.example.com\n    api_key: '${KEY}'\n"
	cfg, err := Parse([]byte(cfgText), envLookup(map[string]string{
		"TOKEN": "a:#tricky\"token'",
		"KEY":   "sk-abc:#not-a-comment",
	}))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Server.Token != "a:#tricky\"token'" || cfg.Sources[0].APIKey != "sk-abc:#not-a-comment" {
		t.Errorf("secrets were altered: token=%q key=%q", cfg.Server.Token, cfg.Sources[0].APIKey)
	}
}

func TestParseRejectsBadConfig(t *testing.T) {
	base := envLookup(map[string]string{"KEY": "sk-key"})
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{"empty", "", "empty"},
		{"unknown field", "server:\n  bogus: 1\nsources:\n  - name: relay\n    type: newapi\n    base_url: https://r.example\n    api_key: \"${KEY}\"\n", "bogus"},
		{"bad type", "sources:\n  - name: relay\n    type: foo\n    api_key: x\n", "type must be"},
		{"missing key", "sources:\n  - name: relay\n    type: newapi\n    base_url: https://r.example\n", "api_key is required"},
		{"missing env", "sources:\n  - name: relay\n    type: newapi\n    base_url: https://r.example\n    api_key: \"${NOPE}\"\n", "NOPE"},
		{"bad scheme", "sources:\n  - name: relay\n    type: newapi\n    base_url: ftp://r.example\n    api_key: x\n", "http:// or https://"},
		{"userinfo", "sources:\n  - name: relay\n    type: newapi\n    base_url: https://u:p@r.example\n    api_key: x\n", "username or password"},
		{"query", "sources:\n  - name: relay\n    type: newapi\n    base_url: https://r.example?x=1\n    api_key: x\n", "query string"},
		{"missing base", "sources:\n  - name: relay\n    type: newapi\n    api_key: x\n", "base_url is required"},
		{"duplicate name", "sources:\n  - name: relay\n    type: newapi\n    base_url: https://r.example\n    api_key: x\n  - name: relay\n    type: minimax\n    api_key: y\n", "duplicate source name"},
		{"bad name", "sources:\n  - name: Relay One\n    type: newapi\n    base_url: https://r.example\n    api_key: x\n", "name"},
		{"bad kind", "sources:\n  - name: relay\n    type: newapi\n    base_url: https://r.example\n    api_key: x\n    window_kind: yearly\n", "window_kind"},
		{"bad region", "sources:\n  - name: mm\n    type: minimax\n    api_key: x\n    region: mars\n", "region"},
		{"bad pi id", "sources:\n  - name: mm\n    type: minimax\n    api_key: x\n    provider_instance_id: 9bad\n", "provider_instance_id"},
		{"short refresh", "server:\n  refresh_interval: 5s\nsources:\n  - name: mm\n    type: minimax\n    api_key: x\n", "refresh_interval"},
		{"long timeout", "server:\n  request_timeout: 1m\nsources:\n  - name: mm\n    type: minimax\n    api_key: x\n", "request_timeout"},
		{"bad duration", "server:\n  refresh_interval: soon\nsources:\n  - name: mm\n    type: minimax\n    api_key: x\n", "invalid duration"},
		{"bad log level", "server:\n  log_level: verbose\nsources:\n  - name: mm\n    type: minimax\n    api_key: x\n", "log_level"},
		{"bad listen", "server:\n  listen: nonsense\nsources:\n  - name: mm\n    type: minimax\n    api_key: x\n", "host:port"},
		{"token space", "server:\n  token: \"a b\"\nsources:\n  - name: mm\n    type: minimax\n    api_key: x\n", "whitespace"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml), base)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestParseAllowsNoEnabledSources(t *testing.T) {
	// A fresh deployment may start before any upstream keys exist.
	cfg, err := Parse([]byte("server: {}\nsources: []\n"), envLookup(nil))
	if err != nil {
		t.Fatalf("Parse with no sources: %v", err)
	}
	if len(cfg.Sources) != 0 {
		t.Errorf("sources = %d, want 0", len(cfg.Sources))
	}
	cfg, err = Parse([]byte("sources:\n  - name: relay\n    type: newapi\n    enabled: false\n"), envLookup(nil))
	if err != nil {
		t.Fatalf("Parse with only disabled sources: %v", err)
	}
	if cfg.Sources[0].IsEnabled() {
		t.Error("source should be disabled")
	}
}

func TestDisabledSourceAllowsDraft(t *testing.T) {
	cfg, err := Parse([]byte(`
sources:
  - name: relay
    type: newapi
    base_url: https://relay.example.com
    api_key: "${KEY}"
  - name: minimax
    type: minimax
    enabled: false
`), envLookup(map[string]string{"KEY": "sk"}))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Sources[1].IsEnabled() {
		t.Error("minimax should be disabled")
	}
}

func TestExampleConfigIsValid(t *testing.T) {
	data, err := os.ReadFile("../../config.example.yaml")
	if err != nil {
		t.Fatalf("read config.example.yaml: %v", err)
	}
	// Values that docker compose passes from .env.example.
	cfg, err := Parse(data, envLookup(map[string]string{
		"T3_USAGE_HUB_TOKEN": "0123456789abcdef0123456789abcdef",
		"RELAY_BASE_URL":     "https://relay.example.com",
		"RELAY_API_KEY":      "sk-relay",
		"MINIMAX_API_KEY":    "sk-minimax",
	}))
	if err != nil {
		t.Fatalf("config.example.yaml is invalid: %v", err)
	}
	if len(cfg.Sources) != 2 || cfg.Sources[0].Type != "newapi" || cfg.Sources[1].Type != "minimax" {
		t.Errorf("unexpected example sources: %+v", cfg.Sources)
	}
}

func TestBaseURLNormalization(t *testing.T) {
	cases := []struct {
		in, want string
		stripV1  bool
	}{
		{"https://relay.example.com/", "https://relay.example.com", true},
		{"https://relay.example.com/v1", "https://relay.example.com", true},
		{"https://relay.example.com/v1/", "https://relay.example.com", true},
		{"https://relay.example.com/newapi/v1", "https://relay.example.com/newapi", true},
		{"https://relay.example.com/api", "https://relay.example.com/api", true},
		{"https://api.minimax.cn/", "https://api.minimax.cn", false},
		{"https://proxy.example.com/minimax/", "https://proxy.example.com/minimax", false},
		{"https://proxy.example.com/v1", "https://proxy.example.com/v1", false},
	}
	for _, tc := range cases {
		got, err := normalizeBaseURL(tc.in, tc.stripV1)
		if err != nil {
			t.Errorf("normalizeBaseURL(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("normalizeBaseURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
