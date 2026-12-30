import React, { useEffect, useState } from 'react';
import { X } from 'lucide-react';
import { api } from '../api/client';
import type {
  AlertRule,
  AlertRuleType,
  NotificationChannel,
  ServerSummary,
} from '../types/models';
import { getRuleTypeLabel } from '../utils/format';

export function getDefaultParamsForRule(ruleType: AlertRuleType): Record<string, unknown> {
  switch (ruleType) {
    case 'offline':
      return { grace_sec: 60, recovery_sec: 15 };
    case 'traffic_quota':
      return { tiers: [80, 90, 95] };
    case 'bandwidth_spike':
      return {
        direction: 'total',
        static_enabled: true,
        static_threshold_mbps: 50,
        baseline_enabled: false,
        baseline_multiplier: 3,
        min_floor_mbps: 10,
        sustained_sec: 180,
        cooldown_sec: 1800,
        recovery_sec: 120,
      };
    case 'provider_sync_error':
      return { continuous_error_sec: 3600 };
  }
}

export function formatRuleParamsSummary(rule: AlertRule): string {
  const p = rule.params as Record<string, unknown>;
  switch (rule.rule_type) {
    case 'offline':
      return `离线宽限 ${Number(p.grace_sec ?? 60)} 秒 · 恢复确认 ${Number(p.recovery_sec ?? 15)} 秒`;
    case 'traffic_quota': {
      const tiers = Array.isArray(p.tiers) ? p.tiers : [80, 90, 95];
      return `梯度档位：${tiers.map((t) => `${t}%`).join(' / ')}（每周期每档仅触发一次）`;
    }
    case 'bandwidth_spike': {
      const parts: string[] = [];
      const dir =
        p.direction === 'outbound'
          ? '仅出站 TX'
          : p.direction === 'inbound'
            ? '仅入站 RX'
            : '总速率 RX+TX';
      parts.push(dir);
      if (p.static_enabled !== false) {
        parts.push(`静态 >= ${Number(p.static_threshold_mbps ?? 50)} Mbps`);
      }
      if (p.baseline_enabled) {
        parts.push(
          `24h 基线 ${Number(p.baseline_multiplier ?? 3)}x (底噪 >= ${Number(
            p.min_floor_mbps ?? 10
          )} Mbps)`
        );
      }
      parts.push(`持续 ${Math.round(Number(p.sustained_sec ?? 180) / 60)} 分钟`);
      parts.push(`冷却 ${Math.round(Number(p.cooldown_sec ?? 1800) / 60)} 分钟`);
      return parts.join(' · ');
    }
    case 'provider_sync_error':
      return `连续同步失败超过 ${Math.round(
        Number(p.continuous_error_sec ?? 3600) / 60
      )} 分钟触发`;
    default:
      return JSON.stringify(p);
  }
}

interface RuleEditorModalProps {
  open: boolean;
  editingRule?: AlertRule | null;
  defaultServerId?: number | null;
  defaultRuleType?: AlertRuleType;
  servers: ServerSummary[];
  channels: NotificationChannel[];
  onClose: () => void;
  onSaved: () => void;
}

