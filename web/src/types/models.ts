export interface AuthStatus {
  needs_setup: boolean;
  authenticated: boolean;
  username?: string;
}

export type AgentStatus = 'never_connected' | 'online' | 'offline';

export interface ServerMeta {
  os?: string;
  kernel?: string;
  arch?: string;
  cpu_cores?: number;
  mem_total_bytes?: number;
  disk_total_bytes?: number;
  nic?: string;
}

export interface AgentMetricPoint {
  ts: number;
  // Raw metric fields
  cpu_pct?: number;
  mem_used_bytes?: number;
  mem_total_bytes?: number;
  disk_used_bytes?: number;
  disk_total_bytes?: number;
  load1?: number;
  rx_bps?: number;
  tx_bps?: number;
  uptime_sec?: number;
  // Rollup metric fields
  granularity?: '1m' | '5m' | '1h';
  cpu_avg?: number;
  cpu_max?: number;
  mem_pct_avg?: number;
  disk_pct_avg?: number;
  rx_bps_avg?: number;
  rx_bps_max?: number;
  tx_bps_avg?: number;
  tx_bps_max?: number;
}

export type BillingDirection =
  | 'both'
  | 'outbound'
  | 'outbound_estimated'
  | 'local_both'
  | 'local_outbound'
  | 'local_inbound';

export type LocalBillingDirection = 'both' | 'outbound' | 'inbound';

export interface LocalTrafficQuota {
  server_id: number;
  enabled: boolean;
  monthly_limit_bytes: number;
  billing_direction: LocalBillingDirection;
  reset_day: number;
  baseline_used_bytes: number;
  baseline_cycle_key?: string;
  cycle_key?: string;
  cycle_start_at?: number;
  cycle_end_at?: number;
  accumulated_bytes?: number;
  last_sample_ts?: number;
  updated_at?: number;
}

export interface TrafficQuotaSnapshot {
  id?: number;
  server_id?: number;
  binding_id?: number;
  ts: number;
  total_bytes: number;
  used_bytes: number;
  free_bytes: number;
  used_pct: number;
  billing_direction: BillingDirection;
  cycle_start_at?: number | null;
  cycle_end_at?: number | null;
  cycle_key?: string;
}

export interface ProviderBandwidthPoint {
  ts: number;
  rx_bps: number;
  tx_bps: number;
  source: string;
}

export type ProviderType = 'racknerd_solusvm' | 'tencent_cloud';
export type ResourceType = 'solusvm_vps' | 'tc_lighthouse' | 'tc_cvm';

export interface ProviderAccount {
  id: number;
  provider_type: ProviderType;
  name: string;
  enabled: boolean;
  credentials?: Record<string, string>;
  config?: {
    panel_url?: string;
    regions?: string[];
    [key: string]: unknown;
  };
  created_at?: number;
  updated_at?: number;
}

export interface DiscoveredResource {
  resource_type: ResourceType;
  external_id: string;
  name: string;
  region: string;
  public_ip: string;
  billing_mode: string;
  max_bandwidth_mbps: number;
}

export interface ProviderBinding {
  id: number;
  server_id: number;
  account_id: number;
  provider_type?: ProviderType;
  account_name?: string;
  resource_type: ResourceType;
  external_id: string;
  region: string;
  billing_mode: string;
  custom_monthly_quota_bytes?: number | null;
  poll_interval_sec: number;
  last_sync_at?: number | null;
  last_sync_status?: 'ok' | 'error' | '';
  last_sync_error?: string;
}

export interface ServerSummary {
  id: number;
  name: string;
  group_tag: string;
  display_ip: string;
  region: string;
  notes: string;
  agent_status: AgentStatus;
  last_heartbeat_at?: number | null;
  meta?: ServerMeta | null;
  latest_metric?: AgentMetricPoint | null;
  latest_quota?: TrafficQuotaSnapshot | null;
  local_quota?: LocalTrafficQuota | null;
  bindings?: ProviderBinding[];
  active_alerts?: number;
  created_at?: number;
  updated_at?: number;
}

