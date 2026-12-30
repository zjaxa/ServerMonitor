import { useCallback, useEffect, useMemo, useState } from 'react';
import { Link } from 'react-router-dom';
import { Bell, Check, CheckCheck, Pencil, Plus, RefreshCw, ShieldAlert, Trash2 } from 'lucide-react';
import { api } from '../api/client';
import { PageHeader } from '../components/Layout';
import { formatRuleParamsSummary, RuleEditorModal } from '../components/RuleEditorModal';
import { useApp } from '../contexts/AppContext';
import type {
  AlertEvent,
  AlertRule,
  NotificationChannel,
  ServerSummary,
} from '../types/models';
import {
  formatTimestamp,
  getRuleTypeLabel,
  getSeverityInfo,
} from '../utils/format';

export function AlertsPage() {
  const { settings, refreshActiveAlertCount } = useApp();
  const [tab, setTab] = useState<'events' | 'rules'>('events');

  const [rules, setRules] = useState<AlertRule[]>([]);
  const [events, setEvents] = useState<AlertEvent[]>([]);
  const [servers, setServers] = useState<ServerSummary[]>([]);
  const [channels, setChannels] = useState<NotificationChannel[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  // Event filters
  const [filterServerId, setFilterServerId] = useState<string>('all');
  const [filterStatus, setFilterStatus] = useState<string>('all');
  const [filterType, setFilterType] = useState<string>('all');
  const [filterRead, setFilterRead] = useState<'all' | 'unread' | 'read'>('all');
  const [markingAll, setMarkingAll] = useState(false);
  const [markingId, setMarkingId] = useState<number | null>(null);

  // Rule Editor Modal
  const [ruleModalOpen, setRuleModalOpen] = useState(false);
  const [editingRule, setEditingRule] = useState<AlertRule | null>(null);
  const [defaultServerId, setDefaultServerId] = useState<number | null>(null);

  const loadData = useCallback(async () => {
    setError('');
    try {
      const [ruleList, eventList, serverList, channelList] = await Promise.all([
        api.alerts.listRules(),
        api.alerts.listEvents({ limit: 200 }),
        api.servers.list(),
        api.channels.list(),
      ]);
      setRules(ruleList);
      setEvents(eventList);
      setServers(serverList);
      setChannels(channelList);
      void refreshActiveAlertCount();
    } catch (err) {
      setError(err instanceof Error ? err.message : '加载告警数据失败');
    } finally {
      setLoading(false);
    }
  }, [refreshActiveAlertCount]);

  useEffect(() => {
    void loadData();
  }, [loadData]);

  const serverMap = useMemo(() => new Map(servers.map((s) => [s.id, s])), [servers]);
  const channelMap = useMemo(() => new Map(channels.map((c) => [c.id, c])), [channels]);

  const globalRules = useMemo(() => rules.filter((r) => r.server_id === null), [rules]);
  const overrideRules = useMemo(() => rules.filter((r) => r.server_id !== null), [rules]);

  const unreadCount = useMemo(
    () => events.filter((ev) => !ev.is_read && ev.read_at == null).length,
    [events]
  );

  const filteredEvents = useMemo(() => {
    return events.filter((ev) => {
      const isRead = Boolean(ev.is_read || ev.read_at != null);
      if (filterServerId !== 'all' && String(ev.server_id) !== filterServerId) return false;
      if (filterStatus !== 'all' && ev.status !== filterStatus) return false;
      if (filterType !== 'all' && ev.rule_type !== filterType) return false;
      if (filterRead === 'unread' && isRead) return false;
      if (filterRead === 'read' && !isRead) return false;
      return true;
    });
  }, [events, filterServerId, filterStatus, filterType, filterRead]);

  const handleMarkRead = async (ev: AlertEvent) => {
    setMarkingId(ev.id);
    setError('');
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
      setMarkingId(null);
    }
  };

  const handleMarkAllRead = async () => {
    setMarkingAll(true);
    setError('');
    try {
      const scopedServerId = filterServerId !== 'all' ? Number(filterServerId) : undefined;
      const res = await api.alerts.markAllEventsRead(scopedServerId);
      setEvents((prev) =>
        prev.map((item) => {
          if (scopedServerId != null && item.server_id !== scopedServerId) return item;
          if (item.is_read || item.read_at != null) return item;
          return { ...item, is_read: true, read_at: res.read_at };
        })
      );
      void refreshActiveAlertCount();
    } catch (err) {
      setError(err instanceof Error ? err.message : '批量标记已读失败');
    } finally {
      setMarkingAll(false);
    }
  };

  const handleToggleRule = async (rule: AlertRule) => {
    try {
      await api.alerts.updateRule(rule.id, {
        enabled: !rule.enabled,
        params: rule.params as Record<string, unknown>,
        channel_ids: rule.channel_ids,
      });
      await loadData();
    } catch (err) {
      setError(err instanceof Error ? err.message : '切换规则状态失败');
    }
  };

  const handleDeleteRule = async (rule: AlertRule) => {
    if (!window.confirm('确认删除该告警规则？')) return;
    try {
      await api.alerts.deleteRule(rule.id);
      await loadData();
    } catch (err) {
      setError(err instanceof Error ? err.message : '删除规则失败');
    }
  };

  return (
    <div className="space-y-6">
      <PageHeader
        title="告警中心"
        subtitle="离线、流量配额梯度、带宽异常飙升（静态/24h 基线）与运营商同步异常规则及事件审计"
        actions={
          <>
            <button
              type="button"
              onClick={() => {
                setLoading(true);
                void loadData();
              }}
              className="inline-flex items-center gap-1.5 rounded-lg border border-slate-200 bg-white px-3 py-2 text-sm font-medium text-slate-700 hover:bg-slate-50 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200 dark:hover:bg-slate-800"
            >
              <RefreshCw className={`h-4 w-4 ${loading ? 'animate-spin' : ''}`} />
              <span>刷新</span>
            </button>
            <button
              type="button"
              onClick={() => {
                setEditingRule(null);
                setDefaultServerId(null);
                setRuleModalOpen(true);
              }}
              className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-3.5 py-2 text-sm font-medium text-white shadow-xs hover:bg-indigo-700"
            >
              <Plus className="h-4 w-4" />
              <span>新建告警规则</span>
            </button>
          </>
        }
      />

      {error ? (
        <div className="rounded-xl border border-red-200 bg-red-50 px-4 py-2.5 text-sm text-red-700 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300">
          {error}
        </div>
      ) : null}

      {/* Tabs */}
      <div className="flex gap-2 border-b border-slate-200 dark:border-slate-800">
        <button
          type="button"
          onClick={() => setTab('events')}
          className={`inline-flex items-center gap-1.5 border-b-2 px-3 pb-2.5 text-sm font-semibold transition-colors ${
            tab === 'events'
              ? 'border-indigo-600 text-indigo-600 dark:border-indigo-400 dark:text-indigo-400'
              : 'border-transparent text-slate-500 hover:text-slate-800 dark:text-slate-400 dark:hover:text-slate-200'
          }`}
        >
          <Bell className="h-4 w-4" />
          <span>告警事件记录 ({events.length})</span>
          {unreadCount > 0 ? (
            <span className="ml-0.5 inline-flex min-w-5 items-center justify-center rounded-full bg-red-500 px-1.5 py-0.5 text-[10px] font-semibold leading-none text-white tabular-nums">
              {unreadCount} 未读
            </span>
          ) : null}
        </button>
        <button
          type="button"
          onClick={() => setTab('rules')}
          className={`inline-flex items-center gap-1.5 border-b-2 px-3 pb-2.5 text-sm font-semibold transition-colors ${
            tab === 'rules'
              ? 'border-indigo-600 text-indigo-600 dark:border-indigo-400 dark:text-indigo-400'
              : 'border-transparent text-slate-500 hover:text-slate-800 dark:text-slate-400 dark:hover:text-slate-200'
          }`}
        >
          <ShieldAlert className="h-4 w-4" />
          <span>告警规则配置 ({rules.length})</span>
        </button>
      </div>

      {tab === 'events' ? (
        <section className="space-y-4">
          {/* Filters */}
          <div className="flex flex-wrap items-center gap-3">
            <select
              value={filterServerId}
              onChange={(e) => setFilterServerId(e.target.value)}
              className="rounded-lg border border-slate-200 bg-white px-3 py-1.5 text-xs text-slate-700 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200"
            >
              <option value="all">全部服务器</option>
              {servers.map((s) => (
                <option key={s.id} value={String(s.id)}>
                  {s.name}
                </option>
              ))}
            </select>

            <select
              value={filterStatus}
              onChange={(e) => setFilterStatus(e.target.value)}
              className="rounded-lg border border-slate-200 bg-white px-3 py-1.5 text-xs text-slate-700 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200"
            >
              <option value="all">全部状态</option>
              <option value="firing">告警中 (Firing)</option>
              <option value="resolved">已恢复 (Resolved)</option>
            </select>

            <select
              value={filterType}
              onChange={(e) => setFilterType(e.target.value)}
              className="rounded-lg border border-slate-200 bg-white px-3 py-1.5 text-xs text-slate-700 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200"
            >
              <option value="all">全部规则类型</option>
              <option value="offline">服务器离线</option>
              <option value="traffic_quota">流量配额预警</option>
              <option value="bandwidth_spike">带宽异常飙升</option>
              <option value="provider_sync_error">运营商同步异常</option>
            </select>

            <select
              value={filterRead}
              onChange={(e) => setFilterRead(e.target.value as 'all' | 'unread' | 'read')}
              className="rounded-lg border border-slate-200 bg-white px-3 py-1.5 text-xs text-slate-700 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200"
            >
              <option value="all">全部阅读状态</option>
              <option value="unread">仅看未读 ({unreadCount})</option>
              <option value="read">仅看已读</option>
            </select>

            <button
              type="button"
              disabled={markingAll || unreadCount === 0}
              onClick={() => void handleMarkAllRead()}
              className="ml-auto inline-flex items-center gap-1.5 rounded-lg border border-slate-200 bg-white px-3 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-50 disabled:cursor-not-allowed disabled:opacity-50 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200 dark:hover:bg-slate-800"
            >
              <CheckCheck className="h-3.5 w-3.5 text-emerald-600 dark:text-emerald-400" />
              <span>
                {markingAll
                  ? '处理中...'
                  : filterServerId !== 'all'
                    ? '当前服务器全部已读'
                    : `全部标为已读${unreadCount > 0 ? ` (${unreadCount})` : ''}`}
              </span>
            </button>
          </div>

          <div className="overflow-hidden rounded-xl border border-slate-200 bg-white shadow-xs dark:border-slate-800 dark:bg-slate-900">
            {filteredEvents.length === 0 ? (
              <div className="py-12 text-center text-sm text-slate-500 dark:text-slate-400">
                当前筛选条件下暂无告警事件
              </div>
            ) : (
              <div className="overflow-x-auto">
                <table className="w-full text-left text-xs">
                  <thead className="bg-slate-50 text-slate-500 dark:bg-slate-950/60 dark:text-slate-400">
                    <tr>
                      <th className="px-4 py-3 font-medium">触发时间 ({settings.timezone})</th>
                      <th className="px-4 py-3 font-medium">服务器</th>
                      <th className="px-4 py-3 font-medium">类型 / 级别</th>
                      <th className="px-4 py-3 font-medium">状态</th>
                      <th className="px-4 py-3 font-medium">告警内容</th>
                      <th className="px-4 py-3 font-medium">通知状态</th>
                      <th className="px-4 py-3 text-right font-medium">操作</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-slate-100 dark:divide-slate-800">
                    {filteredEvents.map((ev) => {
                      const srv = serverMap.get(ev.server_id);
                      const sev = getSeverityInfo(ev.severity);
                      const isRead = Boolean(ev.is_read || ev.read_at != null);
                      return (
                        <tr
                          key={ev.id}
                          className={`transition-colors hover:bg-slate-50/70 dark:hover:bg-slate-800/40 ${
                            isRead ? 'opacity-75' : 'bg-indigo-50/30 dark:bg-indigo-500/5'
                          }`}
                        >
                          <td className="whitespace-nowrap px-4 py-3 font-mono text-slate-600 dark:text-slate-300 tabular-nums">
                            <span className="inline-flex items-center gap-2">
                              <span
                                title={isRead ? '已读' : '未读'}
                                className={`h-2 w-2 rounded-full ${
                                  isRead ? 'bg-slate-300 dark:bg-slate-700' : 'bg-red-500'
                                }`}
                              />
                              {formatTimestamp(ev.created_at, settings.timezone)}
                            </span>
                          </td>
                          <td className="whitespace-nowrap px-4 py-3 font-medium">
                            <Link
                              to={`/servers/${ev.server_id}`}
                              className="text-indigo-600 hover:underline dark:text-indigo-400"
                            >
                              {ev.server_name || srv?.name || `Server #${ev.server_id}`}
                            </Link>
                          </td>
                          <td className="whitespace-nowrap px-4 py-3">
                            <span className="mr-1.5 text-slate-700 dark:text-slate-300">
                              {getRuleTypeLabel(ev.rule_type)}
                            </span>
                            <span
                              className={`inline-flex rounded-full px-2 py-0.5 text-[10px] font-medium ring-1 ring-inset ${sev.badgeClass}`}
                            >
                              {sev.label}
                            </span>
                          </td>
                          <td className="whitespace-nowrap px-4 py-3">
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
                          <td className="px-4 py-3 text-slate-800 dark:text-slate-200">
                            {ev.title}
                          </td>
                          <td className="px-4 py-3">
                            <span
                              className={`text-xs ${
                                ev.notify_status === 'failed'
                                  ? 'font-medium text-red-600 dark:text-red-400'
                                  : 'text-slate-500 dark:text-slate-400'
                              }`}
                            >
                              {ev.notify_status || '—'}
                            </span>
                            {ev.notify_error ? (
                              <div className="mt-0.5 max-w-xs truncate text-[11px] text-red-500">
                                {ev.notify_error}
                              </div>
                            ) : null}
                          </td>
                          <td className="whitespace-nowrap px-4 py-3 text-right">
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
                                disabled={markingId === ev.id}
                                onClick={() => void handleMarkRead(ev)}
                                className="inline-flex items-center gap-1 rounded-lg border border-emerald-200 bg-emerald-50 px-2.5 py-1 text-[11px] font-medium text-emerald-700 hover:bg-emerald-100 disabled:opacity-50 dark:border-emerald-500/30 dark:bg-emerald-500/15 dark:text-emerald-300 dark:hover:bg-emerald-500/25"
                              >
                                <Check className="h-3 w-3" />
                                {markingId === ev.id ? '标记中...' : '标为已读'}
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
          </div>
        </section>
      ) : (
        <div className="space-y-6">
          {/* Global Default Rules */}
          <section className="rounded-xl border border-slate-200 bg-white p-5 shadow-xs dark:border-slate-800 dark:bg-slate-900">
            <div className="mb-4 flex items-center justify-between">
              <div>
                <h2 className="text-sm font-semibold text-slate-900 dark:text-white">
                  全局默认规则 ({globalRules.length})
                </h2>
                <p className="text-xs text-slate-500 dark:text-slate-400">
                  对所有未配置单机覆盖规则的服务器生效。
                </p>
              </div>
            </div>

            <RuleList
              rules={globalRules}
              serverMap={serverMap}
              channelMap={channelMap}
              onToggle={(r) => void handleToggleRule(r)}
              onEdit={(r) => {
                setEditingRule(r);
                setRuleModalOpen(true);
              }}
              onDelete={(r) => void handleDeleteRule(r)}
            />
          </section>

          {/* Per-server Overrides */}
          <section className="rounded-xl border border-slate-200 bg-white p-5 shadow-xs dark:border-slate-800 dark:bg-slate-900">
            <div className="mb-4 flex items-center justify-between">
              <div>
                <h2 className="text-sm font-semibold text-slate-900 dark:text-white">
                  单机覆盖规则 ({overrideRules.length})
                </h2>
                <p className="text-xs text-slate-500 dark:text-slate-400">
                  针对特定服务器定制独立宽限期、流量档位或带宽飙升方向与阈值。
                </p>
              </div>
              {servers.length > 0 ? (
                <button
                  type="button"
                  onClick={() => {
                    setEditingRule(null);
                    setDefaultServerId(servers[0].id);
                    setRuleModalOpen(true);
                  }}
                  className="inline-flex items-center gap-1 rounded-lg border border-slate-200 px-3 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-50 dark:border-slate-700 dark:text-slate-200 dark:hover:bg-slate-800"
                >
                  <Plus className="h-3.5 w-3.5" />
                  <span>添加单机覆盖</span>
                </button>
              ) : null}
            </div>

            <RuleList
              rules={overrideRules}
              serverMap={serverMap}
              channelMap={channelMap}
              onToggle={(r) => void handleToggleRule(r)}
              onEdit={(r) => {
                setEditingRule(r);
                setRuleModalOpen(true);
              }}
              onDelete={(r) => void handleDeleteRule(r)}
            />
          </section>
        </div>
      )}

      <RuleEditorModal
        open={ruleModalOpen}
        editingRule={editingRule}
        defaultServerId={defaultServerId}
        servers={servers}
        channels={channels}
        onClose={() => setRuleModalOpen(false)}
        onSaved={() => {
          setRuleModalOpen(false);
          void loadData();
        }}
      />
    </div>
  );
}

function RuleList({
  rules,
  serverMap,
  channelMap,
  onToggle,
  onEdit,
  onDelete,
}: {
  rules: AlertRule[];
  serverMap: Map<number, ServerSummary>;
  channelMap: Map<number, NotificationChannel>;
  onToggle: (rule: AlertRule) => void;
  onEdit: (rule: AlertRule) => void;
  onDelete: (rule: AlertRule) => void;
}) {
  if (rules.length === 0) {
    return (
      <p className="py-6 text-center text-sm text-slate-500 dark:text-slate-400">
        暂无此类规则
      </p>
    );
  }

  return (
    <div className="divide-y divide-slate-100 dark:divide-slate-800">
      {rules.map((rule) => {
        const srv = rule.server_id != null ? serverMap.get(rule.server_id) : null;
        return (
          <div
            key={rule.id}
            className="flex flex-wrap items-center justify-between gap-3 py-3.5"
          >
            <div className="space-y-1">
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-sm font-semibold text-slate-900 dark:text-white">
                  {getRuleTypeLabel(rule.rule_type)}
                </span>
                {rule.server_id != null ? (
                  <Link
                    to={`/servers/${rule.server_id}`}
                    className="rounded-full bg-indigo-50 px-2 py-0.5 text-[11px] font-medium text-indigo-700 hover:underline dark:bg-indigo-500/15 dark:text-indigo-300"
                  >
                    {srv?.name || `Server #${rule.server_id}`}
                  </Link>
                ) : (
                  <span className="rounded-full bg-slate-100 px-2 py-0.5 text-[11px] font-medium text-slate-600 dark:bg-slate-800 dark:text-slate-400">
                    全局默认
                  </span>
                )}
                {rule.channel_ids.map((cid) => (
                  <span
                    key={cid}
                    className="rounded bg-emerald-50 px-1.5 py-0.5 text-[10px] font-medium text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300"
                  >
                    {channelMap.get(cid)?.name || `渠道 #${cid}`}
                  </span>
                ))}
              </div>
              <p className="text-xs text-slate-500 dark:text-slate-400">
                {formatRuleParamsSummary(rule)}
              </p>
            </div>

            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={() => onToggle(rule)}
                className={`rounded-full px-2.5 py-1 text-xs font-medium transition-colors ${
                  rule.enabled
                    ? 'bg-emerald-50 text-emerald-700 hover:bg-emerald-100 dark:bg-emerald-500/15 dark:text-emerald-300'
                    : 'bg-slate-100 text-slate-500 hover:bg-slate-200 dark:bg-slate-800 dark:text-slate-400'
                }`}
              >
                {rule.enabled ? '已启用' : '已停用'}
              </button>
              <button
                type="button"
                onClick={() => onEdit(rule)}
                className="rounded-lg p-1.5 text-slate-400 hover:bg-slate-100 hover:text-slate-700 dark:hover:bg-slate-800 dark:hover:text-slate-200"
                title="编辑规则"
              >
                <Pencil className="h-4 w-4" />
              </button>
              <button
                type="button"
                onClick={() => onDelete(rule)}
                className="rounded-lg p-1.5 text-slate-400 hover:bg-red-50 hover:text-red-600 dark:hover:bg-red-500/15 dark:hover:text-red-400"
                title="删除规则"
              >
                <Trash2 className="h-4 w-4" />
              </button>
            </div>
          </div>
        );
      })}
    </div>
  );
}
