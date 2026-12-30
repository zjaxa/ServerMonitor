package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jay/servermonitor/internal/storage"
)

func openTestDB(t *testing.T) *storage.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("storage.Open() error = %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})
	return db
}

func createTestServer(t *testing.T, db *storage.DB, name, rawToken string) *storage.Server {
	t.Helper()
	srv := &storage.Server{
		Name:           name,
		AgentTokenHash: HashToken(rawToken),
	}
	if _, err := db.CreateServer(context.Background(), srv); err != nil {
		t.Fatalf("CreateServer() error = %v", err)
	}
	return srv
}

func TestHub_RejectsInvalidTokenWith401(t *testing.T) {
	db := openTestDB(t)
	_ = createTestServer(t, db, "ddrn0", "real-secret-token")

	hub := NewHub(db)
	hub.SetLogger(log.New(io.Discard, "", 0))

	mux := http.NewServeMux()
	mux.HandleFunc("/api/agent/ws", hub.HandleAgentWS)
	mux.HandleFunc("/api/agent/push", hub.HandleAgentPush)

	// Push endpoint auth & input validation cases
	pushCases := []struct {
		name       string
		method     string
		authHeader string
		body       string
		wantCode   int
	}{
		{"missing auth header", http.MethodPost, "", `{"ts":1700000001}`, http.StatusUnauthorized},
		{"non-bearer auth", http.MethodPost, "Basic dXNlcjpwYXNz", `{"ts":1700000001}`, http.StatusUnauthorized},
		{"empty bearer token", http.MethodPost, "Bearer   ", `{"ts":1700000001}`, http.StatusUnauthorized},
		{"wrong bearer token", http.MethodPost, "Bearer wrong-token", `{"ts":1700000001}`, http.StatusUnauthorized},
		{"wrong HTTP method", http.MethodGet, "Bearer real-secret-token", "", http.StatusMethodNotAllowed},
		{"malformed JSON body", http.MethodPost, "Bearer real-secret-token", `{not-json`, http.StatusBadRequest},
		{"empty batch array", http.MethodPost, "Bearer real-secret-token", `[]`, http.StatusBadRequest},
	}

	for _, tc := range pushCases {
		t.Run("push/"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/api/agent/push", strings.NewReader(tc.body))
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Errorf("status = %d, want %d (body=%q)", rec.Code, tc.wantCode, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "wrong-token") || strings.Contains(rec.Body.String(), "real-secret-token") {
				t.Errorf("response leaked token: %q", rec.Body.String())
			}
		})
	}

	// Oversized push body -> 413
	t.Run("push/oversized body", func(t *testing.T) {
		huge := strings.Repeat("a", maxPushBodyBytes+16)
		req := httptest.NewRequest(http.MethodPost, "/api/agent/push", strings.NewReader(huge))
		req.Header.Set("Authorization", "Bearer real-secret-token")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("status = %d, want %d", rec.Code, http.StatusRequestEntityTooLarge)
		}
	})

	// WebSocket endpoint must reject missing/invalid token with 401 BEFORE upgrade
	srv := newMemHTTPServer(t, mux)
	defer srv.Close()

	httpClient := &http.Client{
		Transport: &http.Transport{DialContext: srv.DialContext},
	}
	for _, tc := range []struct {
		name string
		auth string
	}{
		{"missing auth", ""},
		{"wrong token", "Bearer invalid-ws-token"},
	} {
		t.Run("ws/"+tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			hdr := http.Header{}
			if tc.auth != "" {
				hdr.Set("Authorization", tc.auth)
			}
			conn, resp, err := websocket.Dial(ctx, "ws://ingest-test.local/api/agent/ws", &websocket.DialOptions{
				HTTPClient: httpClient,
				HTTPHeader: hdr,
			})
			if err == nil {
				_ = conn.CloseNow()
				t.Fatal("expected websocket.Dial to fail with 401")
			}
			if resp == nil || resp.StatusCode != http.StatusUnauthorized {
				code := 0
				if resp != nil {
					code = resp.StatusCode
				}
				t.Fatalf("WS handshake status = %d, want 401 (err=%v)", code, err)
			}
		})
	}
}

