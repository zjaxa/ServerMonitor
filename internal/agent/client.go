package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

const maxInboundWSBytes = 16 * 1024

// Client collects host metrics on a fixed interval, buffers samples during
// outages in a bounded RingBuffer, and pushes them over outbound WebSocket
// (/api/agent/ws) with automatic HTTPS POST (/api/agent/push) fallback.
//
// Strictly read-only: unsolicited inbound WebSocket frames are discarded and
// never interpreted as commands.
type Client struct {
	cfg       Config
	collector Collector
	buf       *RingBuffer
	logger    *log.Logger

	wsHTTPClient   *http.Client
	postHTTPClient *http.Client

	forceMeta atomic.Bool
}

// NewClient constructs a push agent client from cfg and collector.
func NewClient(cfg Config, collector Collector) *Client {
	cfg.ApplyDefaults()

	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: cfg.InsecureSkipVerify, //nolint:gosec // user opt-in for self-signed servers
	}
	wsTransport := &http.Transport{
		TLSClientConfig:     tlsCfg,
		DialContext:         cfg.DialContext,
		MaxIdleConns:        2,
		MaxIdleConnsPerHost: 2,
		IdleConnTimeout:     60 * time.Second,
	}
	postTransport := &http.Transport{
		TLSClientConfig:     tlsCfg.Clone(),
		DialContext:         cfg.DialContext,
		MaxIdleConns:        2,
		MaxIdleConnsPerHost: 2,
		IdleConnTimeout:     60 * time.Second,
	}

	return &Client{
		cfg:       cfg,
		collector: collector,
		buf:       NewRingBuffer(cfg.BufferSize),
		logger:    log.Default(),
		wsHTTPClient: &http.Client{
			Transport: wsTransport,
			// Timeout intentionally 0 so long-lived WebSocket streams are not cut short;
			// dial timeout is enforced via context.WithTimeout.
		},
		postHTTPClient: &http.Client{
			Transport: postTransport,
			Timeout:   cfg.HTTPTimeout,
		},
	}
}

// SetLogger replaces the logger used for operational messages.
func (c *Client) SetLogger(l *log.Logger) {
	if l != nil {
		c.logger = l
	}
}

// BufferedLen returns the number of samples currently queued in the ring buffer.
func (c *Client) BufferedLen() int {
	return c.buf.Len()
}

// NextBackoff calculates a jittered exponential backoff duration bounded within
// [min, max]. randFloat must return a value in [0.0, 1.0).
func NextBackoff(attempt int, min, max time.Duration, randFloat func() float64) time.Duration {
	if min <= 0 {
		min = time.Second
	}
	if max < min {
		max = min
	}
	if attempt < 0 {
		attempt = 0
	}

	base := min
	for i := 0; i < attempt && base < max; i++ {
		if base > max/2 {
			base = max
			break
		}
		base *= 2
	}
	if base > max {
		base = max
	}

	r := 0.5
	if randFloat != nil {
		r = randFloat()
		if r < 0 {
			r = 0
		} else if r > 1 {
			r = 1
		}
	}
	// Apply +/-25% jitter while clamping strictly within [min, max].
	jittered := time.Duration(float64(base) * (0.75 + 0.5*r))
	if jittered < min {
		return min
	}
	if jittered > max {
		return max
	}
	return jittered
}

// Run starts the metric collection and delivery loops until ctx is canceled.
func (c *Client) Run(ctx context.Context) error {
	if err := c.cfg.Validate(); err != nil {
		return err
	}
	if c.collector == nil {
		return errors.New("collector is required")
	}
	wsURL, err := c.cfg.WSURL()
	if err != nil {
		return err
	}
	pushURL, err := c.cfg.PushURL()
	if err != nil {
		return err
	}

	notifyCh := make(chan struct{}, 1)
	signalReady := func() {
		select {
		case notifyCh <- struct{}{}:
		default:
		}
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		c.collectLoop(ctx, signalReady)
	}()

	c.sendLoop(ctx, wsURL, pushURL, notifyCh)
	wg.Wait()
	return nil
}

func (c *Client) collectLoop(ctx context.Context, onSample func()) {
	collectOne := func(includeMeta bool) {
		p, err := c.collector.Collect(ctx, includeMeta)
		if err != nil {
			if ctx.Err() == nil {
				c.logger.Printf("agent collect error: %v", err)
			}
			return
		}
		c.buf.Push(p)
		onSample()
	}

	// Emit an initial sample immediately with HostMeta so the server marks the
	// host online right after agent startup.
	lastMetaAt := time.Now()
	collectOne(true)

	ticker := time.NewTicker(c.cfg.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			includeMeta := c.forceMeta.Swap(false) || time.Since(lastMetaAt) >= c.cfg.MetaRefreshEvery
			if includeMeta {
				lastMetaAt = time.Now()
			}
			collectOne(includeMeta)
		}
	}
}

type wsSession struct {
	conn   *websocket.Conn
	cancel context.CancelFunc
	closed chan struct{}
}

func (s *wsSession) isClosed() bool {
	select {
	case <-s.closed:
		return true
	default:
		return false
	}
}

func (s *wsSession) close(graceful bool) {
	if s == nil {
		return
	}
	if graceful && !s.isClosed() {
		_ = s.conn.Close(websocket.StatusNormalClosure, "agent shutdown")
		s.cancel()
	} else {
		s.cancel()
		_ = s.conn.CloseNow()
	}
	<-s.closed
}

