import type {
  AgentMetricPoint,
  AgentStatus,
  AlertRuleType,
  AlertSeverity,
  BillingDirection,
  ProviderType,
  ResourceType,
  TrafficQuotaSnapshot,
} from '../types/models';

export type QuotaTone = 'emerald' | 'amber' | 'red';

export const DEFAULT_TIMEZONE = 'Asia/Shanghai';

export function formatBytes(bytes: number | null | undefined): string {
  if (bytes == null || !Number.isFinite(bytes) || bytes <= 0) {
    return '0 B';
  }
  const KB = 1024;
  const MB = KB * 1024;
  const GB = MB * 1024;
  const TB = GB * 1024;

  if (bytes < KB) {
    return `${Math.round(bytes)} B`;
  }
  if (bytes < MB) {
    return `${(bytes / KB).toFixed(1)} KB`;
  }
  if (bytes < GB) {
    return `${(bytes / MB).toFixed(1)} MB`;
  }
  if (bytes < TB) {
    return `${(bytes / GB).toFixed(1)} GB`;
  }
  return `${(bytes / TB).toFixed(2)} TB`;
}

export function bpsToMbps(bps: number | null | undefined): number {
  if (bps == null || !Number.isFinite(bps) || bps <= 0) {
    return 0;
  }
  return bps / 1_000_000;
}

export function formatRateMbps(bps: number | null | undefined, digits = 2): string {
  return `${bpsToMbps(bps).toFixed(digits)} Mbps`;
}

export function formatRateCompact(bps: number | null | undefined): string {
  const mbps = bpsToMbps(bps);
  if (mbps >= 100) return `${mbps.toFixed(0)}`;
  if (mbps >= 10) return `${mbps.toFixed(1)}`;
  return `${mbps.toFixed(2)}`;
}

export function getQuotaTone(usedPct: number): QuotaTone {
  if (usedPct >= 85) return 'red';
  if (usedPct >= 70) return 'amber';
  return 'emerald';
}

export function getQuotaToneClasses(tone: QuotaTone): {
  bar: string;
  text: string;
  badge: string;
  border: string;
} {
  switch (tone) {
    case 'red':
      return {
        bar: 'bg-red-500 dark:bg-red-500',
        text: 'text-red-600 dark:text-red-400',
        badge:
          'bg-red-50 text-red-700 ring-red-600/20 dark:bg-red-500/15 dark:text-red-300 dark:ring-red-400/30',
        border: 'border-red-200 dark:border-red-500/30',
      };
    case 'amber':
      return {
        bar: 'bg-amber-500 dark:bg-amber-400',
        text: 'text-amber-600 dark:text-amber-400',
        badge:
          'bg-amber-50 text-amber-700 ring-amber-600/20 dark:bg-amber-500/15 dark:text-amber-300 dark:ring-amber-400/30',
        border: 'border-amber-200 dark:border-amber-500/30',
      };
    default:
      return {
        bar: 'bg-emerald-500 dark:bg-emerald-400',
        text: 'text-emerald-600 dark:text-emerald-400',
        badge:
          'bg-emerald-50 text-emerald-700 ring-emerald-600/20 dark:bg-emerald-500/15 dark:text-emerald-300 dark:ring-emerald-400/30',
        border: 'border-emerald-200 dark:border-emerald-500/30',
      };
  }
}

export function isLocalQuotaDirection(direction?: BillingDirection | string): boolean {
  return typeof direction === 'string' && direction.startsWith('local_');
}

export function getBillingDirectionInfo(direction?: BillingDirection | string): {
  label: string;
  shortLabel: string;
  description: string;
} {
  switch (direction) {
    case 'both':
      return {
        label: '双向计费 (RX+TX)',
        shortLabel: '双向',
        description: '入站与出站公网流量均计入月度配额',
      };
    case 'outbound':
      return {
        label: '仅计出流量 (TX)',
        shortLabel: '出流量',
        description: '仅公网出站流量计入月流量包',
      };
    case 'outbound_estimated':
      return {
        label: '出流量估算 (自定义月预算)',
        shortLabel: '预算估算',
        description: '基于云监控出站带宽积分估算当月流量，对照自定义月预算告警',
      };
    case 'local_both':
      return {
        label: '本机网卡双向 (RX+TX)',
        shortLabel: '本机双向',
        description: '由本机 Agent 实时网卡双向速率累计（官方接口可用时将自动优先切换为官方统计）',
      };
    case 'local_outbound':
      return {
        label: '本机网卡出流量 (TX)',
        shortLabel: '本机出流',
        description: '由本机 Agent 实时网卡出站速率累计（官方接口可用时将自动优先切换为官方统计）',
      };
    case 'local_inbound':
      return {
        label: '本机网卡入流量 (RX)',
        shortLabel: '本机入流',
        description: '由本机 Agent 实时网卡入站速率累计（官方接口可用时将自动优先切换为官方统计）',
      };
    default:
      return {
        label: '运营商官方统计',
        shortLabel: '官方',
        description: '以运营商 API 返回的流量配额口径为准',
      };
  }
}