func TestHub_IngestsViaWSAndHTTPSPostAndBroadcastsLive(t *testing.T) {
	const token = "valid-agent-token-001"
	db := openTestDB(t)
	srvRecord := createTestServer(t, db, "ddrn0", token)

	fixedNow := time.Unix(1700000500, 0).UTC()
	hub := NewHub(db)
	hub.SetLogger(log.New(io.Discard, "", 0))
	hub.SetClock(func() time.Time { return fixedNow })

	liveCh, unsub := hub.SubscribeLive()
	defer unsub()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/agent/ws", hub.HandleAgentWS)
	mux.HandleFunc("/api/agent/push", hub.HandleAgentPush)

	memSrv := newMemHTTPServer(t, mux)
	defer memSrv.Close()

	// --- Part 1: WebSocket ingestion (single frame with meta + follow-up without meta + batch frame) ---
	wsClient := &http.Client{
		Transport: &http.Transport{DialContext: memSrv.DialContext},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, resp, err := websocket.Dial(ctx, "ws://ingest-test.local/api/agent/ws", &websocket.DialOptions{
		HTTPClient: wsClient,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}},
	})
	if err != nil {
		t.Fatalf("websocket.Dial() error = %v (resp=%v)", err, resp)
	}

	// Verify Hub is strictly read-only: any read with a short deadline must NOT receive server commands.
	readErrCh := make(chan error, 1)
	go func() {
		readCtx, readCancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer readCancel()
		_, data, err := conn.Read(readCtx)
		if err == nil {
			t.Errorf("unexpected unsolicited frame sent by hub to agent: %q", string(data))
		}
		readErrCh <- err
	}()

	p1 := MetricPayload{
		TS:             1700000100,
		CPUPct:         18.5,
		MemUsedBytes:   400_000_000,
		MemTotalBytes:  1_000_000_000,
		DiskUsedBytes:  10_000_000_000,
		DiskTotalBytes: 25_000_000_000,
		Load1:          0.42,
		RxBps:          1_200_000,
		TxBps:          3_400_000,
		UptimeSec:      86400,
		Meta: &HostMeta{
			OS:             "Ubuntu 18.04.6 LTS",
			Kernel:         "4.15.0-213-generic",
			Arch:           "amd64",
			CPUCores:       1,
			MemTotalBytes:  1_000_000_000,
			DiskTotalBytes: 25_000_000_000,
			NIC:            "eth0",
		},
	}
	raw1, _ := json.Marshal(p1)
	if err := conn.Write(ctx, websocket.MessageText, raw1); err != nil {
		t.Fatalf("WS Write(p1) error = %v", err)
	}

	u1 := readLiveUpdate(t, liveCh)
	if u1.Type != "metric" || u1.ServerID != srvRecord.ID || u1.AgentStatus != "online" {
		t.Fatalf("unexpected LiveUpdate u1: %+v", u1)
	}
	if u1.LastHeartbeatAt != fixedNow.Unix() {
		t.Errorf("u1.LastHeartbeatAt = %d, want %d", u1.LastHeartbeatAt, fixedNow.Unix())
	}
	if u1.Metric.TS != p1.TS || u1.Metric.RxBps != p1.RxBps || u1.Metric.TxBps != p1.TxBps {
		t.Errorf("u1.Metric mismatch: got %+v", u1.Metric)
	}
	if u1.Meta == nil || u1.Meta.OS != "Ubuntu 18.04.6 LTS" || u1.Meta.NIC != "eth0" {
		t.Errorf("u1.Meta mismatch: %+v", u1.Meta)
	}

	// Send second WS frame WITHOUT Meta -> stored meta_json must be preserved!
	p2 := MetricPayload{
		TS:             1700000105,
		CPUPct:         21.0,
		MemUsedBytes:   410_000_000,
		MemTotalBytes:  1_000_000_000,
		DiskUsedBytes:  10_000_000_000,
		DiskTotalBytes: 25_000_000_000,
		Load1:          0.50,
		RxBps:          2_000_000,
		TxBps:          4_000_000,
		UptimeSec:      86405,
	}
	raw2, _ := json.Marshal(p2)
	if err := conn.Write(ctx, websocket.MessageText, raw2); err != nil {
		t.Fatalf("WS Write(p2) error = %v", err)
	}
	u2 := readLiveUpdate(t, liveCh)
	if u2.Metric.TS != p2.TS || u2.Meta != nil {
		t.Errorf("unexpected u2: %+v", u2)
	}

	// Send a WS batch array frame (2 buffered samples)
	batchWS := []MetricPayload{
		{TS: 1700000110, CPUPct: 22.0, MemUsedBytes: 420_000_000, MemTotalBytes: 1_000_000_000, DiskUsedBytes: 10_000_000_000, DiskTotalBytes: 25_000_000_000, RxBps: 500_000, TxBps: 600_000, UptimeSec: 86410},
		{TS: 1700000115, CPUPct: 23.0, MemUsedBytes: 430_000_000, MemTotalBytes: 1_000_000_000, DiskUsedBytes: 10_000_000_000, DiskTotalBytes: 25_000_000_000, RxBps: 700_000, TxBps: 800_000, UptimeSec: 86415},
	}
	rawBatchWS, _ := json.Marshal(batchWS)
	if err := conn.Write(ctx, websocket.MessageText, rawBatchWS); err != nil {
		t.Fatalf("WS Write(batchWS) error = %v", err)
	}
	u3 := readLiveUpdate(t, liveCh)
	u4 := readLiveUpdate(t, liveCh)
	if u3.Metric.TS != 1700000110 || u4.Metric.TS != 1700000115 {
		t.Errorf("WS batch LiveUpdates mismatch: %d, %d", u3.Metric.TS, u4.Metric.TS)
	}

	<-readErrCh
	_ = conn.Close(websocket.StatusNormalClosure, "done")

	// Verify DB server state preserved meta_json from p1 after p2/batchWS
	gotSrv, err := db.GetServer(context.Background(), srvRecord.ID)
	if err != nil {
		t.Fatalf("GetServer() error = %v", err)
	}
	if gotSrv.AgentStatus != "online" {
		t.Errorf("AgentStatus = %q, want online", gotSrv.AgentStatus)
	}
	if gotSrv.LastHeartbeatAt == nil || *gotSrv.LastHeartbeatAt != fixedNow.Unix() {
		t.Errorf("LastHeartbeatAt = %v, want %d", gotSrv.LastHeartbeatAt, fixedNow.Unix())
	}
	var storedMeta HostMeta
	if err := json.Unmarshal([]byte(gotSrv.MetaJSON), &storedMeta); err != nil {
		t.Fatalf("stored MetaJSON invalid (%q): %v", gotSrv.MetaJSON, err)
	}
	if storedMeta.OS != "Ubuntu 18.04.6 LTS" || storedMeta.NIC != "eth0" || storedMeta.CPUCores != 1 {
		t.Errorf("stored MetaJSON mismatch: %+v", storedMeta)
	}

	// --- Part 2: HTTPS POST fallback ingestion (single object + batch array) ---
	fixedNow = time.Unix(1700000600, 0).UTC()
	p5 := MetricPayload{
		TS:             1700000120,
		CPUPct:         30.5,
		MemUsedBytes:   450_000_000,
		MemTotalBytes:  1_000_000_000,
		DiskUsedBytes:  11_000_000_000,
		DiskTotalBytes: 25_000_000_000,
		Load1:          0.75,
		RxBps:          5_000_000,
		TxBps:          9_000_000,
		UptimeSec:      86420,
	}
	raw5, _ := json.Marshal(p5)
	req := httptest.NewRequest(http.MethodPost, "/api/agent/push", bytes.NewReader(raw5))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST single status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
	}
	u5 := readLiveUpdate(t, liveCh)
	if u5.Metric.TS != p5.TS || u5.LastHeartbeatAt != fixedNow.Unix() {
		t.Errorf("POST single LiveUpdate mismatch: %+v", u5)
	}

	// POST batch array
	batchPost := []MetricPayload{
		{TS: 1700000125, CPUPct: 31.0, MemUsedBytes: 460_000_000, MemTotalBytes: 1_000_000_000, DiskUsedBytes: 11_000_000_000, DiskTotalBytes: 25_000_000_000, RxBps: 1_000_000, TxBps: 2_000_000, UptimeSec: 86425},
		{TS: 1700000130, CPUPct: 32.0, MemUsedBytes: 470_000_000, MemTotalBytes: 1_000_000_000, DiskUsedBytes: 11_000_000_000, DiskTotalBytes: 25_000_000_000, RxBps: 3_000_000, TxBps: 4_000_000, UptimeSec: 86430},
	}
	rawBatchPost, _ := json.Marshal(batchPost)
	reqBatch := httptest.NewRequest(http.MethodPost, "/api/agent/push", bytes.NewReader(rawBatchPost))
	reqBatch.Header.Set("Authorization", "Bearer "+token)
	reqBatch.Header.Set("Content-Type", "application/json")
	recBatch := httptest.NewRecorder()
	mux.ServeHTTP(recBatch, reqBatch)
	if recBatch.Code != http.StatusOK {
		t.Fatalf("POST batch status = %d, want 200 (body=%q)", recBatch.Code, recBatch.Body.String())
	}
	u6 := readLiveUpdate(t, liveCh)
	u7 := readLiveUpdate(t, liveCh)
	if u6.Metric.TS != 1700000125 || u7.Metric.TS != 1700000130 {
		t.Errorf("POST batch LiveUpdates mismatch: %d, %d", u6.Metric.TS, u7.Metric.TS)
	}

	// Verify all 7 raw metrics were persisted in SQLite in order
	rows, err := db.ListAgentMetricsRaw(context.Background(), srvRecord.ID, 1700000000, 1700001000)
	if err != nil {
		t.Fatalf("ListAgentMetricsRaw() error = %v", err)
	}
	if len(rows) != 7 {
		t.Fatalf("persisted raw metric count = %d, want 7", len(rows))
	}
	wantTS := []int64{1700000100, 1700000105, 1700000110, 1700000115, 1700000120, 1700000125, 1700000130}
	for i, want := range wantTS {
		if rows[i].TS != want {
			t.Errorf("rows[%d].TS = %d, want %d", i, rows[i].TS, want)
		}
	}
}

