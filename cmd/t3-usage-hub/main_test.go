package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRunBasics(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"version"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "t3-usage-hub dev") {
		t.Errorf("version: code=%d out=%q", code, out.String())
	}
	out.Reset()
	if code := run([]string{"--help"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "t3-usage-hub serve") {
		t.Errorf("help: code=%d out=%q", code, out.String())
	}
	if code := run(nil, &out, &errOut); code != 2 {
		t.Errorf("no args: code=%d, want 2", code)
	}
	if code := run([]string{"nope"}, &out, &errOut); code != 2 {
		t.Errorf("unknown command: code=%d, want 2", code)
	}
	if code := run([]string{"serve", "--config", "/nonexistent/config.yaml"}, &out, &errOut); code != 1 {
		t.Errorf("missing config: code=%d, want 1", code)
	}
}

func TestHealthcheck(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	if code := run([]string{"healthcheck", "--url", srv.URL, "--timeout", "2s"}, &out, &errOut); code != 0 {
		t.Errorf("healthy: code=%d err=%q", code, errOut.String())
	}
	status = http.StatusServiceUnavailable
	if code := run([]string{"healthcheck", "--url", srv.URL}, &out, &errOut); code != 1 {
		t.Errorf("unhealthy: code=%d, want 1", code)
	}
	if code := run([]string{"healthcheck", "--url", "http://127.0.0.1:1/healthz", "--timeout", "300ms"}, &out, &errOut); code != 1 {
		t.Errorf("unreachable: code=%d, want 1", code)
	}
}
