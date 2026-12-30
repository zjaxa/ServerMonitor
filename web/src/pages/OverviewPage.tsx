import { useCallback, useEffect, useMemo, useState } from 'react';
import { Link } from 'react-router-dom';
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  Bell,
  ChevronRight,
  Gauge,
  Pencil,
  Plus,
  RefreshCw,
  Search,
  Server,
  Terminal,
  Trash2,
} from 'lucide-react';
import { api, liveStream } from '../api/client';
import { PageHeader } from '../components/Layout';
import { CompactQuotaBar } from '../components/QuotaCard';
import { InstallScriptModal, ServerFormModal } from '../components/ServerModal';
import { useApp } from '../contexts/AppContext';
import type { LiveUpdate, ServerSummary } from '../types/models';
import {
  formatRateCompact,
  formatRelativeTime,
  getAgentStatusInfo,
  getMetricCpuPct,
  getMetricDiskPct,
  getMetricMemPct,
  getMetricRxBps,
  getMetricTxBps,
  getProviderLabel,
} from '../utils/format';

function applyLiveUpdateToServer(server: ServerSummary, update: LiveUpdate): ServerSummary {
  if (server.id !== update.server_id) return server;
  const nextMetric =
    update.metric ??
    (typeof update.ts === 'number'
      ? {
          ts: update.ts,
          cpu_pct: update.cpu_pct,
          mem_used_bytes: update.mem_used_bytes,
          mem_total_bytes: update.mem_total_bytes,
          disk_used_bytes: update.disk_used_bytes,
          disk_total_bytes: update.disk_total_bytes,
          load1: update.load1,
          rx_bps: update.rx_bps,
          tx_bps: update.tx_bps,
          uptime_sec: update.uptime_sec,
        }
      : server.latest_metric);

  return {
    ...server,
    agent_status: update.agent_status ?? (nextMetric ? 'online' : server.agent_status),
    last_heartbeat_at:
      update.last_heartbeat_at ?? nextMetric?.ts ?? server.last_heartbeat_at,
    latest_metric: nextMetric,
    latest_quota: update.quota ?? server.latest_quota,
    active_alerts:
      typeof update.active_alerts === 'number' ? update.active_alerts : server.active_alerts,
  };
}