func TestHub_SlowSubscriberNeverBlocksIngestion(t *testing.T) {
	const token = "slow-sub-token"
	db := openTestDB(t)
	srvRecord := createTestServer(t, db, "tx-sh-01", token)

	hub := NewHub(db)
	hub.SetLogger(log.New(io.Discard, "", 0))

	// Slow subscriber that never drains its channel
	slowCh, unsubSlow := hub.SubscribeLive()
	// Fast subscriber
	fastCh, unsubFast := hub.SubscribeLive()

	const total = 100
	var fastCount int
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range fastCh {
			fastCount++
		}
	}()

	for i := 0; i < total; i++ {
		body, _ := json.Marshal(MetricPayload{
			TS:            1700001000 + int64(i),
			CPUPct:        10.0,
			MemUsedBytes:  100,
			MemTotalBytes: 200,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/agent/push", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		hub.HandleAgentPush(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("push #%d failed with status %d", i, rec.Code)
		}
	}

	// Unsubscribe must be idempotent and close the channel
	unsubFast()
	unsubFast()
	wg.Wait()

	unsubSlow()
	unsubSlow()
	// Draining closed slowCh must terminate immediately with <= subscriberBufferSize items
	drainedSlow := 0
	for range slowCh {
		drainedSlow++
	}
	if drainedSlow == 0 || drainedSlow >= total {
		t.Errorf("slow subscriber buffered %d items, expected bounded drop (< %d)", drainedSlow, total)
	}
	if fastCount == 0 {
		t.Error("fast subscriber received 0 updates")
	}

	// All 100 samples must still be persisted in DB regardless of slow UI subscribers
	rows, err := db.ListAgentMetricsRaw(context.Background(), srvRecord.ID, 1700000000, 1700002000)
	if err != nil {
		t.Fatalf("ListAgentMetricsRaw() error = %v", err)
	}
	if len(rows) != total {
		t.Fatalf("persisted rows = %d, want %d", len(rows), total)
	}
}

