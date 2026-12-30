package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestRingBuffer_CapsAtCapacityAndPreservesChronologicalOrder(t *testing.T) {
	// Default capacity when <= 0 must be 24 (2 min @ 5s)
	rb := NewRingBuffer(0)
	if rb.Cap() != DefaultBufferCapacity || rb.Cap() != 24 {
		t.Fatalf("default Cap() = %d, want 24", rb.Cap())
	}

	for i := int64(1); i <= 30; i++ {
		rb.Push(MetricPayload{TS: i, CPUPct: float64(i)})
	}
	if rb.Len() != 24 {
		t.Fatalf("Len() = %d, want 24", rb.Len())
	}

	// PeekWithSeq + Ack verifies oldest sample (TS=7)
	seq, first, ok := rb.PeekWithSeq()
	if !ok || first.TS != 7 {
		t.Fatalf("PeekWithSeq() = (%d, %+v, %v), want TS=7", seq, first, ok)
	}
	// Stale seq must not evict head
	if rb.Ack(seq + 999) {
		t.Fatal("Ack with mismatched seq must return false")
	}
	if !rb.Ack(seq) {
		t.Fatal("Ack with matching seq must return true")
	}
	if rb.Len() != 23 {
		t.Fatalf("Len() after Ack = %d, want 23", rb.Len())
	}

	// Wraparound safety: push 24 more samples so current head is overwritten;
	// stale Ack must be a safe no-op.
	staleSeq, _, _ := rb.PeekWithSeq()
	for i := int64(31); i <= 54; i++ {
		rb.Push(MetricPayload{TS: i})
	}
	if rb.Ack(staleSeq) {
		t.Fatal("Ack on evicted seq must return false")
	}

	drained := rb.Drain()
	if len(drained) != 24 {
		t.Fatalf("len(Drain()) = %d, want 24", len(drained))
	}
	for idx, p := range drained {
		wantTS := int64(31 + idx)
		if p.TS != wantTS {
			t.Fatalf("drained[%d].TS = %d, want %d", idx, p.TS, wantTS)
		}
	}
	if rb.Len() != 0 {
		t.Fatalf("Len() after Drain = %d, want 0", rb.Len())
	}
}

func TestRingBuffer_ConcurrentPushAndAck(t *testing.T) {
	rb := NewRingBuffer(16)
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		for i := int64(1); i <= 500; i++ {
			rb.Push(MetricPayload{TS: i})
		}
	}()
	go func() {
		defer wg.Done()
		var lastTS int64
		for i := 0; i < 500; i++ {
			if seq, p, ok := rb.PeekWithSeq(); ok {
				if p.TS < lastTS {
					t.Errorf("non-monotonic TS observed: %d < %d", p.TS, lastTS)
				}
				lastTS = p.TS
				rb.Ack(seq)
			}
		}
	}()
	wg.Wait()
}

func TestConfig_LoadYAMLAndURLHelpers(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	yamlContent := `server_url: "https://monitor.example.com/sm/"
token: "secret-agent-token"
interval_sec: 10
nic: "ens3"
`
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatalf("WriteFile error: %v", err)
	}

	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if cfg.IntervalSec != 10 {
		t.Errorf("IntervalSec = %d, want 10", cfg.IntervalSec)
	}
	if cfg.BufferSize != DefaultBufferCapacity {
		t.Errorf("BufferSize = %d, want %d", cfg.BufferSize, DefaultBufferCapacity)
	}
	if cfg.NIC != "ens3" {
		t.Errorf("NIC = %q, want ens3", cfg.NIC)
	}

	wsURL, err := cfg.WSURL()
	if err != nil || wsURL != "wss://monitor.example.com/sm/api/agent/ws" {
		t.Errorf("WSURL() = (%q, %v), want wss://monitor.example.com/sm/api/agent/ws", wsURL, err)
	}
	pushURL, err := cfg.PushURL()
	if err != nil || pushURL != "https://monitor.example.com/sm/api/agent/push" {
		t.Errorf("PushURL() = (%q, %v), want https://monitor.example.com/sm/api/agent/push", pushURL, err)
	}

	// Out-of-range interval_sec must fail validation
	bad := Config{ServerURL: "https://example.com", Token: "tok", IntervalSec: 2}
	if err := bad.Validate(); err == nil {
		t.Error("expected validation error for interval_sec < 3")
	}
	badHigh := Config{ServerURL: "https://example.com", Token: "tok", IntervalSec: 31}
	if err := badHigh.Validate(); err == nil {
		t.Error("expected validation error for interval_sec > 30")
	}
	missingTok := Config{ServerURL: "https://example.com"}
	if err := missingTok.Validate(); err == nil {
		t.Error("expected validation error for empty token")
	}
}

