import React, { createContext, useCallback, useContext, useEffect, useState } from 'react';
import { api, liveStream, setUnauthorizedHandler, type ConnectionState } from '../api/client';
import type { AuthStatus, SystemSettings } from '../types/models';
import { DEFAULT_TIMEZONE } from '../utils/format';

export type ThemeMode = 'light' | 'dark';

interface AppContextValue {
  auth: AuthStatus | null;
  authLoading: boolean;
  refreshAuth: () => Promise<AuthStatus | null>;
  logout: () => Promise<void>;
  theme: ThemeMode;
  toggleTheme: () => void;
  settings: SystemSettings;
  refreshSettings: () => Promise<void>;
  activeAlertCount: number;
  refreshActiveAlertCount: () => Promise<void>;
  wsState: ConnectionState;
}

const AppContext = createContext<AppContextValue | null>(null);

function getInitialTheme(): ThemeMode {
  if (typeof window === 'undefined') return 'light';
  const stored = window.localStorage.getItem('sm_theme');
  if (stored === 'dark' || stored === 'light') return stored;
  return window.matchMedia?.('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
}

export function AppProvider({ children }: { children: React.ReactNode }) {
  const [auth, setAuth] = useState<AuthStatus | null>(null);
  const [authLoading, setAuthLoading] = useState(true);
  const [theme, setTheme] = useState<ThemeMode>(getInitialTheme);
  const [settings, setSettings] = useState<SystemSettings>({
    timezone: DEFAULT_TIMEZONE,
    external_url: '',
  });
  const [activeAlertCount, setActiveAlertCount] = useState(0);
  const [wsState, setWsState] = useState<ConnectionState>('disconnected');

  useEffect(() => {
    const root = document.documentElement;
    if (theme === 'dark') {
      root.classList.add('dark');
    } else {
      root.classList.remove('dark');
    }
    try {
      window.localStorage.setItem('sm_theme', theme);
    } catch {
      // ignore storage failure
    }
  }, [theme]);

  const toggleTheme = useCallback(() => {
    setTheme((prev) => (prev === 'dark' ? 'light' : 'dark'));
  }, []);

  const refreshSettings = useCallback(async () => {
    try {
      const data = await api.settings.get();
      setSettings({
        ...data,
        timezone: data.timezone || DEFAULT_TIMEZONE,
        external_url: data.external_url || '',
      });
    } catch {
      // keep default timezone on failure
    }
  }, []);

  const refreshActiveAlertCount = useCallback(async () => {
    try {
      const events = await api.alerts.listEvents({ status: 'firing', limit: 200 });
      setActiveAlertCount(events.length);
    } catch {
      // ignore
    }
  }, []);

  const refreshAuth = useCallback(async (): Promise<AuthStatus | null> => {
    setAuthLoading(true);
    try {
      const status = await api.auth.status();
      setAuth(status);
      return status;
    } catch {
      setAuth({ needs_setup: false, authenticated: false });
      return null;
    } finally {
      setAuthLoading(false);
    }
  }, []);

  const logout = useCallback(async () => {
    try {
      await api.auth.logout();
    } finally {
      liveStream.stop();
      setAuth((prev) => ({
        needs_setup: prev?.needs_setup ?? false,
        authenticated: false,
      }));
    }
  }, []);

  useEffect(() => {
    setUnauthorizedHandler(() => {
      liveStream.stop();
      setAuth((prev) => ({
        needs_setup: prev?.needs_setup ?? false,
        authenticated: false,
      }));
    });
    void refreshAuth();
    return () => setUnauthorizedHandler(null);
  }, [refreshAuth]);

  useEffect(() => {
    const unsubState = liveStream.subscribeState(setWsState);
    if (auth?.authenticated) {
      liveStream.start();
      void refreshSettings();
      void refreshActiveAlertCount();
    } else {
      liveStream.stop();
    }
    return () => {
      unsubState();
    };
  }, [auth?.authenticated, refreshSettings, refreshActiveAlertCount]);

  return (
    <AppContext.Provider
      value={{
        auth,
        authLoading,
        refreshAuth,
        logout,
        theme,
        toggleTheme,
        settings,
        refreshSettings,
        activeAlertCount,
        refreshActiveAlertCount,
        wsState,
      }}
    >
      {children}
    </AppContext.Provider>
  );
}

export function useApp(): AppContextValue {
  const ctx = useContext(AppContext);
  if (!ctx) throw new Error('useApp must be used inside AppProvider');
  return ctx;
}
