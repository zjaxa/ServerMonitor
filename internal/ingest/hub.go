package ingest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/jay/servermonitor/internal/storage"
)

const (
	maxPushBodyBytes     = 1 << 20 // 1 MiB
	maxWSFrameBytes      = 256 << 10
	maxBatchPayloads     = 256
	subscriberBufferSize = 64
)

// HostMeta matches the JSON metadata object sent by servermonitor-agent.
type HostMeta struct {
	OS             string `json:"os"`
	Kernel         string `json:"kernel"`
	Arch           string `json:"arch"`
	CPUCores       int    `json:"cpu_cores"`
	MemTotalBytes  int64  `json:"mem_total_bytes"`
	DiskTotalBytes int64  `json:"disk_total_bytes"`
	NIC            string `json:"nic"`
}

// MetricPayload matches the JSON telemetry wire contract sent by
// servermonitor-agent over /api/agent/ws and /api/agent/push.
type MetricPayload struct {
	TS             int64     `json:"ts"`
	CPUPct         float64   `json:"cpu_pct"`
	MemUsedBytes   int64     `json:"mem_used_bytes"`
	MemTotalBytes  int64     `json:"mem_total_bytes"`
	DiskUsedBytes  int64     `json:"disk_used_bytes"`
	DiskTotalBytes int64     `json:"disk_total_bytes"`
	Load1          float64   `json:"load1"`
	RxBps          int64     `json:"rx_bps"`
	TxBps          int64     `json:"tx_bps"`
	UptimeSec      int64     `json:"uptime_sec"`
	Meta           *HostMeta `json:"meta,omitempty"`
}

// LiveUpdate is fanned out to authenticated browser WebSocket subscribers
// whenever an agent sample is ingested.
type LiveUpdate struct {
	Type            string              `json:"type"`
	ServerID        int64               `json:"server_id"`
	AgentStatus     string              `json:"agent_status"`
	LastHeartbeatAt int64               `json:"last_heartbeat_at"`
	Metric          storage.AgentMetric      `json:"metric"`
	Meta            *HostMeta                `json:"meta,omitempty"`
	Quota           *storage.TrafficSnapshot `json:"quota,omitempty"`
}

// HashToken computes the lowercase SHA-256 hex digest stored in
// servers.agent_token_hash.
func HashToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}

// Hub authenticates incoming push-agent WebSocket and HTTPS POST connections,
// persists telemetry to SQLite, updates server heartbeat/metadata, and fans out
// LiveUpdate notifications to UI subscribers.
//
// Strictly read-only toward agents: the Hub never sends command frames to
// connected agents.
type Hub struct {
	db *storage.DB

	mu     sync.RWMutex
	logger *log.Logger
	nowFn  func() time.Time

	subMu       sync.RWMutex
	nextSubID   uint64
	subscribers map[uint64]chan LiveUpdate

	connMu     sync.Mutex
	nextConnID uint64
	conns      map[int64]map[uint64]func()
}

// NewHub constructs an ingestion Hub backed by db.
func NewHub(db *storage.DB) *Hub {
	return &Hub{
		db:          db,
		logger:      log.Default(),
		nowFn:       func() time.Time { return time.Now().UTC() },
		subscribers: make(map[uint64]chan LiveUpdate),
		conns:       make(map[int64]map[uint64]func()),
	}
}

// SetLogger overrides the logger used for ingestion diagnostics.
func (h *Hub) SetLogger(l *log.Logger) {
	if l == nil {
		return
	}
	h.mu.Lock()
	h.logger = l
	h.mu.Unlock()
}

// SetClock overrides the UTC wall clock (intended for deterministic tests).
func (h *Hub) SetClock(fn func() time.Time) {
	if fn == nil {
		return
	}
	h.mu.Lock()
	h.nowFn = fn
	h.mu.Unlock()
}

func (h *Hub) now() time.Time {
	h.mu.RLock()
	fn := h.nowFn
	h.mu.RUnlock()
	return fn().UTC()
}

func (h *Hub) logf(format string, args ...any) {
	h.mu.RLock()
	l := h.logger
	h.mu.RUnlock()
	if l != nil {
		l.Printf(format, args...)
	}
}

// SubscribeLive registers a live UI update listener and returns a buffered
// read-only channel along with an idempotent unsubscribe function. Slow
// subscribers drop updates non-blockingly so agent ingestion never stalls.
func (h *Hub) SubscribeLive() (<-chan LiveUpdate, func()) {
	ch := make(chan LiveUpdate, subscriberBufferSize)

	h.subMu.Lock()
	h.nextSubID++
	id := h.nextSubID
	h.subscribers[id] = ch
	h.subMu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			h.subMu.Lock()
			if sub, ok := h.subscribers[id]; ok {
				delete(h.subscribers, id)
				close(sub)
			}
			h.subMu.Unlock()
		})
	}
	return ch, unsub
}

