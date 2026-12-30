import React, { useEffect, useState } from 'react';
import { Check, Copy, KeyRound, RefreshCw, Terminal, X } from 'lucide-react';
import { api } from '../api/client';
import type { CreateServerPayload, ServerSummary } from '../types/models';

export function ServerFormModal({
  open,
  initial,
  onClose,
  onSaved,
}: {
  open: boolean;
  initial?: ServerSummary | null;
  onClose: () => void;
  onSaved: (server: ServerSummary, newlyCreatedToken?: string, installScript?: string) => void;
}) {
  const [name, setName] = useState('');
  const [groupTag, setGroupTag] = useState('');
  const [displayIp, setDisplayIp] = useState('');
  const [region, setRegion] = useState('');
  const [notes, setNotes] = useState('');
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (open) {
      setName(initial?.name ?? '');
      setGroupTag(initial?.group_tag ?? '');
      setDisplayIp(initial?.display_ip ?? '');
      setRegion(initial?.region ?? '');
      setNotes(initial?.notes ?? '');
      setError('');
    }
  }, [open, initial]);

  if (!open) return null;

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!name.trim()) {
      setError('请输入服务器名称');
      return;
    }
    setSaving(true);
    setError('');
    const payload: CreateServerPayload = {
      name: name.trim(),
      group_tag: groupTag.trim(),
      display_ip: displayIp.trim(),
      region: region.trim(),
      notes: notes.trim(),
    };
    try {
      if (initial) {
        const updated = await api.servers.update(initial.id, payload);
        onSaved(updated);
      } else {
        const created = await api.servers.create(payload);
        onSaved(created.server, created.agent_token, created.install_script);
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存失败');
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60 p-4 backdrop-blur-xs">
      <div className="w-full max-w-lg rounded-2xl border border-slate-200 bg-white shadow-xl dark:border-slate-800 dark:bg-slate-900">
        <div className="flex items-center justify-between border-b border-slate-200 px-5 py-4 dark:border-slate-800">
          <h2 className="text-base font-semibold text-slate-900 dark:text-white">
            {initial ? '编辑服务器信息' : '添加服务器'}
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
                服务器名称 *
              </label>
              <input
                type="text"
                required
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="例如 ddrn0 / tx-sh-01"
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20 dark:border-slate-700 dark:bg-slate-950 dark:text-white"
              />
            </div>

            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                分组标签
              </label>
              <input
                type="text"
                value={groupTag}
                onChange={(e) => setGroupTag(e.target.value)}
                placeholder="例如 RackNerd / 生产环境"
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20 dark:border-slate-700 dark:bg-slate-950 dark:text-white"
              />
            </div>
          </div>

          <div className="grid gap-4 sm:grid-cols-2">
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                展示 IP 地址
              </label>
              <input
                type="text"
                value={displayIp}
                onChange={(e) => setDisplayIp(e.target.value)}
                placeholder="例如 192.3.81.206"
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-sm text-slate-900 outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20 dark:border-slate-700 dark:bg-slate-950 dark:text-white"
              />
            </div>

            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                地域 / 机房
              </label>
              <input
                type="text"
                value={region}
                onChange={(e) => setRegion(e.target.value)}
                placeholder="例如 New York / 上海"
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20 dark:border-slate-700 dark:bg-slate-950 dark:text-white"
              />
            </div>
          </div>

          <div>
            <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
              备注
            </label>
            <textarea
              rows={2}
              value={notes}
              onChange={(e) => setNotes(e.target.value)}
              placeholder="可选：用途说明、续费日期等"
              className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900 outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20 dark:border-slate-700 dark:bg-slate-950 dark:text-white"
            />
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
              {saving ? '保存中...' : initial ? '保存修改' : '创建并生成安装命令'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}

export function InstallScriptModal({
  open,
  server,
  initialToken,
  initialScript,
  onClose,
}: {
  open: boolean;
  server: ServerSummary | null;
  initialToken?: string;
  initialScript?: string;
  onClose: () => void;
}) {
  const [script, setScript] = useState(initialScript || '');
  const [token, setToken] = useState(initialToken || '');
  const [loading, setLoading] = useState(false);
  const [rotating, setRotating] = useState(false);
  const [copied, setCopied] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (!open || !server) return;
    setToken(initialToken || '');
    setCopied(false);
    setError('');
    if (initialScript) {
      setScript(initialScript);
      return;
    }
    setLoading(true);
    api.servers
      .installScript(server.id)
      .then((res) => {
        setScript(res.script || res.command || '');
      })
      .catch((err) => {
        setError(err instanceof Error ? err.message : '获取安装脚本失败');
      })
      .finally(() => setLoading(false));
  }, [open, server, initialToken, initialScript]);

  if (!open || !server) return null;

  const displayedScript =
    token && script.includes('<AGENT_TOKEN>')
      ? script.replaceAll('<AGENT_TOKEN>', token)
      : script;

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(displayedScript);
      setCopied(true);
      setTimeout(() => setCopied(false), 2000);
    } catch {
      setError('剪贴板复制失败，请手动选中复制');
    }
  };

  const handleRotate = async () => {
    if (
      !window.confirm(
        '确认重置 Agent Token？重置后旧 Token 将立即失效，需在服务器上更新配置并重启 Agent。'
      )
    ) {
      return;
    }
    setRotating(true);
    setError('');
    try {
      const res = await api.servers.rotateToken(server.id);
      setToken(res.agent_token);
      if (res.install_script) {
        setScript(res.install_script);
      } else {
        const fetched = await api.servers.installScript(server.id);
        setScript(fetched.script || fetched.command || '');
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : '重置 Token 失败');
    } finally {
      setRotating(false);
    }
  };

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60 p-4 backdrop-blur-xs">
      <div className="w-full max-w-2xl rounded-2xl border border-slate-200 bg-white shadow-xl dark:border-slate-800 dark:bg-slate-900">
        <div className="flex items-center justify-between border-b border-slate-200 px-5 py-4 dark:border-slate-800">
          <div className="flex items-center gap-2">
            <Terminal className="h-5 w-5 text-indigo-500" />
            <h2 className="text-base font-semibold text-slate-900 dark:text-white">
              部署轻量 Agent · {server.name}
            </h2>
          </div>
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg p-1 text-slate-400 hover:bg-slate-100 hover:text-slate-600 dark:hover:bg-slate-800 dark:hover:text-slate-200"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="space-y-4 p-5">
          <p className="text-sm text-slate-600 dark:text-slate-400">
            静态编译零依赖 Go Agent（兼容 Ubuntu 18.04 / 1GB 低配 VPS，仅发起出站上报，无需开放入站端口，只读采集不接受远程控制命令）。
          </p>

          {token ? (
            <div className="rounded-lg border border-emerald-200 bg-emerald-50 p-3 dark:border-emerald-500/30 dark:bg-emerald-500/10">
              <div className="flex items-center gap-1.5 text-xs font-semibold text-emerald-800 dark:text-emerald-300">
                <KeyRound className="h-3.5 w-3.5" />
                <span>一次性 Agent Token（服务端仅保存哈希，关闭后不可再次查看原值）：</span>
              </div>
              <code className="mt-1.5 block break-all rounded bg-white/80 px-2.5 py-1.5 font-mono text-xs text-emerald-950 dark:bg-slate-950/70 dark:text-emerald-200">
                {token}
              </code>
            </div>
          ) : (
            <div className="rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-200">
              出于安全考虑，服务端仅保存 Agent Token 哈希。如需完整带 Token 的安装命令，请点击下方「重置 Agent Token」生成新凭证。
            </div>
          )}

          {error ? (
            <div className="rounded-lg border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-700 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300">
              {error}
            </div>
          ) : null}

          <div className="relative">
            <pre className="max-h-72 overflow-auto rounded-xl border border-slate-200 bg-slate-950 p-4 font-mono text-xs leading-relaxed text-slate-100 dark:border-slate-800">
              {loading ? '正在生成安装脚本...' : displayedScript || '# 暂无可用安装脚本'}
            </pre>
            <button
              type="button"
              disabled={!displayedScript}
              onClick={() => void handleCopy()}
              className="absolute right-3 top-3 inline-flex items-center gap-1 rounded-lg bg-slate-800 px-2.5 py-1.5 text-xs font-medium text-slate-100 hover:bg-slate-700 disabled:opacity-50"
            >
              {copied ? (
                <>
                  <Check className="h-3.5 w-3.5 text-emerald-400" />
                  <span>已复制</span>
                </>
              ) : (
                <>
                  <Copy className="h-3.5 w-3.5" />
                  <span>复制命令</span>
                </>
              )}
            </button>
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2 pt-2">
            <button
              type="button"
              disabled={rotating}
              onClick={() => void handleRotate()}
              className="inline-flex items-center gap-1.5 rounded-lg border border-amber-300 bg-amber-50 px-3 py-2 text-xs font-medium text-amber-800 hover:bg-amber-100 disabled:opacity-50 dark:border-amber-500/40 dark:bg-amber-500/10 dark:text-amber-300 dark:hover:bg-amber-500/20"
            >
              <RefreshCw className={`h-3.5 w-3.5 ${rotating ? 'animate-spin' : ''}`} />
              <span>{rotating ? '正在重置...' : '重置 Agent Token'}</span>
            </button>
            <button
              type="button"
              onClick={onClose}
              className="rounded-lg bg-slate-900 px-4 py-2 text-sm font-medium text-white hover:bg-slate-800 dark:bg-slate-100 dark:text-slate-900 dark:hover:bg-white"
            >
              完成
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}