func TestNextBackoff_ExponentialAndBounded(t *testing.T) {
	min := 1 * time.Second
	max := 30 * time.Second
	// Deterministic midpoint jitter (randFloat = 0.5 -> multiplier 1.0)
	mid := func() float64 { return 0.5 }
	wantSeq := []time.Duration{
		1 * time.Second,
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		16 * time.Second,
		30 * time.Second,
		30 * time.Second,
	}
	for attempt, want := range wantSeq {
		if got := NextBackoff(attempt, min, max, mid); got != want {
			t.Errorf("NextBackoff(attempt=%d, mid) = %v, want %v", attempt, got, want)
		}
	}
	// Extreme jitter values must stay within [min, max]
	for attempt := 0; attempt < 10; attempt++ {
		lo := NextBackoff(attempt, min, max, func() float64 { return 0.0 })
		hi := NextBackoff(attempt, min, max, func() float64 { return 1.0 })
		if lo < min || lo > max {
			t.Errorf("attempt=%d lo=%v out of [%v, %v]", attempt, lo, min, max)
		}
		if hi < min || hi > max {
			t.Errorf("attempt=%d hi=%v out of [%v, %v]", attempt, hi, min, max)
		}
		if lo > hi {
			t.Errorf("attempt=%d lo=%v > hi=%v", attempt, lo, hi)
		}
	}
}

type fakeCollector struct {
	counter atomic.Int64
}

func (f *fakeCollector) Collect(_ context.Context, includeMeta bool) (MetricPayload, error) {
	n := f.counter.Add(1)
	p := MetricPayload{
		TS:             1700000000 + n,
		CPUPct:         12.5,
		MemUsedBytes:   400_000_000,
		MemTotalBytes:  1_000_000_000,
		DiskUsedBytes:  10_000_000_000,
		DiskTotalBytes: 25_000_000_000,
		Load1:          0.25,
		RxBps:          1_200_000,
		TxBps:          3_400_000,
		UptimeSec:      3600 + n,
	}
	if includeMeta {
		p.Meta = &HostMeta{
			OS:             "Ubuntu 18.04.6 LTS",
			Kernel:         "4.15.0-213-generic",
			Arch:           "amd64",
			CPUCores:       1,
			MemTotalBytes:  1_000_000_000,
			DiskTotalBytes: 25_000_000_000,
			NIC:            "eth0",
		}
	}
	return p, nil
}

