package provider

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

const (
	ProviderTypeRackNerd = "racknerd_solusvm"
	ProviderTypeTencent  = "tencent_cloud"

	ResourceTypeSolusVMVPS = "solusvm_vps"
	ResourceTypeLighthouse = "tc_lighthouse"
	ResourceTypeCVM        = "tc_cvm"

	BillingDirectionBoth              = "both"
	BillingDirectionOutbound          = "outbound"
	BillingDirectionOutboundEstimated = "outbound_estimated"
)

var (
	// ErrUnsupportedProvider is returned when no adapter is registered for a provider type.
	ErrUnsupportedProvider = errors.New("provider: unsupported provider type")
	// ErrNotSupported is returned when an adapter does not support an optional capability.
	ErrNotSupported = errors.New("provider: operation not supported by adapter")
)

// RawCredentials holds decrypted provider credential key-value pairs.
// Its fmt.Stringer and fmt.GoStringer implementations redact contents to prevent accidental secret leaks.
type RawCredentials map[string]string

// String redacts credential contents when formatted with fmt.
func (RawCredentials) String() string {
	return "[REDACTED]"
}

// GoString redacts credential contents when formatted with %#v.
func (RawCredentials) GoString() string {
	return "provider.RawCredentials{[REDACTED]}"
}

// AccountConfig holds non-secret account-level provider settings.
type AccountConfig struct {
	PanelURL string            `json:"panel_url,omitempty"`
	Regions  []string          `json:"regions,omitempty"`
	Extra    map[string]string `json:"extra,omitempty"`
}

// BindingConfig describes a bound provider resource independently of storage models.
type BindingConfig struct {
	ResourceType            string `json:"resource_type"`
	ExternalID              string `json:"external_id"`
	Region                  string `json:"region"`
	BillingMode             string `json:"billing_mode"`
	CustomMonthlyQuotaBytes int64  `json:"custom_monthly_quota_bytes"`
	PollIntervalSec         int    `json:"poll_interval_sec"`
}

// ProviderCapabilities advertises which optional operations a provider adapter supports.
type ProviderCapabilities struct {
	SupportsDiscovery       bool `json:"supports_discovery"`
	SupportsQuota           bool `json:"supports_quota"`
	SupportsBandwidthSeries bool `json:"supports_bandwidth_series"`
}

// DiscoveredResource represents a cloud or VPS instance discovered from a provider account.
type DiscoveredResource struct {
	ResourceType     string `json:"resource_type"`
	ExternalID       string `json:"external_id"`
	Name             string `json:"name"`
	Region           string `json:"region"`
	PublicIP         string `json:"public_ip"`
	BillingMode      string `json:"billing_mode"`
	MaxBandwidthMbps int64  `json:"max_bandwidth_mbps"`
}

// TrafficQuotaSnapshot represents an authoritative traffic quota reading from a provider.
type TrafficQuotaSnapshot struct {
	Timestamp        time.Time  `json:"timestamp"`
	TotalBytes       int64      `json:"total_bytes"`
	UsedBytes        int64      `json:"used_bytes"`
	FreeBytes        int64      `json:"free_bytes"`
	UsedPct          float64    `json:"used_pct"`
	BillingDirection string     `json:"billing_direction"`
	CycleStart       *time.Time `json:"cycle_start,omitempty"`
	CycleEnd         *time.Time `json:"cycle_end,omitempty"`
	CycleKey         string     `json:"cycle_key"`
}

// BandwidthPoint represents a single provider cloud-monitor bandwidth measurement in bits per second.
type BandwidthPoint struct {
	Timestamp time.Time `json:"timestamp"`
	RxBps     float64   `json:"rx_bps"`
	TxBps     float64   `json:"tx_bps"`
	Source    string    `json:"source"`
}

// ProviderAdapter defines the unified read-only interface implemented by each provider plugin.
type ProviderAdapter interface {
	Type() string
	Capabilities() ProviderCapabilities
	ValidateCredentials(ctx context.Context, creds RawCredentials, cfg AccountConfig) error
	DiscoverResources(ctx context.Context, creds RawCredentials, cfg AccountConfig) ([]DiscoveredResource, error)
	FetchQuota(ctx context.Context, creds RawCredentials, binding BindingConfig) (*TrafficQuotaSnapshot, error)
	FetchBandwidthSeries(ctx context.Context, creds RawCredentials, binding BindingConfig, from, to time.Time) ([]BandwidthPoint, error)
}

// Registry stores registered ProviderAdapter implementations keyed by provider type.
type Registry struct {
	mu       sync.RWMutex
	adapters map[string]ProviderAdapter
}

// NewRegistry constructs an empty provider Registry.
func NewRegistry() *Registry {
	return &Registry{
		adapters: make(map[string]ProviderAdapter),
	}
}

// Register adds or replaces a provider adapter in the registry.
func (r *Registry) Register(adapter ProviderAdapter) {
	if adapter == nil || adapter.Type() == "" {
		panic("provider: cannot register nil adapter or empty provider type")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.adapters == nil {
		r.adapters = make(map[string]ProviderAdapter)
	}
	r.adapters[adapter.Type()] = adapter
}

// Get retrieves the adapter registered for providerType.
func (r *Registry) Get(providerType string) (ProviderAdapter, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	adapter, ok := r.adapters[providerType]
	return adapter, ok
}

// ListTypes returns all registered provider types in sorted order.
func (r *Registry) ListTypes() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	types := make([]string, 0, len(r.adapters))
	for k := range r.adapters {
		types = append(types, k)
	}
	sort.Strings(types)
	return types
}