export interface CreateServerPayload {
  name: string;
  group_tag: string;
  display_ip: string;
  region: string;
  notes: string;
}

export interface CreateServerResponse {
  server: ServerSummary;
  agent_token: string;
  install_script?: string;
}

export interface InstallScriptResponse {
  script: string;
  command?: string;
  server_url?: string;
}

export interface ServerMetricsResponse {
  server_id: number;
  from: number;
  to: number;
  resolution: 'raw' | '1m' | '5m' | '1h';
  agent_metrics: AgentMetricPoint[];
  quota_snapshots: TrafficQuotaSnapshot[];
  provider_bandwidth: ProviderBandwidthPoint[];
}

export type AlertRuleType =
  | 'offline'
  | 'traffic_quota'
  | 'bandwidth_spike'
  | 'provider_sync_error';

export interface OfflineRuleParams {
  grace_sec: number;
  recovery_sec: number;
}

export interface TrafficQuotaRuleParams {
  tiers: number[];
}

export interface BandwidthSpikeRuleParams {
  direction: 'total' | 'outbound' | 'inbound';
  static_enabled: boolean;
  static_threshold_mbps: number;
  baseline_enabled: boolean;
  baseline_multiplier: number;
  min_floor_mbps: number;
  sustained_sec: number;
  cooldown_sec: number;
  recovery_sec: number;
}

export interface ProviderSyncErrorRuleParams {
  continuous_error_sec: number;
}

export type AlertRuleParams =
  | OfflineRuleParams
  | TrafficQuotaRuleParams
  | BandwidthSpikeRuleParams
  | ProviderSyncErrorRuleParams
  | Record<string, unknown>;

export interface AlertRule {
  id: number;
  server_id: number | null;
  rule_type: AlertRuleType;
  enabled: boolean;
  params: AlertRuleParams;
  channel_ids: number[];
  created_at?: number;
  updated_at?: number;
}

export type AlertSeverity = 'info' | 'warning' | 'critical' | 'emergency';

export interface AlertEvent {
  id: number;
  server_id: number;
  server_name?: string;
  rule_type: AlertRuleType;
  severity: AlertSeverity;
  status: 'firing' | 'resolved';
  title: string;
  detail?: Record<string, unknown>;
  notify_status: string;
  notify_error?: string;
  read_at?: number | null;
  is_read?: boolean;
  created_at: number;
}

export type ChannelType =
  | 'email'
  | 'telegram'
  | 'wecom'
  | 'feishu'
  | 'dingtalk'
  | 'webhook';

export interface ChannelTypeMeta {
  type: ChannelType;
  display_name: string;
  implemented: boolean;
  description: string;
}

export interface EmailChannelConfig {
  host: string;
  port: number;
  encryption: 'starttls' | 'tls' | 'none';
  username: string;
  password?: string;
  from_address: string;
  from_name: string;
  to_addresses: string[];
}

export interface NotificationChannel {
  id: number;
  type: ChannelType;
  name: string;
  enabled: boolean;
  config: EmailChannelConfig & Record<string, unknown>;
  created_at?: number;
  updated_at?: number;
}

export interface SystemSettings {
  timezone: string;
  external_url: string;
  [key: string]: string;
}

export interface LiveUpdate {
  type?: string;
  server_id: number;
  agent_status?: AgentStatus;
  last_heartbeat_at?: number;
  metric?: AgentMetricPoint;
  quota?: TrafficQuotaSnapshot;
  active_alerts?: number;
  // Flat metric fallback fields
  ts?: number;
  cpu_pct?: number;
  mem_used_bytes?: number;
  mem_total_bytes?: number;
  disk_used_bytes?: number;
  disk_total_bytes?: number;
  load1?: number;
  rx_bps?: number;
  tx_bps?: number;
  uptime_sec?: number;
}
