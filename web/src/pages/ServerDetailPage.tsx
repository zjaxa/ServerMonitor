import { useCallback, useEffect, useMemo, useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import {
  ArrowLeft,
  Bell,
  Check,
  CheckCheck,
  Clock,
  Cpu,
  Gauge,
  HardDrive,
  Pencil,
  Plus,
  RefreshCw,
  Terminal,
  Trash2,
} from 'lucide-react';
import { api, liveStream } from '../api/client';
import { LocalQuotaModal } from '../components/LocalQuotaModal';
import { MetricCharts } from '../components/MetricCharts';
import { QuotaCard } from '../components/QuotaCard';
import { formatRuleParamsSummary, RuleEditorModal } from '../components/RuleEditorModal';
import { InstallScriptModal, ServerFormModal } from '../components/ServerModal';
import { useApp } from '../contexts/AppContext';
import type {
  AlertEvent,
  AlertRule,
  NotificationChannel,
  ServerMetricsResponse,
  ServerSummary,
} from '../types/models';
import {
  formatBytes,
  formatTimestamp,
  formatUptime,
  getAgentStatusInfo,
  getProviderLabel,
  getRuleTypeLabel,
  getSeverityInfo,
} from '../utils/format';

type RangeKey = '1h' | '6h' | '1d' | '7d' | '30d' | 'custom';

const RANGE_OPTIONS: Array<{ key: RangeKey; label: string; seconds?: number }> = [
  { key: '1h', label: '1 小时', seconds: 3600 },
  { key: '6h', label: '6 小时', seconds: 6 * 3600 },
  { key: '1d', label: '1 天', seconds: 86400 },
  { key: '7d', label: '7 天', seconds: 7 * 86400 },
  { key: '30d', label: '30 天', seconds: 30 * 86400 },
  { key: 'custom', label: '自定义' },
];

function toDatetimeLocalValue(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(
    date.getHours()
  )}:${pad(date.getMinutes())}`;
}

export function ServerDetailPage() {
  const { id } = useParams<{ id: string }>();
  const serverId = Number(id);
  const { theme, settings, refreshActiveAlertCount } = useApp();

  const [server, setServer] = useState<ServerSummary | null>(null);
  const [metrics, setMetrics] = useState<ServerMetricsResponse | null>(null);
  const [loadingServer, setLoadingServer] = useState(true);
  const [loadingMetrics, setLoadingMetrics] = useState(true);
  const [syncing, setSyncing] = useState(false);
  const [notice, setNotice] = useState('');
  const [error, setError] = useState('');

  const [activeTab, setActiveTab] = useState<'charts' | 'alerts'>('charts');
  const [rangeKey, setRangeKey] = useState<RangeKey>('6h');
  const [customFrom, setCustomFrom] = useState(() =>
    toDatetimeLocalValue(new Date(Date.now() - 24 * 3600 * 1000))
  );
  const [customTo, setCustomTo] = useState(() => toDatetimeLocalValue(new Date()));

  const [installOpen, setInstallOpen] = useState(false);
  const [editOpen, setEditOpen] = useState(false);
  const [localQuotaOpen, setLocalQuotaOpen] = useState(false);

  // Server alerts tab data
  const [rules, setRules] = useState<AlertRule[]>([]);
  const [events, setEvents] = useState<AlertEvent[]>([]);
  const [channels, setChannels] = useState<NotificationChannel[]>([]);
  const [ruleModalOpen, setRuleModalOpen] = useState(false);
  const [editingRule, setEditingRule] = useState<AlertRule | null>(null);
  const [overrideRuleType, setOverrideRuleType] = useState<AlertRule['rule_type']>('offline');
  const [markingEventId, setMarkingEventId] = useState<number | null>(null);
  const [markingAllEvents, setMarkingAllEvents] = useState(false);

  const loadServer = useCallback(async () => {
    if (!Number.isFinite(serverId)) return;
    try {
      const data = await api.servers.get(serverId);
      setServer(data);
    } catch (err) {
      setError(err instanceof Error ? err.message : '加载服务器详情失败');
    } finally {
      setLoadingServer(false);
    }
  }, [serverId]);

  const computeTimeBounds = useCallback((): { from: number; to: number } => {
    const nowSec = Math.floor(Date.now() / 1000);
    if (rangeKey === 'custom') {
      const f = Math.floor(new Date(customFrom).getTime() / 1000);
      const t = Math.floor(new Date(customTo).getTime() / 1000);
      if (Number.isFinite(f) && Number.isFinite(t) && t > f) {
        return { from: f, to: t };
      }
    }
    const preset = RANGE_OPTIONS.find((r) => r.key === rangeKey);
    const span = preset?.seconds ?? 6 * 3600;
    return { from: nowSec - span, to: nowSec };
  }, [rangeKey, customFrom, customTo]);

  const loadMetrics = useCallback(async () => {
    if (!Number.isFinite(serverId)) return;
    setLoadingMetrics(true);
    try {
      const { from, to } = computeTimeBounds();
      const data = await api.servers.metrics(serverId, from, to);
      setMetrics(data);
    } catch (err) {
      setError(err instanceof Error ? err.message : '加载监控指标失败');
    } finally {
      setLoadingMetrics(false);
    }
  }, [serverId, computeTimeBounds]);

  const loadServerAlerts = useCallback(async () => {
    if (!Number.isFinite(serverId)) return;
    try {
      const [allRules, serverEvents, chList] = await Promise.all([
        api.alerts.listRules(),
        api.alerts.listEvents({ server_id: serverId, limit: 100 }),
        api.channels.list(),
      ]);
      setRules(allRules.filter((r) => r.server_id === null || r.server_id === serverId));
      setEvents(serverEvents);
      setChannels(chList);
    } catch {
      // keep existing
    }
  }, [serverId]);

  useEffect(() => {
    void loadServer();
    void loadServerAlerts();
  }, [loadServer, loadServerAlerts]);

  useEffect(() => {
    if (rangeKey !== 'custom') {
      void loadMetrics();
    }
  }, [rangeKey, loadMetrics]);

  // Live WebSocket updates for this server
  useEffect(() => {
    const unsub = liveStream.subscribe((update) => {
      if (update.server_id !== serverId) return;
      const incomingMetric =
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
          : undefined);

      setServer((prev) =>
        prev
          ? {
              ...prev,
              agent_status: update.agent_status ?? (incomingMetric ? 'online' : prev.agent_status),
              last_heartbeat_at:
                update.last_heartbeat_at ?? incomingMetric?.ts ?? prev.last_heartbeat_at,
              latest_metric: incomingMetric ?? prev.latest_metric,
              latest_quota: update.quota ?? prev.latest_quota,
            }
          : prev
      );

      if (incomingMetric && (rangeKey === '1h' || rangeKey === '6h')) {
        setMetrics((prev) => {
          if (!prev || prev.resolution !== 'raw') return prev;
          const nextPoints = [...prev.agent_metrics, incomingMetric].slice(-1200);
          return { ...prev, agent_metrics: nextPoints };
        });
      }
    });
    return unsub;
  }, [serverId, rangeKey]);

  const handleSyncNow = async () => {
    const bindings = server?.bindings ?? [];
    if (bindings.length === 0) {
      setNotice('该服务器尚未绑定运营商实例，请先前往「运营商账号」进行绑定。');
      return;
    }
    setSyncing(true);
    setError('');
    setNotice('');
    try {
      await Promise.all(bindings.map((b) => api.providers.syncBinding(b.id)));
      setNotice('已触发运营商 API 同步并更新最新流量数据。');
      await Promise.all([loadServer(), loadMetrics()]);
    } catch (err) {
      setError(err instanceof Error ? err.message : '立即同步失败');
    } finally {
      setSyncing(false);
    }
  };

  const handleDeleteOverride = async (rule: AlertRule) => {
    if (!window.confirm('确认删除该单机覆盖规则？删除后将恢复继承全局默认规则。')) return;
    try {
      await api.alerts.deleteRule(rule.id);
      await loadServerAlerts();
    } catch (err) {
      setError(err instanceof Error ? err.message : '删除规则失败');
    }
  };

  const serverUnreadCount = useMemo(
    () => events.filter((ev) => !ev.is_read && ev.read_at == null).length,
    [events]
  );

  const handleMarkEventRead = async (ev: AlertEvent) => {
    setMarkingEventId(ev.id);
    try {
      const res = await api.alerts.markEventRead(ev.id);
      setEvents((prev) =>
        prev.map((item) =>
          item.id === ev.id ? { ...item, is_read: true, read_at: res.read_at } : item
        )
      );
      void refreshActiveAlertCount();
    } catch (err) {
      setError(err instanceof Error ? err.message : '标记已读失败');
    } finally {
      setMarkingEventId(null);
    }
  };

  const handleMarkServerEventsRead = async () => {
    setMarkingAllEvents(true);
    try {
      const res = await api.alerts.markAllEventsRead(serverId);
      setEvents((prev) =>
        prev.map((item) =>
          item.is_read || item.read_at != null ? item : { ...item, is_read: true, read_at: res.read_at }
        )
      );
      void refreshActiveAlertCount();
    } catch (err) {
      setError(err instanceof Error ? err.message : '批量标记已读失败');
    } finally {
      setMarkingAllEvents(false);
    }
  };

  const primaryBinding = server?.bindings?.[0] ?? null;
  const includeDateOnAxis = rangeKey === '7d' || rangeKey === '30d' || rangeKey === 'custom';

  const effectiveRules = useMemo(() => {
    const serverSpecific = rules.filter((r) => r.server_id === serverId);
    const overriddenTypes = new Set(serverSpecific.map((r) => r.rule_type));
    const inherited = rules.filter(
      (r) => r.server_id === null && !overriddenTypes.has(r.rule_type)
    );
    return [...serverSpecific, ...inherited];
  }, [rules, serverId]);

  if (loadingServer) {
    return (
      <div className="space-y-4">
        <div className="h-24 animate-pulse rounded-xl border border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900" />
        <div className="h-44 animate-pulse rounded-xl border border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900" />
      </div>
    );
  }

  if (!server) {
    return (
      <div className="rounded-xl border border-slate-200 bg-white p-8 text-center dark:border-slate-800 dark:bg-slate-900">
        <p className="text-slate-600 dark:text-slate-400">未找到该服务器或已被删除。</p>
        <Link
          to="/"
          className="mt-4 inline-flex items-center gap-1 text-sm font-medium text-indigo-600 hover:underline dark:text-indigo-400"
        >
          <ArrowLeft className="h-4 w-4" />
          返回总览
        </Link>
      </div>
    );
  }

  const statusInfo = getAgentStatusInfo(server.agent_status);

  return (
    <div className="space-y-5">
      {/* Top Breadcrumb & Header Card */}
      <div className="rounded-xl border border-slate-200 bg-white p-5 shadow-xs dark:border-slate-800 dark:bg-slate-900">
        <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
          <Link
            to="/"
            className="inline-flex items-center gap-1 text-xs font-medium text-slate-500 hover:text-indigo-600 dark:text-slate-400 dark:hover:text-indigo-400"
          >
            <ArrowLeft className="h-3.5 w-3.5" />
            返回服务器总览
          </Link>

          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              disabled={syncing}
              onClick={() => void handleSyncNow()}
              className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-700 disabled:opacity-50"
            >
              <RefreshCw className={`h-3.5 w-3.5 ${syncing ? 'animate-spin' : ''}`} />
              <span>{syncing ? '同步中...' : '立即同步'}</span>
            </button>
            <button
              type="button"
              onClick={() => setLocalQuotaOpen(true)}
              className="inline-flex items-center gap-1.5 rounded-lg border border-teal-200 bg-teal-50/70 px-3 py-1.5 text-xs font-medium text-teal-800 hover:bg-teal-100 dark:border-teal-500/40 dark:bg-teal-500/15 dark:text-teal-200 dark:hover:bg-teal-500/25"
            >
              <Gauge className="h-3.5 w-3.5" />
              <span>本机流量配额</span>
            </button>
            <button
              type="button"
              onClick={() => setInstallOpen(true)}
              className="inline-flex items-center gap-1.5 rounded-lg border border-slate-200 bg-white px-3 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-50 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200 dark:hover:bg-slate-700"
            >
              <Terminal className="h-3.5 w-3.5" />
              <span>Agent 安装脚本</span>
            </button>
            <button
              type="button"
              onClick={() => setEditOpen(true)}
              className="inline-flex items-center gap-1.5 rounded-lg border border-slate-200 bg-white px-3 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-50 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200 dark:hover:bg-slate-700"
            >
              <Pencil className="h-3.5 w-3.5" />
              <span>编辑</span>
            </button>
          </div>
        </div>

        <div className="flex flex-wrap items-baseline gap-2.5">
          <span className={`h-3 w-3 rounded-full ${statusInfo.dotClass}`} />
          <h1 className="text-xl font-bold text-slate-900 dark:text-white">{server.name}</h1>
          <span
            className={`inline-flex items-center rounded-full px-2.5 py-0.5 text-xs font-medium ring-1 ring-inset ${statusInfo.badgeClass}`}
          >
            {statusInfo.label}
          </span>
          <span className="rounded-full bg-slate-100 px-2.5 py-0.5 text-xs font-medium text-slate-600 dark:bg-slate-800 dark:text-slate-300">
            {getProviderLabel(primaryBinding?.provider_type)}
            {server.region ? ` · ${server.region}` : ''}
          </span>
          {server.display_ip ? (
            <span className="font-mono text-xs text-slate-500 dark:text-slate-400">
              {server.display_ip}
            </span>
          ) : null}
        </div>

        {/* Host Specs Grid */}
        <div className="mt-4 grid gap-3 border-t border-slate-100 pt-4 text-xs sm:grid-cols-2 lg:grid-cols-4 dark:border-slate-800">
          <div className="flex items-center gap-2 text-slate-600 dark:text-slate-300">
            <Cpu className="h-4 w-4 shrink-0 text-slate-400" />
            <span className="truncate">
              {server.meta?.os || '系统未知'}
              {server.meta?.cpu_cores ? ` · ${server.meta.cpu_cores} vCPU` : ''}
            </span>
          </div>
          <div className="flex items-center gap-2 text-slate-600 dark:text-slate-300 tabular-nums">
            <HardDrive className="h-4 w-4 shrink-0 text-slate-400" />
            <span>
              内存 {formatBytes(server.meta?.mem_total_bytes ?? server.latest_metric?.mem_total_bytes)} · 磁盘{' '}
              {formatBytes(server.meta?.disk_total_bytes ?? server.latest_metric?.disk_total_bytes)}
            </span>
          </div>
          <div className="flex items-center gap-2 text-slate-600 dark:text-slate-300 tabular-nums">
            <Clock className="h-4 w-4 shrink-0 text-slate-400" />
            <span>运行时长：{formatUptime(server.latest_metric?.uptime_sec)}</span>
          </div>
          <div className="flex items-center gap-2 text-slate-600 dark:text-slate-300 tabular-nums">
            <RefreshCw className="h-4 w-4 shrink-0 text-slate-400" />
            <span>
              运营商同步：{formatTimestamp(primaryBinding?.last_sync_at, settings.timezone)}
            </span>
          </div>
        </div>
      </div>

      {notice ? (
        <div className="rounded-xl border border-emerald-200 bg-emerald-50 px-4 py-2.5 text-sm text-emerald-800 dark:border-emerald-500/30 dark:bg-emerald-500/10 dark:text-emerald-200">
          {notice}
        </div>
      ) : null}

      {error ? (
        <div className="rounded-xl border border-red-200 bg-red-50 px-4 py-2.5 text-sm text-red-700 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300">
          {error}
        </div>
      ) : null}

      {/* Hero Quota Card */}
      <QuotaCard
        quota={server.latest_quota}
        binding={primaryBinding}
        timezone={settings.timezone}
        onConfigureLocalQuota={() => setLocalQuotaOpen(true)}
      />

      {/* Tabs: Monitoring Charts vs Server Alert Rules & History */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-200 dark:border-slate-800">
        <div className="flex gap-2">
          <button
            type="button"
            onClick={() => setActiveTab('charts')}
            className={`border-b-2 px-3 pb-2.5 text-sm font-semibold transition-colors ${
              activeTab === 'charts'
                ? 'border-indigo-600 text-indigo-600 dark:border-indigo-400 dark:text-indigo-400'
                : 'border-transparent text-slate-500 hover:text-slate-800 dark:text-slate-400 dark:hover:text-slate-200'
            }`}
          >
            监控图表（流量 / 速率 / 资源）
          </button>
          <button
            type="button"
            onClick={() => setActiveTab('alerts')}
            className={`inline-flex items-center gap-1.5 border-b-2 px-3 pb-2.5 text-sm font-semibold transition-colors ${
              activeTab === 'alerts'
                ? 'border-indigo-600 text-indigo-600 dark:border-indigo-400 dark:text-indigo-400'
                : 'border-transparent text-slate-500 hover:text-slate-800 dark:text-slate-400 dark:hover:text-slate-200'
            }`}
          >
            <Bell className="h-4 w-4" />
            <span>单机告警规则与历史 ({events.length})</span>
          </button>
        </div>

        {/* Synchronized Time Range Selector */}
        {activeTab === 'charts' ? (
          <div className="mb-2 flex flex-wrap items-center gap-2">
            <div className="inline-flex rounded-lg border border-slate-200 bg-white p-0.5 text-xs dark:border-slate-700 dark:bg-slate-900">
              {RANGE_OPTIONS.map((opt) => (
                <button
                  key={opt.key}
                  type="button"
                  onClick={() => setRangeKey(opt.key)}
                  className={`rounded-md px-2.5 py-1 font-medium transition-colors ${
                    rangeKey === opt.key
                      ? 'bg-indigo-600 text-white'
                      : 'text-slate-600 hover:text-slate-900 dark:text-slate-400 dark:hover:text-white'
                  }`}
                >
                  {opt.label}
                </button>
              ))}
            </div>

            {rangeKey === 'custom' ? (
              <div className="flex flex-wrap items-center gap-1.5 text-xs">
                <input
                  type="datetime-local"
                  value={customFrom}
                  onChange={(e) => setCustomFrom(e.target.value)}
                  className="rounded-lg border border-slate-200 bg-white px-2 py-1 text-slate-700 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200"
                />
                <span className="text-slate-400">至</span>
                <input
                  type="datetime-local"
                  value={customTo}
                  onChange={(e) => setCustomTo(e.target.value)}
                  className="rounded-lg border border-slate-200 bg-white px-2 py-1 text-slate-700 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200"
                />
                <button
                  type="button"
                  onClick={() => void loadMetrics()}
                  className="rounded-lg bg-slate-900 px-2.5 py-1 font-medium text-white hover:bg-slate-800 dark:bg-slate-100 dark:text-slate-900"
                >
                  查询
                </button>
              </div>
            ) : null}
          </div>
        ) : null}
      </div>

      {activeTab === 'charts' ? (
        <MetricCharts
          agentMetrics={metrics?.agent_metrics ?? []}
          quotaSnapshots={metrics?.quota_snapshots ?? []}
          providerBandwidth={metrics?.provider_bandwidth ?? []}
          resolution={metrics?.resolution}
          timezone={settings.timezone}
          isDark={theme === 'dark'}
          includeDateOnAxis={includeDateOnAxis}
          loading={loadingMetrics}
        />
      ) : (
        <div className="space-y-6">
          {/* Effective Rules for this Server */}
          <section className="rounded-xl border border-slate-200 bg-white p-5 shadow-xs dark:border-slate-800 dark:bg-slate-900">
            <div className="mb-4 flex items-center justify-between gap-3">
              <div>
                <h3 className="text-sm font-semibold text-slate-900 dark:text-white">
                  本机生效告警规则
                </h3>
                <p className="text-xs text-slate-500 dark:text-slate-400">
                  单机覆盖规则优先级高于全局默认规则；删除单机规则后自动回退继承全局默认。
                </p>
              </div>
              <button
                type="button"
                onClick={() => {
                  setEditingRule(null);
                  setRuleModalOpen(true);
                }}
                className="inline-flex items-center gap-1 rounded-lg bg-indigo-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-700"
              >
                <Plus className="h-3.5 w-3.5" />
                <span>添加单机覆盖规则</span>
              </button>
            </div>

            <div className="divide-y divide-slate-100 dark:divide-slate-800">
              {effectiveRules.length === 0 ? (
                <p className="py-6 text-center text-sm text-slate-500">暂无告警规则</p>
              ) : (
                effectiveRules.map((rule) => {
                  const isOverride = rule.server_id === serverId;
                  return (
                    <div
                      key={rule.id}
                      className="flex flex-wrap items-center justify-between gap-3 py-3"
                    >
                      <div className="space-y-1">
                        <div className="flex items-center gap-2">
                          <span className="text-sm font-semibold text-slate-900 dark:text-white">
                            {getRuleTypeLabel(rule.rule_type)}
                          </span>
                          <span
                            className={`rounded-full px-2 py-0.5 text-[11px] font-medium ${
                              isOverride
                                ? 'bg-indigo-50 text-indigo-700 dark:bg-indigo-500/15 dark:text-indigo-300'
                                : 'bg-slate-100 text-slate-600 dark:bg-slate-800 dark:text-slate-400'
                            }`}
                          >
                            {isOverride ? '单机覆盖' : '继承全局默认'}
                          </span>
                          <span
                            className={`rounded-full px-2 py-0.5 text-[11px] font-medium ${
                              rule.enabled
                                ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300'
                                : 'bg-slate-100 text-slate-500 dark:bg-slate-800 dark:text-slate-400'
                            }`}
                          >
                            {rule.enabled ? '已启用' : '已禁用'}
                          </span>
                        </div>
                        <p className="text-xs text-slate-500 dark:text-slate-400">
                          {formatRuleParamsSummary(rule)}
                        </p>
                      </div>

                      <div className="flex items-center gap-1.5">
                        {isOverride ? (
                          <>
                            <button
                              type="button"
                              onClick={() => {
                                setEditingRule(rule);
                                setRuleModalOpen(true);
                              }}
                              className="rounded-lg border border-slate-200 px-2.5 py-1 text-xs font-medium text-slate-700 hover:bg-slate-50 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800"
                            >
                              编辑
                            </button>
                            <button
                              type="button"
                              onClick={() => void handleDeleteOverride(rule)}
                              className="rounded-lg p-1.5 text-slate-400 hover:bg-red-50 hover:text-red-600 dark:hover:bg-red-500/15 dark:hover:text-red-400"
                              title="删除单机覆盖"
                            >
                              <Trash2 className="h-3.5 w-3.5" />
                            </button>
                          </>
                        ) : (
                          <button
                            type="button"
                            onClick={() => {
                              setEditingRule(null);
                              setOverrideRuleType(rule.rule_type);
                              setRuleModalOpen(true);
                            }}
                            className="rounded-lg border border-indigo-200 bg-indigo-50 px-2.5 py-1 text-xs font-medium text-indigo-700 hover:bg-indigo-100 dark:border-indigo-500/30 dark:bg-indigo-500/15 dark:text-indigo-300"
                          >
                            自定义覆盖
                          </button>
                        )}
                      </div>
                    </div>
                  );
                })
              )}
            </div>
          </section>

          {/* Server Alert Event History */}
          <section className="rounded-xl border border-slate-200 bg-white p-5 shadow-xs dark:border-slate-800 dark:bg-slate-900">
            <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
              <h3 className="text-sm font-semibold text-slate-900 dark:text-white">
                本机历史告警记录
                {serverUnreadCount > 0 ? (
                  <span className="ml-2 inline-flex items-center rounded-full bg-red-500 px-1.5 py-0.5 text-[10px] font-semibold text-white tabular-nums">
                    {serverUnreadCount} 未读
                  </span>
                ) : null}
              </h3>
              {events.length > 0 ? (
                <button
                  type="button"
                  disabled={markingAllEvents || serverUnreadCount === 0}
                  onClick={() => void handleMarkServerEventsRead()}
                  className="inline-flex items-center gap-1 rounded-lg border border-slate-200 bg-white px-2.5 py-1 text-xs font-medium text-slate-700 hover:bg-slate-50 disabled:cursor-not-allowed disabled:opacity-50 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200"
                >
                  <CheckCheck className="h-3.5 w-3.5 text-emerald-600 dark:text-emerald-400" />
                  <span>{markingAllEvents ? '处理中...' : '本机全部标为已读'}</span>
                </button>
              ) : null}
            </div>
            {events.length === 0 ? (
              <p className="py-8 text-center text-sm text-slate-500 dark:text-slate-400">
                该服务器暂无告警历史记录
              </p>
            ) : (
              <div className="overflow-x-auto">
                <table className="w-full text-left text-xs">
                  <thead>
                    <tr className="border-b border-slate-200 text-slate-500 dark:border-slate-800 dark:text-slate-400">
                      <th className="py-2 pr-3 font-medium">时间</th>
                      <th className="py-2 pr-3 font-medium">类型 / 级别</th>
                      <th className="py-2 pr-3 font-medium">状态</th>
                      <th className="py-2 pr-3 font-medium">标题</th>
                      <th className="py-2 pr-3 font-medium">通知投递</th>
                      <th className="py-2 text-right font-medium">操作</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-slate-100 dark:divide-slate-800">
                    {events.map((ev) => {
                      const sev = getSeverityInfo(ev.severity);
                      const isRead = Boolean(ev.is_read || ev.read_at != null);
                      return (
                        <tr key={ev.id} className={isRead ? 'opacity-75' : ''}>
                          <td className="whitespace-nowrap py-2.5 pr-3 font-mono text-slate-600 dark:text-slate-300 tabular-nums">
                            <span className="inline-flex items-center gap-1.5">
                              <span
                                className={`h-1.5 w-1.5 rounded-full ${
                                  isRead ? 'bg-slate-300 dark:bg-slate-700' : 'bg-red-500'
                                }`}
                              />
                              {formatTimestamp(ev.created_at, settings.timezone)}
                            </span>
                          </td>
                          <td className="whitespace-nowrap py-2.5 pr-3">
                            <span className="mr-1.5 text-slate-700 dark:text-slate-300">
                              {getRuleTypeLabel(ev.rule_type)}
                            </span>
                            <span
                              className={`inline-flex rounded-full px-1.5 py-0.5 text-[10px] font-medium ring-1 ring-inset ${sev.badgeClass}`}
                            >
                              {sev.label}
                            </span>
                          </td>
                          <td className="whitespace-nowrap py-2.5 pr-3">
                            <span
                              className={`inline-flex rounded-full px-2 py-0.5 text-[11px] font-medium ${
                                ev.status === 'firing'
                                  ? 'bg-red-50 text-red-700 dark:bg-red-500/15 dark:text-red-300'
                                  : 'bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300'
                              }`}
                            >
                              {ev.status === 'firing' ? '告警中' : '已恢复'}
                            </span>
                          </td>
                          <td className="py-2.5 pr-3 text-slate-800 dark:text-slate-200">
                            {ev.title}
                          </td>
                          <td className="whitespace-nowrap py-2.5 pr-3 text-slate-500 dark:text-slate-400">
                            {ev.notify_status}
                            {ev.notify_error ? ` (${ev.notify_error})` : ''}
                          </td>
                          <td className="whitespace-nowrap py-2.5 text-right">
                            {isRead ? (
                              <span
                                title={
                                  ev.read_at
                                    ? `已读于 ${formatTimestamp(ev.read_at, settings.timezone)}`
                                    : '已读'
                                }
                                className="inline-flex items-center gap-1 rounded-full bg-slate-100 px-2 py-0.5 text-[11px] font-medium text-slate-500 dark:bg-slate-800 dark:text-slate-400"
                              >
                                <Check className="h-3 w-3" />
                                已读
                              </span>
                            ) : (
                              <button
                                type="button"
                                disabled={markingEventId === ev.id}
                                onClick={() => void handleMarkEventRead(ev)}
                                className="inline-flex items-center gap-1 rounded-lg border border-emerald-200 bg-emerald-50 px-2 py-0.5 text-[11px] font-medium text-emerald-700 hover:bg-emerald-100 disabled:opacity-50 dark:border-emerald-500/30 dark:bg-emerald-500/15 dark:text-emerald-300"
                              >
                                <Check className="h-3 w-3" />
                                {markingEventId === ev.id ? '处理中...' : '标为已读'}
                              </button>
                            )}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </section>
        </div>
      )}

      <LocalQuotaModal
        open={localQuotaOpen}
        server={server}
        onClose={() => setLocalQuotaOpen(false)}
        onSaved={() => {
          setLocalQuotaOpen(false);
          setNotice('已保存本机网卡月流量配额配置。');
          void Promise.all([loadServer(), loadMetrics()]);
        }}
      />

      <InstallScriptModal
        open={installOpen}
        server={server}
        onClose={() => setInstallOpen(false)}
      />

      <ServerFormModal
        open={editOpen}
        initial={server}
        onClose={() => setEditOpen(false)}
        onSaved={(updated) => {
          setEditOpen(false);
          setServer((prev) => (prev ? { ...prev, ...updated } : updated));
        }}
      />

      <RuleEditorModal
        open={ruleModalOpen}
        editingRule={editingRule}
        defaultServerId={serverId}
        defaultRuleType={overrideRuleType}
        servers={[server]}
        channels={channels}
        onClose={() => setRuleModalOpen(false)}
        onSaved={() => {
          setRuleModalOpen(false);
          void loadServerAlerts();
        }}
      />
    </div>
  );
}