export function formatTimestamp(
  ts: number | null | undefined,
  timezone: string = DEFAULT_TIMEZONE
): string {
  if (ts == null || !Number.isFinite(ts) || ts <= 0) {
    return '从未';
  }
  const ms = ts > 1e12 ? ts : ts * 1000;
  const date = new Date(ms);
  const tz = timezone || DEFAULT_TIMEZONE;
  try {
    const parts = new Intl.DateTimeFormat('en-US', {
      timeZone: tz,
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hourCycle: 'h23',
    }).formatToParts(date);

    const lookup = Object.fromEntries(parts.map((p) => [p.type, p.value]));
    return `${lookup.year}-${lookup.month}-${lookup.day} ${lookup.hour}:${lookup.minute}:${lookup.second}`;
  } catch {
    return date.toISOString().replace('T', ' ').slice(0, 19);
  }
}

export function formatChartTime(
  ts: number,
  timezone: string = DEFAULT_TIMEZONE,
  includeDate = false
): string {
  const full = formatTimestamp(ts, timezone);
  if (full === '从未') return '';
  return includeDate ? full.slice(5, 16) : full.slice(11, 16);
}

export function formatRelativeTime(ts: number | null | undefined, nowSec?: number): string {
  if (ts == null || !Number.isFinite(ts) || ts <= 0) return '从未';
  const sec = ts > 1e12 ? Math.floor(ts / 1000) : Math.floor(ts);
  const now = nowSec ?? Math.floor(Date.now() / 1000);
  const diff = Math.max(0, now - sec);
  if (diff < 60) return `${diff} 秒前`;
  if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`;
  if (diff < 86400) return `${Math.floor(diff / 3600)} 小时前`;
  return `${Math.floor(diff / 86400)} 天前`;
}

export function formatUptime(seconds: number | null | undefined): string {
  if (seconds == null || !Number.isFinite(seconds) || seconds <= 0) {
    return '—';
  }
  const s = Math.floor(seconds);
  const days = Math.floor(s / 86400);
  const hours = Math.floor((s % 86400) / 3600);
  const mins = Math.floor((s % 3600) / 60);
  if (days > 0) return `${days} 天 ${hours} 小时 ${mins} 分`;
  if (hours > 0) return `${hours} 小时 ${mins} 分`;
  if (mins > 0) return `${mins} 分`;
  return `${s} 秒`;
}

export function formatCycleResetHint(
  quota: TrafficQuotaSnapshot | null | undefined,
  timezone: string = DEFAULT_TIMEZONE,
  nowSec?: number
): string {
  if (!quota) return '';
  if (quota.cycle_end_at && quota.cycle_end_at > 0) {
    const endSec = quota.cycle_end_at > 1e12 ? Math.floor(quota.cycle_end_at / 1000) : quota.cycle_end_at;
    const now = nowSec ?? Math.floor(Date.now() / 1000);
    const remainSec = Math.max(0, endSec - now);
    const remainDays = Math.ceil(remainSec / 86400);
    const endStr = formatTimestamp(endSec, timezone);
    return `距周期重置约 ${remainDays} 天（重置时间：${endStr}）`;
  }
  if (quota.billing_direction === 'outbound_estimated') {
    return '按自然月累计估算，月初自动归零';
  }
  return '周期重置由系统自动检测（用量回落 >20% 且 >100MB 时开启新周期）';
}

export function getMetricCpuPct(m: AgentMetricPoint | null | undefined): number {
  if (!m) return 0;
  return clampPct(m.cpu_pct ?? m.cpu_avg ?? 0);
}

export function getMetricMemPct(m: AgentMetricPoint | null | undefined): number {
  if (!m) return 0;
  if (m.mem_pct_avg != null) return clampPct(m.mem_pct_avg);
  if (m.mem_total_bytes && m.mem_total_bytes > 0 && m.mem_used_bytes != null) {
    return clampPct((m.mem_used_bytes / m.mem_total_bytes) * 100);
  }
  return 0;
}

export function getMetricDiskPct(m: AgentMetricPoint | null | undefined): number {
  if (!m) return 0;
  if (m.disk_pct_avg != null) return clampPct(m.disk_pct_avg);
  if (m.disk_total_bytes && m.disk_total_bytes > 0 && m.disk_used_bytes != null) {
    return clampPct((m.disk_used_bytes / m.disk_total_bytes) * 100);
  }
  return 0;
}

export function getMetricRxBps(m: AgentMetricPoint | null | undefined): number {
  if (!m) return 0;
  return m.rx_bps ?? m.rx_bps_avg ?? 0;
}

export function getMetricTxBps(m: AgentMetricPoint | null | undefined): number {
  if (!m) return 0;
  return m.tx_bps ?? m.tx_bps_avg ?? 0;
}

export function clampPct(v: number): number {
  if (!Number.isFinite(v)) return 0;
  return Math.max(0, Math.min(100, v));
}

export function isMaskedOrEmptySecret(val: string | undefined | null): boolean {
  const s = (val ?? '').trim();
  if (!s) return true;
  if (/^\*+$/.test(s)) return true;
  if (/\*{4,}/.test(s)) return true;
  return false;
}

export function preserveSecretValue(inputValue: string, originalMasked?: string): string {
  const trimmed = inputValue.trim();
  if (isMaskedOrEmptySecret(trimmed)) {
    return '';
  }
  if (originalMasked && trimmed === originalMasked.trim()) {
    return '';
  }
  return trimmed;
}

export function getProviderLabel(providerType?: ProviderType | string): string {
  switch (providerType) {
    case 'racknerd_solusvm':
      return 'RackNerd';
    case 'tencent_cloud':
      return '腾讯云';
    default:
      return '独立主机';
  }
}

export function getResourceTypeLabel(resourceType?: ResourceType | string): string {
  switch (resourceType) {
    case 'solusvm_vps':
      return 'RackNerd SolusVM VPS';
    case 'tc_lighthouse':
      return '腾讯云 轻量应用服务器';
    case 'tc_cvm':
      return '腾讯云 CVM 云服务器';
    default:
      return resourceType || '未知资源';
  }
}

export function getAgentStatusInfo(status?: AgentStatus | string): {
  label: string;
  dotClass: string;
  badgeClass: string;
} {
  switch (status) {
    case 'online':
      return {
        label: '在线',
        dotClass: 'bg-emerald-500',
        badgeClass:
          'bg-emerald-50 text-emerald-700 ring-emerald-600/20 dark:bg-emerald-500/15 dark:text-emerald-300 dark:ring-emerald-400/30',
      };
    case 'offline':
      return {
        label: '离线',
        dotClass: 'bg-red-500',
        badgeClass:
          'bg-red-50 text-red-700 ring-red-600/20 dark:bg-red-500/15 dark:text-red-300 dark:ring-red-400/30',
      };
    default:
      return {
        label: '未接入 Agent',
        dotClass: 'bg-slate-400',
        badgeClass:
          'bg-slate-100 text-slate-600 ring-slate-500/20 dark:bg-slate-700/60 dark:text-slate-300 dark:ring-slate-500/30',
      };
  }
}

export function getRuleTypeLabel(ruleType: AlertRuleType | string): string {
  switch (ruleType) {
    case 'offline':
      return '服务器离线';
    case 'traffic_quota':
      return '流量配额预警';
    case 'bandwidth_spike':
      return '带宽异常飙升';
    case 'provider_sync_error':
      return '运营商同步异常';
    default:
      return ruleType;
  }
}

export function getSeverityInfo(severity: AlertSeverity | string): {
  label: string;
  badgeClass: string;
} {
  switch (severity) {
    case 'emergency':
      return {
        label: '紧急',
        badgeClass:
          'bg-rose-100 text-rose-800 ring-rose-600/30 dark:bg-rose-500/20 dark:text-rose-300 dark:ring-rose-400/30',
      };
    case 'critical':
      return {
        label: '严重',
        badgeClass:
          'bg-red-50 text-red-700 ring-red-600/20 dark:bg-red-500/15 dark:text-red-300 dark:ring-red-400/30',
      };
    case 'warning':
      return {
        label: '警告',
        badgeClass:
          'bg-amber-50 text-amber-700 ring-amber-600/20 dark:bg-amber-500/15 dark:text-amber-300 dark:ring-amber-400/30',
      };
    default:
      return {
        label: '提示',
        badgeClass:
          'bg-sky-50 text-sky-700 ring-sky-600/20 dark:bg-sky-500/15 dark:text-sky-300 dark:ring-sky-400/30',
      };
  }
}
