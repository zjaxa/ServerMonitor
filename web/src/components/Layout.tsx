import React from 'react';
import { NavLink, Outlet } from 'react-router-dom';
import {
  Activity,
  Bell,
  Cloud,
  LogOut,
  Moon,
  Server,
  Settings,
  Sun,
  Wifi,
  WifiOff,
} from 'lucide-react';
import { useApp } from '../contexts/AppContext';

export function Layout() {
  const { auth, logout, theme, toggleTheme, activeAlertCount, wsState } = useApp();

  const navLinkClass = ({ isActive }: { isActive: boolean }) =>
    `inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-sm font-medium transition-colors ${
      isActive
        ? 'bg-slate-900 text-white dark:bg-slate-100 dark:text-slate-900'
        : 'text-slate-600 hover:bg-slate-100 hover:text-slate-900 dark:text-slate-300 dark:hover:bg-slate-800 dark:hover:text-white'
    }`;

  return (
    <div className="min-h-screen bg-slate-50 text-slate-900 transition-colors dark:bg-slate-950 dark:text-slate-100">
      <header className="sticky top-0 z-30 border-b border-slate-200/90 bg-white/90 backdrop-blur-md dark:border-slate-800/90 dark:bg-slate-900/90">
        <div className="mx-auto flex max-w-7xl flex-wrap items-center justify-between gap-3 px-4 py-3 sm:px-6">
          <div className="flex items-center gap-6">
            <NavLink to="/" className="flex items-center gap-2.5">
              <div className="flex h-8 w-8 items-center justify-center rounded-lg bg-gradient-to-br from-indigo-600 to-sky-500 text-white shadow-xs">
                <Activity className="h-4.5 w-4.5" />
              </div>
              <div className="leading-tight">
                <span className="text-base font-bold tracking-tight text-slate-900 dark:text-white">
                  ServerMonitor
                </span>
              </div>
            </NavLink>

            <nav className="flex flex-wrap items-center gap-1">
              <NavLink to="/" end className={navLinkClass}>
                <Server className="h-4 w-4" />
                <span>总览</span>
              </NavLink>
              <NavLink to="/alerts" className={navLinkClass}>
                <Bell className="h-4 w-4" />
                <span>告警记录</span>
                {activeAlertCount > 0 ? (
                  <span className="ml-0.5 inline-flex min-w-5 items-center justify-center rounded-full bg-red-500 px-1.5 py-0.5 text-[11px] font-semibold leading-none text-white tabular-nums">
                    {activeAlertCount}
                  </span>
                ) : null}
              </NavLink>
              <NavLink to="/providers" className={navLinkClass}>
                <Cloud className="h-4 w-4" />
                <span>运营商账号</span>
              </NavLink>
              <NavLink to="/settings" className={navLinkClass}>
                <Settings className="h-4 w-4" />
                <span>设置</span>
              </NavLink>
            </nav>
          </div>

          <div className="flex items-center gap-2.5">
            <div
              title={
                wsState === 'connected'
                  ? '实时数据流已连接 (/api/ws/live)'
                  : wsState === 'connecting'
                    ? '正在连接实时数据流...'
                    : '实时数据流未连接，自动重连中'
              }
              className="hidden items-center gap-1.5 rounded-full border border-slate-200 px-2.5 py-1 text-xs text-slate-600 sm:inline-flex dark:border-slate-700 dark:text-slate-300"
            >
              {wsState === 'connected' ? (
                <>
                  <span className="h-2 w-2 rounded-full bg-emerald-500" />
                  <Wifi className="h-3.5 w-3.5 text-emerald-500" />
                  <span>实时</span>
                </>
              ) : (
                <>
                  <span
                    className={`h-2 w-2 rounded-full ${
                      wsState === 'connecting' ? 'bg-amber-400 animate-pulse' : 'bg-slate-400'
                    }`}
                  />
                  <WifiOff className="h-3.5 w-3.5 text-slate-400" />
                  <span>{wsState === 'connecting' ? '重连中' : '离线'}</span>
                </>
              )}
            </div>

            <button
              type="button"
              onClick={toggleTheme}
              title={theme === 'dark' ? '切换浅色主题' : '切换深色主题'}
              className="inline-flex h-8 w-8 items-center justify-center rounded-lg border border-slate-200 text-slate-600 transition-colors hover:bg-slate-100 hover:text-slate-900 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800 dark:hover:text-white"
            >
              {theme === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
            </button>

            {auth?.username ? (
              <span className="hidden text-xs font-medium text-slate-500 md:inline dark:text-slate-400">
                {auth.username}
              </span>
            ) : null}

            <button
              type="button"
              onClick={() => void logout()}
              className="inline-flex items-center gap-1.5 rounded-lg border border-slate-200 px-2.5 py-1.5 text-xs font-medium text-slate-600 transition-colors hover:border-red-200 hover:bg-red-50 hover:text-red-600 dark:border-slate-700 dark:text-slate-300 dark:hover:border-red-500/40 dark:hover:bg-red-500/10 dark:hover:text-red-400"
            >
              <LogOut className="h-3.5 w-3.5" />
              <span>退出</span>
            </button>
          </div>
        </div>
      </header>

      <main className="mx-auto max-w-7xl px-4 py-6 sm:px-6">
        <Outlet />
      </main>
    </div>
  );
}

export function PageHeader({
  title,
  subtitle,
  actions,
}: {
  title: string;
  subtitle?: string;
  actions?: React.ReactNode;
}) {
  return (
    <div className="mb-6 flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 className="text-xl font-bold tracking-tight text-slate-900 dark:text-white sm:text-2xl">
          {title}
        </h1>
        {subtitle ? (
          <p className="mt-1 text-sm text-slate-500 dark:text-slate-400">{subtitle}</p>
        ) : null}
      </div>
      {actions ? <div className="flex flex-wrap items-center gap-2">{actions}</div> : null}
    </div>
  );
}
