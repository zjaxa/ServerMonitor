package storage

// User represents the single administrator account.
type User struct {
	ID           int64  `json:"id"`
	Username     string `json:"username"`
	PasswordHash string `json:"-"`
	CreatedAt    int64  `json:"created_at"`
}

// Server represents a logical monitored host.
type Server struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	GroupTag        string `json:"group_tag"`
	DisplayIP       string `json:"display_ip"`
	Region          string `json:"region"`
	Notes           string `json:"notes"`
	AgentTokenHash  string `json:"-"`
	AgentStatus     string `json:"agent_status"`
	LastHeartbeatAt *int64 `json:"last_heartbeat_at"`
	MetaJSON        string `json:"meta_json"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
}

// ProviderAccount holds encrypted credentials for a cloud/VPS provider account.
type ProviderAccount struct {
	ID             int64  `json:"id"`
	ProviderType   string `json:"provider_type"`
	Name           string `json:"name"`
	CredentialsEnc string `json:"-"`
	ConfigJSON     string `json:"config_json"`
	Enabled        bool   `json:"enabled"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
}

// ProviderBinding maps a logical server to a specific provider resource.
type ProviderBinding struct {
	ID                      int64  `json:"id"`
	ServerID                int64  `json:"server_id"`
	AccountID               int64  `json:"account_id"`
	ResourceType            string `json:"resource_type"`
	ExternalID              string `json:"external_id"`
	Region                  string `json:"region"`
	BillingMode             string `json:"billing_mode"`
	CustomMonthlyQuotaBytes int64  `json:"custom_monthly_quota_bytes"`
	PollIntervalSec         int    `json:"poll_interval_sec"`
	LastSyncAt              *int64 `json:"last_sync_at"`
	LastSyncStatus          string `json:"last_sync_status"`
	LastSyncError           string `json:"last_sync_error"`
	FirstErrorAt            *int64 `json:"first_error_at"`
	CreatedAt               int64  `json:"created_at"`
	UpdatedAt               int64  `json:"updated_at"`
}

// AgentMetric is a single raw sample pushed by servermonitor-agent.
type AgentMetric struct {
	ServerID       int64   `json:"server_id"`
	TS             int64   `json:"ts"`
	CPUPct         float64 `json:"cpu_pct"`
	MemUsedBytes   int64   `json:"mem_used_bytes"`
	MemTotalBytes  int64   `json:"mem_total_bytes"`
	DiskUsedBytes  int64   `json:"disk_used_bytes"`
	DiskTotalBytes int64   `json:"disk_total_bytes"`
	Load1          float64 `json:"load1"`
	RxBps          int64   `json:"rx_bps"`
	TxBps          int64   `json:"tx_bps"`
	UptimeSec      int64   `json:"uptime_sec"`
}

// AgentRollup is a downsampled time-series bucket (1m/5m/1h).
type AgentRollup struct {
	ServerID    int64   `json:"server_id"`
	Granularity string  `json:"granularity"`
	TS          int64   `json:"ts"`
	CPUAvg      float64 `json:"cpu_avg"`
	CPUMax      float64 `json:"cpu_max"`
	MemPctAvg   float64 `json:"mem_pct_avg"`
	DiskPctAvg  float64 `json:"disk_pct_avg"`
	RxBpsAvg    float64 `json:"rx_bps_avg"`
	RxBpsMax    int64   `json:"rx_bps_max"`
	TxBpsAvg    float64 `json:"tx_bps_avg"`
	TxBpsMax    int64   `json:"tx_bps_max"`
}

// TrafficSnapshot represents an official provider traffic quota reading (or CVM/local NIC estimate).
type TrafficSnapshot struct {
	ID               int64   `json:"id"`
	ServerID         int64   `json:"server_id"`
	BindingID        int64   `json:"binding_id"`
	TS               int64   `json:"ts"`
	TotalBytes       int64   `json:"total_bytes"`
	UsedBytes        int64   `json:"used_bytes"`
	FreeBytes        int64   `json:"free_bytes"`
	UsedPct          float64 `json:"used_pct"`
	BillingDirection string  `json:"billing_direction"`
	CycleStartAt     *int64  `json:"cycle_start_at"`
	CycleEndAt       *int64  `json:"cycle_end_at"`
	CycleKey         string  `json:"cycle_key"`
}

// ServerTrafficQuota stores optional Agent-based local NIC monthly traffic quota configuration and live accumulator state.
type ServerTrafficQuota struct {
	ServerID          int64  `json:"server_id"`
	Enabled           bool   `json:"enabled"`
	MonthlyLimitBytes int64  `json:"monthly_limit_bytes"`
	BillingDirection  string `json:"billing_direction"` // "both" | "outbound" | "inbound"
	ResetDay          int    `json:"reset_day"`         // 1..31 (clamped to month length)
	BaselineUsedBytes int64  `json:"baseline_used_bytes"`
	BaselineCycleKey  string `json:"baseline_cycle_key"`
	CycleKey          string `json:"cycle_key"`
	CycleStartAt      int64  `json:"cycle_start_at"`
	CycleEndAt        int64  `json:"cycle_end_at"`
	AccumulatedBytes  int64  `json:"accumulated_bytes"`
	LastSampleTS      int64  `json:"last_sample_ts"`
	LastSnapshotTS    int64  `json:"last_snapshot_ts"`
	UpdatedAt         int64  `json:"updated_at"`
}

// BandwidthPoint is a provider cloud-monitor bandwidth sample.
type BandwidthPoint struct {
	ServerID  int64  `json:"server_id"`
	BindingID int64  `json:"binding_id"`
	TS        int64  `json:"ts"`
	RxBps     int64  `json:"rx_bps"`
	TxBps     int64  `json:"tx_bps"`
	Source    string `json:"source"`
}

// AlertRule defines either a global default (ServerID == nil) or a per-server override.
type AlertRule struct {
	ID             int64  `json:"id"`
	ServerID       *int64 `json:"server_id"`
	RuleType       string `json:"rule_type"`
	Enabled        bool   `json:"enabled"`
	ParamsJSON     string `json:"params_json"`
	ChannelIDsJSON string `json:"channel_ids_json"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
}

// AlertState tracks the state machine state for (rule_id, server_id, sub_key).
type AlertState struct {
	RuleID         int64  `json:"rule_id"`
	ServerID       int64  `json:"server_id"`
	SubKey         string `json:"sub_key"`
	State          string `json:"state"`
	PendingSince   *int64 `json:"pending_since"`
	FiredAt        *int64 `json:"fired_at"`
	LastNotifiedAt *int64 `json:"last_notified_at"`
	ResolvedAt     *int64 `json:"resolved_at"`
}

// AlertEvent is an audit log entry for alert firing/recovery and notification delivery.
type AlertEvent struct {
	ID           int64  `json:"id"`
	ServerID     *int64 `json:"server_id"`
	RuleType     string `json:"rule_type"`
	Severity     string `json:"severity"`
	Status       string `json:"status"`
	Title        string `json:"title"`
	DetailJSON   string `json:"detail_json"`
	NotifyStatus string `json:"notify_status"`
	NotifyError  string `json:"notify_error"`
	ReadAt       *int64 `json:"read_at"`
	CreatedAt    int64  `json:"created_at"`
}

// NotificationChannel stores an encrypted notification channel configuration.
type NotificationChannel struct {
	ID        int64  `json:"id"`
	Type      string `json:"type"`
	Name      string `json:"name"`
	ConfigEnc string `json:"-"`
	Enabled   bool   `json:"enabled"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}
