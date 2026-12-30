package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jay/servermonitor/internal/alert"
	"github.com/jay/servermonitor/internal/ingest"
	"github.com/jay/servermonitor/internal/storage"
)

type serverPayload struct {
	Name      string `json:"name"`
	GroupTag  string `json:"group_tag"`
	DisplayIP string `json:"display_ip"`
	Region    string `json:"region"`
	Notes     string `json:"notes"`
}

type serverUpdatePayload struct {
	Name      *string `json:"name"`
	GroupTag  *string `json:"group_tag"`
	DisplayIP *string `json:"display_ip"`
	Region    *string `json:"region"`
	Notes     *string `json:"notes"`
}

type serverResponse struct {
	ID              int64                    `json:"id"`
	Name            string                   `json:"name"`
	GroupTag        string                   `json:"group_tag"`
	DisplayIP       string                   `json:"display_ip"`
	Region          string                   `json:"region"`
	Notes           string                   `json:"notes"`
	AgentStatus     string                   `json:"agent_status"`
	LastHeartbeatAt *int64                   `json:"last_heartbeat_at"`
	Meta            json.RawMessage          `json:"meta"`
	LatestMetric    *storage.AgentMetric        `json:"latest_metric"`
	LatestQuota     *storage.TrafficSnapshot    `json:"latest_quota"`
	LocalQuota      *storage.ServerTrafficQuota `json:"local_quota"`
	Bindings        []bindingResponse           `json:"bindings"`
	ActiveAlerts    int                      `json:"active_alerts"`
	CreatedAt       int64                    `json:"created_at"`
	UpdatedAt       int64                    `json:"updated_at"`
}

type unifiedMetricPoint struct {
	TS             int64    `json:"ts"`
	Granularity    string   `json:"granularity,omitempty"`
	CPUPct         float64  `json:"cpu_pct"`
	MemPct         float64  `json:"mem_pct"`
	DiskPct        float64  `json:"disk_pct"`
	RxBps          int64    `json:"rx_bps"`
	TxBps          int64    `json:"tx_bps"`
	Load1          *float64 `json:"load1,omitempty"`
	MemUsedBytes   int64    `json:"mem_used_bytes,omitempty"`
	MemTotalBytes  int64    `json:"mem_total_bytes,omitempty"`
	DiskUsedBytes  int64    `json:"disk_used_bytes,omitempty"`
	DiskTotalBytes int64    `json:"disk_total_bytes,omitempty"`
	UptimeSec      int64    `json:"uptime_sec,omitempty"`
	CPUAvg         float64  `json:"cpu_avg,omitempty"`
	CPUMax         float64  `json:"cpu_max,omitempty"`
	MemPctAvg      float64  `json:"mem_pct_avg,omitempty"`
	DiskPctAvg     float64  `json:"disk_pct_avg,omitempty"`
	RxBpsAvg       float64  `json:"rx_bps_avg,omitempty"`
	RxBpsMax       int64    `json:"rx_bps_max,omitempty"`
	TxBpsAvg       float64  `json:"tx_bps_avg,omitempty"`
	TxBpsMax       int64    `json:"tx_bps_max,omitempty"`
}

func (s *apiServer) handleListServers(w http.ResponseWriter, r *http.Request) {
	servers, err := s.db.ListServers(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list servers")
		return
	}

	acctByID := s.loadAccountMap(r.Context())
	out := make([]serverResponse, 0, len(servers))
	for i := range servers {
		resp, err := s.enrichServer(r.Context(), &servers[i], acctByID)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to load server details")
			return
		}
		out = append(out, resp)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *apiServer) handleCreateServer(w http.ResponseWriter, r *http.Request) {
	var req serverPayload
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeJSONError(w, http.StatusBadRequest, "server name is required")
		return
	}

	rawToken, err := generateRandomTokenHex(32)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to generate agent token")
		return
	}

	srv := &storage.Server{
		Name:           req.Name,
		GroupTag:       strings.TrimSpace(req.GroupTag),
		DisplayIP:      strings.TrimSpace(req.DisplayIP),
		Region:         strings.TrimSpace(req.Region),
		Notes:          strings.TrimSpace(req.Notes),
		AgentTokenHash: ingest.HashToken(rawToken),
		AgentStatus:    "never_connected",
		MetaJSON:       "{}",
	}
	if _, err := s.db.CreateServer(r.Context(), srv); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to create server")
		return
	}

	resp, err := s.enrichServer(r.Context(), srv, nil)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to load created server")
		return
	}

	serverURL := s.resolveExternalURL(r)
	script := renderAgentInstallScript(serverURL, rawToken)

	writeJSON(w, http.StatusCreated, map[string]any{
		"server":         resp,
		"agent_token":    rawToken,
		"install_script": script,
	})
}

