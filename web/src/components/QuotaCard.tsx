import { AlertTriangle, ArrowDownUp, ArrowUpRight, CalendarClock, Gauge, Info } from 'lucide-react';
import type { ProviderBinding, TrafficQuotaSnapshot } from '../types/models';
import {
  DEFAULT_TIMEZONE,
  clampPct,
  formatBytes,
  formatCycleResetHint,
  formatTimestamp,
  getBillingDirectionInfo,
  getQuotaTone,
  getQuotaToneClasses,
  getResourceTypeLabel,
  isLocalQuotaDirection,
} from '../utils/format';

interface QuotaCardProps {
  quota?: TrafficQuotaSnapshot | null;
  binding?: ProviderBinding | null;
  timezone?: string;
  onConfigureLocalQuota?: () => void;
}

export function QuotaCard({
  quota,
  binding,
  timezone = DEFAULT_TIMEZONE,
  onConfigureLocalQuota,
}: QuotaCardProps) {
  const isCVMWithoutPackage =
    binding?.resource_type === 'tc_cvm' && (!quota || quota.total_bytes <= 0);

  if (isCVMWithoutPackage) {
    return (
      <div className="rounded-xl border border-slate-200 bg-white p-5 shadow-xs dark:border-slate-800 dark:bg-slate-900">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <div className="flex items-center gap-2">
              <Gauge className="h-5 w-5 text-sky-500" />
              <h2 className="text-base font-semibold text-slate-900 dark:text-slate-100">
                运营商流量配额
              </h2>
              <span className="inline-flex items-center rounded-full bg-sky-50 px-2.5 py-0.5 text-xs font-medium text-sky-700 ring-1 ring-inset ring-sky-600/20 dark:bg-sky-500/15 dark:text-sky-300 dark:ring-sky-400/30">
                {getResourceTypeLabel(binding.resource_type)}
              </span>
            </div>
            <p className="mt-1 text-sm text-slate-600 dark:text-slate-400">
              当前实例为无官方月流量包配额的计费模式，系统不会伪造官方流量包进度条。
            </p>
          </div>
          {binding.last_sync_at ? (
            <span className="text-xs text-slate-500 dark:text-slate-400 tabular-nums">
              同步于 {formatTimestamp(binding.last_sync_at, timezone)}
            </span>
          ) : null}
        </div>

        <div className="mt-4 grid gap-3 rounded-lg border border-slate-200/80 bg-slate-50/70 p-4 sm:grid-cols-2 dark:border-slate-800 dark:bg-slate-950/60">
          <div>
            <div className="text-xs text-slate-500 dark:text-slate-400">计费模式</div>
            <div className="mt-1 font-mono text-sm font-semibold text-slate-800 dark:text-slate-200">
              {binding.billing_mode || '按带宽 / 按量流量计费'}
            </div>
          </div>
          <div>
            <div className="text-xs text-slate-500 dark:text-slate-400">自定义月流量预算</div>
            <div className="mt-1 text-sm text-slate-700 dark:text-slate-300">
              {binding.custom_monthly_quota_bytes && binding.custom_monthly_quota_bytes > 0
                ? `${formatBytes(binding.custom_monthly_quota_bytes)}（等待下一次云监控积分同步）`
                : '未设置（可在「运营商账号」绑定管理中设置自定义月预算用于告警）'}
            </div>
          </div>
        </div>

        {binding.last_sync_status === 'error' && binding.last_sync_error ? (
          <SyncErrorBanner error={binding.last_sync_error} />
        ) : null}
      </div>
    );
  }

  if (!quota) {
    return (
      <div className="rounded-xl border border-dashed border-slate-300 bg-white/70 p-5 dark:border-slate-700 dark:bg-slate-900/50">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="flex items-start gap-3">
            <Info className="mt-0.5 h-5 w-5 shrink-0 text-slate-400" />
            <div>
              <h2 className="text-base font-semibold text-slate-900 dark:text-slate-100">
                尚未同步运营商官方流量配额
              </h2>
              <p className="mt-1 text-sm text-slate-500 dark:text-slate-400">
                {binding
                  ? '已绑定运营商实例，可点击右上角「立即同步」，或开启「本机网卡月流量统计」作为备用。'
                  : '当前服务器处于仅主机监控模式，可在「运营商账号」关联对应实例，或开启「本机网卡月流量统计」。'}
              </p>
            </div>
          </div>
          {onConfigureLocalQuota ? (
            <button
              type="button"
              onClick={onConfigureLocalQuota}
              className="inline-flex items-center gap-1.5 rounded-lg border border-teal-300 bg-teal-50 px-3 py-1.5 text-xs font-medium text-teal-800 hover:bg-teal-100 dark:border-teal-500/40 dark:bg-teal-500/15 dark:text-teal-200 dark:hover:bg-teal-500/25"
            >
              <Gauge className="h-3.5 w-3.5" />
              <span>配置本机月流量统计</span>
            </button>
          ) : null}
        </div>
        {binding?.last_sync_status === 'error' && binding.last_sync_error ? (
          <SyncErrorBanner error={binding.last_sync_error} />
        ) : null}
      </div>
    );
  }

  const pct = clampPct(quota.used_pct);
  const pctLabel = Number.isInteger(pct) ? `${pct}%` : `${pct.toFixed(1)}%`;
  const tone = getQuotaTone(pct);
  const toneClasses = getQuotaToneClasses(tone);
  const directionInfo = getBillingDirectionInfo(quota.billing_direction);
  const isLocal = isLocalQuotaDirection(quota.billing_direction);
  const resetHint = formatCycleResetHint(quota, timezone);
  const freeBytes =
    quota.free_bytes >= 0
      ? quota.free_bytes
      : Math.max(0, quota.total_bytes - quota.used_bytes);

  return (
    <div
      className={`rounded-xl border bg-white p-5 shadow-xs dark:bg-slate-900 ${toneClasses.border}`}
    >
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="space-y-1">
          <div className="flex flex-wrap items-center gap-2">
            <h2 className="text-base font-semibold text-slate-900 dark:text-slate-100">
              {isLocal ? '本机网卡月流量统计' : '运营商官方流量配额'}
            </h2>
            <span className="inline-flex items-center gap-1 rounded-full bg-slate-100 px-2.5 py-0.5 text-xs font-medium text-slate-700 ring-1 ring-inset ring-slate-500/20 dark:bg-slate-800 dark:text-slate-300 dark:ring-slate-600/40">
              {quota.billing_direction === 'both' || quota.billing_direction === 'local_both' ? (
                <ArrowDownUp className="h-3 w-3" />
              ) : (
                <ArrowUpRight className="h-3 w-3" />
              )}
              {directionInfo.label}
            </span>
            {isLocal ? (
              <span className="inline-flex items-center rounded-full bg-teal-50 px-2.5 py-0.5 text-xs font-medium text-teal-700 ring-1 ring-inset ring-teal-600/20 dark:bg-teal-500/15 dark:text-teal-300 dark:ring-teal-400/30">
                本机 Agent 统计
              </span>
            ) : binding ? (
              <span className="inline-flex items-center rounded-full bg-indigo-50 px-2.5 py-0.5 text-xs font-medium text-indigo-700 ring-1 ring-inset ring-indigo-600/20 dark:bg-indigo-500/15 dark:text-indigo-300 dark:ring-indigo-400/30">
                {getResourceTypeLabel(binding.resource_type)}
              </span>
            ) : null}
          </div>
          <p className="text-xs text-slate-500 dark:text-slate-400">
            {directionInfo.description}
          </p>
        </div>

        <div className="text-right">
          <div
            className={`text-3xl font-bold tracking-tight tabular-nums ${toneClasses.text}`}
          >
            {pctLabel}
          </div>
          <div className="text-xs text-slate-500 dark:text-slate-400 tabular-nums">
            快照时间：{formatTimestamp(quota.ts, timezone)}
          </div>
        </div>
      </div>

      {/* Progress Bar */}
      <div className="mt-4">
        <div className="h-3.5 w-full overflow-hidden rounded-full bg-slate-100 dark:bg-slate-800">
          <div
            data-testid="quota-progress-fill"
            data-tone={tone}
            className={`h-full rounded-full transition-all duration-500 ${toneClasses.bar}`}
            style={{ width: `${Math.min(100, Math.max(0, pct))}%` }}
          />
        </div>
      </div>

      {/* RackNerd-style concise summary line + structured stat pills */}
      <div className="mt-4 flex flex-wrap items-center justify-between gap-3">
        <div className="text-sm font-medium text-slate-800 dark:text-slate-200 tabular-nums">
          <span className="font-semibold">{formatBytes(quota.used_bytes)}</span>
          <span className="mx-1.5 text-slate-400">of</span>
          <span className="font-semibold">{formatBytes(quota.total_bytes)}</span>
          <span className="ml-1 text-slate-500 dark:text-slate-400">已用</span>
          <span className="mx-2 text-slate-300 dark:text-slate-700">/</span>
          <span className={`font-semibold ${toneClasses.text}`}>
            {formatBytes(freeBytes)}
          </span>
          <span className="ml-1 text-slate-500 dark:text-slate-400">剩余</span>
        </div>

        <div className="flex items-center gap-1.5 text-xs text-slate-500 dark:text-slate-400">
          <CalendarClock className="h-3.5 w-3.5 shrink-0 text-slate-400" />
          <span className="tabular-nums">{resetHint}</span>
        </div>
      </div>

      {binding?.last_sync_status === 'error' && binding.last_sync_error ? (
        <SyncErrorBanner error={binding.last_sync_error} />
      ) : null}
    </div>
  );
}

