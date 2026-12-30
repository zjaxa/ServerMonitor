package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/jay/servermonitor/internal/alert"
	"github.com/jay/servermonitor/internal/auth"
	"github.com/jay/servermonitor/internal/crypto"
	"github.com/jay/servermonitor/internal/ingest"
	"github.com/jay/servermonitor/internal/notify"
	"github.com/jay/servermonitor/internal/provider"
	"github.com/jay/servermonitor/internal/storage"
)

const (
	maxJSONBodyBytes   = 1 << 20 // 1 MiB
	liveWSWriteTimeout = 10 * time.Second
)

var allowedAgentArchFiles = map[string]string{
	"amd64": "servermonitor-agent-linux-amd64",
	"arm64": "servermonitor-agent-linux-arm64",
}

// Dependencies holds the collaborators required by the ServerMonitor HTTP API router.
type Dependencies struct {
	DB          *storage.DB
	Box         *crypto.SecretBox
	Auth        *auth.Manager
	Providers   *provider.Registry
	Poller      *provider.Poller
	Notifiers   *notify.Registry
	AlertEngine *alert.Engine
	Hub         *ingest.Hub
	AgentBinDir string
	Logger      *log.Logger
	BaseCtx     context.Context
}

type apiServer struct {
	db          *storage.DB
	box         *crypto.SecretBox
	auth        *auth.Manager
	providers   *provider.Registry
	poller      *provider.Poller
	notifiers   *notify.Registry
	alertEngine *alert.Engine
	hub         *ingest.Hub
	agentBinDir string
	logger      *log.Logger
	baseCtx     context.Context
}

// NewRouter constructs the complete ServerMonitor HTTP handler covering public
// auth/agent endpoints, cookie-authenticated REST endpoints, live browser WS, and
// the embedded React SPA fallback.
func NewRouter(deps Dependencies) http.Handler {
	logger := deps.Logger
	if logger == nil {
		logger = log.Default()
	}
	baseCtx := deps.BaseCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}

	s := &apiServer{
		db:          deps.DB,
		box:         deps.Box,
		auth:        deps.Auth,
		providers:   deps.Providers,
		poller:      deps.Poller,
		notifiers:   deps.Notifiers,
		alertEngine: deps.AlertEngine,
		hub:         deps.Hub,
		agentBinDir: deps.AgentBinDir,
		logger:      logger,
		baseCtx:     baseCtx,
	}

	mux := http.NewServeMux()
	protect := func(fn http.HandlerFunc) http.Handler {
		return s.auth.RequireAuth(fn)
	}

	// Public endpoints.
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/auth/status", s.handleAuthStatus)
	mux.HandleFunc("POST /api/auth/setup", s.handleAuthSetup)
	mux.HandleFunc("POST /api/auth/login", s.handleAuthLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleAuthLogout)
	mux.HandleFunc("GET /api/agent/download/{arch}", s.handleAgentDownload)
	if s.hub != nil {
		mux.HandleFunc("GET /api/agent/ws", s.hub.HandleAgentWS)
		mux.HandleFunc("POST /api/agent/push", s.hub.HandleAgentPush)
	}

	// Auth-protected server endpoints.
	mux.Handle("GET /api/servers", protect(s.handleListServers))
	mux.Handle("POST /api/servers", protect(s.handleCreateServer))
	mux.Handle("GET /api/servers/{id}", protect(s.handleGetServer))
	mux.Handle("PUT /api/servers/{id}", protect(s.handleUpdateServer))
	mux.Handle("DELETE /api/servers/{id}", protect(s.handleDeleteServer))
	mux.Handle("POST /api/servers/{id}/rotate-token", protect(s.handleRotateServerToken))
	mux.Handle("GET /api/servers/{id}/install-script", protect(s.handleGetInstallScript))
	mux.Handle("GET /api/servers/{id}/metrics", protect(s.handleGetServerMetrics))
	mux.Handle("GET /api/servers/{id}/local-quota", protect(s.handleGetLocalQuota))
	mux.Handle("PUT /api/servers/{id}/local-quota", protect(s.handleUpsertLocalQuota))

	// Auth-protected provider account & binding endpoints.
	mux.Handle("GET /api/providers/accounts", protect(s.handleListProviderAccounts))
	mux.Handle("POST /api/providers/accounts", protect(s.handleCreateProviderAccount))
	mux.Handle("PUT /api/providers/accounts/{id}", protect(s.handleUpdateProviderAccount))
	mux.Handle("PATCH /api/providers/accounts/{id}", protect(s.handleUpdateProviderAccount))
	mux.Handle("DELETE /api/providers/accounts/{id}", protect(s.handleDeleteProviderAccount))
	mux.Handle("POST /api/providers/accounts/{id}/test", protect(s.handleTestProviderAccount))
	mux.Handle("POST /api/providers/accounts/{id}/discover", protect(s.handleDiscoverProviderAccount))
	mux.Handle("GET /api/providers/tencent/cam-policy", protect(s.handleTencentCAMPolicy))

	mux.Handle("GET /api/providers/bindings", protect(s.handleListProviderBindings))
	mux.Handle("POST /api/providers/bindings", protect(s.handleCreateProviderBinding))
	mux.Handle("PUT /api/providers/bindings/{id}", protect(s.handleUpdateProviderBinding))
	mux.Handle("PATCH /api/providers/bindings/{id}", protect(s.handleUpdateProviderBinding))
	mux.Handle("DELETE /api/providers/bindings/{id}", protect(s.handleDeleteProviderBinding))
	mux.Handle("POST /api/providers/bindings/{id}/sync", protect(s.handleSyncProviderBinding))

	// Auth-protected alerts, notification channels & system settings endpoints.
	mux.Handle("GET /api/alerts/rules", protect(s.handleListAlertRules))
	mux.Handle("POST /api/alerts/rules", protect(s.handleCreateAlertRule))
	mux.Handle("PUT /api/alerts/rules/{id}", protect(s.handleUpdateAlertRule))
	mux.Handle("DELETE /api/alerts/rules/{id}", protect(s.handleDeleteAlertRule))
	mux.Handle("GET /api/alerts/events", protect(s.handleListAlertEvents))
	mux.Handle("GET /api/alerts/events/unread-count", protect(s.handleUnreadAlertCount))
	mux.Handle("POST /api/alerts/events/{id}/read", protect(s.handleMarkAlertEventRead))
	mux.Handle("POST /api/alerts/events/read-all", protect(s.handleMarkAllAlertEventsRead))

	mux.Handle("GET /api/channels/types", protect(s.handleListChannelTypes))
	mux.Handle("GET /api/channels", protect(s.handleListChannels))
	mux.Handle("POST /api/channels", protect(s.handleCreateChannel))
	mux.Handle("PUT /api/channels/{id}", protect(s.handleUpdateChannel))
	mux.Handle("PATCH /api/channels/{id}", protect(s.handleUpdateChannel))
	mux.Handle("DELETE /api/channels/{id}", protect(s.handleDeleteChannel))
	mux.Handle("POST /api/channels/{id}/test", protect(s.handleTestChannel))

	mux.Handle("GET /api/settings", protect(s.handleGetSettings))
	mux.Handle("PUT /api/settings", protect(s.handleUpdateSettings))

	// Authenticated browser WebSocket live stream.
	mux.Handle("GET /api/ws/live", protect(s.handleLiveWS))

	// Embedded SPA fallback (returns 404 JSON for any unmatched /api/* route).
	mux.Handle("/", newSPAHandler())

	return mux
}