export function RuleEditorModal({
  open,
  editingRule,
  defaultServerId = null,
  defaultRuleType = 'offline',
  servers,
  channels,
  onClose,
  onSaved,
}: RuleEditorModalProps) {
  const [serverId, setServerId] = useState<number | null>(defaultServerId);
  const [ruleType, setRuleType] = useState<AlertRuleType>(defaultRuleType);
  const [enabled, setEnabled] = useState(true);
  const [channelIds, setChannelIds] = useState<number[]>([]);

  // Offline params
  const [graceSec, setGraceSec] = useState(60);
  const [offlineRecoverySec, setOfflineRecoverySec] = useState(15);

  // Quota params
  const [tiersText, setTiersText] = useState('80, 90, 95');

  // Bandwidth spike params
  const [direction, setDirection] = useState<'total' | 'outbound' | 'inbound'>('total');
  const [staticEnabled, setStaticEnabled] = useState(true);
  const [staticThresholdMbps, setStaticThresholdMbps] = useState(50);
  const [baselineEnabled, setBaselineEnabled] = useState(false);
  const [baselineMultiplier, setBaselineMultiplier] = useState(3);
  const [minFloorMbps, setMinFloorMbps] = useState(10);
  const [sustainedMin, setSustainedMin] = useState(3);
  const [cooldownMin, setCooldownMin] = useState(30);
  const [spikeRecoveryMin, setSpikeRecoveryMin] = useState(2);

  // Sync error params
  const [continuousErrorMin, setContinuousErrorMin] = useState(60);

  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (!open) return;
    setError('');
    const type = editingRule?.rule_type ?? defaultRuleType;
    const p = (editingRule?.params ?? getDefaultParamsForRule(type)) as Record<string, unknown>;

    setServerId(editingRule ? editingRule.server_id : defaultServerId);
    setRuleType(type);
    setEnabled(editingRule ? editingRule.enabled : true);
    setChannelIds(
      editingRule
        ? editingRule.channel_ids
        : channels.filter((c) => c.enabled).map((c) => c.id)
    );

    setGraceSec(Number(p.grace_sec ?? 60));
    setOfflineRecoverySec(Number(p.recovery_sec ?? 15));

    const tiers = Array.isArray(p.tiers) ? p.tiers : [80, 90, 95];
    setTiersText(tiers.join(', '));

    setDirection(
      p.direction === 'outbound' || p.direction === 'inbound' ? p.direction : 'total'
    );
    setStaticEnabled(p.static_enabled !== false);
    setStaticThresholdMbps(Number(p.static_threshold_mbps ?? 50));
    setBaselineEnabled(Boolean(p.baseline_enabled));
    setBaselineMultiplier(Number(p.baseline_multiplier ?? 3));
    setMinFloorMbps(Number(p.min_floor_mbps ?? 10));
    setSustainedMin(Math.max(1, Math.round(Number(p.sustained_sec ?? 180) / 60)));
    setCooldownMin(Math.max(1, Math.round(Number(p.cooldown_sec ?? 1800) / 60)));
    setSpikeRecoveryMin(Math.max(1, Math.round(Number(p.recovery_sec ?? 120) / 60)));

    setContinuousErrorMin(Math.max(5, Math.round(Number(p.continuous_error_sec ?? 3600) / 60)));
  }, [open, editingRule, defaultServerId, defaultRuleType, channels]);

  if (!open) return null;

  const toggleChannel = (id: number) => {
    setChannelIds((prev) =>
      prev.includes(id) ? prev.filter((item) => item !== id) : [...prev, id]
    );
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError('');

    let params: Record<string, unknown> = {};
    if (ruleType === 'offline') {
      params = {
        grace_sec: Math.max(15, Number(graceSec) || 60),
        recovery_sec: Math.max(5, Number(offlineRecoverySec) || 15),
      };
    } else if (ruleType === 'traffic_quota') {
      const tiers = tiersText
        .split(/[,，\s]+/)
        .map((s) => Number(s.trim()))
        .filter((n) => Number.isFinite(n) && n > 0 && n <= 100);
      if (tiers.length === 0) {
        setError('请至少填写一个 1~100 之间的流量百分比档位，例如 80, 90, 95');
        return;
      }
      params = { tiers: Array.from(new Set(tiers)).sort((a, b) => a - b) };
    } else if (ruleType === 'bandwidth_spike') {
      if (!staticEnabled && !baselineEnabled) {
        setError('静态上限模式与 24h 基线突增模式请至少启用一项');
        return;
      }
      params = {
        direction,
        static_enabled: staticEnabled,
        static_threshold_mbps: Math.max(1, Number(staticThresholdMbps) || 50),
        baseline_enabled: baselineEnabled,
        baseline_multiplier: Math.max(1.2, Number(baselineMultiplier) || 3),
        min_floor_mbps: Math.max(1, Number(minFloorMbps) || 10),
        sustained_sec: Math.max(30, (Number(sustainedMin) || 3) * 60),
        cooldown_sec: Math.max(60, (Number(cooldownMin) || 30) * 60),
        recovery_sec: Math.max(30, (Number(spikeRecoveryMin) || 2) * 60),
      };
    } else {
      params = {
        continuous_error_sec: Math.max(300, (Number(continuousErrorMin) || 60) * 60),
      };
    }

    setSaving(true);
    try {
      if (editingRule) {
        await api.alerts.updateRule(editingRule.id, {
          enabled,
          params,
          channel_ids: channelIds,
        });
      } else {
        await api.alerts.createRule({
          server_id: serverId,
          rule_type: ruleType,
          enabled,
          params,
          channel_ids: channelIds,
        });
      }
      onSaved();
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存告警规则失败');
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60 p-4 backdrop-blur-xs">
      <div className="max-h-[90vh] w-full max-w-xl overflow-y-auto rounded-2xl border border-slate-200 bg-white shadow-xl dark:border-slate-800 dark:bg-slate-900">
        <div className="flex items-center justify-between border-b border-slate-200 px-5 py-4 dark:border-slate-800">
          <h2 className="text-base font-semibold text-slate-900 dark:text-white">
            {editingRule ? '编辑告警规则' : '新建告警规则'}
          </h2>
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 hover:text-slate-600 dark:hover:bg-slate-800 dark:hover:text-slate-200"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <form onSubmit={(e) => void handleSubmit(e)} className="space-y-4 p-5">
          {error ? (
            <div className="rounded-lg border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-700 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300">
              {error}
            </div>
          ) : null}

          <div className="grid gap-4 sm:grid-cols-2">
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                作用范围
              </label>
              <select
                disabled={Boolean(editingRule)}
                value={serverId === null ? '' : String(serverId)}
                onChange={(e) => setServerId(e.target.value ? Number(e.target.value) : null)}
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 disabled:opacity-60 dark:border-slate-700 dark:bg-slate-950 dark:text-white"
              >
                <option value="">全局默认规则</option>
                {servers.map((s) => (
                  <option key={s.id} value={s.id}>
                    单机覆盖：{s.name}
                  </option>
                ))}
              </select>
            </div>

            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                规则类型
              </label>
              <select
                disabled={Boolean(editingRule)}
                value={ruleType}
                onChange={(e) => setRuleType(e.target.value as AlertRuleType)}
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 disabled:opacity-60 dark:border-slate-700 dark:bg-slate-950 dark:text-white"
              >
                {(['offline', 'traffic_quota', 'bandwidth_spike', 'provider_sync_error'] as const).map(
                  (t) => (
                    <option key={t} value={t}>
                      {getRuleTypeLabel(t)}
                    </option>
                  )
                )}
              </select>
            </div>
          </div>

          <label className="inline-flex cursor-pointer items-center gap-2 text-sm font-medium text-slate-700 dark:text-slate-300">
            <input
              type="checkbox"
              checked={enabled}
              onChange={(e) => setEnabled(e.target.checked)}
              className="h-4 w-4 rounded border-slate-300 text-indigo-600 focus:ring-indigo-500"
            />
            <span>启用此规则</span>
          </label>

          {/* Rule-specific fields */}
          <div className="space-y-3 rounded-xl border border-slate-200 bg-slate-50/70 p-4 dark:border-slate-800 dark:bg-slate-950/60">
            {ruleType === 'offline' ? (
              <div className="grid gap-3 sm:grid-cols-2">
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-400">
                    离线宽限期（秒）
                  </label>
                  <input
                    type="number"
                    min={15}
                    max={600}
                    value={graceSec}
                    onChange={(e) => setGraceSec(Number(e.target.value))}
                    className="w-full rounded-lg border border-slate-300 bg-white px-3 py-1.5 text-sm dark:border-slate-700 dark:bg-slate-900"
                  />
                </div>
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-400">
                    恢复稳定确认（秒）
                  </label>
                  <input
                    type="number"
                    min={5}
                    max={300}
                    value={offlineRecoverySec}
                    onChange={(e) => setOfflineRecoverySec(Number(e.target.value))}
                    className="w-full rounded-lg border border-slate-300 bg-white px-3 py-1.5 text-sm dark:border-slate-700 dark:bg-slate-900"
                  />
                </div>
              </div>
            ) : null}

            {ruleType === 'traffic_quota' ? (
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-400">
                  配额告警梯度百分比（逗号分隔）
                </label>
                <input
                  type="text"
                  value={tiersText}
                  onChange={(e) => setTiersText(e.target.value)}
                  placeholder="80, 90, 95"
                  className="w-full rounded-lg border border-slate-300 bg-white px-3 py-1.5 text-sm dark:border-slate-700 dark:bg-slate-900"
                />
                <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
                  同一计费周期内每个档位仅触发一次告警，周期重置后自动解锁。
                </p>
              </div>
            ) : null}

            {ruleType === 'bandwidth_spike' ? (
              <div className="space-y-3">
                <div>
                  <label className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-400">
                    监测流量方向
                  </label>
                  <select
                    value={direction}
                    onChange={(e) =>
                      setDirection(e.target.value as 'total' | 'outbound' | 'inbound')
                    }
                    className="w-full rounded-lg border border-slate-300 bg-white px-3 py-1.5 text-sm dark:border-slate-700 dark:bg-slate-900"
                  >
                    <option value="total">总速率 (RX + TX) — RackNerd 推荐</option>
                    <option value="outbound">仅出站 (TX) — 腾讯云轻量推荐</option>
                    <option value="inbound">仅入站 (RX)</option>
                  </select>
                </div>

                <div className="grid gap-3 sm:grid-cols-2">
                  <label className="flex items-center gap-2 text-xs font-medium text-slate-700 dark:text-slate-300">
                    <input
                      type="checkbox"
                      checked={staticEnabled}
                      onChange={(e) => setStaticEnabled(e.target.checked)}
                    />
                    <span>静态速率上限模式</span>
                  </label>
                  <div className="flex items-center gap-2">
                    <input
                      type="number"
                      min={1}
                      disabled={!staticEnabled}
                      value={staticThresholdMbps}
                      onChange={(e) => setStaticThresholdMbps(Number(e.target.value))}
                      className="w-24 rounded-lg border border-slate-300 bg-white px-2.5 py-1 text-sm disabled:opacity-50 dark:border-slate-700 dark:bg-slate-900"
                    />
                    <span className="text-xs text-slate-500">Mbps</span>
                  </div>
                </div>

                <div className="space-y-2 border-t border-slate-200 pt-2 dark:border-slate-800">
                  <label className="flex items-center gap-2 text-xs font-medium text-slate-700 dark:text-slate-300">
                    <input
                      type="checkbox"
                      checked={baselineEnabled}
                      onChange={(e) => setBaselineEnabled(e.target.checked)}
                    />
                    <span>24h 中位数基线突增模式</span>
                  </label>
                  <div className="grid gap-3 sm:grid-cols-2">
                    <div>
                      <label className="mb-1 block text-[11px] text-slate-500">
                        基线倍率（N 倍）
                      </label>
                      <input
                        type="number"
                        step="0.5"
                        min={1.5}
                        disabled={!baselineEnabled}
                        value={baselineMultiplier}
                        onChange={(e) => setBaselineMultiplier(Number(e.target.value))}
                        className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-1 text-sm disabled:opacity-50 dark:border-slate-700 dark:bg-slate-900"
                      />
                    </div>
                    <div>
                      <label className="mb-1 block text-[11px] text-slate-500">
                        最低底噪门槛（Mbps）
                      </label>
                      <input
                        type="number"
                        min={1}
                        disabled={!baselineEnabled}
                        value={minFloorMbps}
                        onChange={(e) => setMinFloorMbps(Number(e.target.value))}
                        className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-1 text-sm disabled:opacity-50 dark:border-slate-700 dark:bg-slate-900"
                      />
                    </div>
                  </div>
                </div>

                <div className="grid gap-3 border-t border-slate-200 pt-2 sm:grid-cols-3 dark:border-slate-800">
                  <div>
                    <label className="mb-1 block text-[11px] text-slate-500">
                      持续触发（分钟）
                    </label>
                    <input
                      type="number"
                      min={1}
                      value={sustainedMin}
                      onChange={(e) => setSustainedMin(Number(e.target.value))}
                      className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-1 text-sm dark:border-slate-700 dark:bg-slate-900"
                    />
                  </div>
                  <div>
                    <label className="mb-1 block text-[11px] text-slate-500">
                      告警冷却（分钟）
                    </label>
                    <input
                      type="number"
                      min={1}
                      value={cooldownMin}
                      onChange={(e) => setCooldownMin(Number(e.target.value))}
                      className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-1 text-sm dark:border-slate-700 dark:bg-slate-900"
                    />
                  </div>
                  <div>
                    <label className="mb-1 block text-[11px] text-slate-500">
                      恢复确认（分钟）
                    </label>
                    <input
                      type="number"
                      min={1}
                      value={spikeRecoveryMin}
                      onChange={(e) => setSpikeRecoveryMin(Number(e.target.value))}
                      className="w-full rounded-lg border border-slate-300 bg-white px-2.5 py-1 text-sm dark:border-slate-700 dark:bg-slate-900"
                    />
                  </div>
                </div>
              </div>
            ) : null}

            {ruleType === 'provider_sync_error' ? (
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-400">
                  连续同步失败触发时长（分钟）
                </label>
                <input
                  type="number"
                  min={5}
                  value={continuousErrorMin}
                  onChange={(e) => setContinuousErrorMin(Number(e.target.value))}
                  className="w-full rounded-lg border border-slate-300 bg-white px-3 py-1.5 text-sm dark:border-slate-700 dark:bg-slate-900"
                />
              </div>
            ) : null}
          </div>

          {/* Notification channels */}
          <div>
            <label className="mb-1.5 block text-xs font-medium text-slate-700 dark:text-slate-300">
              绑定通知渠道
            </label>
            {channels.length === 0 ? (
              <p className="text-xs text-slate-500 dark:text-slate-400">
                暂未配置通知渠道，请先前往「设置」页面配置 SMTP 邮件渠道。
              </p>
            ) : (
              <div className="flex flex-wrap gap-2">
                {channels.map((ch) => (
                  <label
                    key={ch.id}
                    className={`inline-flex cursor-pointer items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium ${
                      channelIds.includes(ch.id)
                        ? 'border-indigo-500 bg-indigo-50 text-indigo-700 dark:border-indigo-400 dark:bg-indigo-500/15 dark:text-indigo-300'
                        : 'border-slate-200 bg-white text-slate-600 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-400'
                    }`}
                  >
                    <input
                      type="checkbox"
                      checked={channelIds.includes(ch.id)}
                      onChange={() => toggleChannel(ch.id)}
                      className="sr-only"
                    />
                    <span>{ch.name}</span>
                    <span className="opacity-60">({ch.type})</span>
                  </label>
                ))}
              </div>
            )}
          </div>

          <div className="flex items-center justify-end gap-2 pt-2">
            <button
              type="button"
              onClick={onClose}
              className="rounded-lg border border-slate-200 px-4 py-2 text-sm font-medium text-slate-700 hover:bg-slate-50 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800"
            >
              取消
            </button>
            <button
              type="submit"
              disabled={saving}
              className="rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700 disabled:opacity-50"
            >
              {saving ? '保存中...' : '保存规则'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