export function OverviewPage() {
  const { activeAlertCount, refreshActiveAlertCount } = useApp();
  const [servers, setServers] = useState<ServerSummary[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  const [providerFilter, setProviderFilter] = useState<string>('all');
  const [search, setSearch] = useState('');

  const [formOpen, setFormOpen] = useState(false);
  const [editingServer, setEditingServer] = useState<ServerSummary | null>(null);
  const [installModal, setInstallModal] = useState<{
    server: ServerSummary;
    token?: string;
    script?: string;
  } | null>(null);

  const loadServers = useCallback(async () => {
    setError('');
    try {
      const list = await api.servers.list();
      setServers(list);
    } catch (err) {
      setError(err instanceof Error ? err.message : '加载服务器列表失败');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadServers();
    const unsub = liveStream.subscribe((update) => {
      setServers((prev) => prev.map((s) => applyLiveUpdateToServer(s, update)));
      if (update.type === 'alert') {
        void refreshActiveAlertCount();
      }
    });
    return unsub;
  }, [loadServers, refreshActiveAlertCount]);

  const stats = useMemo(() => {
    const total = servers.length;
    const online = servers.filter((s) => s.agent_status === 'online').length;
    const offline = servers.filter((s) => s.agent_status === 'offline').length;
    const quotaHigh = servers.filter(
      (s) => s.latest_quota && s.latest_quota.total_bytes > 0 && s.latest_quota.used_pct >= 80
    ).length;
    return { total, online, offline, quotaHigh };
  }, [servers]);

  const filteredServers = useMemo(() => {
    const q = search.trim().toLowerCase();
    return servers.filter((server) => {
      const primaryProvider = server.bindings?.[0]?.provider_type ?? 'standalone';
      if (providerFilter !== 'all' && primaryProvider !== providerFilter) {
        return false;
      }
      if (!q) return true;
      const haystack = [
        server.name,
        server.display_ip,
        server.region,
        server.group_tag,
        server.notes,
        ...(server.bindings ?? []).map((b) => `${b.external_id} ${b.region}`),
      ]
        .join(' ')
        .toLowerCase();
      return haystack.includes(q);
    });
  }, [servers, providerFilter, search]);

  const handleDelete = async (server: ServerSummary) => {
    if (!window.confirm(`确认删除服务器「${server.name}」及其所有监控历史数据？此操作不可撤销。`)) {
      return;
    }
    try {
      await api.servers.delete(server.id);
      setServers((prev) => prev.filter((s) => s.id !== server.id));
    } catch (err) {
      setError(err instanceof Error ? err.message : '删除失败');
    }
  };

  return (
    <div>
      <PageHeader
        title="监控总览"
        subtitle="实时主机状态与 RackNerd / 腾讯云官方计费流量配额统一看板"
        actions={
          <>
            <button
              type="button"
              onClick={() => {
                setLoading(true);
                void loadServers();
                void refreshActiveAlertCount();
              }}
              className="inline-flex items-center gap-1.5 rounded-lg border border-slate-200 bg-white px-3 py-2 text-sm font-medium text-slate-700 hover:bg-slate-50 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200 dark:hover:bg-slate-800"
            >
              <RefreshCw className={`h-4 w-4 ${loading ? 'animate-spin' : ''}`} />
              <span>刷新</span>
            </button>
            <button
              type="button"
              onClick={() => {
                setEditingServer(null);
                setFormOpen(true);
              }}
              className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-3.5 py-2 text-sm font-medium text-white shadow-xs hover:bg-indigo-700"
            >
              <Plus className="h-4 w-4" />
              <span>添加服务器</span>
            </button>
          </>
        }
      />

      {/* Summary KPI Bar */}
      <div className="mb-6 grid gap-4 sm:grid-cols-3">
        <div className="rounded-xl border border-slate-200 bg-white p-4 shadow-xs dark:border-slate-800 dark:bg-slate-900">
          <div className="flex items-center justify-between">
            <span className="text-xs font-medium text-slate-500 dark:text-slate-400">
              在线服务器
            </span>
            <Server className="h-4 w-4 text-emerald-500" />
          </div>
          <div className="mt-2 flex items-baseline gap-2 tabular-nums">
            <span className="text-2xl font-bold text-slate-900 dark:text-white">
              {stats.online}
            </span>
            <span className="text-sm text-slate-400">/ {stats.total} 台</span>
            {stats.offline > 0 ? (
              <span className="ml-auto rounded-full bg-red-50 px-2 py-0.5 text-xs font-medium text-red-700 dark:bg-red-500/15 dark:text-red-300">
                {stats.offline} 台离线
              </span>
            ) : null}
          </div>
        </div>

        <div className="rounded-xl border border-slate-200 bg-white p-4 shadow-xs dark:border-slate-800 dark:bg-slate-900">
          <div className="flex items-center justify-between">
            <span className="text-xs font-medium text-slate-500 dark:text-slate-400">
              流量告警 (&gt;= 80%)
            </span>
            <Gauge
              className={`h-4 w-4 ${stats.quotaHigh > 0 ? 'text-amber-500' : 'text-slate-400'}`}
            />
          </div>
          <div className="mt-2 flex items-baseline gap-2 tabular-nums">
            <span
              className={`text-2xl font-bold ${
                stats.quotaHigh > 0
                  ? 'text-amber-600 dark:text-amber-400'
                  : 'text-slate-900 dark:text-white'
              }`}
            >
              {stats.quotaHigh}
            </span>
            <span className="text-sm text-slate-400">台高流量消耗</span>
          </div>
        </div>

        <Link
          to="/alerts"
          className="group rounded-xl border border-slate-200 bg-white p-4 shadow-xs transition-colors hover:border-indigo-300 dark:border-slate-800 dark:bg-slate-900 dark:hover:border-indigo-500/50"
        >
          <div className="flex items-center justify-between">
            <span className="text-xs font-medium text-slate-500 dark:text-slate-400">
              当前活跃告警
            </span>
            <Bell
              className={`h-4 w-4 ${
                activeAlertCount > 0 ? 'text-red-500' : 'text-slate-400'
              }`}
            />
          </div>
          <div className="mt-2 flex items-baseline justify-between tabular-nums">
            <div>
              <span
                className={`text-2xl font-bold ${
                  activeAlertCount > 0
                    ? 'text-red-600 dark:text-red-400'
                    : 'text-slate-900 dark:text-white'
                }`}
              >
                {activeAlertCount}
              </span>
              <span className="ml-2 text-sm text-slate-400">条未恢复</span>
            </div>
            <ChevronRight className="h-4 w-4 text-slate-400 transition-transform group-hover:translate-x-0.5" />
          </div>
        </Link>
      </div>

      {/* Filter & Search Bar */}
      <div className="mb-5 flex flex-wrap items-center gap-3">
        <select
          value={providerFilter}
          onChange={(e) => setProviderFilter(e.target.value)}
          aria-label="按运营商筛选"
          className="rounded-lg border border-slate-200 bg-white px-3 py-2 text-sm text-slate-700 outline-none focus:border-indigo-500 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200"
        >
          <option value="all">全部运营商</option>
          <option value="racknerd_solusvm">RackNerd</option>
          <option value="tencent_cloud">腾讯云 (Lighthouse / CVM)</option>
          <option value="standalone">仅 Agent 独立主机</option>
        </select>

        <div className="relative min-w-56 flex-1 sm:max-w-sm">
          <Search className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-slate-400" />
          <input
            type="text"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="搜索名称 / IP / 地域 / 标签..."
            className="w-full rounded-lg border border-slate-200 bg-white py-2 pl-9 pr-3 text-sm text-slate-900 outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20 dark:border-slate-700 dark:bg-slate-900 dark:text-white"
          />
        </div>
      </div>

      {error ? (
        <div className="mb-4 rounded-xl border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-700 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300">
          {error}
        </div>
      ) : null}

      {/* Server Cards List */}
      {loading && servers.length === 0 ? (
        <div className="grid gap-4">
          {[1, 2, 3].map((n) => (
            <div
              key={n}
              className="h-36 animate-pulse rounded-xl border border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900"
            />
          ))}
        </div>
      ) : filteredServers.length === 0 ? (
        <div className="rounded-2xl border border-dashed border-slate-300 bg-white/70 px-6 py-14 text-center dark:border-slate-700 dark:bg-slate-900/50">
          <Server className="mx-auto h-10 w-10 text-slate-300 dark:text-slate-600" />
          <h3 className="mt-3 text-base font-semibold text-slate-900 dark:text-white">
            {servers.length === 0 ? '尚未添加任何服务器' : '没有匹配的服务器'}
          </h3>
          <p className="mt-1 text-sm text-slate-500 dark:text-slate-400">
            {servers.length === 0
              ? '点击「添加服务器」创建逻辑主机并部署轻量 Agent，或前往「运营商账号」自动发现腾讯云实例。'
              : '请尝试清空搜索关键字或切换运营商筛选条件。'}
          </p>
        </div>
      ) : (
        <div className="grid gap-4">
          {filteredServers.map((server) => {
            const status = getAgentStatusInfo(server.agent_status);
            const primaryBinding = server.bindings?.[0] ?? null;
            const providerLabel = getProviderLabel(primaryBinding?.provider_type);
            const hasSyncError = (server.bindings ?? []).some(
              (b) => b.last_sync_status === 'error'
            );
            const m = server.latest_metric;
            const cpu = getMetricCpuPct(m);
            const mem = getMetricMemPct(m);
            const disk = getMetricDiskPct(m);

            return (
              <div
                key={server.id}
                className="rounded-xl border border-slate-200 bg-white p-5 shadow-xs transition-all hover:border-indigo-300/80 dark:border-slate-800 dark:bg-slate-900 dark:hover:border-indigo-500/40"
              >
                <div className="flex flex-wrap items-start justify-between gap-4">
                  {/* Left Identity */}
                  <div className="min-w-0 flex-1 space-y-1.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <span
                        className={`h-2.5 w-2.5 shrink-0 rounded-full ${status.dotClass}`}
                        title={status.label}
                      />
                      <Link
                        to={`/servers/${server.id}`}
                        className="truncate text-base font-semibold text-slate-900 hover:text-indigo-600 dark:text-white dark:hover:text-indigo-400"
                      >
                        {server.name}
                      </Link>
                      <span
                        className={`inline-flex items-center rounded-full px-2 py-0.5 text-[11px] font-medium ring-1 ring-inset ${status.badgeClass}`}
                      >
                        {status.label}
                      </span>
                      <span className="inline-flex items-center rounded-full bg-slate-100 px-2 py-0.5 text-[11px] font-medium text-slate-600 dark:bg-slate-800 dark:text-slate-300">
                        {providerLabel}
                        {server.region ? ` · ${server.region}` : ''}
                      </span>
                      {server.group_tag ? (
                        <span className="inline-flex items-center rounded-full bg-indigo-50 px-2 py-0.5 text-[11px] font-medium text-indigo-700 dark:bg-indigo-500/15 dark:text-indigo-300">
                          {server.group_tag}
                        </span>
                      ) : null}
                      {server.active_alerts && server.active_alerts > 0 ? (
                        <Link
                          to={`/servers/${server.id}`}
                          className="inline-flex items-center gap-1 rounded-full bg-red-50 px-2 py-0.5 text-[11px] font-semibold text-red-700 ring-1 ring-inset ring-red-600/20 dark:bg-red-500/15 dark:text-red-300 dark:ring-red-400/30"
                        >
                          <Bell className="h-3 w-3" />
                          {server.active_alerts} 条告警
                        </Link>
                      ) : null}
                      {hasSyncError ? (
                        <span
                          title="运营商 API 最近一次同步失败"
                          className="inline-flex items-center gap-1 rounded-full bg-amber-50 px-2 py-0.5 text-[11px] font-medium text-amber-700 dark:bg-amber-500/15 dark:text-amber-300"
                        >
                          <AlertTriangle className="h-3 w-3" />
                          同步异常
                        </span>
                      ) : null}
                    </div>

                    <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-slate-500 dark:text-slate-400 tabular-nums">
                      <span className="font-mono">
                        {server.display_ip || '未填写 IP'}
                      </span>
                      {m ? (
                        <span className="inline-flex items-center gap-2">
                          <span className="inline-flex items-center gap-0.5 text-emerald-600 dark:text-emerald-400">
                            <ArrowDown className="h-3 w-3" />
                            {formatRateCompact(getMetricRxBps(m))}
                          </span>
                          <span className="text-slate-300 dark:text-slate-700">/</span>
                          <span className="inline-flex items-center gap-0.5 text-sky-600 dark:text-sky-400">
                            <ArrowUp className="h-3 w-3" />
                            {formatRateCompact(getMetricTxBps(m))} Mbps
                          </span>
                        </span>
                      ) : (
                        <span>暂无实时网速</span>
                      )}
                      {server.last_heartbeat_at ? (
                        <span>心跳：{formatRelativeTime(server.last_heartbeat_at)}</span>
                      ) : null}
                    </div>
                  </div>

                  {/* Right Resource Bars + Actions */}
                  <div className="flex flex-wrap items-center gap-4">
                    <div className="grid grid-cols-3 gap-3">
                      <MiniMetricBar label="CPU" value={m ? cpu : null} color="bg-sky-500" />
                      <MiniMetricBar label="RAM" value={m ? mem : null} color="bg-emerald-500" />
                      <MiniMetricBar label="Disk" value={m ? disk : null} color="bg-amber-500" />
                    </div>

                    <div className="flex items-center gap-1 border-l border-slate-200 pl-3 dark:border-slate-800">
                      <button
                        type="button"
                        title="部署 Agent 安装命令"
                        onClick={() => setInstallModal({ server })}
                        className="rounded-lg p-1.5 text-slate-500 hover:bg-slate-100 hover:text-indigo-600 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-indigo-400"
                      >
                        <Terminal className="h-4 w-4" />
                      </button>
                      <button
                        type="button"
                        title="编辑服务器"
                        onClick={() => {
                          setEditingServer(server);
                          setFormOpen(true);
                        }}
                        className="rounded-lg p-1.5 text-slate-500 hover:bg-slate-100 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-white"
                      >
                        <Pencil className="h-4 w-4" />
                      </button>
                      <button
                        type="button"
                        title="删除服务器"
                        onClick={() => void handleDelete(server)}
                        className="rounded-lg p-1.5 text-slate-500 hover:bg-red-50 hover:text-red-600 dark:text-slate-400 dark:hover:bg-red-500/15 dark:hover:text-red-400"
                      >
                        <Trash2 className="h-4 w-4" />
                      </button>
                      <Link
                        to={`/servers/${server.id}`}
                        className="ml-1 inline-flex items-center gap-0.5 rounded-lg bg-slate-100 px-2.5 py-1.5 text-xs font-medium text-slate-700 hover:bg-indigo-600 hover:text-white dark:bg-slate-800 dark:text-slate-200 dark:hover:bg-indigo-600"
                      >
                        <span>详情</span>
                        <ChevronRight className="h-3.5 w-3.5" />
                      </Link>
                    </div>
                  </div>
                </div>

                {/* Official Quota Progress Bar */}
                <div className="mt-4 border-t border-slate-100 pt-3 dark:border-slate-800/80">
                  <CompactQuotaBar quota={server.latest_quota} binding={primaryBinding} />
                </div>
              </div>
            );
          })}
        </div>
      )}

      <ServerFormModal
        open={formOpen}
        initial={editingServer}
        onClose={() => setFormOpen(false)}
        onSaved={(saved, newToken, newScript) => {
          setFormOpen(false);
          void loadServers();
          if (newToken) {
            setInstallModal({ server: saved, token: newToken, script: newScript });
          }
        }}
      />

      <InstallScriptModal
        open={Boolean(installModal)}
        server={installModal?.server ?? null}
        initialToken={installModal?.token}
        initialScript={installModal?.script}
        onClose={() => setInstallModal(null)}
      />
    </div>
  );
}

function MiniMetricBar({
  label,
  value,
  color,
}: {
  label: string;
  value: number | null;
  color: string;
}) {
  return (
    <div className="w-20">
      <div className="flex items-center justify-between text-[11px] tabular-nums">
        <span className="text-slate-500 dark:text-slate-400">{label}</span>
        <span className="font-semibold text-slate-800 dark:text-slate-200">
          {value == null ? '—' : `${value.toFixed(0)}%`}
        </span>
      </div>
      <div className="mt-1 h-1.5 w-full overflow-hidden rounded-full bg-slate-100 dark:bg-slate-800">
        <div
          className={`h-full rounded-full ${value != null && value >= 90 ? 'bg-red-500' : color}`}
          style={{ width: `${value == null ? 0 : Math.min(100, Math.max(0, value))}%` }}
        />
      </div>
    </div>
  );
}