function SyncErrorBanner({ error }: { error: string }) {
  return (
    <div className="mt-4 flex items-start gap-2 rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-200">
      <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-amber-500" />
      <div>
        <span className="font-semibold">最近一次运营商 API 同步失败（已保留上次有效快照）：</span>
        <span className="break-all">{error}</span>
      </div>
    </div>
  );
}

export function CompactQuotaBar({
  quota,
  binding,
}: {
  quota?: TrafficQuotaSnapshot | null;
  binding?: ProviderBinding | null;
}) {
  if (!quota || quota.total_bytes <= 0) {
    if (binding?.resource_type === 'tc_cvm') {
      return (
        <div className="flex items-center justify-between text-xs text-slate-500 dark:text-slate-400">
          <span>流量计费</span>
          <span className="rounded bg-slate-100 px-1.5 py-0.5 font-mono text-[11px] dark:bg-slate-800">
            {binding.billing_mode || '无官方月流量包'}
          </span>
        </div>
      );
    }
    return (
      <div className="flex items-center justify-between text-xs text-slate-400 dark:text-slate-500">
        <span>官方流量配额</span>
        <span>未绑定运营商资源</span>
      </div>
    );
  }

  const pct = clampPct(quota.used_pct);
  const tone = getQuotaTone(pct);
  const toneClasses = getQuotaToneClasses(tone);
  const freeBytes =
    quota.free_bytes >= 0
      ? quota.free_bytes
      : Math.max(0, quota.total_bytes - quota.used_bytes);
  const dirInfo = getBillingDirectionInfo(quota.billing_direction);

  return (
    <div className="space-y-1.5">
      <div className="flex items-center justify-between gap-2 text-xs">
        <div className="flex items-center gap-1.5 text-slate-600 dark:text-slate-300">
          <span className="font-medium">
            {isLocalQuotaDirection(quota.billing_direction)
              ? '本机流量'
              : quota.billing_direction === 'outbound'
                ? '月流量包'
                : quota.billing_direction === 'outbound_estimated'
                  ? '月预算估算'
                  : '官方流量'}
          </span>
          <span className="rounded bg-slate-100 px-1.5 py-0.5 text-[10px] text-slate-500 dark:bg-slate-800 dark:text-slate-400">
            {dirInfo.shortLabel}
          </span>
        </div>
        <div className="tabular-nums">
          <span className={`font-semibold ${toneClasses.text}`}>
            {pct.toFixed(pct >= 10 ? 0 : 1)}%
          </span>
          <span className="ml-1.5 text-slate-500 dark:text-slate-400">
            {formatBytes(quota.used_bytes)} / {formatBytes(quota.total_bytes)} · 余{' '}
            {formatBytes(freeBytes)}
          </span>
        </div>
      </div>
      <div className="h-2 w-full overflow-hidden rounded-full bg-slate-100 dark:bg-slate-800">
        <div
          className={`h-full rounded-full transition-all duration-300 ${toneClasses.bar}`}
          style={{ width: `${Math.min(100, Math.max(0, pct))}%` }}
        />
      </div>
    </div>
  );
}