func (c *Client) sendLoop(ctx context.Context, wsURL, pushURL string, notifyCh <-chan struct{}) {
	var (
		ws                *wsSession
		postFallbackUntil time.Time
		backoffAttempt    int
		hadDisconnect     bool
	)

	closeWS := func(graceful bool) {
		if ws != nil {
			ws.close(graceful)
			ws = nil
			hadDisconnect = true
		}
	}
	defer func() {
		closeWS(true)
	}()

	for {
		if ctx.Err() != nil {
			return
		}

		// Close dead WS session proactively if the reader loop saw a server close.
		if ws != nil && ws.isClosed() {
			closeWS(false)
		}

		if c.buf.Len() == 0 {
			var wsClosedCh <-chan struct{}
			if ws != nil {
				wsClosedCh = ws.closed
			}
			select {
			case <-ctx.Done():
				return
			case <-notifyCh:
			case <-wsClosedCh:
				closeWS(false)
			}
			continue
		}

		// Drain buffered samples in strict chronological order.
		for ctx.Err() == nil {
			if ws != nil && ws.isClosed() {
				closeWS(false)
			}

			seq, payload, ok := c.buf.PeekWithSeq()
			if !ok {
				break
			}

			data, err := json.Marshal(payload)
			if err != nil {
				// Unmarshalable payload cannot be retried; drop and advance.
				c.buf.Ack(seq)
				continue
			}

			delivered := false

			// 1) Try active WebSocket if open.
			if ws != nil {
				if err := c.writeWSFrame(ctx, ws.conn, data); err == nil {
					c.buf.Ack(seq)
					backoffAttempt = 0
					delivered = true
				} else {
					c.logger.Printf("agent websocket write failed, falling back: %v", err)
					closeWS(false)
				}
			}

			// 2) Dial WebSocket unless we are within the POST fallback cooldown window.
			if !delivered && time.Now().After(postFallbackUntil) {
				sess, err := c.dialWS(ctx, wsURL)
				if err == nil {
					ws = sess
					if hadDisconnect {
						c.forceMeta.Store(true)
						hadDisconnect = false
					}
					if err := c.writeWSFrame(ctx, ws.conn, data); err == nil {
						c.buf.Ack(seq)
						backoffAttempt = 0
						delivered = true
					} else {
						c.logger.Printf("agent websocket initial write failed: %v", err)
						closeWS(false)
					}
				} else if ctx.Err() == nil {
					c.logger.Printf("agent websocket dial unavailable, trying HTTP POST fallback: %v", err)
				}
			}

			// 3) Automatic HTTPS POST fallback (/api/agent/push).
			if !delivered {
				if err := c.sendPost(ctx, pushURL, data); err == nil {
					c.buf.Ack(seq)
					backoffAttempt = 0
					if hadDisconnect {
						c.forceMeta.Store(true)
						hadDisconnect = false
					}
					postFallbackUntil = time.Now().Add(c.cfg.WSRetryInterval)
					delivered = true
				} else if ctx.Err() == nil {
					c.logger.Printf("agent push failed (buffered=%d): %v", c.buf.Len(), err)
				}
			}

			if !delivered {
				// Outage on both transports: keep sample in RingBuffer, reset
				// POST cooldown so WS is tried first upon recovery, and sleep
				// with jittered exponential backoff.
				hadDisconnect = true
				postFallbackUntil = time.Time{}
				wait := NextBackoff(backoffAttempt, c.cfg.MinBackoff, c.cfg.MaxBackoff, rand.Float64)
				backoffAttempt++
				if !sleepContext(ctx, wait) {
					return
				}
				break
			}
		}
	}
}

func (c *Client) dialWS(parentCtx context.Context, wsURL string) (*wsSession, error) {
	dialCtx, cancelDial := context.WithTimeout(parentCtx, c.cfg.HTTPTimeout)
	defer cancelDial()

	opts := &websocket.DialOptions{
		HTTPClient: c.wsHTTPClient,
		HTTPHeader: http.Header{
			"Authorization": {"Bearer " + c.cfg.Token},
		},
	}

	conn, resp, err := websocket.Dial(dialCtx, wsURL, opts)
	if resp != nil && resp.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("ws handshake HTTP %d", resp.StatusCode)
		}
		return nil, err
	}

	// Strictly read-only security guard: cap inbound frame size and spawn a
	// reader goroutine that handles Ping/Pong/Close while discarding all
	// unsolicited inbound data frames.
	conn.SetReadLimit(maxInboundWSBytes)
	connCtx, connCancel := context.WithCancel(parentCtx)
	closed := make(chan struct{})

	go func() {
		defer close(closed)
		defer connCancel()
		for {
			if _, _, readErr := conn.Read(connCtx); readErr != nil {
				return
			}
			// Intentionally discard all inbound frames; agent accepts NO remote commands.
		}
	}()

	return &wsSession{
		conn:   conn,
		cancel: connCancel,
		closed: closed,
	}, nil
}

func (c *Client) writeWSFrame(parentCtx context.Context, conn *websocket.Conn, data []byte) error {
	writeCtx, cancel := context.WithTimeout(parentCtx, c.cfg.HTTPTimeout)
	defer cancel()
	return conn.Write(writeCtx, websocket.MessageText, data)
}

func (c *Client) sendPost(parentCtx context.Context, pushURL string, data []byte) error {
	reqCtx, cancel := context.WithTimeout(parentCtx, c.cfg.HTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, pushURL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.postHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
