import type {
  AlertEvent,
  AlertRule,
  AuthStatus,
  ChannelTypeMeta,
  CreateServerPayload,
  CreateServerResponse,
  DiscoveredResource,
  InstallScriptResponse,
  LiveUpdate,
  LocalBillingDirection,
  LocalTrafficQuota,
  NotificationChannel,
  ProviderAccount,
  ProviderBinding,
  ServerMetricsResponse,
  ServerSummary,
  SystemSettings,
  TrafficQuotaSnapshot,
} from '../types/models';

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

type UnauthorizedHandler = () => void;
let onUnauthorized: UnauthorizedHandler | null = null;

export function setUnauthorizedHandler(handler: UnauthorizedHandler | null): void {
  onUnauthorized = handler;
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const headers: Record<string, string> = {
    Accept: 'application/json',
    ...(init?.headers as Record<string, string> | undefined),
  };
  if (init?.body && typeof init.body === 'string' && !headers['Content-Type']) {
    headers['Content-Type'] = 'application/json';
  }

  const res = await fetch(path, {
    credentials: 'same-origin',
    ...init,
    headers,
  });

  if (res.status === 401 && !path.startsWith('/api/auth/')) {
    onUnauthorized?.();
  }

  const contentType = res.headers.get('content-type') || '';
  if (!res.ok) {
    let msg = `请求失败 (${res.status})`;
    try {
      if (contentType.includes('application/json')) {
        const data = (await res.json()) as { error?: string; message?: string };
        msg = data.error || data.message || msg;
      } else {
        const text = await res.text();
        if (text.trim()) msg = text.trim();
      }
    } catch {
      // ignore parse failure
    }
    throw new ApiError(res.status, msg);
  }

  if (res.status === 204) {
    return undefined as T;
  }

  if (contentType.includes('application/json')) {
    return (await res.json()) as T;
  }
  return (await res.text()) as unknown as T;
}

function asArray<T>(data: T[] | { items?: T[] } | null | undefined): T[] {
  if (Array.isArray(data)) return data;
  if (data && typeof data === 'object' && Array.isArray(data.items)) return data.items;
  return [];
}

function parseMaybeJSON<T>(value: unknown): T | undefined {
  if (value == null) return undefined;
  if (typeof value === 'string') {
    if (!value.trim()) return undefined;
    try {
      return JSON.parse(value) as T;
    } catch {
      return undefined;
    }
  }
  return value as T;
}

function normalizeServer(raw: ServerSummary & { meta_json?: string }): ServerSummary {
  return {
    ...raw,
    meta: parseMaybeJSON(raw.meta ?? raw.meta_json) ?? null,
    bindings: Array.isArray(raw.bindings) ? raw.bindings : [],
  };
}

function normalizeAccount(
  raw: ProviderAccount & { credentials_masked?: Record<string, string>; config_json?: string }
): ProviderAccount {
  return {
    ...raw,
    credentials: raw.credentials ?? raw.credentials_masked ?? {},
    config: parseMaybeJSON(raw.config ?? raw.config_json) ?? {},
  };
}