func TestHub_DisconnectServerAndSanitizeMetrics(t *testing.T) {
	const tokenV1 = "token-v1"
	const tokenV2 = "token-v2"
	db := openTestDB(t)
	srvRecord := createTestServer(t, db, "rn-ny-02", tokenV1)

	fixedNow := time.Unix(1700009999, 0).UTC()
	hub := NewHub(db)
	hub.SetLogger(log.New(io.Discard, "", 0))
	hub.SetClock(func() time.Time { return fixedNow })

	// Verify metric sanitization & zero-TS fallback
	dirtyBody := `{"ts":0,"cpu_pct":250.5,"mem_used_bytes":-10,"mem_total_bytes":1000,"disk_used_bytes":-5,"disk_total_bytes":5000,"load1":-1.2,"rx_bps":-99,"tx_bps":1234,"uptime_sec":-3}`
	req := httptest.NewRequest(http.MethodPost, "/api/agent/push", strings.NewReader(dirtyBody))
	req.Header.Set("Authorization", "Bearer "+tokenV1)
	rec := httptest.NewRecorder()
	hub.HandleAgentPush(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	latest, err := db.GetLatestAgentMetric(context.Background(), srvRecord.ID)
	if err != nil {
		t.Fatalf("GetLatestAgentMetric() error = %v", err)
	}
	if latest.TS != fixedNow.Unix() || latest.CPUPct != 100 || latest.MemUsedBytes != 0 || latest.DiskUsedBytes != 0 || latest.Load1 != 0 || latest.RxBps != 0 || latest.TxBps != 1234 || latest.UptimeSec != 0 {
		t.Errorf("sanitized metric mismatch: %+v", latest)
	}

	// Open WS with tokenV1, rotate token to tokenV2, call DisconnectServer
	mux := http.NewServeMux()
	mux.HandleFunc("/api/agent/ws", hub.HandleAgentWS)
	memSrv := newMemHTTPServer(t, mux)
	defer memSrv.Close()

	wsClient := &http.Client{Transport: &http.Transport{DialContext: memSrv.DialContext}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, "ws://ingest-test.local/api/agent/ws", &websocket.DialOptions{
		HTTPClient: wsClient,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + tokenV1}},
	})
	if err != nil {
		t.Fatalf("dial v1 error = %v", err)
	}
	defer conn.CloseNow()

	liveCh, unsub := hub.SubscribeLive()
	defer unsub()

	// Send one metric and await its LiveUpdate to guarantee the WS session is registered
	raw, _ := json.Marshal(MetricPayload{TS: 1700010000, CPUPct: 5})
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatalf("write v1 error = %v", err)
	}
	_ = readLiveUpdate(t, liveCh)

	if err := db.RotateServerToken(context.Background(), srvRecord.ID, HashToken(tokenV2)); err != nil {
		t.Fatalf("RotateServerToken() error = %v", err)
	}
	hub.DisconnectServer(srvRecord.ID)

	// Active v1 WS connection must close promptly
	if _, _, err := conn.Read(ctx); err == nil {
		t.Fatal("expected v1 WS connection to close after DisconnectServer")
	}

	// Old token v1 must now fail with 401; new token v2 must succeed
	_, respOld, errOld := websocket.Dial(ctx, "ws://ingest-test.local/api/agent/ws", &websocket.DialOptions{
		HTTPClient: wsClient,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + tokenV1}},
	})
	if errOld == nil || respOld == nil || respOld.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for rotated old token, got err=%v resp=%v", errOld, respOld)
	}

	connV2, _, errV2 := websocket.Dial(ctx, "ws://ingest-test.local/api/agent/ws", &websocket.DialOptions{
		HTTPClient: wsClient,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + tokenV2}},
	})
	if errV2 != nil {
		t.Fatalf("expected v2 token to connect, got error = %v", errV2)
	}
	_ = connV2.Close(websocket.StatusNormalClosure, "ok")
}

