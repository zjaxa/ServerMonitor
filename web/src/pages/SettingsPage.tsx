import React, { useCallback, useEffect, useMemo, useState } from 'react';
import {
  CheckCircle2,
  Globe,
  Mail,
  Pencil,
  Plus,
  Send,
  Trash2,
  Webhook,
  X,
} from 'lucide-react';
import { api } from '../api/client';
import { PageHeader } from '../components/Layout';
import { useApp } from '../contexts/AppContext';
import type {
  ChannelTypeMeta,
  EmailChannelConfig,
  NotificationChannel,
} from '../types/models';
import { DEFAULT_TIMEZONE, formatTimestamp, preserveSecretValue } from '../utils/format';

const COMMON_TIMEZONES = [
  { value: 'Asia/Shanghai', label: 'Asia/Shanghai (中国标准时间 UTC+8)' },
  { value: 'Asia/Hong_Kong', label: 'Asia/Hong_Kong (香港时间 UTC+8)' },
  { value: 'Asia/Singapore', label: 'Asia/Singapore (新加坡时间 UTC+8)' },
  { value: 'Asia/Tokyo', label: 'Asia/Tokyo (东京时间 UTC+9)' },
  { value: 'UTC', label: 'UTC (世界协调时 UTC+0)' },
  { value: 'America/New_York', label: 'America/New_York (美东时间)' },
  { value: 'America/Los_Angeles', label: 'America/Los_Angeles (美西时间)' },
  { value: 'Europe/London', label: 'Europe/London (伦敦时间)' },
];

const FALLBACK_RESERVED_TYPES: ChannelTypeMeta[] = [
  {
    type: 'telegram',
    display_name: 'Telegram Bot',
    implemented: false,
    description: '通过 Telegram Bot Token 与 Chat ID 推送实时告警卡片。',
  },
  {
    type: 'wecom',
    display_name: '企业微信机器人',
    implemented: false,
    description: '通过企业微信群 Webhook 推送 Markdown 告警通知。',
  },
  {
    type: 'feishu',
    display_name: '飞书机器人',
    implemented: false,
    description: '通过飞书自定义机器人推送交互式告警消息卡片。',
  },
  {
    type: 'dingtalk',
    display_name: '钉钉机器人',
    implemented: false,
    description: '通过钉钉群机器人 Webhook（支持加签校验）推送告警。',
  },
  {
    type: 'webhook',
    display_name: '通用 Webhook',
    implemented: false,
    description: '以标准 JSON Payload 回调任意第三方自动化平台。',
  },
];

