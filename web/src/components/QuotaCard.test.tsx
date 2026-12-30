import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { QuotaCard } from './QuotaCard';
import type { ProviderBinding, TrafficQuotaSnapshot } from '../types/models';

const rackNerdQuota85: TrafficQuotaSnapshot = {
  ts: Date.UTC(2026, 11, 30, 4, 0, 0) / 1000,
  total_bytes: 2147483648000, // 1.95 TB
  used_bytes: 1814194185830, // 1.65 TB
  free_bytes: Math.round(309.9 * 1024 ** 3), // 309.9 GB
  used_pct: 85,
  billing_direction: 'both',
  cycle_key: 'rn-2026-12-01',
};

const lighthouseQuota35: TrafficQuotaSnapshot = {
  ts: Date.UTC(2026, 11, 30, 4, 0, 0) / 1000,
  total_bytes: 1000 * 1024 ** 3,
  used_bytes: 350 * 1024 ** 3,
  free_bytes: 650 * 1024 ** 3,
  used_pct: 35,
  billing_direction: 'outbound',
  cycle_start_at: Date.UTC(2026, 11, 1, 0, 0, 0) / 1000,
  cycle_end_at: Date.UTC(2027, 0, 1, 0, 0, 0) / 1000,
  cycle_key: 'lh-123-2027-01-01',
};

const amberQuota75: TrafficQuotaSnapshot = {
  ts: Date.UTC(2026, 11, 30, 4, 0, 0) / 1000,
  total_bytes: 1000 * 1024 ** 3,
  used_bytes: 750 * 1024 ** 3,
  free_bytes: 250 * 1024 ** 3,
  used_pct: 75,
  billing_direction: 'both',
};

const cvmBindingNoQuota: ProviderBinding = {
  id: 3,
  server_id: 3,
  account_id: 2,
  provider_type: 'tencent_cloud',
  resource_type: 'tc_cvm',
  external_id: 'ins-abcd1234',
  region: 'ap-shanghai',
  billing_mode: 'TRAFFIC_POSTPAID_BY_HOUR',
  custom_monthly_quota_bytes: null,
  poll_interval_sec: 300,
  last_sync_at: Date.UTC(2026, 11, 30, 4, 0, 0) / 1000,
  last_sync_status: 'ok',
};

describe('QuotaCard', () => {
  it('renders RackNerd 85% critical state with red bar, formatted TB/GB usage, and bidirectional badge', () => {
    render(
      <QuotaCard
        quota={rackNerdQuota85}
        binding={{
          id: 1,
          server_id: 1,
          account_id: 1,
          provider_type: 'racknerd_solusvm',
          resource_type: 'solusvm_vps',
          external_id: 'rn-1',
          region: 'New York',
          billing_mode: 'monthly_package',
          poll_interval_sec: 300,
          last_sync_at: rackNerdQuota85.ts,
          last_sync_status: 'ok',
        }}
        timezone="Asia/Shanghai"
      />
    );

    expect(screen.getByText('85%')).toBeInTheDocument();
    expect(screen.getByText(/1\.65 TB/)).toBeInTheDocument();
    expect(screen.getByText(/1\.95 TB/)).toBeInTheDocument();
    expect(screen.getByText(/309\.9 GB/)).toBeInTheDocument();
    expect(screen.getByText(/双向计费 \(RX\+TX\)/)).toBeInTheDocument();

    const bar = screen.getByTestId('quota-progress-fill');
    expect(bar).toHaveAttribute('data-tone', 'red');
    expect(bar.className).toMatch(/bg-red-|bg-rose-/);
    // Asia/Shanghai timestamp for 2026-12-30T04:00:00Z -> 2026-12-30 12:00:00
    expect(screen.getByText(/2026-12-30 12:00:00/)).toBeInTheDocument();
  });

  it('renders emerald tone for <70% and outbound-only badge with cycle end date for Tencent Lighthouse', () => {
    render(
      <QuotaCard
        quota={lighthouseQuota35}
        binding={{
          id: 2,
          server_id: 2,
          account_id: 2,
          provider_type: 'tencent_cloud',
          resource_type: 'tc_lighthouse',
          external_id: 'lhins-xyz',
          region: 'ap-shanghai',
          billing_mode: 'monthly_package',
          poll_interval_sec: 300,
          last_sync_at: lighthouseQuota35.ts,
          last_sync_status: 'ok',
        }}
        timezone="Asia/Shanghai"
      />
    );

    expect(screen.getByText('35%')).toBeInTheDocument();
    expect(screen.getByText(/仅计出流量 \(TX\)/)).toBeInTheDocument();
    expect(screen.getByText(/2027-01-01 08:00:00/)).toBeInTheDocument();

    const bar = screen.getByTestId('quota-progress-fill');
    expect(bar).toHaveAttribute('data-tone', 'emerald');
    expect(bar.className).toMatch(/bg-emerald-/);
  });

  it('renders amber tone for 70-85% warning tier', () => {
    render(<QuotaCard quota={amberQuota75} timezone="Asia/Shanghai" />);
    const bar = screen.getByTestId('quota-progress-fill');
    expect(bar).toHaveAttribute('data-tone', 'amber');
    expect(bar.className).toMatch(/bg-amber-/);
  });

  it('renders CVM non-package billing mode clearly without fabricating a fake official percentage', () => {
    render(
      <QuotaCard
        quota={null}
        binding={cvmBindingNoQuota}
        timezone="Asia/Shanghai"
      />
    );

    expect(screen.getByText(/无官方月流量包配额/)).toBeInTheDocument();
    expect(screen.getByText(/TRAFFIC_POSTPAID_BY_HOUR/)).toBeInTheDocument();
    expect(screen.queryByTestId('quota-progress-fill')).not.toBeInTheDocument();
  });

  it('shows transient sync error warning while preserving last valid quota snapshot', () => {
    render(
      <QuotaCard
        quota={rackNerdQuota85}
        binding={{
          id: 1,
          server_id: 1,
          account_id: 1,
          provider_type: 'racknerd_solusvm',
          resource_type: 'solusvm_vps',
          external_id: 'rn-1',
          region: 'New York',
          billing_mode: 'monthly_package',
          poll_interval_sec: 300,
          last_sync_at: rackNerdQuota85.ts,
          last_sync_status: 'error',
          last_sync_error: 'HTTP 502 Bad Gateway',
        }}
        timezone="Asia/Shanghai"
      />
    );

    expect(screen.getByText('85%')).toBeInTheDocument();
    expect(screen.getByText(/已保留上次有效快照/)).toBeInTheDocument();
    expect(screen.getByText(/HTTP 502 Bad Gateway/)).toBeInTheDocument();
  });

  it('clearly distinguishes local NIC agent quota from official provider quota', () => {
    render(
      <QuotaCard
        quota={{
          ts: rackNerdQuota85.ts,
          total_bytes: 2000 * 1024 * 1024 * 1024,
          used_bytes: 1690 * 1024 * 1024 * 1024,
          free_bytes: 310 * 1024 * 1024 * 1024,
          used_pct: 84.5,
          billing_direction: 'local_both',
          cycle_end_at: rackNerdQuota85.ts + 10 * 86400,
          cycle_key: 'local-2026-12-01',
        }}
        timezone="Asia/Shanghai"
      />
    );

    expect(screen.getByText('本机网卡月流量统计')).toBeInTheDocument();
    expect(screen.getByText('本机 Agent 统计')).toBeInTheDocument();
    expect(screen.getByText('本机网卡双向 (RX+TX)')).toBeInTheDocument();
    expect(screen.queryByText('运营商官方流量配额')).not.toBeInTheDocument();
  });
});