func readLiveUpdate(t *testing.T, ch <-chan LiveUpdate) LiveUpdate {
	t.Helper()
	select {
	case u := <-ch:
		return u
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for LiveUpdate")
		return LiveUpdate{}
	}
}

// memHTTPServer runs a real net/http.Server over an in-memory full-duplex
// net.Conn listener so WebSocket tests exercise the real HTTP/WS wire protocol
// without binding TCP ports (runs cleanly inside strict sandboxes).
type memHTTPServer struct {
	listener *memListener
	server   *http.Server
}

func newMemHTTPServer(t *testing.T, handler http.Handler) *memHTTPServer {
	t.Helper()
	ln := newMemListener()
	srv := &http.Server{Handler: handler}
	go func() {
		_ = srv.Serve(ln)
	}()
	return &memHTTPServer{listener: ln, server: srv}
}

func (m *memHTTPServer) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	return m.listener.DialContext(ctx)
}

func (m *memHTTPServer) Close() {
	_ = m.server.Close()
	_ = m.listener.Close()
}

type memAddr string

func (a memAddr) Network() string { return "mem" }
func (a memAddr) String() string  { return string(a) }

type memListener struct {
	mu     sync.Mutex
	closed bool
	ch     chan net.Conn
	done   chan struct{}
}

