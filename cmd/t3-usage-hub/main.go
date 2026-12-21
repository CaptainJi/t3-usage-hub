// Command t3-usage-hub serves usage quotas in the HTTP quota source format
// consumed by T3 Code.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/CaptainJi/t3-usage-hub/internal/config"
	"github.com/CaptainJi/t3-usage-hub/internal/provider"
	"github.com/CaptainJi/t3-usage-hub/internal/server"
)

// Set at build time with -ldflags "-X main.version=... -X main.commit=... -X main.buildDate=...".
var (
	version   = "dev"
	commit    = "unknown"
	buildDate = "unknown"
)

const usageText = `t3-usage-hub - HTTP quota source for T3 Code

Usage:
  t3-usage-hub serve [--config /etc/t3-usage-hub/config.yaml]
  t3-usage-hub healthcheck [--url http://127.0.0.1:8318/healthz] [--timeout 3s]
  t3-usage-hub version

In config.yaml, ${NAME} expands to a required non-empty environment variable
and ${NAME:-default} falls back to "default" when NAME is unset or empty.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return 2
	}
	switch args[0] {
	case "serve":
		return runServe(args[1:], stderr)
	case "healthcheck":
		return runHealthcheck(args[1:], stderr)
	case "version", "--version", "-version":
		fmt.Fprintf(stdout, "t3-usage-hub %s (commit %s, built %s)\n", version, commit, buildDate)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usageText)
		return 2
	}
}

func newLogger(level string, w io.Writer) *slog.Logger {
	var lvl slog.Level
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: lvl}))
}

func runServe(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "/etc/t3-usage-hub/config.yaml", "path to the YAML configuration file")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "t3-usage-hub: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "t3-usage-hub: %v\n", err)
		return 1
	}
	logger := newLogger(cfg.Server.LogLevel, stderr)

	client := provider.NewHTTPClient()
	adapters, err := provider.BuildAdapters(cfg, client, "t3-usage-hub/"+version)
	if err != nil {
		logger.Error("invalid sources", "error", err)
		return 1
	}
	mgr := provider.NewManager(
		adapters,
		cfg.Server.RefreshInterval.Duration,
		cfg.Server.RequestTimeout.Duration,
		cfg.Server.MaxStale.Duration,
		logger,
	)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("starting t3-usage-hub",
		"version", version, "commit", commit, "listen", cfg.Server.Listen,
		"sources", len(adapters), "refresh_interval", cfg.Server.RefreshInterval.Duration.String(),
		"request_timeout", cfg.Server.RequestTimeout.Duration.String(),
		"max_stale", cfg.Server.MaxStale.Duration.String(),
		"auth", cfg.Server.Token != "",
	)
	if cfg.Server.Token == "" {
		logger.Warn("no bearer token configured; /v1/quota and /api/status are unauthenticated")
	}
	if len(adapters) == 0 {
		logger.Warn("no enabled sources configured; /v1/quota returns 503 until sources are added and the service is restarted")
	}

	started := time.Now()
	mgr.RefreshOnce(ctx)
	if resp, ok := mgr.Quota(time.Now()); ok {
		logger.Info("initial quota refresh complete", "accounts", len(resp.Accounts), "elapsed", time.Since(started).Round(time.Millisecond).String())
	} else {
		logger.Warn("initial quota refresh produced no usable accounts; see the dashboard and source errors", "elapsed", time.Since(started).Round(time.Millisecond).String())
	}
	if ctx.Err() != nil {
		logger.Info("stopped before serving")
		return 0
	}

	handler := server.New(mgr, cfg.Server.Token, logger, server.BuildInfo{
		Version:   version,
		Commit:    commit,
		BuildDate: buildDate,
	})
	httpServer := &http.Server{
		Addr:              cfg.Server.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	go mgr.Run(ctx)
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- httpServer.ListenAndServe()
	}()
	logger.Info("http server listening", "addr", cfg.Server.Listen)

	exitCode := 0
	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server failed", "error", err)
			exitCode = 1
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Warn("graceful shutdown timed out; closing connections", "error", err)
		_ = httpServer.Close()
	}
	logger.Info("stopped")
	return exitCode
}

func runHealthcheck(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	url := fs.String("url", "http://127.0.0.1:8318/healthz", "health endpoint URL")
	timeout := fs.Duration("timeout", 3*time.Second, "request timeout")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *timeout <= 0 {
		fmt.Fprintln(stderr, "t3-usage-hub healthcheck: --timeout must be positive")
		return 2
	}
	client := &http.Client{Timeout: *timeout}
	resp, err := client.Get(*url)
	if err != nil {
		fmt.Fprintf(stderr, "t3-usage-hub healthcheck: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "t3-usage-hub healthcheck: unexpected HTTP %d\n", resp.StatusCode)
		return 1
	}
	return 0
}
