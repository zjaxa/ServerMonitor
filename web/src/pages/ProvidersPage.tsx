import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { Link } from 'react-router-dom';
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  Cloud,
  Copy,
  Link2,
  Pencil,
  Plus,
  RefreshCw,
  Search,
  Shield,
  Trash2,
  X,
} from 'lucide-react';
import { api } from '../api/client';
import { PageHeader } from '../components/Layout';
import { useApp } from '../contexts/AppContext';
import type {
  DiscoveredResource,
  ProviderAccount,
  ProviderBinding,
  ProviderType,
  ServerSummary,
} from '../types/models';
import {
  formatBytes,
  formatTimestamp,
  getProviderLabel,
  getResourceTypeLabel,
  preserveSecretValue,
} from '../utils/format';

const COMMON_TENCENT_REGIONS = [
  'ap-shanghai',
  'ap-guangzhou',
  'ap-beijing',
  'ap-hongkong',
  'ap-singapore',
  'ap-tokyo',
  'ap-seoul',
  'na-siliconvalley',
];

const FALLBACK_CAM_POLICY = JSON.stringify(
  {
    version: '2.0',
    statement: [
      {
        effect: 'allow',
        action: [
          'lighthouse:DescribeInstances',
          'lighthouse:DescribeInstancesTrafficPackages',
          'cvm:DescribeInstances',
          'monitor:GetMonitorData',
        ],
        resource: ['*'],
      },
    ],
  },
  null,
  2
);