func newMemListener() *memListener {
	return &memListener{
		ch:   make(chan net.Conn, 16),
		done: make(chan struct{}),
	}
}

func (l *memListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *memListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.closed {
		l.closed = true
		close(l.done)
	}
	return nil
}

func (l *memListener) Addr() net.Addr { return memAddr("ingest-test.local") }

func (l *memListener) DialContext(ctx context.Context) (net.Conn, error) {
	c1, c2 := newMemConnPair()
	select {
	case <-ctx.Done():
		_ = c1.Close()
		_ = c2.Close()
		return nil, ctx.Err()
	case <-l.done:
		_ = c1.Close()
		_ = c2.Close()
		return nil, net.ErrClosed
	case l.ch <- c2:
		return c1, nil
	}
}

type memStream struct {
	mu       sync.Mutex
	cond     *sync.Cond
	buf      bytes.Buffer
	closed   bool
	deadline time.Time
}

func newMemStream() *memStream {
	s := &memStream{}
	s.cond = sync.NewCond(&s.mu)
	return s
}

func (s *memStream) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.buf.Len() == 0 && !s.closed {
		if !s.deadline.IsZero() {
			rem := time.Until(s.deadline)
			if rem <= 0 {
				return 0, os.ErrDeadlineExceeded
			}
			timer := time.AfterFunc(rem, func() {
				s.mu.Lock()
				s.cond.Broadcast()
				s.mu.Unlock()
			})
			s.cond.Wait()
			timer.Stop()
			continue
		}
		s.cond.Wait()
	}
	if s.buf.Len() > 0 {
		return s.buf.Read(p)
	}
	return 0, io.EOF
}

func (s *memStream) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, net.ErrClosed
	}
	n, err := s.buf.Write(p)
	s.cond.Broadcast()
	return n, err
}

func (s *memStream) Close() {
	s.mu.Lock()
	s.closed = true
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *memStream) SetDeadline(t time.Time) {
	s.mu.Lock()
	s.deadline = t
	s.cond.Broadcast()
	s.mu.Unlock()
}

type memConn struct {
	r      *memStream
	w      *memStream
	local  net.Addr
	remote net.Addr
}

func newMemConnPair() (net.Conn, net.Conn) {
	c2s := newMemStream()
	s2c := newMemStream()
	client := &memConn{r: s2c, w: c2s, local: memAddr("client"), remote: memAddr("server")}
	server := &memConn{r: c2s, w: s2c, local: memAddr("server"), remote: memAddr("client")}
	return client, server
}

func (c *memConn) Read(p []byte) (int, error)         { return c.r.Read(p) }
func (c *memConn) Write(p []byte) (int, error)        { return c.w.Write(p) }
func (c *memConn) LocalAddr() net.Addr                { return c.local }
func (c *memConn) RemoteAddr() net.Addr               { return c.remote }
func (c *memConn) SetReadDeadline(t time.Time) error  { c.r.SetDeadline(t); return nil }
func (c *memConn) SetWriteDeadline(t time.Time) error { c.w.SetDeadline(t); return nil }
func (c *memConn) SetDeadline(t time.Time) error {
	c.r.SetDeadline(t)
	c.w.SetDeadline(t)
	return nil
}
func (c *memConn) Close() error {
	c.r.Close()
	c.w.Close()
	return nil
}