func (h *Hub) broadcast(u LiveUpdate) {
	h.subMu.RLock()
	defer h.subMu.RUnlock()
	for _, ch := range h.subscribers {
		select {
		case ch <- u:
		default:
			// Slow UI subscriber: drop update rather than stalling ingestion.
		}
	}
}

// DisconnectServer closes all active agent WebSocket connections belonging to
// serverID (e.g. after rotating the server's agent token or deleting the server).
func (h *Hub) DisconnectServer(serverID int64) {
	h.connMu.Lock()
	m := h.conns[serverID]
	closers := make([]func(), 0, len(m))
	for _, fn := range m {
		closers = append(closers, fn)
	}
	delete(h.conns, serverID)
	h.connMu.Unlock()

	for _, fn := range closers {
		fn()
	}
}

func (h *Hub) registerConn(serverID int64, closeFn func()) uint64 {
	h.connMu.Lock()
	defer h.connMu.Unlock()
	h.nextConnID++
	id := h.nextConnID
	if h.conns[serverID] == nil {
		h.conns[serverID] = make(map[uint64]func())
	}
	h.conns[serverID][id] = closeFn
	return id
}

func (h *Hub) unregisterConn(serverID int64, connID uint64) {
	h.connMu.Lock()
	defer h.connMu.Unlock()
	if m, ok := h.conns[serverID]; ok {
		delete(m, connID)
		if len(m) == 0 {
			delete(h.conns, serverID)
		}
	}
}

// HandleAgentWS handles GET /api/agent/ws WebSocket telemetry streams from
// push agents authenticated with Authorization: Bearer <token>.
func (h *Hub) HandleAgentWS(w http.ResponseWriter, r *http.Request) {
	srv, statusCode, err := h.authenticateRequest(r)
	if err != nil {
		http.Error(w, http.StatusText(statusCode), statusCode)
		return
	}

	// Agent authenticates via Bearer token, not cookies; Origin checks do not apply.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		h.logf("ingest: websocket accept failed for server %d: %v", srv.ID, err)
		return
	}
	conn.SetReadLimit(maxWSFrameBytes)

	connCtx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var closeOnce sync.Once
	closeSession := func() {
		closeOnce.Do(func() {
			cancel()
			_ = conn.CloseNow()
		})
	}
	connID := h.registerConn(srv.ID, closeSession)
	defer func() {
		h.unregisterConn(srv.ID, connID)
		_ = conn.CloseNow()
	}()

	// Strictly read-only: only read telemetry frames from the agent; never write
	// command frames back.
	for {
		msgType, data, err := conn.Read(connCtx)
		if err != nil {
			status := websocket.CloseStatus(err)
			if status != websocket.StatusNormalClosure &&
				status != websocket.StatusGoingAway &&
				!errors.Is(err, context.Canceled) &&
				!errors.Is(err, io.EOF) {
				h.logf("ingest: websocket read ended for server %d: %v", srv.ID, err)
			}
			return
		}
		if msgType != websocket.MessageText && msgType != websocket.MessageBinary {
			continue
		}

		payloads, err := decodePayloads(data)
		if err != nil {
			h.logf("ingest: invalid payload from server %d: %v", srv.ID, err)
			continue
		}

		if err := h.ingestPayloads(connCtx, srv.ID, payloads); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				_ = conn.Close(websocket.StatusPolicyViolation, "server removed")
				return
			}
			h.logf("ingest: persist failed for server %d: %v", srv.ID, err)
		}
	}
}

// HandleAgentPush handles POST /api/agent/push HTTPS fallback telemetry uploads
// (accepting either a single JSON MetricPayload or a JSON array batch).
func (h *Hub) HandleAgentPush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	srv, statusCode, err := h.authenticateRequest(r)
	if err != nil {
		http.Error(w, http.StatusText(statusCode), statusCode)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxPushBodyBytes+1))
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}
	if len(body) > maxPushBodyBytes {
		http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
		return
	}

	payloads, err := decodePayloads(body)
	if err != nil {
		http.Error(w, "invalid metric payload", http.StatusBadRequest)
		return
	}

	if err := h.ingestPayloads(r.Context(), srv.ID, payloads); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
			return
		}
		h.logf("ingest: push persist failed for server %d: %v", srv.ID, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":   "ok",
		"ingested": len(payloads),
	})
}