// Auth
export const api = {
  auth: {
    status: () => request<AuthStatus>('/api/auth/status'),
    setup: (username: string, password: string) =>
      request<{ username?: string; ok?: boolean }>('/api/auth/setup', {
        method: 'POST',
        body: JSON.stringify({ username, password }),
      }),
    login: (username: string, password: string) =>
      request<{ username?: string; ok?: boolean }>('/api/auth/login', {
        method: 'POST',
        body: JSON.stringify({ username, password }),
      }),
    logout: () =>
      request<{ ok?: boolean }>('/api/auth/logout', {
        method: 'POST',
      }),
  },

  servers: {
    list: async (): Promise<ServerSummary[]> => {
      const data = await request<ServerSummary[] | { items?: ServerSummary[] } | null>('/api/servers');
      return asArray(data).map((s) => normalizeServer(s));
    },
    get: async (id: number): Promise<ServerSummary> => {
      const raw = await request<ServerSummary>(`/api/servers/${id}`);
      return normalizeServer(raw);
    },
    create: async (payload: CreateServerPayload): Promise<CreateServerResponse> => {
      const raw = await request<CreateServerResponse & Partial<ServerSummary>>('/api/servers', {
        method: 'POST',
        body: JSON.stringify(payload),
      });
      if (raw.server) return raw;
      return {
        server: raw as unknown as ServerSummary,
        agent_token: raw.agent_token || '',
        install_script: raw.install_script,
      };
    },
    update: (id: number, payload: Partial<CreateServerPayload>) =>
      request<ServerSummary>(`/api/servers/${id}`, {
        method: 'PUT',
        body: JSON.stringify(payload),
      }),
    delete: (id: number) =>
      request<{ ok?: boolean }>(`/api/servers/${id}`, {
        method: 'DELETE',
      }),
    rotateToken: (id: number) =>
      request<{ agent_token: string; install_script?: string }>(`/api/servers/${id}/rotate-token`, {
        method: 'POST',
      }),
    installScript: async (id: number): Promise<InstallScriptResponse> => {
      const raw = await request<InstallScriptResponse | string>(`/api/servers/${id}/install-script`);
      if (typeof raw === 'string') {
        return { script: raw };
      }
      return raw;
    },
    metrics: async (id: number, from: number, to: number): Promise<ServerMetricsResponse> => {
      const params = new URLSearchParams({
        from: String(Math.floor(from)),
        to: String(Math.floor(to)),
      });
      const res = await request<ServerMetricsResponse>(`/api/servers/${id}/metrics?${params.toString()}`);
      return {
        ...res,
        agent_metrics: Array.isArray(res.agent_metrics) ? res.agent_metrics : [],
        quota_snapshots: Array.isArray(res.quota_snapshots) ? res.quota_snapshots : [],
        provider_bandwidth: Array.isArray(res.provider_bandwidth) ? res.provider_bandwidth : [],
      };
    },
    getLocalQuota: (id: number) =>
      request<LocalTrafficQuota>(`/api/servers/${id}/local-quota`),
    updateLocalQuota: (
      id: number,
      payload: {
        enabled: boolean;
        monthly_limit_bytes: number;
        billing_direction: LocalBillingDirection;
        reset_day: number;
        baseline_used_bytes: number;
        reset_accumulated: boolean;
      }
    ) =>
      request<{ local_quota: LocalTrafficQuota; effective_quota: TrafficQuotaSnapshot | null }>(
        `/api/servers/${id}/local-quota`,
        {
          method: 'PUT',
          body: JSON.stringify(payload),
        }
      ),
  },

  providers: {
    listAccounts: async (): Promise<ProviderAccount[]> => {
      const data = await request<ProviderAccount[] | { items?: ProviderAccount[] } | null>(
        '/api/providers/accounts'
      );
      return asArray(data).map((a) => normalizeAccount(a));
    },
    createAccount: (payload: {
      provider_type: ProviderAccount['provider_type'];
      name: string;
      enabled: boolean;
      credentials: Record<string, string>;
      config?: Record<string, unknown>;
    }) =>
      request<ProviderAccount>('/api/providers/accounts', {
        method: 'POST',
        body: JSON.stringify(payload),
      }),
    updateAccount: (
      id: number,
      payload: {
        name: string;
        enabled: boolean;
        credentials: Record<string, string>;
        config?: Record<string, unknown>;
      }
    ) =>
      request<ProviderAccount>(`/api/providers/accounts/${id}`, {
        method: 'PUT',
        body: JSON.stringify(payload),
      }),
    deleteAccount: (id: number) =>
      request<{ ok?: boolean }>(`/api/providers/accounts/${id}`, {
        method: 'DELETE',
      }),
    testAccount: (id: number) =>
      request<{ ok?: boolean; message?: string; error?: string }>(`/api/providers/accounts/${id}/test`, {
        method: 'POST',
      }),
    discoverAccount: async (id: number): Promise<DiscoveredResource[]> => {
      const data = await request<DiscoveredResource[] | { items?: DiscoveredResource[]; resources?: DiscoveredResource[] } | null>(
        `/api/providers/accounts/${id}/discover`,
        { method: 'POST' }
      );
      if (data && typeof data === 'object' && !Array.isArray(data) && Array.isArray(data.resources)) {
        return data.resources;
      }
      return asArray(data);
    },
    tencentCamPolicy: async (): Promise<string> => {
      const res = await request<{ policy?: string | object } | string>('/api/providers/tencent/cam-policy');
      if (typeof res === 'string') return res;
      if (typeof res?.policy === 'string') return res.policy;
      if (res?.policy && typeof res.policy === 'object') return JSON.stringify(res.policy, null, 2);
      return JSON.stringify(res, null, 2);
    },

    listBindings: async (): Promise<ProviderBinding[]> => {
      const data = await request<ProviderBinding[] | { items?: ProviderBinding[] } | null>(
        '/api/providers/bindings'
      );
      return asArray(data);
    },
    createBinding: (payload: {
      server_id: number;
      account_id: number;
      resource_type: ProviderBinding['resource_type'];
      external_id: string;
      region: string;
      billing_mode: string;
      custom_monthly_quota_bytes?: number | null;
      poll_interval_sec?: number;
    }) =>
      request<ProviderBinding>('/api/providers/bindings', {
        method: 'POST',
        body: JSON.stringify(payload),
      }),
    updateBinding: (
      id: number,
      payload: {
        region?: string;
        billing_mode?: string;
        custom_monthly_quota_bytes?: number | null;
        poll_interval_sec?: number;
      }
    ) =>
      request<ProviderBinding>(`/api/providers/bindings/${id}`, {
        method: 'PUT',
        body: JSON.stringify(payload),
      }),
    deleteBinding: (id: number) =>
      request<{ ok?: boolean }>(`/api/providers/bindings/${id}`, {
        method: 'DELETE',
      }),
    syncBinding: (id: number) =>
      request<{ ok?: boolean; message?: string }>(`/api/providers/bindings/${id}/sync`, {
        method: 'POST',
      }),
  },

  alerts: {
    listRules: async (serverId?: number): Promise<AlertRule[]> => {
      const qs = serverId != null ? `?server_id=${serverId}` : '';
      const data = await request<AlertRule[] | { items?: AlertRule[] } | null>(`/api/alerts/rules${qs}`);
      return asArray(data).map((rule) => ({
        ...rule,
        params:
          typeof rule.params === 'string'
            ? (JSON.parse(rule.params) as Record<string, unknown>)
            : rule.params || {},
        channel_ids: Array.isArray(rule.channel_ids) ? rule.channel_ids : [],
      }));
    },
    createRule: (payload: {
      server_id: number | null;
      rule_type: AlertRule['rule_type'];
      enabled: boolean;
      params: Record<string, unknown>;
      channel_ids: number[];
    }) =>
      request<AlertRule>('/api/alerts/rules', {
        method: 'POST',
        body: JSON.stringify(payload),
      }),
    updateRule: (
      id: number,
      payload: {
        enabled: boolean;
        params: Record<string, unknown>;
        channel_ids: number[];
      }
    ) =>
      request<AlertRule>(`/api/alerts/rules/${id}`, {
        method: 'PUT',
        body: JSON.stringify(payload),
      }),
    deleteRule: (id: number) =>
      request<{ ok?: boolean }>(`/api/alerts/rules/${id}`, {
        method: 'DELETE',
      }),
    listEvents: async (filters?: {
      server_id?: number;
      status?: string;
      rule_type?: string;
      unread?: boolean;
      limit?: number;
    }): Promise<AlertEvent[]> => {
      const params = new URLSearchParams();
      if (filters?.server_id != null) params.set('server_id', String(filters.server_id));
      if (filters?.status) params.set('status', filters.status);
      if (filters?.rule_type) params.set('rule_type', filters.rule_type);
      if (filters?.unread != null) params.set('unread', String(filters.unread));
      if (filters?.limit != null) params.set('limit', String(filters.limit));
      const qs = params.toString() ? `?${params.toString()}` : '';
      const data = await request<AlertEvent[] | { items?: AlertEvent[] } | null>(`/api/alerts/events${qs}`);
      return asArray(data);
    },
    unreadCount: async (serverId?: number): Promise<number> => {
      const qs = serverId != null ? `?server_id=${serverId}` : '';
      const res = await request<{ unread?: number }>(`/api/alerts/events/unread-count${qs}`);
      return typeof res?.unread === 'number' ? res.unread : 0;
    },
    markEventRead: (id: number) =>
      request<{ ok?: boolean; id: number; read_at: number; is_read: boolean }>(
        `/api/alerts/events/${id}/read`,
        { method: 'POST' }
      ),
    markAllEventsRead: (serverId?: number) =>
      request<{ ok?: boolean; marked: number; read_at: number }>('/api/alerts/events/read-all', {
        method: 'POST',
        body: JSON.stringify(serverId != null ? { server_id: serverId } : {}),
      }),
  },

  channels: {
    listTypes: async (): Promise<ChannelTypeMeta[]> => {
      const data = await request<ChannelTypeMeta[] | { items?: ChannelTypeMeta[] } | null>(
        '/api/channels/types'
      );
      return asArray(data);
    },
    list: async (): Promise<NotificationChannel[]> => {
      const data = await request<NotificationChannel[] | { items?: NotificationChannel[] } | null>(
        '/api/channels'
      );
      return asArray(data);
    },
    create: (payload: {
      type: NotificationChannel['type'];
      name: string;
      enabled: boolean;
      config: Record<string, unknown>;
    }) =>
      request<NotificationChannel>('/api/channels', {
        method: 'POST',
        body: JSON.stringify(payload),
      }),
    update: (
      id: number,
      payload: {
        name: string;
        enabled: boolean;
        config: Record<string, unknown>;
      }
    ) =>
      request<NotificationChannel>(`/api/channels/${id}`, {
        method: 'PUT',
        body: JSON.stringify(payload),
      }),
    delete: (id: number) =>
      request<{ ok?: boolean }>(`/api/channels/${id}`, {
        method: 'DELETE',
      }),
    test: (id: number) =>
      request<{ ok?: boolean; message?: string; error?: string }>(`/api/channels/${id}/test`, {
        method: 'POST',
      }),
  },

  settings: {
    get: () => request<SystemSettings>('/api/settings'),
    update: (payload: Partial<SystemSettings>) =>
      request<SystemSettings>('/api/settings', {
        method: 'PUT',
        body: JSON.stringify(payload),
      }),
  },
};