export function ProvidersPage() {
  const { settings } = useApp();
  const [accounts, setAccounts] = useState<ProviderAccount[]>([]);
  const [bindings, setBindings] = useState<ProviderBinding[]>([]);
  const [servers, setServers] = useState<ServerSummary[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');

  const [testingId, setTestingId] = useState<number | null>(null);
  const [testResults, setTestResults] = useState<Record<number, { ok: boolean; text: string }>>({});
  const [syncingBindingId, setSyncingBindingId] = useState<number | null>(null);

  // CAM Policy Drawer/Modal
  const [camPolicyOpen, setCamPolicyOpen] = useState(false);
  const [camPolicyText, setCamPolicyText] = useState(FALLBACK_CAM_POLICY);
  const [camCopied, setCamCopied] = useState(false);

  // Account Form Modal
  const [accountModalOpen, setAccountModalOpen] = useState(false);
  const [editingAccount, setEditingAccount] = useState<ProviderAccount | null>(null);

  // Discover Modal (Tencent)
  const [discoverAccount, setDiscoverAccount] = useState<ProviderAccount | null>(null);

  // Manual Binding Modal (RackNerd / CVM / Lighthouse)
  const [bindingModalOpen, setBindingModalOpen] = useState(false);
  const [editingBinding, setEditingBinding] = useState<ProviderBinding | null>(null);
  const [defaultBindAccountId, setDefaultBindAccountId] = useState<number | null>(null);

  const loadAll = useCallback(async () => {
    setError('');
    try {
      const [accList, bindList, srvList] = await Promise.all([
        api.providers.listAccounts(),
        api.providers.listBindings(),
        api.servers.list(),
      ]);
      setAccounts(accList);
      setBindings(bindList);
      setServers(srvList);
    } catch (err) {
      setError(err instanceof Error ? err.message : '加载运营商配置失败');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const serverMap = useMemo(
    () => new Map(servers.map((s) => [s.id, s])),
    [servers]
  );
  const accountMap = useMemo(
    () => new Map(accounts.map((a) => [a.id, a])),
    [accounts]
  );

  const handleOpenCamPolicy = async () => {
    setCamPolicyOpen(true);
    setCamCopied(false);
    try {
      const text = await api.providers.tencentCamPolicy();
      if (text.trim()) setCamPolicyText(text);
    } catch {
      setCamPolicyText(FALLBACK_CAM_POLICY);
    }
  };

  const handleCopyCamPolicy = async () => {
    try {
      await navigator.clipboard.writeText(camPolicyText);
      setCamCopied(true);
      setTimeout(() => setCamCopied(false), 2000);
    } catch {
      setError('复制失败，请手动选中复制');
    }
  };

  const handleTestAccount = async (account: ProviderAccount) => {
    setTestingId(account.id);
    setTestResults((prev) => {
      const next = { ...prev };
      delete next[account.id];
      return next;
    });
    try {
      const res = await api.providers.testAccount(account.id);
      const ok = res.ok !== false && !res.error;
      setTestResults((prev) => ({
        ...prev,
        [account.id]: {
          ok,
          text: ok ? res.message || '凭据验证成功，连接正常' : res.error || '验证失败',
        },
      }));
    } catch (err) {
      setTestResults((prev) => ({
        ...prev,
        [account.id]: {
          ok: false,
          text: err instanceof Error ? err.message : '连接测试失败',
        },
      }));
    } finally {
      setTestingId(null);
    }
  };

  const handleDeleteAccount = async (account: ProviderAccount) => {
    if (!window.confirm(`确认删除运营商账号「${account.name}」？关联的绑定记录也会被移除。`)) {
      return;
    }
    try {
      await api.providers.deleteAccount(account.id);
      await loadAll();
    } catch (err) {
      setError(err instanceof Error ? err.message : '删除账号失败');
    }
  };

  const handleSyncBinding = async (binding: ProviderBinding) => {
    setSyncingBindingId(binding.id);
    setNotice('');
    setError('');
    try {
      await api.providers.syncBinding(binding.id);
      setNotice(`已完成实例 ${binding.external_id} 的立即同步。`);
      await loadAll();
    } catch (err) {
      setError(err instanceof Error ? err.message : '同步失败');
    } finally {
      setSyncingBindingId(null);
    }
  };

  const handleDeleteBinding = async (binding: ProviderBinding) => {
    if (!window.confirm(`确认解除服务器与实例「${binding.external_id}」的绑定？`)) {
      return;
    }
    try {
      await api.providers.deleteBinding(binding.id);
      await loadAll();
    } catch (err) {
      setError(err instanceof Error ? err.message : '解除绑定失败');
    }
  };

  return (
    <div className="space-y-6">
      <PageHeader
        title="运营商账号与实例绑定"
        subtitle="管理 RackNerd (SolusVM) 单机 API 凭据与腾讯云只读 CAM 账号，所有密钥均使用 AES-256-GCM 加密存储"
        actions={
          <>
            <button
              type="button"
              onClick={() => void handleOpenCamPolicy()}
              className="inline-flex items-center gap-1.5 rounded-lg border border-sky-200 bg-sky-50 px-3 py-2 text-xs font-medium text-sky-800 hover:bg-sky-100 dark:border-sky-500/30 dark:bg-sky-500/15 dark:text-sky-300 dark:hover:bg-sky-500/25"
            >
              <Shield className="h-4 w-4" />
              <span>只读 CAM 权限策略 JSON</span>
            </button>
            <button
              type="button"
              onClick={() => {
                setEditingAccount(null);
                setAccountModalOpen(true);
              }}
              className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-3.5 py-2 text-sm font-medium text-white shadow-xs hover:bg-indigo-700"
            >
              <Plus className="h-4 w-4" />
              <span>添加运营商账号</span>
            </button>
          </>
        }
      />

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

      {/* Accounts List */}
      <section className="space-y-3">
        <h2 className="text-sm font-semibold text-slate-900 dark:text-white">
          已配置的运营商凭据 ({accounts.length})
        </h2>

        {loading && accounts.length === 0 ? (
          <div className="grid gap-4 md:grid-cols-2">
            {[1, 2].map((n) => (
              <div
                key={n}
                className="h-40 animate-pulse rounded-xl border border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900"
              />
            ))}
          </div>
        ) : accounts.length === 0 ? (
          <div className="rounded-xl border border-dashed border-slate-300 bg-white/70 p-8 text-center dark:border-slate-700 dark:bg-slate-900/50">
            <Cloud className="mx-auto h-9 w-9 text-slate-300 dark:text-slate-600" />
            <p className="mt-2 text-sm font-medium text-slate-700 dark:text-slate-300">
              尚未添加运营商账号
            </p>
            <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
              支持 RackNerd (ctrl.racknerd.com Key/Hash) 与腾讯云只读 CAM 子账号 (Lighthouse &amp; CVM)。
            </p>
          </div>
        ) : (
          <div className="grid gap-4 md:grid-cols-2">
            {accounts.map((acc) => {
              const isTencent = acc.provider_type === 'tencent_cloud';
              const testRes = testResults[acc.id];
              const regions = Array.isArray(acc.config?.regions) ? acc.config.regions : [];
              const panelUrl =
                typeof acc.config?.panel_url === 'string' && acc.config.panel_url
                  ? acc.config.panel_url
                  : 'https://ctrl.racknerd.com';

              return (
                <div
                  key={acc.id}
                  className="flex flex-col justify-between rounded-xl border border-slate-200 bg-white p-5 shadow-xs dark:border-slate-800 dark:bg-slate-900"
                >
                  <div>
                    <div className="flex items-start justify-between gap-3">
                      <div className="space-y-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <span
                            className={`rounded-full px-2 py-0.5 text-[11px] font-semibold ${
                              isTencent
                                ? 'bg-sky-50 text-sky-700 dark:bg-sky-500/15 dark:text-sky-300'
                                : 'bg-indigo-50 text-indigo-700 dark:bg-indigo-500/15 dark:text-indigo-300'
                            }`}
                          >
                            {getProviderLabel(acc.provider_type)}
                          </span>
                          <h3 className="text-base font-semibold text-slate-900 dark:text-white">
                            {acc.name}
                          </h3>
                          {!acc.enabled ? (
                            <span className="rounded bg-slate-100 px-1.5 py-0.5 text-[11px] text-slate-500 dark:bg-slate-800 dark:text-slate-400">
                              已停用
                            </span>
                          ) : null}
                        </div>

                        <div className="text-xs text-slate-500 dark:text-slate-400">
                          {isTencent ? (
                            <span>
                              扫描地域：{regions.length > 0 ? regions.join(', ') : '未选择地域'}
                            </span>
                          ) : (
                            <span className="font-mono">面板地址：{panelUrl}</span>
                          )}
                        </div>
                      </div>

                      <div className="flex items-center gap-1">
                        <button
                          type="button"
                          title="编辑账号"
                          onClick={() => {
                            setEditingAccount(acc);
                            setAccountModalOpen(true);
                          }}
                          className="rounded-lg p-1.5 text-slate-400 hover:bg-slate-100 hover:text-slate-700 dark:hover:bg-slate-800 dark:hover:text-slate-200"
                        >
                          <Pencil className="h-4 w-4" />
                        </button>
                        <button
                          type="button"
                          title="删除账号"
                          onClick={() => void handleDeleteAccount(acc)}
                          className="rounded-lg p-1.5 text-slate-400 hover:bg-red-50 hover:text-red-600 dark:hover:bg-red-500/15 dark:hover:text-red-400"
                        >
                          <Trash2 className="h-4 w-4" />
                        </button>
                      </div>
                    </div>

                    {/* Masked credential display */}
                    {acc.credentials && Object.keys(acc.credentials).length > 0 ? (
                      <div className="mt-3 flex flex-wrap gap-2">
                        {Object.entries(acc.credentials).map(([k, v]) => (
                          <span
                            key={k}
                            className="inline-flex items-center gap-1 rounded bg-slate-100 px-2 py-0.5 font-mono text-[11px] text-slate-600 dark:bg-slate-800 dark:text-slate-300"
                          >
                            <span className="text-slate-400">{k}:</span>
                            <span>{v || '********'}</span>
                          </span>
                        ))}
                      </div>
                    ) : null}

                    {testRes ? (
                      <div
                        className={`mt-3 flex items-center gap-1.5 rounded-lg px-3 py-2 text-xs ${
                          testRes.ok
                            ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300'
                            : 'bg-red-50 text-red-700 dark:bg-red-500/15 dark:text-red-300'
                        }`}
                      >
                        {testRes.ok ? (
                          <CheckCircle2 className="h-4 w-4 shrink-0" />
                        ) : (
                          <AlertTriangle className="h-4 w-4 shrink-0" />
                        )}
                        <span className="break-all">{testRes.text}</span>
                      </div>
                    ) : null}
                  </div>

                  <div className="mt-4 flex flex-wrap items-center gap-2 border-t border-slate-100 pt-3 dark:border-slate-800">
                    <button
                      type="button"
                      disabled={testingId === acc.id}
                      onClick={() => void handleTestAccount(acc)}
                      className="inline-flex items-center gap-1.5 rounded-lg border border-slate-200 bg-white px-3 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-50 disabled:opacity-50 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200 dark:hover:bg-slate-700"
                    >
                      <RefreshCw
                        className={`h-3.5 w-3.5 ${testingId === acc.id ? 'animate-spin' : ''}`}
                      />
                      <span>{testingId === acc.id ? '测试中...' : '测试连接'}</span>
                    </button>

                    {isTencent ? (
                      <button
                        type="button"
                        onClick={() => setDiscoverAccount(acc)}
                        className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-sky-700"
                      >
                        <Search className="h-3.5 w-3.5" />
                        <span>发现并绑定实例</span>
                      </button>
                    ) : (
                      <button
                        type="button"
                        onClick={() => {
                          setEditingBinding(null);
                          setDefaultBindAccountId(acc.id);
                          setBindingModalOpen(true);
                        }}
                        className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-700"
                      >
                        <Link2 className="h-3.5 w-3.5" />
                        <span>绑定到服务器</span>
                      </button>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </section>

      {/* Bindings Table */}
      <section className="rounded-xl border border-slate-200 bg-white p-5 shadow-xs dark:border-slate-800 dark:bg-slate-900">
        <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 className="text-sm font-semibold text-slate-900 dark:text-white">
              服务器 ↔ 运营商实例绑定关系 ({bindings.length})
            </h2>
            <p className="text-xs text-slate-500 dark:text-slate-400">
              默认每 5 分钟自动拉取官方流量与云监控数据；CVM 实例可在此配置自定义月流量预算上限。
            </p>
          </div>
          {accounts.length > 0 && servers.length > 0 ? (
            <button
              type="button"
              onClick={() => {
                setEditingBinding(null);
                setDefaultBindAccountId(accounts[0].id);
                setBindingModalOpen(true);
              }}
              className="inline-flex items-center gap-1 rounded-lg border border-slate-200 px-3 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-50 dark:border-slate-700 dark:text-slate-200 dark:hover:bg-slate-800"
            >
              <Link2 className="h-3.5 w-3.5" />
              <span>手动新增绑定</span>
            </button>
          ) : null}
        </div>

        {bindings.length === 0 ? (
          <p className="py-8 text-center text-sm text-slate-500 dark:text-slate-400">
            暂无实例绑定记录
          </p>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left text-xs">
              <thead>
                <tr className="border-b border-slate-200 text-slate-500 dark:border-slate-800 dark:text-slate-400">
                  <th className="py-2 pr-3 font-medium">逻辑服务器</th>
                  <th className="py-2 pr-3 font-medium">运营商账号</th>
                  <th className="py-2 pr-3 font-medium">资源类型 / 实例 ID</th>
                  <th className="py-2 pr-3 font-medium">地域 / 计费模式</th>
                  <th className="py-2 pr-3 font-medium">自定义月预算</th>
                  <th className="py-2 pr-3 font-medium">最近同步</th>
                  <th className="py-2 text-right font-medium">操作</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-100 dark:divide-slate-800">
                {bindings.map((b) => {
                  const srv = serverMap.get(b.server_id);
                  const acc = accountMap.get(b.account_id);
                  return (
                    <tr key={b.id}>
                      <td className="py-3 pr-3 font-medium">
                        {srv ? (
                          <Link
                            to={`/servers/${srv.id}`}
                            className="text-indigo-600 hover:underline dark:text-indigo-400"
                          >
                            {srv.name}
                          </Link>
                        ) : (
                          `Server #${b.server_id}`
                        )}
                      </td>
                      <td className="py-3 pr-3 text-slate-700 dark:text-slate-300">
                        {acc?.name || b.account_name || `账号 #${b.account_id}`}
                      </td>
                      <td className="py-3 pr-3">
                        <div className="font-medium text-slate-800 dark:text-slate-200">
                          {getResourceTypeLabel(b.resource_type)}
                        </div>
                        <div className="font-mono text-[11px] text-slate-500">
                          {b.external_id}
                        </div>
                      </td>
                      <td className="py-3 pr-3 text-slate-600 dark:text-slate-300">
                        <div>{b.region || '—'}</div>
                        <div className="font-mono text-[11px] text-slate-400">
                          {b.billing_mode || '—'}
                        </div>
                      </td>
                      <td className="py-3 pr-3 tabular-nums text-slate-600 dark:text-slate-300">
                        {b.custom_monthly_quota_bytes && b.custom_monthly_quota_bytes > 0
                          ? formatBytes(b.custom_monthly_quota_bytes)
                          : '—'}
                      </td>
                      <td className="py-3 pr-3">
                        <div className="flex items-center gap-1.5">
                          <span
                            className={`h-2 w-2 rounded-full ${
                              b.last_sync_status === 'ok'
                                ? 'bg-emerald-500'
                                : b.last_sync_status === 'error'
                                  ? 'bg-red-500'
                                  : 'bg-slate-400'
                            }`}
                          />
                          <span className="tabular-nums text-slate-600 dark:text-slate-300">
                            {formatTimestamp(b.last_sync_at, settings.timezone)}
                          </span>
                        </div>
                        {b.last_sync_status === 'error' && b.last_sync_error ? (
                          <div className="mt-0.5 max-w-xs truncate text-[11px] text-red-600 dark:text-red-400">
                            {b.last_sync_error}
                          </div>
                        ) : null}
                      </td>
                      <td className="py-3 text-right">
                        <div className="inline-flex items-center gap-1">
                          <button
                            type="button"
                            disabled={syncingBindingId === b.id}
                            onClick={() => void handleSyncBinding(b)}
                            className="inline-flex items-center gap-1 rounded-lg border border-slate-200 px-2 py-1 text-[11px] font-medium text-slate-700 hover:bg-slate-50 disabled:opacity-50 dark:border-slate-700 dark:text-slate-200 dark:hover:bg-slate-800"
                          >
                            <RefreshCw
                              className={`h-3 w-3 ${
                                syncingBindingId === b.id ? 'animate-spin' : ''
                              }`}
                            />
                            同步
                          </button>
                          <button
                            type="button"
                            onClick={() => {
                              setEditingBinding(b);
                              setDefaultBindAccountId(b.account_id);
                              setBindingModalOpen(true);
                            }}
                            className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 hover:text-slate-700 dark:hover:bg-slate-800"
                            title="编辑绑定"
                          >
                            <Pencil className="h-3.5 w-3.5" />
                          </button>
                          <button
                            type="button"
                            onClick={() => void handleDeleteBinding(b)}
                            className="rounded-lg p-1 text-slate-400 hover:bg-red-50 hover:text-red-600 dark:hover:bg-red-500/15 dark:hover:text-red-400"
                            title="解除绑定"
                          >
                            <Trash2 className="h-3.5 w-3.5" />
                          </button>
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {/* Read-Only CAM Policy Modal */}
      {camPolicyOpen ? (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60 p-4 backdrop-blur-xs">
          <div className="w-full max-w-2xl rounded-2xl border border-slate-200 bg-white shadow-xl dark:border-slate-800 dark:bg-slate-900">
            <div className="flex items-center justify-between border-b border-slate-200 px-5 py-4 dark:border-slate-800">
              <div className="flex items-center gap-2">
                <Shield className="h-5 w-5 text-sky-500" />
                <h3 className="text-base font-semibold text-slate-900 dark:text-white">
                  腾讯云最小权限只读 CAM 策略 JSON
                </h3>
              </div>
              <button
                type="button"
                onClick={() => setCamPolicyOpen(false)}
                className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800"
              >
                <X className="h-4 w-4" />
              </button>
            </div>
            <div className="space-y-3 p-5">
              <p className="text-xs text-slate-600 dark:text-slate-400">
                强烈建议在腾讯云 CAM 控制台创建独立子账号，按下方最小只读策略授权（仅允许查询轻量/CVM 实例列表、流量包及云监控数据，不含任何修改或开关机权限）。
              </p>
              <div className="relative">
                <pre className="max-h-80 overflow-auto rounded-xl border border-slate-200 bg-slate-950 p-4 font-mono text-xs text-slate-100 dark:border-slate-800">
                  {camPolicyText}
                </pre>
                <button
                  type="button"
                  onClick={() => void handleCopyCamPolicy()}
                  className="absolute right-3 top-3 inline-flex items-center gap-1 rounded-lg bg-slate-800 px-2.5 py-1.5 text-xs font-medium text-white hover:bg-slate-700"
                >
                  {camCopied ? (
                    <>
                      <Check className="h-3.5 w-3.5 text-emerald-400" />
                      <span>已复制</span>
                    </>
                  ) : (
                    <>
                      <Copy className="h-3.5 w-3.5" />
                      <span>一键复制 JSON</span>
                    </>
                  )}
                </button>
              </div>
            </div>
          </div>
        </div>
      ) : null}

      <ProviderAccountModal
        open={accountModalOpen}
        editing={editingAccount}
        onClose={() => setAccountModalOpen(false)}
        onSaved={() => {
          setAccountModalOpen(false);
          void loadAll();
        }}
      />

      <TencentDiscoverModal
        account={discoverAccount}
        servers={servers}
        onClose={() => setDiscoverAccount(null)}
        onBound={() => {
          setDiscoverAccount(null);
          setNotice('已绑定所选腾讯云实例并触发后台初始数据拉取。');
          void loadAll();
        }}
      />

      <BindingModal
        open={bindingModalOpen}
        editing={editingBinding}
        defaultAccountId={defaultBindAccountId}
        accounts={accounts}
        servers={servers}
        onClose={() => setBindingModalOpen(false)}
        onSaved={() => {
          setBindingModalOpen(false);
          void loadAll();
        }}
      />
    </div>
  );
}

function ProviderAccountModal({
  open,
  editing,
  onClose,
  onSaved,
}: {
  open: boolean;
  editing: ProviderAccount | null;
  onClose: () => void;
  onSaved: () => void;
}) {
  const [providerType, setProviderType] = useState<ProviderType>('racknerd_solusvm');
  const [name, setName] = useState('');
  const [enabled, setEnabled] = useState(true);

  // RackNerd
  const [panelUrl, setPanelUrl] = useState('https://ctrl.racknerd.com');
  const [rnKey, setRnKey] = useState('');
  const [rnHash, setRnHash] = useState('');

  // Tencent
  const [tcSecretId, setTcSecretId] = useState('');
  const [tcSecretKey, setTcSecretKey] = useState('');
  const [selectedRegions, setSelectedRegions] = useState<string[]>(['ap-shanghai', 'ap-guangzhou']);
  const [customRegion, setCustomRegion] = useState('');

  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (!open) return;
    setError('');
    if (editing) {
      setProviderType(editing.provider_type);
      setName(editing.name);
      setEnabled(editing.enabled);
      setPanelUrl(
        typeof editing.config?.panel_url === 'string' && editing.config.panel_url
          ? editing.config.panel_url
          : 'https://ctrl.racknerd.com'
      );
      // Leave secret inputs blank on edit so untouched masked secrets are never overwritten
      setRnKey('');
      setRnHash('');
      setTcSecretId('');
      setTcSecretKey('');
      const regs = Array.isArray(editing.config?.regions)
        ? (editing.config.regions as string[])
        : ['ap-shanghai'];
      setSelectedRegions(regs);
    } else {
      setProviderType('racknerd_solusvm');
      setName('');
      setEnabled(true);
      setPanelUrl('https://ctrl.racknerd.com');
      setRnKey('');
      setRnHash('');
      setTcSecretId('');
      setTcSecretKey('');
      setSelectedRegions(['ap-shanghai', 'ap-guangzhou']);
    }
    setCustomRegion('');
  }, [open, editing]);

  if (!open) return null;

  const toggleRegion = (reg: string) => {
    setSelectedRegions((prev) =>
      prev.includes(reg) ? prev.filter((r) => r !== reg) : [...prev, reg]
    );
  };

  const addCustomRegion = () => {
    const r = customRegion.trim();
    if (!r) return;
    if (!selectedRegions.includes(r)) {
      setSelectedRegions((prev) => [...prev, r]);
    }
    setCustomRegion('');
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError('');
    if (!name.trim()) {
      setError('请输入账号备注名称');
      return;
    }

    let credentials: Record<string, string> = {};
    let config: Record<string, unknown> = {};

    if (providerType === 'racknerd_solusvm') {
      const cleanKey = editing
        ? preserveSecretValue(rnKey, editing.credentials?.key)
        : rnKey.trim();
      const cleanHash = editing
        ? preserveSecretValue(rnHash, editing.credentials?.hash)
        : rnHash.trim();

      if (!editing && (!cleanKey || !cleanHash)) {
        setError('请填写 RackNerd API Key 与 API Hash');
        return;
      }
      credentials = {
        key: cleanKey,
        hash: cleanHash,
        panel_url: panelUrl.trim() || 'https://ctrl.racknerd.com',
      };
      config = {
        panel_url: panelUrl.trim() || 'https://ctrl.racknerd.com',
      };
    } else {
      const cleanId = editing
        ? preserveSecretValue(tcSecretId, editing.credentials?.secret_id)
        : tcSecretId.trim();
      const cleanKey = editing
        ? preserveSecretValue(tcSecretKey, editing.credentials?.secret_key)
        : tcSecretKey.trim();

      if (!editing && (!cleanId || !cleanKey)) {
        setError('请填写腾讯云 SecretId 与 SecretKey');
        return;
      }
      if (selectedRegions.length === 0) {
        setError('请至少选择一个腾讯云地域');
        return;
      }
      credentials = {
        secret_id: cleanId,
        secret_key: cleanKey,
      };
      config = {
        regions: selectedRegions,
      };
    }

    setSaving(true);
    try {
      if (editing) {
        await api.providers.updateAccount(editing.id, {
          name: name.trim(),
          enabled,
          credentials,
          config,
        });
      } else {
        await api.providers.createAccount({
          provider_type: providerType,
          name: name.trim(),
          enabled,
          credentials,
          config,
        });
      }
      onSaved();
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存账号失败');
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60 p-4 backdrop-blur-xs">
      <div className="max-h-[90vh] w-full max-w-lg overflow-y-auto rounded-2xl border border-slate-200 bg-white shadow-xl dark:border-slate-800 dark:bg-slate-900">
        <div className="flex items-center justify-between border-b border-slate-200 px-5 py-4 dark:border-slate-800">
          <h3 className="text-base font-semibold text-slate-900 dark:text-white">
            {editing ? '编辑运营商账号' : '添加运营商账号'}
          </h3>
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800"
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

          <div>
            <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
              运营商类型
            </label>
            <select
              disabled={Boolean(editing)}
              value={providerType}
              onChange={(e) => setProviderType(e.target.value as ProviderType)}
              className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm disabled:opacity-60 dark:border-slate-700 dark:bg-slate-950"
            >
              <option value="racknerd_solusvm">RackNerd (SolusVM 单机 API)</option>
              <option value="tencent_cloud">腾讯云 (Lighthouse &amp; CVM 只读 CAM)</option>
            </select>
          </div>

          <div>
            <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
              账号备注名称 *
            </label>
            <input
              type="text"
              required
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder={
                providerType === 'racknerd_solusvm' ? '例如 RackNerd-ddrn0' : '例如 腾讯云主账号只读'
              }
              className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm dark:border-slate-700 dark:bg-slate-950"
            />
          </div>

          {editing ? (
            <div className="rounded-lg border border-indigo-200 bg-indigo-50/70 px-3 py-2 text-xs text-indigo-800 dark:border-indigo-500/30 dark:bg-indigo-500/10 dark:text-indigo-200">
              安全保护：编辑模式下密钥输入框默认留空，留空或未修改的脱敏占位符不会覆盖已加密保存的原密钥。
            </div>
          ) : null}

          {providerType === 'racknerd_solusvm' ? (
            <div className="space-y-3">
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                  SolusVM 面板地址
                </label>
                <input
                  type="url"
                  value={panelUrl}
                  onChange={(e) => setPanelUrl(e.target.value)}
                  placeholder="https://ctrl.racknerd.com"
                  className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-sm dark:border-slate-700 dark:bg-slate-950"
                />
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                  API Key {editing ? `（已保存：${editing.credentials?.key || '********'}）` : '*'}
                </label>
                <input
                  type="password"
                  value={rnKey}
                  onChange={(e) => setRnKey(e.target.value)}
                  placeholder={editing ? '留空保持原 API Key 不变' : '在 ctrl.racknerd.com 左侧 API 菜单获取'}
                  className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-sm dark:border-slate-700 dark:bg-slate-950"
                />
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                  API Hash {editing ? `（已保存：${editing.credentials?.hash || '********'}）` : '*'}
                </label>
                <input
                  type="password"
                  value={rnHash}
                  onChange={(e) => setRnHash(e.target.value)}
                  placeholder={editing ? '留空保持原 API Hash 不变' : '40 位十六进制 API Hash'}
                  className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-sm dark:border-slate-700 dark:bg-slate-950"
                />
              </div>
            </div>
          ) : (
            <div className="space-y-3">
              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                  SecretId{' '}
                  {editing ? `（已保存：${editing.credentials?.secret_id || '********'}）` : '*'}
                </label>
                <input
                  type="password"
                  value={tcSecretId}
                  onChange={(e) => setTcSecretId(e.target.value)}
                  placeholder={editing ? '留空保持原 SecretId 不变' : 'AKID...'}
                  className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-sm dark:border-slate-700 dark:bg-slate-950"
                />
              </div>

              <div>
                <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                  SecretKey{' '}
                  {editing ? `（已保存：${editing.credentials?.secret_key || '********'}）` : '*'}
                </label>
                <input
                  type="password"
                  value={tcSecretKey}
                  onChange={(e) => setTcSecretKey(e.target.value)}
                  placeholder={editing ? '留空保持原 SecretKey 不变' : '请输入只读 CAM 子账号 SecretKey'}
                  className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-sm dark:border-slate-700 dark:bg-slate-950"
                />
              </div>

              <div>
                <label className="mb-1.5 block text-xs font-medium text-slate-700 dark:text-slate-300">
                  扫描地域列表
                </label>
                <div className="flex flex-wrap gap-1.5">
                  {Array.from(new Set([...COMMON_TENCENT_REGIONS, ...selectedRegions])).map(
                    (reg) => (
                      <button
                        key={reg}
                        type="button"
                        onClick={() => toggleRegion(reg)}
                        className={`rounded-md border px-2 py-1 font-mono text-xs transition-colors ${
                          selectedRegions.includes(reg)
                            ? 'border-sky-500 bg-sky-50 text-sky-700 dark:border-sky-400 dark:bg-sky-500/15 dark:text-sky-300'
                            : 'border-slate-200 text-slate-600 dark:border-slate-700 dark:text-slate-400'
                        }`}
                      >
                        {reg}
                      </button>
                    )
                  )}
                </div>
                <div className="mt-2 flex gap-2">
                  <input
                    type="text"
                    value={customRegion}
                    onChange={(e) => setCustomRegion(e.target.value)}
                    placeholder="添加其他地域，如 eu-frankfurt"
                    className="flex-1 rounded-lg border border-slate-300 bg-white px-2.5 py-1.5 font-mono text-xs dark:border-slate-700 dark:bg-slate-950"
                  />
                  <button
                    type="button"
                    onClick={addCustomRegion}
                    className="rounded-lg border border-slate-200 px-3 py-1.5 text-xs font-medium hover:bg-slate-50 dark:border-slate-700 dark:hover:bg-slate-800"
                  >
                    添加
                  </button>
                </div>
              </div>
            </div>
          )}

          <label className="inline-flex cursor-pointer items-center gap-2 text-sm text-slate-700 dark:text-slate-300">
            <input
              type="checkbox"
              checked={enabled}
              onChange={(e) => setEnabled(e.target.checked)}
              className="h-4 w-4 rounded border-slate-300 text-indigo-600"
            />
            <span>启用此账号自动轮询</span>
          </label>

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
              {saving ? '保存中...' : '保存账号'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}

function TencentDiscoverModal({
  account,
  servers,
  onClose,
  onBound,
}: {
  account: ProviderAccount | null;
  servers: ServerSummary[];
  onClose: () => void;
  onBound: () => void;
}) {
  const [resources, setResources] = useState<DiscoveredResource[]>([]);
  const [loading, setLoading] = useState(false);
  const [bindingKey, setBindingKey] = useState<string | null>(null);
  const [targetByExtId, setTargetByExtId] = useState<Record<string, string>>({});
  const [budgetGbByExtId, setBudgetGbByExtId] = useState<Record<string, string>>({});
  const [error, setError] = useState('');

  useEffect(() => {
    if (!account) return;
    setLoading(true);
    setError('');
    setResources([]);
    api.providers
      .discoverAccount(account.id)
      .then((list) => {
        setResources(list);
      })
      .catch((err) => {
        setError(err instanceof Error ? err.message : '自动发现实例失败');
      })
      .finally(() => setLoading(false));
  }, [account]);

  if (!account) return null;

  const handleBind = async (res: DiscoveredResource) => {
    setBindingKey(res.external_id);
    setError('');
    try {
      const targetVal = targetByExtId[res.external_id] || 'new';
      let serverId: number;
      if (targetVal === 'new') {
        const created = await api.servers.create({
          name: res.name || res.external_id,
          group_tag: res.resource_type === 'tc_lighthouse' ? '腾讯云轻量' : '腾讯云CVM',
          display_ip: res.public_ip || '',
          region: res.region,
          notes: `自动发现导入 (${res.external_id})`,
        });
        serverId = created.server.id;
      } else {
        serverId = Number(targetVal);
      }

      const budgetGb = Number(budgetGbByExtId[res.external_id] || '0');
      const customQuotaBytes =
        res.resource_type === 'tc_cvm' && Number.isFinite(budgetGb) && budgetGb > 0
          ? Math.round(budgetGb * 1024 ** 3)
          : null;

      await api.providers.createBinding({
        server_id: serverId,
        account_id: account.id,
        resource_type: res.resource_type,
        external_id: res.external_id,
        region: res.region,
        billing_mode: res.billing_mode || '',
        custom_monthly_quota_bytes: customQuotaBytes,
        poll_interval_sec: 300,
      });
      onBound();
    } catch (err) {
      setError(err instanceof Error ? err.message : '绑定实例失败');
    } finally {
      setBindingKey(null);
    }
  };

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60 p-4 backdrop-blur-xs">
      <div className="max-h-[88vh] w-full max-w-3xl overflow-y-auto rounded-2xl border border-slate-200 bg-white shadow-xl dark:border-slate-800 dark:bg-slate-900">
        <div className="flex items-center justify-between border-b border-slate-200 px-5 py-4 dark:border-slate-800">
          <div>
            <h3 className="text-base font-semibold text-slate-900 dark:text-white">
              腾讯云实例自动发现 · {account.name}
            </h3>
            <p className="text-xs text-slate-500 dark:text-slate-400">
              从所选地域自动拉取 Lighthouse 与 CVM 实例，支持一键新建或绑定已有服务器。
            </p>
          </div>
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="p-5">
          {error ? (
            <div className="mb-4 rounded-lg border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-700 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300">
              {error}
            </div>
          ) : null}

          {loading ? (
            <div className="py-12 text-center text-sm text-slate-500">
              正在调用腾讯云只读 API 发现实例...
            </div>
          ) : resources.length === 0 ? (
            <div className="py-12 text-center text-sm text-slate-500">
              所选地域下未发现 Lighthouse 或 CVM 实例，请检查账号地域配置或 CAM 权限。
            </div>
          ) : (
            <div className="space-y-3">
              {resources.map((res) => (
                <div
                  key={`${res.region}-${res.external_id}`}
                  className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-slate-200 bg-slate-50/70 p-4 dark:border-slate-800 dark:bg-slate-950/60"
                >
                  <div className="space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="rounded bg-sky-100 px-1.5 py-0.5 text-[11px] font-medium text-sky-800 dark:bg-sky-500/20 dark:text-sky-300">
                        {getResourceTypeLabel(res.resource_type)}
                      </span>
                      <span className="font-semibold text-slate-900 dark:text-white">
                        {res.name || res.external_id}
                      </span>
                      <span className="font-mono text-xs text-slate-500">{res.external_id}</span>
                    </div>
                    <div className="flex flex-wrap items-center gap-3 text-xs text-slate-500">
                      <span>地域：{res.region}</span>
                      <span className="font-mono">IP：{res.public_ip || '无公网 IP'}</span>
                      <span>计费：{res.billing_mode || '默认'}</span>
                      {res.max_bandwidth_mbps > 0 ? (
                        <span>带宽上限：{res.max_bandwidth_mbps} Mbps</span>
                      ) : null}
                    </div>
                  </div>

                  <div className="flex flex-wrap items-center gap-2">
                    <select
                      value={targetByExtId[res.external_id] || 'new'}
                      onChange={(e) =>
                        setTargetByExtId((prev) => ({
                          ...prev,
                          [res.external_id]: e.target.value,
                        }))
                      }
                      className="rounded-lg border border-slate-300 bg-white px-2.5 py-1.5 text-xs dark:border-slate-700 dark:bg-slate-900"
                    >
                      <option value="new">+ 新建逻辑服务器</option>
                      {servers.map((s) => (
                        <option key={s.id} value={String(s.id)}>
                          绑定到：{s.name}
                        </option>
                      ))}
                    </select>

                    {res.resource_type === 'tc_cvm' ? (
                      <input
                        type="number"
                        min={0}
                        placeholder="月预算 GB (可选)"
                        value={budgetGbByExtId[res.external_id] || ''}
                        onChange={(e) =>
                          setBudgetGbByExtId((prev) => ({
                            ...prev,
                            [res.external_id]: e.target.value,
                          }))
                        }
                        className="w-32 rounded-lg border border-slate-300 bg-white px-2 py-1.5 text-xs dark:border-slate-700 dark:bg-slate-900"
                      />
                    ) : null}

                    <button
                      type="button"
                      disabled={bindingKey === res.external_id}
                      onClick={() => void handleBind(res)}
                      className="rounded-lg bg-indigo-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-700 disabled:opacity-50"
                    >
                      {bindingKey === res.external_id ? '绑定中...' : '绑定'}
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

function BindingModal({
  open,
  editing,
  defaultAccountId,
  accounts,
  servers,
  onClose,
  onSaved,
}: {
  open: boolean;
  editing: ProviderBinding | null;
  defaultAccountId: number | null;
  accounts: ProviderAccount[];
  servers: ServerSummary[];
  onClose: () => void;
  onSaved: () => void;
}) {
  const [serverId, setServerId] = useState<number>(servers[0]?.id ?? 0);
  const [accountId, setAccountId] = useState<number>(defaultAccountId ?? accounts[0]?.id ?? 0);
  const [resourceType, setResourceType] =
    useState<ProviderBinding['resource_type']>('solusvm_vps');
  const [externalId, setExternalId] = useState('');
  const [region, setRegion] = useState('');
  const [billingMode, setBillingMode] = useState('monthly_package');
  const [customBudgetGb, setCustomBudgetGb] = useState('');
  const [pollIntervalSec, setPollIntervalSec] = useState(300);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (!open) return;
    setError('');
    if (editing) {
      setServerId(editing.server_id);
      setAccountId(editing.account_id);
      setResourceType(editing.resource_type);
      setExternalId(editing.external_id);
      setRegion(editing.region);
      setBillingMode(editing.billing_mode);
      setCustomBudgetGb(
        editing.custom_monthly_quota_bytes && editing.custom_monthly_quota_bytes > 0
          ? String(Math.round(editing.custom_monthly_quota_bytes / 1024 ** 3))
          : ''
      );
      setPollIntervalSec(editing.poll_interval_sec || 300);
    } else {
      const accId = defaultAccountId ?? accounts[0]?.id ?? 0;
      const acc = accounts.find((a) => a.id === accId);
      setServerId(servers[0]?.id ?? 0);
      setAccountId(accId);
      setResourceType(acc?.provider_type === 'tencent_cloud' ? 'tc_lighthouse' : 'solusvm_vps');
      setExternalId(acc?.provider_type === 'racknerd_solusvm' ? `solusvm-${accId}` : '');
      setRegion('');
      setBillingMode('monthly_package');
      setCustomBudgetGb('');
      setPollIntervalSec(300);
    }
  }, [open, editing, defaultAccountId, accounts, servers]);

  if (!open) return null;

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError('');
    const gb = Number(customBudgetGb);
    const customQuotaBytes =
      customBudgetGb.trim() && Number.isFinite(gb) && gb > 0 ? Math.round(gb * 1024 ** 3) : null;

    setSaving(true);
    try {
      if (editing) {
        await api.providers.updateBinding(editing.id, {
          region: region.trim(),
          billing_mode: billingMode.trim(),
          custom_monthly_quota_bytes: customQuotaBytes,
          poll_interval_sec: Math.max(60, Number(pollIntervalSec) || 300),
        });
      } else {
        if (!serverId || !accountId) {
          setError('请选择服务器与运营商账号');
          setSaving(false);
          return;
        }
        await api.providers.createBinding({
          server_id: serverId,
          account_id: accountId,
          resource_type: resourceType,
          external_id: externalId.trim() || `res-${Date.now()}`,
          region: region.trim(),
          billing_mode: billingMode.trim(),
          custom_monthly_quota_bytes: customQuotaBytes,
          poll_interval_sec: Math.max(60, Number(pollIntervalSec) || 300),
        });
      }
      onSaved();
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存绑定失败');
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60 p-4 backdrop-blur-xs">
      <div className="w-full max-w-lg rounded-2xl border border-slate-200 bg-white shadow-xl dark:border-slate-800 dark:bg-slate-900">
        <div className="flex items-center justify-between border-b border-slate-200 px-5 py-4 dark:border-slate-800">
          <h3 className="text-base font-semibold text-slate-900 dark:text-white">
            {editing ? '编辑实例绑定' : '绑定服务器到运营商实例'}
          </h3>
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800"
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

          <div className="grid gap-3 sm:grid-cols-2">
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                逻辑服务器
              </label>
              <select
                disabled={Boolean(editing)}
                value={serverId}
                onChange={(e) => setServerId(Number(e.target.value))}
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm disabled:opacity-60 dark:border-slate-700 dark:bg-slate-950"
              >
                {servers.map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.name}
                  </option>
                ))}
              </select>
            </div>
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                运营商账号
              </label>
              <select
                disabled={Boolean(editing)}
                value={accountId}
                onChange={(e) => {
                  const id = Number(e.target.value);
                  setAccountId(id);
                  const acc = accounts.find((a) => a.id === id);
                  if (acc?.provider_type === 'racknerd_solusvm') {
                    setResourceType('solusvm_vps');
                  } else if (acc?.provider_type === 'tencent_cloud') {
                    setResourceType('tc_lighthouse');
                  }
                }}
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm disabled:opacity-60 dark:border-slate-700 dark:bg-slate-950"
              >
                {accounts.map((a) => (
                  <option key={a.id} value={a.id}>
                    {a.name} ({getProviderLabel(a.provider_type)})
                  </option>
                ))}
              </select>
            </div>
          </div>

          <div className="grid gap-3 sm:grid-cols-2">
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                资源类型
              </label>
              <select
                disabled={Boolean(editing)}
                value={resourceType}
                onChange={(e) =>
                  setResourceType(e.target.value as ProviderBinding['resource_type'])
                }
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm disabled:opacity-60 dark:border-slate-700 dark:bg-slate-950"
              >
                <option value="solusvm_vps">RackNerd SolusVM VPS</option>
                <option value="tc_lighthouse">腾讯云 轻量 (Lighthouse)</option>
                <option value="tc_cvm">腾讯云 云服务器 (CVM)</option>
              </select>
            </div>
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                实例 ID (External ID)
              </label>
              <input
                type="text"
                disabled={Boolean(editing)}
                value={externalId}
                onChange={(e) => setExternalId(e.target.value)}
                placeholder="如 lhins-xxx / ins-xxx / vserverid"
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-sm disabled:opacity-60 dark:border-slate-700 dark:bg-slate-950"
              />
            </div>
          </div>

          <div className="grid gap-3 sm:grid-cols-2">
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                地域
              </label>
              <input
                type="text"
                value={region}
                onChange={(e) => setRegion(e.target.value)}
                placeholder="如 New York / ap-shanghai"
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm dark:border-slate-700 dark:bg-slate-950"
              />
            </div>
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                轮询周期（秒）
              </label>
              <input
                type="number"
                min={60}
                value={pollIntervalSec}
                onChange={(e) => setPollIntervalSec(Number(e.target.value))}
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm dark:border-slate-700 dark:bg-slate-950"
              />
            </div>
          </div>

          <div className="grid gap-3 sm:grid-cols-2">
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                计费模式标注
              </label>
              <input
                type="text"
                value={billingMode}
                onChange={(e) => setBillingMode(e.target.value)}
                placeholder="monthly_package / TRAFFIC_POSTPAID_BY_HOUR"
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-xs dark:border-slate-700 dark:bg-slate-950"
              />
            </div>
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                自定义月预算（GB，CVM 可选）
              </label>
              <input
                type="number"
                min={0}
                value={customBudgetGb}
                onChange={(e) => setCustomBudgetGb(e.target.value)}
                placeholder="留空则使用官方流量包"
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm dark:border-slate-700 dark:bg-slate-950"
              />
            </div>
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
              {saving ? '保存中...' : '保存绑定'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
