package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	DefaultIntervalSec    = 5
	MinIntervalSec        = 3
	MaxIntervalSec        = 30
	DefaultBufferCapacity = 24 // 2 minutes at 5s interval
)

// HostMeta describes static or slow-changing host characteristics sent on
// connect and periodic refresh.
type HostMeta struct {
	OS             string `json:"os"`
	Kernel         string `json:"kernel"`
	Arch           string `json:"arch"`
	CPUCores       int    `json:"cpu_cores"`
	MemTotalBytes  int64  `json:"mem_total_bytes"`
	DiskTotalBytes int64  `json:"disk_total_bytes"`
	NIC            string `json:"nic"`
}

// MetricPayload is the JSON wire contract sent by the agent to /api/agent/ws
// and /api/agent/push.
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

// Collector samples host metrics on demand.
type Collector interface {
	Collect(ctx context.Context, includeMeta bool) (MetricPayload, error)
}

// Config configures the ServerMonitor push agent.
type Config struct {
	ServerURL          string `yaml:"server_url"`
	Token              string `yaml:"token"`
	IntervalSec        int    `yaml:"interval_sec"`
	NIC                string `yaml:"nic"`
	BufferSize         int    `yaml:"buffer_size"`
	InsecureSkipVerify bool   `yaml:"insecure_skip_verify"`

	// Programmatic timing & transport overrides (primarily used in tests; not exposed in YAML).
	Interval         time.Duration                                                     `yaml:"-"`
	MetaRefreshEvery time.Duration                                                     `yaml:"-"`
	MinBackoff       time.Duration                                                     `yaml:"-"`
	MaxBackoff       time.Duration                                                     `yaml:"-"`
	HTTPTimeout      time.Duration                                                     `yaml:"-"`
	WSRetryInterval  time.Duration                                                     `yaml:"-"`
	DialContext      func(ctx context.Context, network, addr string) (net.Conn, error) `yaml:"-"`
}

// ReadConfigFile parses an agent YAML configuration file without validating or
// applying defaults, allowing callers (such as CLI entrypoints) to merge
// environment variables and flags before Validate and ApplyDefaults.
func ReadConfigFile(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %q: %w", path, err)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %q: %w", path, err)
	}
	return cfg, nil
}

// LoadConfig reads, validates, and applies defaults to an agent YAML
// configuration file.
func LoadConfig(path string) (Config, error) {
	cfg, err := ReadConfigFile(path)
	if err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	cfg.ApplyDefaults()
	return cfg, nil
}

// Validate checks required fields and bounds without mutating the Config.
func (c Config) Validate() error {
	rawURL := strings.TrimSpace(c.ServerURL)
	if rawURL == "" {
		return errors.New("server_url is required")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid server_url: %w", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss":
	default:
		return fmt.Errorf("unsupported server_url scheme %q (expected http, https, ws, or wss)", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("server_url must include a host")
	}
	if strings.TrimSpace(c.Token) == "" {
		return errors.New("token is required")
	}
	if c.IntervalSec != 0 && (c.IntervalSec < MinIntervalSec || c.IntervalSec > MaxIntervalSec) {
		return fmt.Errorf("interval_sec must be between %d and %d (got %d)", MinIntervalSec, MaxIntervalSec, c.IntervalSec)
	}
	return nil
}

// ApplyDefaults populates zero-valued optional fields with production defaults.
func (c *Config) ApplyDefaults() {
	c.ServerURL = strings.TrimRight(strings.TrimSpace(c.ServerURL), "/")
	c.Token = strings.TrimSpace(c.Token)
	c.NIC = strings.TrimSpace(c.NIC)

	if c.Interval <= 0 {
		if c.IntervalSec <= 0 {
			c.IntervalSec = DefaultIntervalSec
		}
		c.Interval = time.Duration(c.IntervalSec) * time.Second
	}
	if c.BufferSize <= 0 {
		c.BufferSize = DefaultBufferCapacity
	}
	if c.MetaRefreshEvery <= 0 {
		c.MetaRefreshEvery = 10 * time.Minute
	}
	if c.MinBackoff <= 0 {
		c.MinBackoff = 1 * time.Second
	}
	if c.MaxBackoff <= 0 {
		c.MaxBackoff = 30 * time.Second
	}
	if c.MaxBackoff < c.MinBackoff {
		c.MaxBackoff = c.MinBackoff
	}
	if c.HTTPTimeout <= 0 {
		c.HTTPTimeout = 10 * time.Second
	}
	if c.WSRetryInterval <= 0 {
		c.WSRetryInterval = 60 * time.Second
	}
}

// WSURL builds the agent WebSocket endpoint URL (<server_url>/api/agent/ws).
func (c Config) WSURL() (string, error) {
	u, err := parseBaseURL(c.ServerURL)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/agent/ws"
	return u.String(), nil
}

// PushURL builds the agent HTTPS POST fallback endpoint URL (<server_url>/api/agent/push).
func (c Config) PushURL() (string, error) {
	u, err := parseBaseURL(c.ServerURL)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "ws":
		u.Scheme = "http"
	case "wss":
		u.Scheme = "https"
	case "http", "https":
	default:
		return "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/agent/push"
	return u.String(), nil
}

func parseBaseURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return nil, errors.New("server_url is empty")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("parse server_url: %w", err)
	}
	if u.Host == "" {
		return nil, errors.New("server_url missing host")
	}
	p := strings.TrimRight(u.Path, "/")
	p = strings.TrimSuffix(p, "/api/agent/ws")
	p = strings.TrimSuffix(p, "/api/agent/push")
	u.Path = p
	u.RawQuery = ""
	u.Fragment = ""
	return u, nil
}