func (s *apiServer) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *apiServer) handleAgentDownload(w http.ResponseWriter, r *http.Request) {
	arch := strings.ToLower(strings.TrimSpace(r.PathValue("arch")))
	filename, ok := allowedAgentArchFiles[arch]
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "unsupported agent architecture (allowed: amd64, arm64)")
		return
	}
	if strings.TrimSpace(s.agentBinDir) == "" {
		writeJSONError(w, http.StatusNotFound, "agent binary directory not configured")
		return
	}

	fullPath := filepath.Join(s.agentBinDir, filename)
	info, err := os.Stat(fullPath)
	if err != nil || info.IsDir() {
		writeJSONError(w, http.StatusNotFound, "agent binary not available")
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	http.ServeFile(w, r, fullPath)
}

func (s *apiServer) handleLiveWS(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "live stream unavailable")
		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()

	readCtx := conn.CloseRead(r.Context())
	updates, unsub := s.hub.SubscribeLive()
	defer unsub()

	for {
		select {
		case <-readCtx.Done():
			_ = conn.Close(websocket.StatusNormalClosure, "")
			return
		case <-s.baseCtx.Done():
			_ = conn.Close(websocket.StatusGoingAway, "server shutting down")
			return
		case upd, ok := <-updates:
			if !ok {
				_ = conn.Close(websocket.StatusNormalClosure, "")
				return
			}
			payload, err := json.Marshal(upd)
			if err != nil {
				continue
			}
			wctx, cancel := context.WithTimeout(readCtx, liveWSWriteTimeout)
			err = conn.Write(wctx, websocket.MessageText, payload)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	defer r.Body.Close()
	lr := http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(lr)
	if err := dec.Decode(dst); err != nil {
		return errors.New("invalid JSON payload")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("unexpected trailing JSON content")
	}
	return nil
}

func parsePathID(r *http.Request, name string) (int64, error) {
	raw := strings.TrimSpace(r.PathValue(name))
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid id")
	}
	return id, nil
}

func isNotFound(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}

func redactSecrets(msg string, secrets ...string) string {
	out := msg
	for _, secret := range secrets {
		s := strings.TrimSpace(secret)
		if len(s) < 3 {
			continue
		}
		out = strings.ReplaceAll(out, s, "[REDACTED]")
	}
	return out
}

func (s *apiServer) resolveExternalURL(r *http.Request) string {
	if val, err := s.db.GetSetting(r.Context(), "external_url"); err == nil {
		if trimmed := strings.TrimRight(strings.TrimSpace(val), "/"); trimmed != "" {
			if u, perr := url.Parse(trimmed); perr == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
				return trimmed
			}
		}
	}
	scheme := "http"
	if proto := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))); proto == "https" || proto == "http" {
		scheme = proto
	} else if r.TLS != nil {
		scheme = "https"
	}
	host := strings.TrimSpace(r.Host)
	if host == "" || strings.ContainsAny(host, "\r\n '\"\\/`$") {
		host = "127.0.0.1:8080"
	}
	return scheme + "://" + host
}