export function SettingsPage() {
  const { settings, refreshSettings } = useApp();

  const [timezone, setTimezone] = useState(settings.timezone || DEFAULT_TIMEZONE);
  const [externalUrl, setExternalUrl] = useState(settings.external_url || '');
  const [savingSettings, setSavingSettings] = useState(false);

  const [channelTypes, setChannelTypes] = useState<ChannelTypeMeta[]>([]);
  const [channels, setChannels] = useState<NotificationChannel[]>([]);
  const [loading, setLoading] = useState(true);
  const [testingId, setTestingId] = useState<number | null>(null);
  const [notice, setNotice] = useState('');
  const [error, setError] = useState('');

  // SMTP modal state
  const [smtpModalOpen, setSmtpModalOpen] = useState(false);
  const [editingChannel, setEditingChannel] = useState<NotificationChannel | null>(null);

  const loadAll = useCallback(async () => {
    setError('');
    try {
      const [sys, types, chList] = await Promise.all([
        api.settings.get(),
        api.channels.listTypes(),
        api.channels.list(),
      ]);
      setTimezone(sys.timezone || DEFAULT_TIMEZONE);
      setExternalUrl(sys.external_url || '');
      setChannelTypes(types);
      setChannels(chList);
    } catch (err) {
      setError(err instanceof Error ? err.message : '加载系统设置失败');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const emailChannels = useMemo(
    () => channels.filter((c) => c.type === 'email'),
    [channels]
  );

  const reservedTypes = useMemo(() => {
    const fromApi = channelTypes.filter((t) => !t.implemented);
    return fromApi.length > 0 ? fromApi : FALLBACK_RESERVED_TYPES;
  }, [channelTypes]);

  const handleSaveSettings = async (e: React.FormEvent) => {
    e.preventDefault();
    setSavingSettings(true);
    setError('');
    setNotice('');
    try {
      await api.settings.update({
        timezone: timezone || DEFAULT_TIMEZONE,
        external_url: externalUrl.trim(),
      });
      await refreshSettings();
      setNotice('系统全局设置已保存。');
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存设置失败');
    } finally {
      setSavingSettings(false);
    }
  };

  const handleTestChannel = async (ch: NotificationChannel) => {
    setTestingId(ch.id);
    setError('');
    setNotice('');
    try {
      const res = await api.channels.test(ch.id);
      if (res.ok === false || res.error) {
        setError(res.error || '测试邮件发送失败');
      } else {
        setNotice(res.message || `测试邮件已发送至渠道「${ch.name}」配置的所有收件人！`);
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : '发送测试邮件失败');
    } finally {
      setTestingId(null);
    }
  };

  const handleDeleteChannel = async (ch: NotificationChannel) => {
    if (!window.confirm(`确认删除通知渠道「${ch.name}」？`)) return;
    try {
      await api.channels.delete(ch.id);
      await loadAll();
    } catch (err) {
      setError(err instanceof Error ? err.message : '删除渠道失败');
    }
  };

  const nowPreview = formatTimestamp(Math.floor(Date.now() / 1000), timezone);

  return (
    <div className="space-y-6">
      <PageHeader
        title="系统设置与通知渠道"
        subtitle="配置界面与邮件渲染时区、面板外部访问 URL、SMTP 邮件告警与可扩展通知渠道"
      />

      {notice ? (
        <div className="flex items-center gap-2 rounded-xl border border-emerald-200 bg-emerald-50 px-4 py-2.5 text-sm text-emerald-800 dark:border-emerald-500/30 dark:bg-emerald-500/10 dark:text-emerald-200">
          <CheckCircle2 className="h-4 w-4 shrink-0" />
          <span>{notice}</span>
        </div>
      ) : null}

      {error ? (
        <div className="rounded-xl border border-red-200 bg-red-50 px-4 py-2.5 text-sm text-red-700 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300">
          {error}
        </div>
      ) : null}

      {/* General Display Settings */}
      <section className="rounded-xl border border-slate-200 bg-white p-5 shadow-xs dark:border-slate-800 dark:bg-slate-900">
        <div className="mb-4 flex items-center gap-2">
          <Globe className="h-5 w-5 text-indigo-500" />
          <div>
            <h2 className="text-base font-semibold text-slate-900 dark:text-white">
              常规与时区设置
            </h2>
            <p className="text-xs text-slate-500 dark:text-slate-400">
              后端与数据库统一采用 UTC 时间戳，前端图表与告警邮件按下方展示时区渲染。
            </p>
          </div>
        </div>

        <form onSubmit={(e) => void handleSaveSettings(e)} className="grid gap-4 md:grid-cols-2">
          <div>
            <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
              展示时区（默认 Asia/Shanghai）
            </label>
            <select
              value={timezone}
              onChange={(e) => setTimezone(e.target.value)}
              className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm dark:border-slate-700 dark:bg-slate-950"
            >
              {COMMON_TIMEZONES.map((tz) => (
                <option key={tz.value} value={tz.value}>
                  {tz.label}
                </option>
              ))}
            </select>
            <p className="mt-1 text-xs text-slate-500 dark:text-slate-400 tabular-nums">
              当前时区预览：{nowPreview}
            </p>
          </div>

          <div>
            <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
              外部面板访问地址 (External Dashboard URL)
            </label>
            <input
              type="url"
              value={externalUrl}
              onChange={(e) => setExternalUrl(e.target.value)}
              placeholder="https://monitor.example.com"
              className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-sm dark:border-slate-700 dark:bg-slate-950"
            />
            <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
              用于生成告警邮件中的面板直达链接。
            </p>
          </div>

          <div className="md:col-span-2">
            <button
              type="submit"
              disabled={savingSettings}
              className="rounded-lg bg-indigo-600 px-4 py-2 text-sm font-medium text-white hover:bg-indigo-700 disabled:opacity-50"
            >
              {savingSettings ? '保存中...' : '保存全局设置'}
            </button>
          </div>
        </form>
      </section>

      {/* Active SMTP Email Channels */}
      <section className="rounded-xl border border-slate-200 bg-white p-5 shadow-xs dark:border-slate-800 dark:bg-slate-900">
        <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <Mail className="h-5 w-5 text-emerald-500" />
            <div>
              <h2 className="text-base font-semibold text-slate-900 dark:text-white">
                Email (SMTP) 邮件通知渠道
              </h2>
              <p className="text-xs text-slate-500 dark:text-slate-400">
                v1 完整实现：支持 STARTTLS / SSL(TLS) / None、HTML + 纯文本双格式与多收件人。
              </p>
            </div>
          </div>

          <button
            type="button"
            onClick={() => {
              setEditingChannel(null);
              setSmtpModalOpen(true);
            }}
            className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-indigo-700"
          >
            <Plus className="h-3.5 w-3.5" />
            <span>添加 SMTP 邮件渠道</span>
          </button>
        </div>

        {loading && emailChannels.length === 0 ? (
          <div className="h-24 animate-pulse rounded-lg bg-slate-100 dark:bg-slate-800" />
        ) : emailChannels.length === 0 ? (
          <div className="rounded-xl border border-dashed border-slate-300 bg-slate-50/70 p-6 text-center dark:border-slate-700 dark:bg-slate-950/40">
            <p className="text-sm font-medium text-slate-700 dark:text-slate-300">
              尚未配置 SMTP 邮件通知渠道
            </p>
            <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
              点击右上角「添加 SMTP 邮件渠道」填写发信服务器与收件人邮箱，保存后即可发送测试邮件。
            </p>
          </div>
        ) : (
          <div className="space-y-3">
            {emailChannels.map((ch) => {
              const cfg = ch.config as Partial<EmailChannelConfig>;
              const recipients = Array.isArray(cfg.to_addresses) ? cfg.to_addresses : [];
              return (
                <div
                  key={ch.id}
                  className="flex flex-wrap items-center justify-between gap-4 rounded-xl border border-slate-200 bg-slate-50/70 p-4 dark:border-slate-800 dark:bg-slate-950/60"
                >
                  <div className="space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-semibold text-slate-900 dark:text-white">
                        {ch.name}
                      </span>
                      <span
                        className={`rounded-full px-2 py-0.5 text-[11px] font-medium ${
                          ch.enabled
                            ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300'
                            : 'bg-slate-200 text-slate-600 dark:bg-slate-800 dark:text-slate-400'
                        }`}
                      >
                        {ch.enabled ? '已启用' : '已停用'}
                      </span>
                      <span className="rounded bg-slate-200/80 px-1.5 py-0.5 font-mono text-[11px] uppercase text-slate-600 dark:bg-slate-800 dark:text-slate-300">
                        {cfg.encryption || 'starttls'}
                      </span>
                    </div>
                    <div className="text-xs text-slate-600 dark:text-slate-400">
                      <span className="font-mono">
                        {cfg.host}:{cfg.port}
                      </span>
                      <span className="mx-2 text-slate-300 dark:text-slate-700">|</span>
                      <span>发件人：{cfg.from_address || '—'}</span>
                      <span className="mx-2 text-slate-300 dark:text-slate-700">|</span>
                      <span>收件人：{recipients.join(', ') || '—'}</span>
                    </div>
                  </div>

                  <div className="flex items-center gap-2">
                    <button
                      type="button"
                      disabled={testingId === ch.id}
                      onClick={() => void handleTestChannel(ch)}
                      className="inline-flex items-center gap-1.5 rounded-lg border border-emerald-200 bg-emerald-50 px-3 py-1.5 text-xs font-medium text-emerald-800 hover:bg-emerald-100 disabled:opacity-50 dark:border-emerald-500/30 dark:bg-emerald-500/15 dark:text-emerald-300 dark:hover:bg-emerald-500/25"
                    >
                      <Send className="h-3.5 w-3.5" />
                      <span>{testingId === ch.id ? '发送中...' : '发送测试邮件'}</span>
                    </button>
                    <button
                      type="button"
                      onClick={() => {
                        setEditingChannel(ch);
                        setSmtpModalOpen(true);
                      }}
                      className="rounded-lg p-1.5 text-slate-400 hover:bg-slate-200/60 hover:text-slate-700 dark:hover:bg-slate-800"
                      title="编辑 SMTP 配置"
                    >
                      <Pencil className="h-4 w-4" />
                    </button>
                    <button
                      type="button"
                      onClick={() => void handleDeleteChannel(ch)}
                      className="rounded-lg p-1.5 text-slate-400 hover:bg-red-50 hover:text-red-600 dark:hover:bg-red-500/15 dark:hover:text-red-400"
                      title="删除渠道"
                    >
                      <Trash2 className="h-4 w-4" />
                    </button>
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </section>

      {/* Reserved Future Notification Channels */}
      <section className="rounded-xl border border-slate-200 bg-white p-5 shadow-xs dark:border-slate-800 dark:bg-slate-900">
        <div className="mb-4 flex items-center gap-2">
          <Webhook className="h-5 w-5 text-slate-400" />
          <div>
            <h2 className="text-base font-semibold text-slate-900 dark:text-white">
              可扩展通知渠道（接口已预留）
            </h2>
            <p className="text-xs text-slate-500 dark:text-slate-400">
              后端统一 Notifier 接口与加密存储结构已全部就绪，后续补充对应 Send() 实现即可直接启用。
            </p>
          </div>
        </div>

        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          {reservedTypes.map((meta) => (
            <div
              key={meta.type}
              className="rounded-xl border border-dashed border-slate-200 bg-slate-50/50 p-4 dark:border-slate-800 dark:bg-slate-950/40"
            >
              <div className="flex items-center justify-between gap-2">
                <div>
                  <h3 className="text-sm font-semibold text-slate-800 dark:text-slate-200">
                    {meta.display_name}
                  </h3>
                  <span className="font-mono text-[11px] text-slate-400">{meta.type}</span>
                </div>
                <span className="rounded-full bg-slate-200/80 px-2.5 py-0.5 text-[11px] font-medium text-slate-600 dark:bg-slate-800 dark:text-slate-400">
                  接口已预留，待接入
                </span>
              </div>
              <p className="mt-2 text-xs leading-relaxed text-slate-500 dark:text-slate-400">
                {meta.description}
              </p>
            </div>
          ))}
        </div>
      </section>

      <SmtpChannelModal
        open={smtpModalOpen}
        editing={editingChannel}
        onClose={() => setSmtpModalOpen(false)}
        onSaved={() => {
          setSmtpModalOpen(false);
          setNotice('SMTP 邮件通知渠道已保存。');
          void loadAll();
        }}
      />
    </div>
  );
}

function SmtpChannelModal({
  open,
  editing,
  onClose,
  onSaved,
}: {
  open: boolean;
  editing: NotificationChannel | null;
  onClose: () => void;
  onSaved: () => void;
}) {
  const [name, setName] = useState('默认邮件告警');
  const [enabled, setEnabled] = useState(true);
  const [host, setHost] = useState('');
  const [port, setPort] = useState(587);
  const [encryption, setEncryption] = useState<'starttls' | 'tls' | 'none'>('starttls');
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [fromAddress, setFromAddress] = useState('');
  const [fromName, setFromName] = useState('ServerMonitor');
  const [toAddressesText, setToAddressesText] = useState('');
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (!open) return;
    setError('');
    if (editing) {
      const cfg = editing.config as Partial<EmailChannelConfig>;
      setName(editing.name);
      setEnabled(editing.enabled);
      setHost(cfg.host || '');
      setPort(cfg.port || 587);
      setEncryption(cfg.encryption || 'starttls');
      setUsername(cfg.username || '');
      // Keep password blank on edit so masked value never overwrites stored password
      setPassword('');
      setFromAddress(cfg.from_address || '');
      setFromName(cfg.from_name || 'ServerMonitor');
      setToAddressesText(Array.isArray(cfg.to_addresses) ? cfg.to_addresses.join(', ') : '');
    } else {
      setName('默认邮件告警');
      setEnabled(true);
      setHost('');
      setPort(587);
      setEncryption('starttls');
      setUsername('');
      setPassword('');
      setFromAddress('');
      setFromName('ServerMonitor');
      setToAddressesText('');
    }
  }, [open, editing]);

  if (!open) return null;

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError('');

    const recipients = toAddressesText
      .split(/[,，;\n\s]+/)
      .map((s) => s.trim())
      .filter(Boolean);

    if (!host.trim() || !fromAddress.trim() || recipients.length === 0) {
      setError('请完整填写 SMTP 主机、发件人地址与至少一个收件人邮箱');
      return;
    }

    const originalMaskedPwd = editing
      ? (editing.config as Partial<EmailChannelConfig>).password
      : undefined;
    const cleanPassword = editing
      ? preserveSecretValue(password, originalMaskedPwd)
      : password.trim();

    const config: EmailChannelConfig = {
      host: host.trim(),
      port: Number(port) || 587,
      encryption,
      username: username.trim(),
      password: cleanPassword,
      from_address: fromAddress.trim(),
      from_name: fromName.trim() || 'ServerMonitor',
      to_addresses: recipients,
    };

    setSaving(true);
    try {
      if (editing) {
        await api.channels.update(editing.id, {
          name: name.trim() || '邮件通知',
          enabled,
          config: config as unknown as Record<string, unknown>,
        });
      } else {
        await api.channels.create({
          type: 'email',
          name: name.trim() || '邮件通知',
          enabled,
          config: config as unknown as Record<string, unknown>,
        });
      }
      onSaved();
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存 SMTP 渠道失败');
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60 p-4 backdrop-blur-xs">
      <div className="max-h-[90vh] w-full max-w-xl overflow-y-auto rounded-2xl border border-slate-200 bg-white shadow-xl dark:border-slate-800 dark:bg-slate-900">
        <div className="flex items-center justify-between border-b border-slate-200 px-5 py-4 dark:border-slate-800">
          <h3 className="text-base font-semibold text-slate-900 dark:text-white">
            {editing ? '编辑 SMTP 邮件通知渠道' : '新建 SMTP 邮件通知渠道'}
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
                渠道名称 *
              </label>
              <input
                type="text"
                required
                value={name}
                onChange={(e) => setName(e.target.value)}
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm dark:border-slate-700 dark:bg-slate-950"
              />
            </div>
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                加密方式
              </label>
              <select
                value={encryption}
                onChange={(e) => {
                  const val = e.target.value as 'starttls' | 'tls' | 'none';
                  setEncryption(val);
                  if (val === 'tls' && port === 587) setPort(465);
                  if (val === 'starttls' && port === 465) setPort(587);
                }}
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm dark:border-slate-700 dark:bg-slate-950"
              >
                <option value="starttls">STARTTLS (推荐，默认 587)</option>
                <option value="tls">SSL / TLS (隐式加密，默认 465)</option>
                <option value="none">无加密 (端口 25 / 内网中继)</option>
              </select>
            </div>
          </div>

          <div className="grid gap-3 sm:grid-cols-3">
            <div className="sm:col-span-2">
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                SMTP 服务器地址 *
              </label>
              <input
                type="text"
                required
                value={host}
                onChange={(e) => setHost(e.target.value)}
                placeholder="smtp.qq.com / smtp.gmail.com"
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-sm dark:border-slate-700 dark:bg-slate-950"
              />
            </div>
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                端口 *
              </label>
              <input
                type="number"
                required
                min={1}
                max={65535}
                value={port}
                onChange={(e) => setPort(Number(e.target.value))}
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-sm dark:border-slate-700 dark:bg-slate-950"
              />
            </div>
          </div>

          <div className="grid gap-3 sm:grid-cols-2">
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                SMTP 用户名
              </label>
              <input
                type="text"
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                placeholder="user@example.com"
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm dark:border-slate-700 dark:bg-slate-950"
              />
            </div>
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                密码 / 授权码 {editing ? '（留空保持不变）' : ''}
              </label>
              <input
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder={editing ? '已加密保存，留空则不覆盖' : 'SMTP 密码或应用授权码'}
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm dark:border-slate-700 dark:bg-slate-950"
              />
            </div>
          </div>

          <div className="grid gap-3 sm:grid-cols-2">
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                发件人邮箱 *
              </label>
              <input
                type="email"
                required
                value={fromAddress}
                onChange={(e) => setFromAddress(e.target.value)}
                placeholder="alerts@example.com"
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm dark:border-slate-700 dark:bg-slate-950"
              />
            </div>
            <div>
              <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                发件人显示名称
              </label>
              <input
                type="text"
                value={fromName}
                onChange={(e) => setFromName(e.target.value)}
                placeholder="ServerMonitor"
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm dark:border-slate-700 dark:bg-slate-950"
              />
            </div>
          </div>

          <div>
            <label className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
              收件人邮箱列表 *（支持逗号或换行分隔多个收件人）
            </label>
            <textarea
              rows={2}
              required
              value={toAddressesText}
              onChange={(e) => setToAddressesText(e.target.value)}
              placeholder="ops@example.com, admin@example.com"
              className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-sm dark:border-slate-700 dark:bg-slate-950"
            />
          </div>

          <label className="inline-flex cursor-pointer items-center gap-2 text-sm text-slate-700 dark:text-slate-300">
            <input
              type="checkbox"
              checked={enabled}
              onChange={(e) => setEnabled(e.target.checked)}
              className="h-4 w-4 rounded border-slate-300 text-indigo-600"
            />
            <span>启用此通知渠道</span>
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
              {saving ? '保存中...' : '保存渠道'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