func (s *apiServer) handleGetServer(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	srv, err := s.db.GetServer(r.Context(), id)
	if err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "server not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to load server")
		return
	}

	resp, err := s.enrichServer(r.Context(), srv, s.loadAccountMap(r.Context()))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to enrich server")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *apiServer) handleUpdateServer(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	existing, err := s.db.GetServer(r.Context(), id)
	if err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "server not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to load server")
		return
	}

	var req serverUpdatePayload
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			writeJSONError(w, http.StatusBadRequest, "server name is required")
			return
		}
		existing.Name = name
	}
	if req.GroupTag != nil {
		existing.GroupTag = strings.TrimSpace(*req.GroupTag)
	}
	if req.DisplayIP != nil {
		existing.DisplayIP = strings.TrimSpace(*req.DisplayIP)
	}
	if req.Region != nil {
		existing.Region = strings.TrimSpace(*req.Region)
	}
	if req.Notes != nil {
		existing.Notes = strings.TrimSpace(*req.Notes)
	}

	if err := s.db.UpdateServer(r.Context(), existing); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "server not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to update server")
		return
	}

	updated, err := s.db.GetServer(r.Context(), id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to load updated server")
		return
	}
	resp, err := s.enrichServer(r.Context(), updated, s.loadAccountMap(r.Context()))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to enrich server")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *apiServer) handleDeleteServer(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := s.db.DeleteServer(r.Context(), id); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "server not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to delete server")
		return
	}
	if s.hub != nil {
		s.hub.DisconnectServer(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *apiServer) handleRotateServerToken(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	rawToken, err := generateRandomTokenHex(32)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to generate agent token")
		return
	}
	if err := s.db.RotateServerToken(r.Context(), id, ingest.HashToken(rawToken)); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "server not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to rotate agent token")
		return
	}
	if s.hub != nil {
		s.hub.DisconnectServer(id)
	}

	serverURL := s.resolveExternalURL(r)
	script := renderAgentInstallScript(serverURL, rawToken)

	writeJSON(w, http.StatusOK, map[string]any{
		"agent_token":    rawToken,
		"install_script": script,
	})
}

func (s *apiServer) handleGetInstallScript(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.db.GetServer(r.Context(), id); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "server not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to load server")
		return
	}

	serverURL := s.resolveExternalURL(r)
	script := renderAgentInstallScript(serverURL, "<AGENT_TOKEN>")
	writeJSON(w, http.StatusOK, map[string]any{
		"script":     script,
		"command":    script,
		"server_url": serverURL,
	})
}