export type LiveListener = (update: LiveUpdate) => void;
export type ConnectionState = 'connecting' | 'connected' | 'disconnected';
export type ConnectionListener = (state: ConnectionState) => void;

export class LiveStreamClient {
  private ws: WebSocket | null = null;
  private listeners = new Set<LiveListener>();
  private stateListeners = new Set<ConnectionListener>();
  private retryDelay = 1000;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private stopped = true;
  private state: ConnectionState = 'disconnected';

  start(): void {
    if (!this.stopped) return;
    this.stopped = false;
    this.connect();
  }

  stop(): void {
    this.stopped = true;
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (this.ws) {
      this.ws.close();
      this.ws = null;
    }
    this.setState('disconnected');
  }

  subscribe(listener: LiveListener): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  subscribeState(listener: ConnectionListener): () => void {
    this.stateListeners.add(listener);
    listener(this.state);
    return () => {
      this.stateListeners.delete(listener);
    };
  }

  private setState(next: ConnectionState): void {
    this.state = next;
    this.stateListeners.forEach((cb) => cb(next));
  }

  private connect(): void {
    if (this.stopped || typeof window === 'undefined') return;
    this.setState('connecting');
    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const url = `${proto}//${window.location.host}/api/ws/live`;

    try {
      const ws = new WebSocket(url);
      this.ws = ws;

      ws.onopen = () => {
        this.retryDelay = 1000;
        this.setState('connected');
      };

      ws.onmessage = (event) => {
        try {
          const parsed = JSON.parse(String(event.data)) as LiveUpdate;
          if (parsed && typeof parsed.server_id === 'number') {
            this.listeners.forEach((cb) => cb(parsed));
          }
        } catch {
          // ignore malformed messages
        }
      };

      ws.onerror = () => {
        ws.close();
      };

      ws.onclose = () => {
        this.ws = null;
        this.setState('disconnected');
        if (!this.stopped) {
          const delay = this.retryDelay;
          this.retryDelay = Math.min(30000, this.retryDelay * 2);
          this.reconnectTimer = setTimeout(() => this.connect(), delay);
        }
      };
    } catch {
      this.setState('disconnected');
    }
  }
}

export const liveStream = new LiveStreamClient();