func (h *Hub) authenticateRequest(r *http.Request) (*storage.Server, int, error) {
	if h.db == nil {
		return nil, http.StatusInternalServerError, errors.New("storage db is nil")
	}
	token, ok := extractBearerToken(r)
	if !ok {
		return nil, http.StatusUnauthorized, errors.New("missing bearer token")
	}
	srv, err := h.db.GetServerByTokenHash(r.Context(), HashToken(token))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, http.StatusUnauthorized, errors.New("invalid agent token")
		}
		h.logf("ingest: token lookup failed: %v", err)
		return nil, http.StatusInternalServerError, err
	}
	return srv, http.StatusOK, nil
}

func (h *Hub) ingestPayloads(ctx context.Context, serverID int64, payloads []MetricPayload) error {
	nowUnix := h.now().Unix()

	var latestMetaJSON string
	updates := make([]LiveUpdate, 0, len(payloads))

	for i := range payloads {
		metric := sanitizeMetric(serverID, payloads[i], nowUnix)
		if err := h.db.InsertAgentMetric(ctx, &metric); err != nil {
			return fmt.Errorf("insert raw metric: %w", err)
		}
		if err := h.db.RecordAgentTrafficSample(ctx, serverID, metric.TS, metric.RxBps, metric.TxBps); err != nil {
			h.logf("ingest: local traffic quota update failed for server %d: %v", serverID, err)
		}

		var metaCopy *HostMeta
		if payloads[i].Meta != nil {
			m := *payloads[i].Meta
			metaCopy = &m
			encoded, err := json.Marshal(metaCopy)
			if err == nil {
				latestMetaJSON = string(encoded)
			}
		}

		updates = append(updates, LiveUpdate{
			Type:            "metric",
			ServerID:        serverID,
			AgentStatus:     "online",
			LastHeartbeatAt: nowUnix,
			Metric:          metric,
			Meta:            metaCopy,
		})
	}

	if err := h.db.UpdateServerHeartbeat(ctx, serverID, "online", nowUnix, latestMetaJSON); err != nil {
		return fmt.Errorf("update server heartbeat: %w", err)
	}

	if len(updates) > 0 {
		if q, err := h.db.GetEffectiveLatestTrafficSnapshot(ctx, serverID); err == nil {
			updates[len(updates)-1].Quota = q
		}
	}

	for _, u := range updates {
		h.broadcast(u)
	}
	return nil
}

func extractBearerToken(r *http.Request) (string, bool) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) < 7 || !strings.EqualFold(auth[:7], "Bearer ") {
		return "", false
	}
	tok := strings.TrimSpace(auth[7:])
	if tok == "" {
		return "", false
	}
	return tok, true
}

func decodePayloads(data []byte) ([]MetricPayload, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("empty payload")
	}

	switch trimmed[0] {
	case '{':
		var p MetricPayload
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		if err := dec.Decode(&p); err != nil {
			return nil, err
		}
		if err := ensureEOF(dec); err != nil {
			return nil, err
		}
		return []MetricPayload{p}, nil

	case '[':
		var batch []MetricPayload
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		if err := dec.Decode(&batch); err != nil {
			return nil, err
		}
		if err := ensureEOF(dec); err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			return nil, errors.New("empty metric batch")
		}
		if len(batch) > maxBatchPayloads {
			return nil, fmt.Errorf("metric batch exceeds limit %d", maxBatchPayloads)
		}
		return batch, nil

	default:
		return nil, errors.New("payload must be a JSON object or array")
	}
}

func ensureEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("unexpected trailing JSON data")
	}
	return nil
}

func sanitizeMetric(serverID int64, p MetricPayload, fallbackTS int64) storage.AgentMetric {
	ts := p.TS
	if ts <= 0 {
		ts = fallbackTS
	}
	cpu := p.CPUPct
	if math.IsNaN(cpu) || math.IsInf(cpu, 0) || cpu < 0 {
		cpu = 0
	} else if cpu > 100 {
		cpu = 100
	}
	load1 := p.Load1
	if math.IsNaN(load1) || math.IsInf(load1, 0) || load1 < 0 {
		load1 = 0
	}
	return storage.AgentMetric{
		ServerID:       serverID,
		TS:             ts,
		CPUPct:         cpu,
		MemUsedBytes:   clampNonNegInt64(p.MemUsedBytes),
		MemTotalBytes:  clampNonNegInt64(p.MemTotalBytes),
		DiskUsedBytes:  clampNonNegInt64(p.DiskUsedBytes),
		DiskTotalBytes: clampNonNegInt64(p.DiskTotalBytes),
		Load1:          load1,
		RxBps:          clampNonNegInt64(p.RxBps),
		TxBps:          clampNonNegInt64(p.TxBps),
		UptimeSec:      clampNonNegInt64(p.UptimeSec),
	}
}

func clampNonNegInt64(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}