func (s *apiServer) handleGetServerMetrics(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.db.GetServer(r.Context(), id); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "server not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to load server")
		return
	}

	now := time.Now().UTC().Unix()
	from := now - 6*3600
	to := now

	if rawFrom := strings.TrimSpace(r.URL.Query().Get("from")); rawFrom != "" {
		v, err := strconv.ParseInt(rawFrom, 10, 64)
		if err != nil || v < 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid from timestamp")
			return
		}
		from = v
	}
	if rawTo := strings.TrimSpace(r.URL.Query().Get("to")); rawTo != "" {
		v, err := strconv.ParseInt(rawTo, 10, 64)
		if err != nil || v < 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid to timestamp")
			return
		}
		to = v
	}
	if from > to {
		writeJSONError(w, http.StatusBadRequest, "from must be <= to")
		return
	}

	span := to - from
	var (
		resolution   string
		agentMetrics []unifiedMetricPoint
	)
	switch {
	case span <= 6*3600:
		resolution = "raw"
		rows, err := s.db.ListAgentMetricsRaw(r.Context(), id, from, to)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to query raw metrics")
			return
		}
		agentMetrics = make([]unifiedMetricPoint, 0, len(rows))
		for _, m := range rows {
			var memPct, diskPct float64
			if m.MemTotalBytes > 0 {
				memPct = float64(m.MemUsedBytes) / float64(m.MemTotalBytes) * 100
			}
			if m.DiskTotalBytes > 0 {
				diskPct = float64(m.DiskUsedBytes) / float64(m.DiskTotalBytes) * 100
			}
			load1 := m.Load1
			agentMetrics = append(agentMetrics, unifiedMetricPoint{
				TS:             m.TS,
				CPUPct:         m.CPUPct,
				MemPct:         memPct,
				DiskPct:        diskPct,
				RxBps:          m.RxBps,
				TxBps:          m.TxBps,
				Load1:          &load1,
				MemUsedBytes:   m.MemUsedBytes,
				MemTotalBytes:  m.MemTotalBytes,
				DiskUsedBytes:  m.DiskUsedBytes,
				DiskTotalBytes: m.DiskTotalBytes,
				UptimeSec:      m.UptimeSec,
			})
		}
	default:
		switch {
		case span <= 48*3600:
			resolution = "1m"
		case span <= 14*86400:
			resolution = "5m"
		default:
			resolution = "1h"
		}
		rows, err := s.db.ListAgentMetricsRollup(r.Context(), id, resolution, from, to)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to query rollup metrics")
			return
		}
		agentMetrics = make([]unifiedMetricPoint, 0, len(rows))
		for _, row := range rows {
			agentMetrics = append(agentMetrics, unifiedMetricPoint{
				TS:          row.TS,
				Granularity: row.Granularity,
				CPUPct:      row.CPUAvg,
				MemPct:      row.MemPctAvg,
				DiskPct:     row.DiskPctAvg,
				RxBps:       int64(row.RxBpsAvg),
				TxBps:       int64(row.TxBpsAvg),
				CPUAvg:      row.CPUAvg,
				CPUMax:      row.CPUMax,
				MemPctAvg:   row.MemPctAvg,
				DiskPctAvg:  row.DiskPctAvg,
				RxBpsAvg:    row.RxBpsAvg,
				RxBpsMax:    row.RxBpsMax,
				TxBpsAvg:    row.TxBpsAvg,
				TxBpsMax:    row.TxBpsMax,
			})
		}
	}

	quotaSnapshots, err := s.db.ListEffectiveTrafficSnapshots(r.Context(), id, from, to)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to query traffic snapshots")
		return
	}
	providerBW, err := s.db.ListBandwidthPoints(r.Context(), id, from, to)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to query provider bandwidth")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"server_id":          id,
		"from":               from,
		"to":                 to,
		"resolution":         resolution,
		"agent_metrics":      agentMetrics,
		"quota_snapshots":    quotaSnapshots,
		"provider_bandwidth": providerBW,
	})
}

type localQuotaUpdatePayload struct {
	Enabled           bool   `json:"enabled"`
	MonthlyLimitBytes int64  `json:"monthly_limit_bytes"`
	BillingDirection  string `json:"billing_direction"`
	ResetDay          int    `json:"reset_day"`
	BaselineUsedBytes int64  `json:"baseline_used_bytes"`
	ResetAccumulated  bool   `json:"reset_accumulated"`
}

func (s *apiServer) handleGetLocalQuota(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.db.GetServer(r.Context(), id); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "server not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to load server")
		return
	}
	q, err := s.db.GetLocalTrafficQuota(r.Context(), id)
	if err != nil {
		if isNotFound(err) {
			writeJSON(w, http.StatusOK, &storage.ServerTrafficQuota{
				ServerID:         id,
				Enabled:          false,
				BillingDirection: "both",
				ResetDay:         1,
			})
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to load local traffic quota")
		return
	}
	writeJSON(w, http.StatusOK, q)
}

func (s *apiServer) handleUpsertLocalQuota(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.db.GetServer(r.Context(), id); err != nil {
		if isNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "server not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to load server")
		return
	}

	var req localQuotaUpdatePayload
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.MonthlyLimitBytes < 0 || req.BaselineUsedBytes < 0 {
		writeJSONError(w, http.StatusBadRequest, "monthly_limit_bytes and baseline_used_bytes must be >= 0")
		return
	}
	if req.Enabled && req.MonthlyLimitBytes <= 0 {
		writeJSONError(w, http.StatusBadRequest, "monthly_limit_bytes must be > 0 when enabled")
		return
	}
	if req.ResetDay == 0 {
		req.ResetDay = 1
	}
	if req.ResetDay < 1 || req.ResetDay > 31 {
		writeJSONError(w, http.StatusBadRequest, "reset_day must be between 1 and 31")
		return
	}

	saved, err := s.db.UpsertLocalTrafficQuota(r.Context(), &storage.ServerTrafficQuota{
		ServerID:          id,
		Enabled:           req.Enabled,
		MonthlyLimitBytes: req.MonthlyLimitBytes,
		BillingDirection:  req.BillingDirection,
		ResetDay:          req.ResetDay,
		BaselineUsedBytes: req.BaselineUsedBytes,
	}, req.ResetAccumulated, time.Now().UTC())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to save local traffic quota")
		return
	}

	if s.alertEngine != nil {
		_ = s.alertEngine.EvaluateServer(r.Context(), id, time.Now().UTC())
	}

	var effective *storage.TrafficSnapshot
	if snap, err := s.db.GetEffectiveLatestTrafficSnapshot(r.Context(), id); err == nil {
		effective = snap
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"local_quota":     saved,
		"effective_quota": effective,
	})
}

