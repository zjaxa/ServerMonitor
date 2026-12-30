import { describe, expect, it } from 'vitest';
import {
  formatBytes,
  formatRateMbps,
  formatTimestamp,
  formatUptime,
  getBillingDirectionInfo,
  getQuotaTone,
  isMaskedOrEmptySecret,
  preserveSecretValue,
} from './format';

describe('formatBytes', () => {
  it('formats zero and small byte counts', () => {
    expect(formatBytes(0)).toBe('0 B');
    expect(formatBytes(-10)).toBe('0 B');
    expect(formatBytes(512)).toBe('512 B');
  });

  it('formats KB, MB, GB, and TB using 1024-base matching RackNerd SolusVM style', () => {
    expect(formatBytes(1536)).toBe('1.5 KB');
    expect(formatBytes(250 * 1024 * 1024)).toBe('250.0 MB');
    // 309.9 GiB -> 309.9 GB
    expect(formatBytes(Math.round(309.9 * 1024 ** 3))).toBe('309.9 GB');
    // RackNerd 2000 GiB total = 1.95 TB, 1.65 TiB used = 1.65 TB
    expect(formatBytes(2147483648000)).toBe('1.95 TB');
    expect(formatBytes(1814194185830)).toBe('1.65 TB');
  });
});

describe('getQuotaTone', () => {
  it('returns emerald for < 70%, amber for 70-85%, and red for >= 85%', () => {
    expect(getQuotaTone(0)).toBe('emerald');
    expect(getQuotaTone(69.9)).toBe('emerald');
    expect(getQuotaTone(70)).toBe('amber');
    expect(getQuotaTone(84.99)).toBe('amber');
    expect(getQuotaTone(85)).toBe('red');
    expect(getQuotaTone(99.5)).toBe('red');
  });
});

describe('getBillingDirectionInfo', () => {
  it('distinguishes RackNerd bidirectional, Tencent Lighthouse outbound, and CVM estimated outbound', () => {
    expect(getBillingDirectionInfo('both').label).toContain('双向');
    expect(getBillingDirectionInfo('outbound').label).toContain('仅计出流量');
    expect(getBillingDirectionInfo('outbound_estimated').label).toContain('估算');
  });
});

describe('formatTimestamp', () => {
  it('formats UTC unix seconds in Asia/Shanghai by default (+08:00)', () => {
    // 2026-12-30T00:05:09Z -> 2026-12-30 08:05:09 in Asia/Shanghai
    const utcSec = Date.UTC(2026, 11, 30, 0, 5, 9) / 1000;
    expect(formatTimestamp(utcSec)).toBe('2026-12-30 08:05:09');
    expect(formatTimestamp(utcSec, 'Asia/Shanghai')).toBe('2026-12-30 08:05:09');
    expect(formatTimestamp(utcSec, 'UTC')).toBe('2026-12-30 00:05:09');
  });

  it('handles missing timestamps safely', () => {
    expect(formatTimestamp(null)).toBe('从未');
    expect(formatTimestamp(undefined)).toBe('从未');
  });
});

describe('formatRateMbps & formatUptime', () => {
  it('formats bps to Mbps cleanly', () => {
    expect(formatRateMbps(1_250_000)).toBe('1.25 Mbps');
    expect(formatRateMbps(0)).toBe('0.00 Mbps');
  });

  it('formats uptime durations in Chinese', () => {
    expect(formatUptime(90060)).toBe('1 天 1 小时 1 分');
    expect(formatUptime(3660)).toBe('1 小时 1 分');
    expect(formatUptime(45)).toBe('45 秒');
  });
});

describe('secret masking helpers', () => {
  it('detects empty or masked placeholder strings', () => {
    expect(isMaskedOrEmptySecret('')).toBe(true);
    expect(isMaskedOrEmptySecret('   ')).toBe(true);
    expect(isMaskedOrEmptySecret('********')).toBe(true);
    expect(isMaskedOrEmptySecret('ab********56')).toBe(true);
    expect(isMaskedOrEmptySecret('real-secret-key-123')).toBe(false);
  });

  it('returns empty string when edit secret input is untouched/masked so backend preserves stored secret', () => {
    expect(preserveSecretValue('', 'ab********56')).toBe('');
    expect(preserveSecretValue('********', 'ab********56')).toBe('');
    expect(preserveSecretValue('ab********56', 'ab********56')).toBe('');
    expect(preserveSecretValue('new-real-secret', 'ab********56')).toBe('new-real-secret');
  });
});