func TestAgentClient_StreamsOverWSWithBearerAuthAndDiscardsInboundFrames(t *testing.T) {
	const token = "test-ws-token-123"
	var mu sync.Mutex
	var received []MetricPayload
	var authHeader string

	srv := newMemHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/ws" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		authHeader = r.Header.Get("Authorization")
		mu.Unlock()

		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")

		// Send unsolicited remote command frame — strictly read-only agent MUST discard it!
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"cmd":"exec","shell":"rm -rf /"}`))

		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var p MetricPayload
			if err := json.Unmarshal(data, &p); err != nil {
				t.Errorf("invalid payload JSON: %v", err)
				return
			}
			mu.Lock()
			received = append(received, p)
			mu.Unlock()
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg := Config{
		ServerURL:   srv.URL,
		Token:       token,
		Interval:    25 * time.Millisecond,
		MinBackoff:  10 * time.Millisecond,
		MaxBackoff:  50 * time.Millisecond,
		DialContext: srv.DialContext,
	}
	client := NewClient(cfg, &fakeCollector{})
	client.SetLogger(log.New(io.Discard, "", 0))

	done := make(chan error, 1)
	go func() {
		done <- client.Run(ctx)
	}()

	waitForCondition(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(received) >= 3
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("client.Run() returned error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if authHeader != "Bearer "+token {
		t.Errorf("Authorization header = %q, want %q", authHeader, "Bearer "+token)
	}
	if received[0].Meta == nil || received[0].Meta.OS != "Ubuntu 18.04.6 LTS" || received[0].Meta.NIC != "eth0" {
		t.Errorf("first sample missing expected HostMeta: %+v", received[0].Meta)
	}
	for i := 1; i < len(received); i++ {
		if received[i].TS <= received[i-1].TS {
			t.Errorf("samples out of order: [%d]=%d <= [%d]=%d", i, received[i].TS, i-1, received[i-1].TS)
		}
	}
}

func TestAgentClient_BuffersDuringOutageAndFlushesViaPostFallback(t *testing.T) {
	const token = "test-fallback-token"

	// Server modes:
	// 0 = WS works (accepts 1 frame, then closes to trigger outage)
	// 1 = Total outage (both WS and POST return 503 so samples accumulate in RingBuffer)
	// 2 = WS still blocked (426 Upgrade Required), POST accepts -> triggers POST fallback & replays buffer
	var mode atomic.Int32
	var mu sync.Mutex
	var wsReceived []MetricPayload
	var postReceived []MetricPayload

	srv := newMemHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		m := mode.Load()
		switch r.URL.Path {
		case "/api/agent/ws":
			if m == 0 {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				_, data, err := conn.Read(r.Context())
				if err == nil {
					var p MetricPayload
					if json.Unmarshal(data, &p) == nil {
						mu.Lock()
						wsReceived = append(wsReceived, p)
						mu.Unlock()
					}
				}
				// Drop WS and enter full outage mode
				mode.Store(1)
				_ = conn.Close(websocket.StatusGoingAway, "server restarting")
				return
			}
			if m == 1 {
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
				return
			}
			// Mode 2: reverse proxy rejects WebSocket upgrade
			http.Error(w, "upgrade required", http.StatusUpgradeRequired)

		case "/api/agent/push":
			if m < 2 {
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
				return
			}
			var p MetricPayload
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			mu.Lock()
			postReceived = append(postReceived, p)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg := Config{
		ServerURL:       srv.URL,
		Token:           token,
		BufferSize:      24,
		Interval:        20 * time.Millisecond,
		MinBackoff:      15 * time.Millisecond,
		MaxBackoff:      40 * time.Millisecond,
		WSRetryInterval: 5 * time.Second,
		DialContext:     srv.DialContext,
	}
	client := NewClient(cfg, &fakeCollector{})
	client.SetLogger(log.New(io.Discard, "", 0))

	done := make(chan error, 1)
	go func() {
		done <- client.Run(ctx)
	}()

	// 1) Wait for initial WS sample and transition to outage mode 1
	waitForCondition(t, 2*time.Second, func() bool {
		return mode.Load() == 1
	})

	// 2) Wait until at least 4 samples are buffered in the RingBuffer during outage
	waitForCondition(t, 2*time.Second, func() bool {
		return client.BufferedLen() >= 4
	})

	// 3) Bring POST online while keeping WS rejected (mode 2)
	mode.Store(2)

	// 4) Wait until POST receives the replayed buffered samples + subsequent live samples
	waitForCondition(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(postReceived) >= 5
	})

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("client.Run() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(wsReceived) != 1 {
		t.Errorf("len(wsReceived) = %d, want 1", len(wsReceived))
	}
	if len(postReceived) < 5 {
		t.Fatalf("len(postReceived) = %d, want >= 5", len(postReceived))
	}
	// Verify strict chronological replay across WS -> POST with zero lost samples
	prevTS := wsReceived[0].TS
	for i, p := range postReceived {
		if p.TS != prevTS+1 {
			t.Errorf("postReceived[%d].TS = %d, want %d (chronological replay without gaps)", i, p.TS, prevTS+1)
		}
		prevTS = p.TS
	}
}

func TestAgentClient_OutageExceedingBufferCapacityAndWSReconnectNeverLeaksToken(t *testing.T) {
	const secretToken = "super-secret-agent-token-xyz"

	var serverOnline atomic.Bool
	var mu sync.Mutex
	var wsReceived []MetricPayload
	var logBuf bytes.Buffer
	var logMu sync.Mutex

	srv := newMemHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !serverOnline.Load() {
			http.Error(w, "unauthorized or down", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/api/agent/ws" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+secretToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var p MetricPayload
			if json.Unmarshal(data, &p) == nil {
				mu.Lock()
				wsReceived = append(wsReceived, p)
				mu.Unlock()
			}
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	collector := &fakeCollector{}
	cfg := Config{
		ServerURL:   srv.URL,
		Token:       secretToken,
		BufferSize:  6,
		Interval:    10 * time.Millisecond,
		MinBackoff:  15 * time.Millisecond,
		MaxBackoff:  30 * time.Millisecond,
		DialContext: srv.DialContext,
	}
	client := NewClient(cfg, collector)
	client.SetLogger(log.New(&lockedWriter{mu: &logMu, buf: &logBuf}, "", 0))

	done := make(chan error, 1)
	go func() {
		done <- client.Run(ctx)
	}()

	// Wait until more than BufferSize samples have been collected during outage
	waitForCondition(t, 2*time.Second, func() bool {
		return collector.counter.Load() >= 10 && client.BufferedLen() == 6
	})

	// Bring WS server online -> buffered 6 samples + new samples must replay cleanly over WS
	serverOnline.Store(true)

	waitForCondition(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(wsReceived) >= 8
	})

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("client.Run() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	for i := 1; i < len(wsReceived); i++ {
		if wsReceived[i].TS <= wsReceived[i-1].TS {
			t.Errorf("WS replay not strictly chronological: [%d]=%d <= [%d]=%d", i, wsReceived[i].TS, i-1, wsReceived[i-1].TS)
		}
	}

	logMu.Lock()
	logged := logBuf.String()
	logMu.Unlock()
	if strings.Contains(logged, secretToken) {
		t.Fatalf("agent log leaked bearer token: %s", logged)
	}
}

func TestSystemCollector_Smoke(t *testing.T) {
	c := NewSystemCollector("")
	p, err := c.Collect(context.Background(), true)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if p.TS <= 0 {
		t.Errorf("TS = %d, want > 0", p.TS)
	}
	if p.Meta == nil || p.Meta.Arch == "" || p.Meta.CPUCores <= 0 {
		t.Errorf("unexpected HostMeta: %+v", p.Meta)
	}
}

func waitForCondition(t *testing.T, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not satisfied within %v", timeout)
}

type lockedWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

// memHTTPServer runs a real net/http.Server over an in-memory buffered full-duplex
// net.Conn listener so WebSocket and HTTP POST tests run real wire protocols
// without binding TCP ports (works reliably in strict sandboxes and CI).
type memHTTPServer struct {
	URL      string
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
	return &memHTTPServer{
		URL:      "http://agent-test.local",
		listener: ln,
		server:   srv,
	}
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

func (l *memListener) Addr() net.Addr { return memAddr("agent-test.local") }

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