func (s *apiServer) enrichServer(ctx context.Context, srv *storage.Server, acctByID map[int64]storage.ProviderAccount) (serverResponse, error) {
	var latestMetric *storage.AgentMetric
	if m, err := s.db.GetLatestAgentMetric(ctx, srv.ID); err == nil {
		latestMetric = m
	}

	var latestQuota *storage.TrafficSnapshot
	if q, err := s.db.GetEffectiveLatestTrafficSnapshot(ctx, srv.ID); err == nil {
		latestQuota = q
	}

	var localQuota *storage.ServerTrafficQuota
	if lq, err := s.db.GetLocalTrafficQuota(ctx, srv.ID); err == nil {
		localQuota = lq
	}

	bindings, err := s.db.ListBindingsByServer(ctx, srv.ID)
	if err != nil {
		return serverResponse{}, err
	}
	enrichedBindings := make([]bindingResponse, 0, len(bindings))
	for _, b := range bindings {
		enrichedBindings = append(enrichedBindings, toBindingResponse(b, acctByID))
	}

	activeAlerts := 0
	if states, err := s.db.ListAlertStatesByServer(ctx, srv.ID); err == nil {
		for _, st := range states {
			if st.State == alert.StateFiring {
				activeAlerts++
			}
		}
	}

	metaRaw := json.RawMessage("null")
	if trimmed := strings.TrimSpace(srv.MetaJSON); trimmed != "" && trimmed != "{}" && json.Valid([]byte(trimmed)) {
		metaRaw = json.RawMessage(trimmed)
	}

	return serverResponse{
		ID:              srv.ID,
		Name:            srv.Name,
		GroupTag:        srv.GroupTag,
		DisplayIP:       srv.DisplayIP,
		Region:          srv.Region,
		Notes:           srv.Notes,
		AgentStatus:     srv.AgentStatus,
		LastHeartbeatAt: srv.LastHeartbeatAt,
		Meta:            metaRaw,
		LatestMetric:    latestMetric,
		LatestQuota:     latestQuota,
		LocalQuota:      localQuota,
		Bindings:        enrichedBindings,
		ActiveAlerts:    activeAlerts,
		CreatedAt:       srv.CreatedAt,
		UpdatedAt:       srv.UpdatedAt,
	}, nil
}

func generateRandomTokenHex(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func renderAgentInstallScript(serverURL, token string) string {
	return fmt.Sprintf(`#!/usr/bin/env bash
set -euo pipefail

SERVER_URL=%s
AGENT_TOKEN=%s

ARCH="$(uname -m)"
case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *)
    echo "Unsupported architecture: $ARCH" >&2
    exit 1
    ;;
esac

echo "Downloading servermonitor-agent (linux/${ARCH})..."
curl -fsSL "${SERVER_URL}/api/agent/download/${ARCH}" -o /usr/local/bin/servermonitor-agent
chmod 0755 /usr/local/bin/servermonitor-agent

mkdir -p /etc/servermonitor-agent
cat <<'EOF' >/etc/servermonitor-agent/config.yaml
server_url: %q
token: %q
interval_sec: 5
EOF
chmod 0600 /etc/servermonitor-agent/config.yaml

cat <<'EOF' >/etc/systemd/system/servermonitor-agent.service
[Unit]
Description=ServerMonitor Lightweight Push Agent
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/servermonitor-agent -config /etc/servermonitor-agent/config.yaml
Restart=always
RestartSec=5
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable --now servermonitor-agent.service
systemctl status --no-pager servermonitor-agent.service
`, shellSingleQuote(serverURL), shellSingleQuote(token), serverURL, token)
}
