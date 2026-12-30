import { useEffect, useState } from 'react';
import { Gauge, Info, X } from 'lucide-react';
import { api } from '../api/client';
import type { LocalBillingDirection, LocalTrafficQuota, ServerSummary } from '../types/models';
import { formatBytes } from '../utils/format';

const GIB = 1024 * 1024 * 1024;

interface LocalQuotaModalProps {
  open: boolean;
  server: ServerSummary;
  onClose: () => void;
  onSaved: () => void;
}

export function LocalQuotaModal({ open, server, onClose, onSaved }: LocalQuotaModalProps) {
  const [enabled, setEnabled] = useState(false);
  const [limitGB, setLimitGB] = useState('2000');
  const [direction, setDirection] = useState<LocalBillingDirection>('both');
  const [resetDay, setResetDay] = useState('1');
  const [baselineGB, setBaselineGB] = useState('0');
  const [resetAccumulated, setResetAccumulated] = useState(false);
  const [initialBaselineGB, setInitialBaselineGB] = useState('0');
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (!open) return;
    setError('');
    setLoading(true);
    setResetAccumulated(false);

    const hydrate = (q?: LocalTrafficQuota | null) => {
      if (!q) {
        setEnabled(false);
        setLimitGB('2000');
        setDirection('both');
        setResetDay('1');
        setBaselineGB('0');
        setInitialBaselineGB('0');
        return;
      }
      setEnabled(Boolean(q.enabled));
      setLimitGB(q.monthly_limit_bytes > 0 ? String(Number((q.monthly_limit_bytes / GIB).toFixed(2))) : '2000');
      setDirection((q.billing_direction || 'both') as LocalBillingDirection);
      setResetDay(String(q.reset_day || 1));
      const currentTotalUsedBytes = (q.baseline_used_bytes || 0) + (q.accumulated_bytes || 0);
      const bStr = currentTotalUsedBytes > 0 ? String(Number((currentTotalUsedBytes / GIB).toFixed(2))) : '0';
      setBaselineGB(bStr);
      setInitialBaselineGB(bStr);
    };

    hydrate(server.local_quota);
    void api.servers
      .getLocalQuota(server.id)
      .then((q) => hydrate(q))
      .catch(() => {
        // Keep initial state from server summary
      })
      .finally(() => setLoading(false));
  }, [open, server.id, server.local_quota]);

  if (!open) return null;

  const parsedLimitGB = Number(limitGB);
  const parsedBaselineGB = Number(baselineGB);
  const parsedResetDay = Number(resetDay);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError('');

    if (enabled && (!Number.isFinite(parsedLimitGB) || parsedLimitGB <= 0)) {
      setError('启用本机流量统计时，月流量总额必须大于 0 GB。');
      return;
    }
    if (!Number.isFinite(parsedBaselineGB) || parsedBaselineGB < 0) {
      setError('起始已用流量必须为非负数字。');
      return;
    }
    if (!Number.isInteger(parsedResetDay) || parsedResetDay < 1 || parsedResetDay > 31) {
      setError('每月重置日必须在 1 到 31 之间。');
      return;
    }

    const baselineChanged = baselineGB.trim() !== initialBaselineGB.trim();
    const shouldResetAccum = resetAccumulated || baselineChanged || !server.local_quota?.enabled;

    setSaving(true);
    try {
      await api.servers.updateLocalQuota(server.id, {
        enabled,
        monthly_limit_bytes: Math.round((Number.isFinite(parsedLimitGB) && parsedLimitGB > 0 ? parsedLimitGB : 0) * GIB),
        billing_direction: direction,
        reset_day: parsedResetDay,
        baseline_used_bytes: Math.round(parsedBaselineGB * GIB),
        reset_accumulated: shouldResetAccum,
      });
      onSaved();
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存本机流量配额失败');
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60 p-4 backdrop-blur-xs">
      <div className="w-full max-w-lg rounded-2xl border border-slate-200 bg-white p-6 shadow-2xl dark:border-slate-800 dark:bg-slate-900">
        <div className="flex items-center justify-between border-b border-slate-100 pb-4 dark:border-slate-800">
          <div className="flex items-center gap-2">
            <Gauge className="h-5 w-5 text-teal-600 dark:text-teal-400" />
            <h3 className="text-base font-semibold text-slate-900 dark:text-white">
              本机网卡月流量配额 · {server.name}
            </h3>
          </div>
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 hover:text-slate-600 dark:hover:bg-slate-800 dark:hover:text-slate-200"
          >
            <X className="h-5 w-5" />
          </button>
        </div>

        <div className="mt-4 flex items-start gap-2.5 rounded-xl border border-teal-200/80 bg-teal-50/70 p-3 text-xs text-teal-900 dark:border-teal-500/30 dark:bg-teal-500/10 dark:text-teal-200">
          <Info className="mt-0.5 h-4 w-4 shrink-0 text-teal-600 dark:text-teal-400" />
          <p className="leading-relaxed">
            <strong>优先级说明：</strong>
            当该服务器已成功同步运营商官方流量配额（如 RackNerd 工单放行或腾讯云轻量包）时，系统将<strong>自动优先使用官方数据</strong>；在官方接口未绑定或暂时受限时，自动启用此处的本机 Agent 网卡累计，同样支持流量趋势图与 80%/90%/95% 邮件告警。
          </p>
        </div>

        {loading ? (
          <div className="py-8 text-center text-sm text-slate-500">加载配置中...</div>
        ) : (
          <form onSubmit={handleSubmit} className="mt-4 space-y-4">
            <label className="flex cursor-pointer items-center justify-between rounded-xl border border-slate-200 bg-slate-50/70 px-4 py-3 dark:border-slate-800 dark:bg-slate-950/60">
              <div>
                <div className="text-sm font-medium text-slate-900 dark:text-white">
                  启用本机网卡月流量统计
                </div>
                <div className="text-xs text-slate-500 dark:text-slate-400">
                  按 Agent 每 5 秒采集的主网卡速率实时累计当月流量
                </div>
              </div>
              <input
                type="checkbox"
                checked={enabled}
                onChange={(e) => setEnabled(e.target.checked)}
                className="h-4 w-4 rounded border-slate-300 text-teal-600 focus:ring-teal-500"
              />
            </label>

            <div className="grid gap-4 sm:grid-cols-2">
              <div>
                <label className="block text-xs font-medium text-slate-700 dark:text-slate-300">
                  月流量总额（GB）
                </label>
                <input
                  type="number"
                  step="any"
                  min="0"
                  value={limitGB}
                  onChange={(e) => setLimitGB(e.target.value)}
                  placeholder="例如 2000"
                  className="mt-1 w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 focus:border-teal-500 focus:outline-none dark:border-slate-700 dark:bg-slate-950 dark:text-white"
                />
                {Number.isFinite(parsedLimitGB) && parsedLimitGB > 0 ? (
                  <p className="mt-1 text-[11px] text-slate-500 dark:text-slate-400">
                    约 {formatBytes(parsedLimitGB * GIB)}（按 1024 换算，2000 GB ≈ 1.95 TB）
                  </p>
                ) : null}
              </div>

              <div>
                <label className="block text-xs font-medium text-slate-700 dark:text-slate-300">
                  计费方向
                </label>
                <select
                  value={direction}
                  onChange={(e) => setDirection(e.target.value as LocalBillingDirection)}
                  className="mt-1 w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 focus:border-teal-500 focus:outline-none dark:border-slate-700 dark:bg-slate-950 dark:text-white"
                >
                  <option value="both">双向计费 (RX+TX，RackNerd 推荐)</option>
                  <option value="outbound">仅计出流量 (TX，腾讯云轻量口径)</option>
                  <option value="inbound">仅计入流量 (RX)</option>
                </select>
              </div>
            </div>

            <div className="grid gap-4 sm:grid-cols-2">
              <div>
                <label className="block text-xs font-medium text-slate-700 dark:text-slate-300">
                  每月重置日（1–31 日，UTC 00:00）
                </label>
                <input
                  type="number"
                  min="1"
                  max="31"
                  step="1"
                  value={resetDay}
                  onChange={(e) => setResetDay(e.target.value)}
                  className="mt-1 w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 focus:border-teal-500 focus:outline-none dark:border-slate-700 dark:bg-slate-950 dark:text-white"
                />
                <p className="mt-1 text-[11px] text-slate-500 dark:text-slate-400">
                  到日自动归零，小月自动对齐月末
                </p>
              </div>

              <div>
                <label className="block text-xs font-medium text-slate-700 dark:text-slate-300">
                  当前周期已用校准值（GB）
                </label>
                <input
                  type="number"
                  step="any"
                  min="0"
                  value={baselineGB}
                  onChange={(e) => setBaselineGB(e.target.value)}
                  placeholder="例如 1690（≈ 1.65 TB）"
                  className="mt-1 w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 focus:border-teal-500 focus:outline-none dark:border-slate-700 dark:bg-slate-950 dark:text-white"
                />
                <p className="mt-1 text-[11px] text-slate-500 dark:text-slate-400">
                  {Number.isFinite(parsedBaselineGB) && parsedBaselineGB > 0
                    ? `约 ${formatBytes(parsedBaselineGB * GIB)}，下个周期会自动清零`
                    : '填当前后台已用值即可无缝衔接，下个周期自动归零'}
                </p>
              </div>
            </div>

            {server.local_quota?.enabled ? (
              <label className="flex items-center gap-2 text-xs text-slate-600 dark:text-slate-400">
                <input
                  type="checkbox"
                  checked={resetAccumulated}
                  onChange={(e) => setResetAccumulated(e.target.checked)}
                  className="h-3.5 w-3.5 rounded border-slate-300 text-teal-600 focus:ring-teal-500"
                />
                <span>以当前填写的校准值作为新起点（重置本机已累计增量）</span>
              </label>
            ) : null}

            {error ? (
              <div className="rounded-lg border border-red-200 bg-red-50 px-3 py-2 text-xs text-red-700 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300">
                {error}
              </div>
            ) : null}

            <div className="flex justify-end gap-2 border-t border-slate-100 pt-4 dark:border-slate-800">
              <button
                type="button"
                onClick={onClose}
                className="rounded-lg border border-slate-200 bg-white px-4 py-2 text-xs font-medium text-slate-700 hover:bg-slate-50 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200"
              >
                取消
              </button>
              <button
                type="submit"
                disabled={saving}
                className="rounded-lg bg-teal-600 px-4 py-2 text-xs font-medium text-white hover:bg-teal-700 disabled:opacity-50"
              >
                {saving ? '保存中...' : '保存配置'}
              </button>
            </div>
          </form>
        )}
      </div>
    </div>
  );
}
