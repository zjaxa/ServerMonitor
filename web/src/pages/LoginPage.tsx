import React, { useState } from 'react';
import { Navigate, useNavigate } from 'react-router-dom';
import { Activity, Lock, Moon, ShieldCheck, Sun, User } from 'lucide-react';
import { api } from '../api/client';
import { useApp } from '../contexts/AppContext';

export function LoginPage() {
  const { auth, authLoading, refreshAuth, theme, toggleTheme } = useApp();
  const navigate = useNavigate();

  const [username, setUsername] = useState('admin');
  const [password, setPassword] = useState('');
  const [confirmPassword, setConfirmPassword] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState('');

  if (authLoading) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-slate-50 text-slate-500 dark:bg-slate-950 dark:text-slate-400">
        正在检查登录状态...
      </div>
    );
  }

  if (auth?.authenticated) {
    return <Navigate to="/" replace />;
  }

  const isSetup = Boolean(auth?.needs_setup);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError('');
    const trimmedUser = username.trim();
    if (!trimmedUser) {
      setError('请输入管理员用户名');
      return;
    }

    if (isSetup) {
      if (password.length < 8) {
        setError('管理员密码长度至少需要 8 位');
        return;
      }
      if (password !== confirmPassword) {
        setError('两次输入的密码不一致');
        return;
      }
    } else if (!password) {
      setError('请输入登录密码');
      return;
    }

    setSubmitting(true);
    try {
      if (isSetup) {
        await api.auth.setup(trimmedUser, password);
        const status = await refreshAuth();
        if (!status?.authenticated) {
          await api.auth.login(trimmedUser, password);
          await refreshAuth();
        }
      } else {
        await api.auth.login(trimmedUser, password);
        await refreshAuth();
      }
      navigate('/', { replace: true });
    } catch (err) {
      setError(err instanceof Error ? err.message : '认证失败，请重试');
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div className="relative flex min-h-screen flex-col items-center justify-center bg-slate-50 px-4 py-12 dark:bg-slate-950">
      <button
        type="button"
        onClick={toggleTheme}
        title={theme === 'dark' ? '切换浅色主题' : '切换深色主题'}
        className="absolute right-5 top-5 inline-flex h-9 w-9 items-center justify-center rounded-lg border border-slate-200 bg-white text-slate-600 shadow-xs hover:bg-slate-50 dark:border-slate-800 dark:bg-slate-900 dark:text-slate-300"
      >
        {theme === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
      </button>

      <div className="w-full max-w-md">
        <div className="mb-8 text-center">
          <div className="mx-auto mb-4 flex h-12 w-12 items-center justify-center rounded-2xl bg-gradient-to-br from-indigo-600 to-sky-500 text-white shadow-md">
            <Activity className="h-6 w-6" />
          </div>
          <h1 className="text-2xl font-bold tracking-tight text-slate-900 dark:text-white">
            ServerMonitor
          </h1>
          <p className="mt-1.5 text-sm text-slate-500 dark:text-slate-400">
            服务器主机健康与运营商流量配额统一监控面板
          </p>
        </div>

        <div className="rounded-2xl border border-slate-200 bg-white p-6 shadow-sm sm:p-8 dark:border-slate-800 dark:bg-slate-900">
          <div className="mb-5">
            <div className="flex items-center gap-2">
              {isSetup ? (
                <ShieldCheck className="h-5 w-5 text-emerald-500" />
              ) : (
                <Lock className="h-5 w-5 text-indigo-500" />
              )}
              <h2 className="text-lg font-semibold text-slate-900 dark:text-white">
                {isSetup ? '首次启动 · 初始化管理员账号' : '管理员登录'}
              </h2>
            </div>
            <p className="mt-1 text-xs text-slate-500 dark:text-slate-400">
              {isSetup
                ? '系统采用单管理员鉴权，请设置登录用户名及至少 8 位安全密码。'
                : '请输入管理员账号与密码进入控制台。'}
            </p>
          </div>

          {error ? (
            <div className="mb-4 rounded-lg border border-red-200 bg-red-50 px-3 py-2.5 text-sm text-red-700 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300">
              {error}
            </div>
          ) : null}

          <form onSubmit={(e) => void handleSubmit(e)} className="space-y-4">
            <div>
              <label className="mb-1.5 block text-xs font-medium text-slate-700 dark:text-slate-300">
                管理员用户名
              </label>
              <div className="relative">
                <User className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-slate-400" />
                <input
                  type="text"
                  autoComplete="username"
                  value={username}
                  onChange={(e) => setUsername(e.target.value)}
                  className="w-full rounded-lg border border-slate-300 bg-white py-2 pl-9 pr-3 text-sm text-slate-900 outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20 dark:border-slate-700 dark:bg-slate-950 dark:text-white"
                  placeholder="admin"
                />
              </div>
            </div>

            <div>
              <label className="mb-1.5 block text-xs font-medium text-slate-700 dark:text-slate-300">
                密码 {isSetup ? '（至少 8 位）' : ''}
              </label>
              <div className="relative">
                <Lock className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-slate-400" />
                <input
                  type="password"
                  autoComplete={isSetup ? 'new-password' : 'current-password'}
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  className="w-full rounded-lg border border-slate-300 bg-white py-2 pl-9 pr-3 text-sm text-slate-900 outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20 dark:border-slate-700 dark:bg-slate-950 dark:text-white"
                  placeholder={isSetup ? '请输入至少 8 位强密码' : '请输入登录密码'}
                />
              </div>
            </div>

            {isSetup ? (
              <div>
                <label className="mb-1.5 block text-xs font-medium text-slate-700 dark:text-slate-300">
                  确认密码
                </label>
                <div className="relative">
                  <Lock className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-slate-400" />
                  <input
                    type="password"
                    autoComplete="new-password"
                    value={confirmPassword}
                    onChange={(e) => setConfirmPassword(e.target.value)}
                    className="w-full rounded-lg border border-slate-300 bg-white py-2 pl-9 pr-3 text-sm text-slate-900 outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20 dark:border-slate-700 dark:bg-slate-950 dark:text-white"
                    placeholder="再次输入密码"
                  />
                </div>
              </div>
            ) : null}

            <button
              type="submit"
              disabled={submitting}
              className="mt-2 w-full rounded-lg bg-indigo-600 px-4 py-2.5 text-sm font-semibold text-white shadow-xs transition-colors hover:bg-indigo-700 disabled:opacity-50"
            >
              {submitting
                ? isSetup
                  ? '正在初始化...'
                  : '登录中...'
                : isSetup
                  ? '完成初始化并进入控制台'
                  : '登录控制台'}
            </button>
          </form>
        </div>
      </div>
    </div>
  );
}
