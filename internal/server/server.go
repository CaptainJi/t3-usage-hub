// Package server exposes the T3 Code HTTP quota endpoint, a small dashboard,
// health endpoints and Prometheus metrics.
package server

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/CaptainJi/t3-usage-hub/internal/provider"
	"github.com/CaptainJi/t3-usage-hub/internal/quota"
)

//go:embed web/index.html web/app.js web/style.css web/favicon.svg
var webFS embed.FS

const contentSecurityPolicy = "default-src 'self'; connect-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// BuildInfo carries version metadata injected at build time.
type BuildInfo struct {
	Version   string
	Commit    string
	BuildDate string
}

// Server is the HTTP handler for t3-usage-hub.
type Server struct {
	manager *provider.Manager
	token   string
	logger  *slog.Logger
	info    BuildInfo
	now     func() time.Time
	mux     *http.ServeMux
	assets  map[string]asset
}

type asset struct {
	body        []byte
	contentType string
}

// New wires all routes. If token is non-empty, /v1/quota and /api/status
// require "Authorization: Bearer <token>".
func New(manager *provider.Manager, token string, logger *slog.Logger, info BuildInfo) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		manager: manager,
		token:   token,
		logger:  logger,
		info:    info,
		now:     time.Now,
		assets:  make(map[string]asset),
	}

	index, err := fs.ReadFile(webFS, "web/index.html")
	if err != nil {
		logger.Error("embedded index.html missing", "error", err)
	}
	s.assets["/"] = asset{body: index, contentType: "text/html; charset=utf-8"}
	for route, name := range map[string]struct {
		file        string
		contentType string
	}{
		"/assets/app.js":      {"web/app.js", "text/javascript; charset=utf-8"},
		"/assets/style.css":   {"web/style.css", "text/css; charset=utf-8"},
		"/assets/favicon.svg": {"web/favicon.svg", "image/svg+xml"},
	} {
		body, err := fs.ReadFile(webFS, name.file)
		if err != nil {
			logger.Error("embedded asset missing", "asset", name.file, "error", err)
			continue
		}
		s.assets[route] = asset{body: body, contentType: name.contentType}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/quota", s.withAuth(s.handleQuota))
	mux.HandleFunc("GET /api/status", s.withAuth(s.handleStatus))
	mux.HandleFunc("GET /metrics", s.handleMetrics)
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /readyz", s.handleReadyz)
	mux.HandleFunc("GET /assets/app.js", s.handleAsset("/assets/app.js"))
	mux.HandleFunc("GET /assets/style.css", s.handleAsset("/assets/style.css"))
	mux.HandleFunc("GET /assets/favicon.svg", s.handleAsset("/assets/favicon.svg"))
	mux.HandleFunc("GET /{$}", s.handleIndex)
	s.mux = mux
	return s
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	s.mux.ServeHTTP(w, r)
}

func (s *Server) authorized(r *http.Request) bool {
	if s.token == "" {
		return true
	}
	auth := r.Header.Get("Authorization")
	scheme, credential, ok := strings.Cut(auth, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	credential = strings.TrimSpace(credential)
	return subtle.ConstantTimeCompare([]byte(credential), []byte(s.token)) == 1
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="t3-usage-hub"`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// handleQuota serves the exact HttpQuotaResponse document T3 Code expects.
func (s *Server) handleQuota(w http.ResponseWriter, r *http.Request) {
	resp, ok := s.manager.Quota(s.now())
	if !ok {
		// T3 Code treats any non-2xx or schema mismatch as "Could not read the
		// HTTP quota source" and keeps showing an error on the source.
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "no quota data available yet; check the upstream sources",
		})
		return
	}
	if err := quota.ValidateResponse(resp); err != nil {
		s.logger.Error("refusing to serve quota payload that violates the T3 contract", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type statusResponse struct {
	provider.Status
	Version     string `json:"version"`
	Commit      string `json:"commit,omitempty"`
	BuildDate   string `json:"buildDate,omitempty"`
	AuthEnabled bool   `json:"authEnabled"`
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, statusResponse{
		Status:      s.manager.Status(s.now()),
		Version:     s.info.Version,
		Commit:      s.info.Commit,
		BuildDate:   s.info.BuildDate,
		AuthEnabled: s.token != "",
	})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(s.metricsText()))
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.info.Version})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.manager.Quota(s.now()); !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status": "unavailable",
			"reason": "no usable quota data",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	a, ok := s.assets["/"]
	if !ok || len(a.body) == 0 {
		http.Error(w, "dashboard unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", a.contentType)
	w.Header().Set("Content-Security-Policy", contentSecurityPolicy)
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(a.body)
}

func (s *Server) handleAsset(route string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a, ok := s.assets[route]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", a.contentType)
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(a.body)
	}
}
