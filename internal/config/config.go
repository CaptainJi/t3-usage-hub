// Package config loads and validates the YAML configuration for t3-usage-hub.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration is a time.Duration decoded from YAML strings such as "60s" or "5m".
type Duration struct {
	time.Duration
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode {
		return errors.New("duration must be a string such as \"60s\" or \"5m\"")
	}
	var raw string
	if err := node.Decode(&raw); err != nil {
		return errors.New("duration must be a string such as \"60s\" or \"5m\"")
	}
	raw = strings.TrimSpace(raw)
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("invalid duration %q (use a unit, e.g. 60s, 5m)", raw)
	}
	d.Duration = parsed
	return nil
}

// Config is the root of config.yaml.
type Config struct {
	Server  ServerConfig   `yaml:"server"`
	Sources []SourceConfig `yaml:"sources"`
}

// ServerConfig holds process-wide settings.
type ServerConfig struct {
	Listen          string   `yaml:"listen"`
	Token           string   `yaml:"token"`
	RefreshInterval Duration `yaml:"refresh_interval"`
	RequestTimeout  Duration `yaml:"request_timeout"`
	MaxStale        Duration `yaml:"max_stale"`
	LogLevel        string   `yaml:"log_level"`
}

// SourceConfig describes one upstream quota source. Fields are shared between
// the newapi and minimax types; only the relevant ones are validated.
type SourceConfig struct {
	Name    string `yaml:"name"`
	Type    string `yaml:"type"`
	Enabled *bool  `yaml:"enabled"`
	Label   string `yaml:"label"`
	APIKey  string `yaml:"api_key"`

	ProviderInstanceID string `yaml:"provider_instance_id"`

	// Shared: relay root for newapi; optional custom API origin/base for minimax.
	BaseURL string `yaml:"base_url"`

	// newapi only.
	WindowKind  string `yaml:"window_kind"`
	WindowLabel string `yaml:"window_label"`

	// minimax only.
	Region       string `yaml:"region"`
	SessionLabel string `yaml:"session_label"`
	WeeklyLabel  string `yaml:"weekly_label"`
}

// IsEnabled reports whether the source is enabled. Enabled defaults to true.
func (s SourceConfig) IsEnabled() bool {
	return s.Enabled == nil || *s.Enabled
}

const (
	// MaxSources bounds the number of enabled upstreams (and payload size).
	MaxSources = 64

	defaultListen          = "0.0.0.0:8318"
	defaultRefreshInterval = 60 * time.Second
	defaultRequestTimeout  = 8 * time.Second
	defaultMaxStale        = 15 * time.Minute
	defaultLogLevel        = "info"
)

// Default returns a Config with defaults applied and no sources.
func Default() Config {
	return Config{
		Server: ServerConfig{
			Listen:          defaultListen,
			RefreshInterval: Duration{defaultRefreshInterval},
			RequestTimeout:  Duration{defaultRequestTimeout},
			MaxStale:        Duration{defaultMaxStale},
			LogLevel:        defaultLogLevel,
		},
	}
}

// Load reads, expands and validates a config file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	cfg, err := Parse(data, os.LookupEnv)
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg, nil
}

var envRefPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-((?:[^{}]|\{[^{}]*\})*))?\}`)

// expandEnv replaces ${NAME} (required, non-empty) and ${NAME:-default}
// (default used when unset or empty). Other dollar signs are left untouched.
func expandEnv(value string, lookup func(string) (string, bool)) (string, error) {
	var firstErr error
	out := envRefPattern.ReplaceAllStringFunc(value, func(match string) string {
		if firstErr != nil {
			return match
		}
		sub := envRefPattern.FindStringSubmatch(match)
		name := sub[1]
		hasDefault := strings.Contains(match, ":-")
		def := sub[2]
		val, ok := lookup(name)
		if (!ok || val == "") && hasDefault {
			return def
		}
		if !ok || val == "" {
			firstErr = fmt.Errorf("environment variable %s is not set or is empty", name)
			return match
		}
		return val
	})
	if firstErr != nil {
		return "", firstErr
	}
	return out, nil
}

// expandNode expands environment references in YAML string scalars only, so
// comments are ignored and expanded secrets are never re-parsed as YAML.
func expandNode(node *yaml.Node, lookup func(string) (string, bool)) error {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.ScalarNode && (node.Tag == "!!str" || node.Tag == "") && strings.Contains(node.Value, "${") {
		expanded, err := expandEnv(node.Value, lookup)
		if err != nil {
			if node.Line > 0 {
				return fmt.Errorf("line %d: %w", node.Line, err)
			}
			return err
		}
		node.Value = expanded
		node.Tag = "!!str"
	}
	for _, child := range node.Content {
		if err := expandNode(child, lookup); err != nil {
			return err
		}
	}
	return nil
}

// Parse decodes and validates YAML config bytes. lookup resolves env vars.
func Parse(data []byte, lookup func(string) (string, bool)) (*Config, error) {
	cfg := Default()

	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("parse YAML: %w", err)
	}
	if root.Kind == 0 || len(root.Content) == 0 {
		return nil, errors.New("config is empty")
	}
	if err := expandNode(&root, lookup); err != nil {
		return nil, err
	}
	var expanded bytes.Buffer
	enc := yaml.NewEncoder(&expanded)
	enc.SetIndent(2)
	if err := enc.Encode(&root); err != nil {
		return nil, fmt.Errorf("re-encode config: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("re-encode config: %w", err)
	}

	dec := yaml.NewDecoder(bytes.NewReader(expanded.Bytes()))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("multiple YAML documents are not supported")
	}
	if err := cfg.validateAndNormalize(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

var (
	sourceNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	piIDPattern       = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)
)

func (c *Config) validateAndNormalize() error {
	s := &c.Server
	s.Listen = strings.TrimSpace(s.Listen)
	if s.Listen == "" {
		return errors.New("server.listen must not be empty")
	}
	host, port, err := net.SplitHostPort(s.Listen)
	if err != nil {
		return fmt.Errorf("server.listen %q must be host:port (e.g. 0.0.0.0:8318)", s.Listen)
	}
	_ = host
	portNum, err := strconv.Atoi(port)
	if err != nil || portNum < 1 || portNum > 65535 {
		return fmt.Errorf("server.listen %q has an invalid port", s.Listen)
	}
	s.Token = strings.TrimSpace(s.Token)
	if strings.ContainsAny(s.Token, " \t\r\n") {
		return errors.New("server.token must not contain whitespace")
	}
	if s.LogLevel == "" {
		s.LogLevel = defaultLogLevel
	}
	s.LogLevel = strings.ToLower(strings.TrimSpace(s.LogLevel))
	switch s.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("server.log_level %q must be one of debug, info, warn, error", s.LogLevel)
	}
	if s.RefreshInterval.Duration < 10*time.Second || s.RefreshInterval.Duration > time.Hour {
		return fmt.Errorf("server.refresh_interval must be between 10s and 1h (got %s)", s.RefreshInterval.Duration)
	}
	if s.RequestTimeout.Duration < time.Second || s.RequestTimeout.Duration > 30*time.Second {
		return fmt.Errorf("server.request_timeout must be between 1s and 30s (got %s)", s.RequestTimeout.Duration)
	}
	if s.MaxStale.Duration < 0 || s.MaxStale.Duration > 7*24*time.Hour {
		return fmt.Errorf("server.max_stale must be between 0s (never expire) and 168h (got %s)", s.MaxStale.Duration)
	}

	seenNames := make(map[string]struct{}, len(c.Sources))
	enabledCount := 0
	for i := range c.Sources {
		src := &c.Sources[i]
		if err := normalizeSource(src); err != nil {
			return fmt.Errorf("sources[%d]: %w", i, err)
		}
		if _, dup := seenNames[src.Name]; dup {
			return fmt.Errorf("sources[%d]: duplicate source name %q", i, src.Name)
		}
		seenNames[src.Name] = struct{}{}
		if src.IsEnabled() {
			enabledCount++
		}
	}
	// Zero enabled sources is allowed so the service can be deployed before
	// its upstream keys are configured; main logs a warning and /v1/quota
	// answers 503 until a source is added.
	if enabledCount > MaxSources {
		return fmt.Errorf("too many enabled sources (%d); maximum is %d", enabledCount, MaxSources)
	}
	return nil
}

func normalizeSource(s *SourceConfig) error {
	s.Name = strings.TrimSpace(s.Name)
	if !sourceNamePattern.MatchString(s.Name) {
		return fmt.Errorf("name %q must match %s (lowercase letters, digits, dot, underscore, hyphen; max 64 chars)", s.Name, sourceNamePattern.String())
	}
	s.Type = strings.ToLower(strings.TrimSpace(s.Type))
	s.Label = strings.TrimSpace(s.Label)
	s.APIKey = strings.TrimSpace(s.APIKey)
	s.ProviderInstanceID = strings.TrimSpace(s.ProviderInstanceID)
	s.BaseURL = strings.TrimSpace(s.BaseURL)

	switch s.Type {
	case "newapi", "minimax":
	default:
		return fmt.Errorf("source %q: type must be \"newapi\" or \"minimax\" (got %q)", s.Name, s.Type)
	}
	if s.ProviderInstanceID != "" {
		if len(s.ProviderInstanceID) > 64 || !piIDPattern.MatchString(s.ProviderInstanceID) {
			return fmt.Errorf("source %q: provider_instance_id %q must start with a letter and contain only letters, digits, _ or - (max 64 chars)", s.Name, s.ProviderInstanceID)
		}
	}
	if !s.IsEnabled() {
		// Disabled sources are ignored; allow incomplete drafts.
		return nil
	}
	if s.APIKey == "" {
		return fmt.Errorf("source %q: api_key is required (set it directly or via an environment reference such as ${MY_KEY})", s.Name)
	}

	switch s.Type {
	case "newapi":
		base, err := normalizeBaseURL(s.BaseURL, true)
		if err != nil {
			return fmt.Errorf("source %q: base_url: %w", s.Name, err)
		}
		if base == "" {
			return fmt.Errorf("source %q: base_url is required for newapi sources (the relay root URL, e.g. https://relay.example.com)", s.Name)
		}
		s.BaseURL = base
		s.WindowKind = strings.ToLower(strings.TrimSpace(s.WindowKind))
		if s.WindowKind == "" {
			s.WindowKind = "other"
		}
		switch s.WindowKind {
		case "session", "weekly", "monthly", "other":
		default:
			return fmt.Errorf("source %q: window_kind %q must be one of session, weekly, monthly, other", s.Name, s.WindowKind)
		}
		s.WindowLabel = strings.TrimSpace(s.WindowLabel)
		if s.WindowLabel == "" {
			s.WindowLabel = "Key quota"
		}
	case "minimax":
		if s.BaseURL != "" {
			base, err := normalizeBaseURL(s.BaseURL, false)
			if err != nil {
				return fmt.Errorf("source %q: base_url: %w", s.Name, err)
			}
			s.BaseURL = base
		}
		s.Region = strings.ToLower(strings.TrimSpace(s.Region))
		if s.Region == "" {
			s.Region = "cn"
		}
		switch s.Region {
		case "cn", "global":
		default:
			return fmt.Errorf("source %q: region %q must be \"cn\" or \"global\"", s.Name, s.Region)
		}
		s.SessionLabel = strings.TrimSpace(s.SessionLabel)
		if s.SessionLabel == "" {
			s.SessionLabel = "5-hour window"
		}
		s.WeeklyLabel = strings.TrimSpace(s.WeeklyLabel)
		if s.WeeklyLabel == "" {
			s.WeeklyLabel = "Weekly window"
		}
	}
	return nil
}

// normalizeBaseURL validates an http(s) base URL and trims trailing slashes.
// When stripV1 is true, a trailing "/v1" path is removed so that both
// "https://relay.example.com" and "https://relay.example.com/v1" work.
func normalizeBaseURL(raw string, stripV1 bool) (string, error) {
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("URL %q must start with http:// or https://", raw)
	}
	if u.Host == "" {
		return "", fmt.Errorf("URL %q has no host", raw)
	}
	if u.User != nil {
		return "", errors.New("URL must not contain a username or password")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", errors.New("URL must not contain a query string")
	}
	if u.Fragment != "" {
		return "", errors.New("URL must not contain a fragment")
	}
	path := strings.TrimRight(u.Path, "/")
	if stripV1 {
		path = strings.TrimSuffix(path, "/v1")
		path = strings.TrimRight(path, "/")
	}
	u.Path = path
	u.RawPath = ""
	return strings.TrimRight(u.String(), "/"), nil
}
