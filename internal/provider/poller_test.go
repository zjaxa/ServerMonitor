package provider_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jay/servermonitor/internal/crypto"
	"github.com/jay/servermonitor/internal/provider"
	"github.com/jay/servermonitor/internal/provider/racknerd"
	"github.com/jay/servermonitor/internal/storage"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(t time.Time) *fakeClock {
	return &fakeClock{now: t.UTC()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t.UTC()
}

func (c *fakeClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

type bandwidthCall struct {
	binding provider.BindingConfig
	from    time.Time
	to      time.Time
}

type fakeAdapter struct {
	mu sync.Mutex

	typ  string
	caps provider.ProviderCapabilities

	quotaFn     func(ctx context.Context, creds provider.RawCredentials, binding provider.BindingConfig) (*provider.TrafficQuotaSnapshot, error)
	bandwidthFn func(ctx context.Context, creds provider.RawCredentials, binding provider.BindingConfig, from, to time.Time) ([]provider.BandwidthPoint, error)

	quotaCalls     int
	bandwidthCalls []bandwidthCall
	lastCreds      provider.RawCredentials
	lastBinding    provider.BindingConfig
}

func (f *fakeAdapter) Type() string { return f.typ }

func (f *fakeAdapter) Capabilities() provider.ProviderCapabilities { return f.caps }

func (f *fakeAdapter) ValidateCredentials(context.Context, provider.RawCredentials, provider.AccountConfig) error {
	return nil
}

func (f *fakeAdapter) DiscoverResources(context.Context, provider.RawCredentials, provider.AccountConfig) ([]provider.DiscoveredResource, error) {
	return nil, provider.ErrNotSupported
}

func (f *fakeAdapter) FetchQuota(ctx context.Context, creds provider.RawCredentials, binding provider.BindingConfig) (*provider.TrafficQuotaSnapshot, error) {
	f.mu.Lock()
	f.quotaCalls++
	f.lastCreds = make(provider.RawCredentials, len(creds))
	for k, v := range creds {
		f.lastCreds[k] = v
	}
	f.lastBinding = binding
	fn := f.quotaFn
	f.mu.Unlock()

	if fn == nil {
		return nil, nil
	}
	return fn(ctx, creds, binding)
}

func (f *fakeAdapter) FetchBandwidthSeries(ctx context.Context, creds provider.RawCredentials, binding provider.BindingConfig, from, to time.Time) ([]provider.BandwidthPoint, error) {
	f.mu.Lock()
	f.bandwidthCalls = append(f.bandwidthCalls, bandwidthCall{
		binding: binding,
		from:    from,
		to:      to,
	})
	f.lastCreds = make(provider.RawCredentials, len(creds))
	for k, v := range creds {
		f.lastCreds[k] = v
	}
	f.lastBinding = binding
	fn := f.bandwidthFn
	f.mu.Unlock()

	if fn == nil {
		return nil, nil
	}
	return fn(ctx, creds, binding, from, to)
}

func (f *fakeAdapter) QuotaCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.quotaCalls
}

func (f *fakeAdapter) BandwidthCallHistory() []bandwidthCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]bandwidthCall, len(f.bandwidthCalls))
	copy(out, f.bandwidthCalls)
	return out
}

func (f *fakeAdapter) LastCreds() provider.RawCredentials {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(provider.RawCredentials, len(f.lastCreds))
	for k, v := range f.lastCreds {
		out[k] = v
	}
	return out
}

type pollerTestEnv struct {
	db  *storage.DB
	box *crypto.SecretBox
	reg *provider.Registry
}

func newPollerTestEnv(t *testing.T) *pollerTestEnv {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "poller_test.db")
	db, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("storage.Open failed: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})

	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	box, err := crypto.NewSecretBox(key)
	if err != nil {
		t.Fatalf("crypto.NewSecretBox failed: %v", err)
	}

	return &pollerTestEnv{
		db:  db,
		box: box,
		reg: provider.NewRegistry(),
	}
}

func (e *pollerTestEnv) createServer(t *testing.T, name string) int64 {
	t.Helper()
	id, err := e.db.CreateServer(context.Background(), &storage.Server{
		Name:           name,
		DisplayIP:      "192.0.2.10",
		Region:         "us-ny",
		AgentTokenHash: fmt.Sprintf("hash-%s-%d", name, time.Now().UnixNano()),
		AgentStatus:    "never_connected",
		MetaJSON:       "{}",
	})
	if err != nil {
		t.Fatalf("CreateServer(%q) failed: %v", name, err)
	}
	return id
}

func (e *pollerTestEnv) createAccount(t *testing.T, providerType, name string, creds map[string]string, cfg provider.AccountConfig, enabled bool) int64 {
	t.Helper()
	rawCreds, err := json.Marshal(creds)
	if err != nil {
		t.Fatalf("marshal creds failed: %v", err)
	}
	enc, err := e.box.Encrypt(rawCreds)
	if err != nil {
		t.Fatalf("encrypt creds failed: %v", err)
	}
	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal AccountConfig failed: %v", err)
	}
	id, err := e.db.CreateProviderAccount(context.Background(), &storage.ProviderAccount{
		ProviderType:   providerType,
		Name:           name,
		CredentialsEnc: enc,
		ConfigJSON:     string(cfgBytes),
		Enabled:        enabled,
	})
	if err != nil {
		t.Fatalf("CreateProviderAccount(%q) failed: %v", name, err)
	}
	return id
}

func (e *pollerTestEnv) createBinding(t *testing.T, b *storage.ProviderBinding) int64 {
	t.Helper()
	id, err := e.db.CreateProviderBinding(context.Background(), b)
	if err != nil {
		t.Fatalf("CreateProviderBinding failed: %v", err)
	}
	return id
}

func TestSyncBindingNow_SavesQuotaAndDetectsRackNerdCycleReset(t *testing.T) {
	const (
		gb = int64(1024 * 1024 * 1024)
		tb = int64(1024 * 1024 * 1024 * 1024)
	)
	ctx := context.Background()
	env := newPollerTestEnv(t)
	clock := newFakeClock(time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC))

	snapshots := []*provider.TrafficQuotaSnapshot{
		{
			TotalBytes:       2 * tb,
			UsedBytes:        1650 * gb,
			FreeBytes:        2*tb - 1650*gb,
			UsedPct:          float64(1650*gb) / float64(2*tb) * 100,
			BillingDirection: provider.BillingDirectionBoth,
		},
		{
			// Minor jitter (-10GB, <1% drop): must keep the exact same CycleKey.
			TotalBytes:       2 * tb,
			UsedBytes:        1640 * gb,
			FreeBytes:        2*tb - 1640*gb,
			UsedPct:          float64(1640*gb) / float64(2*tb) * 100,
			BillingDirection: provider.BillingDirectionBoth,
		},
		{
			// Monthly reset (1.64TB -> 1GB, >20% and >100MB drop): must generate a new distinct CycleKey.
			TotalBytes:       2 * tb,
			UsedBytes:        1 * gb,
			FreeBytes:        2*tb - 1*gb,
			UsedPct:          float64(1*gb) / float64(2*tb) * 100,
			BillingDirection: provider.BillingDirectionBoth,
		},
	}

	var idx int
	adapter := &fakeAdapter{
		typ: provider.ProviderTypeRackNerd,
		caps: provider.ProviderCapabilities{
			SupportsQuota:           true,
			SupportsBandwidthSeries: false,
		},
		quotaFn: func(context.Context, provider.RawCredentials, provider.BindingConfig) (*provider.TrafficQuotaSnapshot, error) {
			s := *snapshots[idx]
			s.Timestamp = clock.Now()
			idx++
			return &s, nil
		},
	}
	env.reg.Register(adapter)

	serverID := env.createServer(t, "ddrn0")
	accountID := env.createAccount(t, provider.ProviderTypeRackNerd, "RN-NY",
		map[string]string{"key": "RN-KEY-123456", "hash": "RN-HASH-789012"},
		provider.AccountConfig{PanelURL: "https://ctrl.racknerd.com"},
		true,
	)
	bindingID := env.createBinding(t, &storage.ProviderBinding{
		ServerID:        serverID,
		AccountID:       accountID,
		ResourceType:    provider.ResourceTypeSolusVMVPS,
		ExternalID:      "ddrn0",
		Region:          "New York",
		BillingMode:     "monthly_quota",
		PollIntervalSec: 300,
	})

	var syncedServers []int64
	poller := provider.NewPoller(env.db, env.box, env.reg, func(sid int64) {
		syncedServers = append(syncedServers, sid)
	}).WithClock(clock.Now)

	// Sync 1: 1.65TB
	if err := poller.SyncBindingNow(ctx, bindingID); err != nil {
		t.Fatalf("Sync 1 failed: %v", err)
	}
	if got := adapter.LastCreds()["panel_url"]; got != "https://ctrl.racknerd.com" {
		t.Fatalf("panel_url from AccountConfig = %q, want %q", got, "https://ctrl.racknerd.com")
	}

	snap1, err := env.db.GetLatestTrafficSnapshot(ctx, serverID)
	if err != nil {
		t.Fatalf("GetLatestTrafficSnapshot after sync 1 failed: %v", err)
	}
	wantKey1, _ := racknerd.DetectCycleReset(0, 1650*gb, "", clock.Now())
	if snap1.UsedBytes != 1650*gb || snap1.CycleKey != wantKey1 {
		t.Fatalf("unexpected snap1: %+v (want CycleKey %q)", snap1, wantKey1)
	}

	// Sync 2: minor jitter -> CycleKey must remain unchanged.
	clock.Advance(5 * time.Minute)
	if err := poller.SyncBindingNow(ctx, bindingID); err != nil {
		t.Fatalf("Sync 2 failed: %v", err)
	}
	snap2, err := env.db.GetLatestTrafficSnapshot(ctx, serverID)
	if err != nil {
		t.Fatalf("GetLatestTrafficSnapshot after sync 2 failed: %v", err)
	}
	wantKey2, reset2 := racknerd.DetectCycleReset(1650*gb, 1640*gb, snap1.CycleKey, clock.Now())
	if reset2 || snap2.CycleKey != wantKey2 || snap2.CycleKey != snap1.CycleKey {
		t.Fatalf("minor jitter changed CycleKey: got %q, want %q", snap2.CycleKey, wantKey2)
	}

	// Sync 3: reset to 1GB -> CycleKey must change.
	clock.Advance(5 * time.Minute)
	if err := poller.SyncBindingNow(ctx, bindingID); err != nil {
		t.Fatalf("Sync 3 failed: %v", err)
	}
	snap3, err := env.db.GetLatestTrafficSnapshot(ctx, serverID)
	if err != nil {
		t.Fatalf("GetLatestTrafficSnapshot after sync 3 failed: %v", err)
	}
	wantKey3, reset3 := racknerd.DetectCycleReset(1640*gb, 1*gb, snap2.CycleKey, clock.Now())
	if !reset3 || snap3.UsedBytes != 1*gb || snap3.CycleKey != wantKey3 || snap3.CycleKey == snap1.CycleKey {
		t.Fatalf("expected reset CycleKey %q (distinct from %q), got %+v", wantKey3, snap1.CycleKey, snap3)
	}

	allSnaps, err := env.db.ListTrafficSnapshots(ctx, serverID, 0, clock.Now().Unix()+10)
	if err != nil {
		t.Fatalf("ListTrafficSnapshots failed: %v", err)
	}
	if len(allSnaps) != 3 {
		t.Fatalf("stored snapshot count = %d, want 3", len(allSnaps))
	}

	gotBinding, err := env.db.GetProviderBinding(ctx, bindingID)
	if err != nil {
		t.Fatalf("GetProviderBinding failed: %v", err)
	}
	if gotBinding.LastSyncStatus != "ok" || gotBinding.LastSyncError != "" || gotBinding.FirstErrorAt != nil {
		t.Fatalf("unexpected binding sync status: %+v", gotBinding)
	}
	if gotBinding.LastSyncAt == nil || *gotBinding.LastSyncAt != clock.Now().Unix() {
		t.Fatalf("LastSyncAt = %v, want %d", gotBinding.LastSyncAt, clock.Now().Unix())
	}
	if len(syncedServers) != 3 || syncedServers[0] != serverID || syncedServers[2] != serverID {
		t.Fatalf("onSync calls = %v, want 3 calls for server %d", syncedServers, serverID)
	}
}

func TestSyncBindingNow_TransientFailurePreservesLastValidQuota(t *testing.T) {
	const (
		secretKey  = "RN-SUPER-SECRET-KEY-999"
		secretHash = "RN-SUPER-SECRET-HASH-888"
	)
	ctx := context.Background()
	env := newPollerTestEnv(t)
	t1 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	clock := newFakeClock(t1)

	callNum := 0
	adapter := &fakeAdapter{
		typ: provider.ProviderTypeRackNerd,
		caps: provider.ProviderCapabilities{
			SupportsQuota:           true,
			SupportsBandwidthSeries: false,
		},
		quotaFn: func(context.Context, provider.RawCredentials, provider.BindingConfig) (*provider.TrafficQuotaSnapshot, error) {
			callNum++
			switch callNum {
			case 1:
				return &provider.TrafficQuotaSnapshot{
					Timestamp:        clock.Now(),
					TotalBytes:       2_000_000_000_000,
					UsedBytes:        1_700_000_000_000,
					FreeBytes:        300_000_000_000,
					UsedPct:          85.0,
					BillingDirection: provider.BillingDirectionBoth,
				}, nil
			case 2:
				return nil, fmt.Errorf("racknerd: HTTP 502 Bad Gateway while authenticating key=%s hash=%s", secretKey, secretHash)
			default:
				return nil, errors.New("racknerd: HTTP 503 Service Unavailable")
			}
		},
	}
	env.reg.Register(adapter)

	serverID := env.createServer(t, "ddrn-transient")
	accountID := env.createAccount(t, provider.ProviderTypeRackNerd, "RN-Transient",
		map[string]string{"key": secretKey, "hash": secretHash},
		provider.AccountConfig{},
		true,
	)
	bindingID := env.createBinding(t, &storage.ProviderBinding{
		ServerID:        serverID,
		AccountID:       accountID,
		ResourceType:    provider.ResourceTypeSolusVMVPS,
		ExternalID:      "ddrn-transient",
		PollIntervalSec: 300,
	})

	onSyncCount := 0
	poller := provider.NewPoller(env.db, env.box, env.reg, func(int64) {
		onSyncCount++
	}).WithClock(clock.Now)

	// Sync 1 succeeds with 85%.
	if err := poller.SyncBindingNow(ctx, bindingID); err != nil {
		t.Fatalf("Sync 1 failed: %v", err)
	}
	if onSyncCount != 1 {
		t.Fatalf("onSyncCount after sync 1 = %d, want 1", onSyncCount)
	}

	// Sync 2 fails with HTTP 502 (and attempts to leak credentials).
	t2 := clock.Advance(5 * time.Minute)
	err := poller.SyncBindingNow(ctx, bindingID)
	if err == nil {
		t.Fatalf("Sync 2 expected error, got nil")
	}
	if strings.Contains(err.Error(), secretKey) || strings.Contains(err.Error(), secretHash) {
		t.Fatalf("returned error leaked secret credentials: %q", err.Error())
	}
	if onSyncCount != 1 {
		t.Fatalf("onSync should not be called on failed sync, got %d", onSyncCount)
	}

	// Last valid quota snapshot MUST still be 85%.
	latest, err := env.db.GetLatestTrafficSnapshot(ctx, serverID)
	if err != nil {
		t.Fatalf("GetLatestTrafficSnapshot failed: %v", err)
	}
	if latest.UsedPct != 85.0 || latest.UsedBytes != 1_700_000_000_000 {
		t.Fatalf("transient failure corrupted latest snapshot: %+v", latest)
	}

	bindingAfterErr1, err := env.db.GetProviderBinding(ctx, bindingID)
	if err != nil {
		t.Fatalf("GetProviderBinding failed: %v", err)
	}
	if bindingAfterErr1.LastSyncStatus != "error" {
		t.Fatalf("LastSyncStatus = %q, want %q", bindingAfterErr1.LastSyncStatus, "error")
	}
	if !strings.Contains(bindingAfterErr1.LastSyncError, "HTTP 502") {
		t.Fatalf("LastSyncError = %q, want to contain HTTP 502", bindingAfterErr1.LastSyncError)
	}
	if strings.Contains(bindingAfterErr1.LastSyncError, secretKey) || strings.Contains(bindingAfterErr1.LastSyncError, secretHash) {
		t.Fatalf("stored LastSyncError leaked secret credentials: %q", bindingAfterErr1.LastSyncError)
	}
	if bindingAfterErr1.FirstErrorAt == nil || *bindingAfterErr1.FirstErrorAt != t2.Unix() {
		t.Fatalf("FirstErrorAt = %v, want %d", bindingAfterErr1.FirstErrorAt, t2.Unix())
	}

	// Sync 3 fails 65 minutes later: first_error_at MUST stay pinned at t2 for >1h alerting.
	t3 := clock.Advance(65 * time.Minute)
	if err := poller.SyncBindingNow(ctx, bindingID); err == nil {
		t.Fatalf("Sync 3 expected error, got nil")
	}

	bindingAfterErr2, err := env.db.GetProviderBinding(ctx, bindingID)
	if err != nil {
		t.Fatalf("GetProviderBinding after err 2 failed: %v", err)
	}
	if bindingAfterErr2.FirstErrorAt == nil || *bindingAfterErr2.FirstErrorAt != t2.Unix() {
		t.Fatalf("consecutive error overwrote FirstErrorAt: got %v, want %d", bindingAfterErr2.FirstErrorAt, t2.Unix())
	}
	if bindingAfterErr2.LastSyncAt == nil || *bindingAfterErr2.LastSyncAt != t3.Unix() {
		t.Fatalf("LastSyncAt = %v, want %d", bindingAfterErr2.LastSyncAt, t3.Unix())
	}
	if !strings.Contains(bindingAfterErr2.LastSyncError, "HTTP 503") {
		t.Fatalf("LastSyncError = %q, want to contain HTTP 503", bindingAfterErr2.LastSyncError)
	}

	// Snapshot STILL untouched at 85%.
	latest2, err := env.db.GetLatestTrafficSnapshot(ctx, serverID)
	if err != nil {
		t.Fatalf("GetLatestTrafficSnapshot after err 2 failed: %v", err)
	}
	if latest2.UsedPct != 85.0 || latest2.ID != latest.ID {
		t.Fatalf("second transient failure altered snapshot: got %+v, want ID %d", latest2, latest.ID)
	}
}

func TestSyncBindingNow_RecoveryClearsSyncError(t *testing.T) {
	ctx := context.Background()
	env := newPollerTestEnv(t)
	clock := newFakeClock(time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC))

	callNum := 0
	adapter := &fakeAdapter{
		typ: provider.ProviderTypeRackNerd,
		caps: provider.ProviderCapabilities{
			SupportsQuota: true,
		},
		quotaFn: func(context.Context, provider.RawCredentials, provider.BindingConfig) (*provider.TrafficQuotaSnapshot, error) {
			callNum++
			switch callNum {
			case 1:
				return &provider.TrafficQuotaSnapshot{
					Timestamp:        clock.Now(),
					TotalBytes:       1000,
					UsedBytes:        800,
					FreeBytes:        200,
					UsedPct:          80.0,
					BillingDirection: provider.BillingDirectionBoth,
				}, nil
			case 2:
				return nil, errors.New("racknerd: panel maintenance HTTP 502")
			default:
				return &provider.TrafficQuotaSnapshot{
					Timestamp:        clock.Now(),
					TotalBytes:       1000,
					UsedBytes:        820,
					FreeBytes:        180,
					UsedPct:          82.0,
					BillingDirection: provider.BillingDirectionBoth,
				}, nil
			}
		},
	}
	env.reg.Register(adapter)

	serverID := env.createServer(t, "ddrn-recover")
	accountID := env.createAccount(t, provider.ProviderTypeRackNerd, "RN-Recover",
		map[string]string{"key": "valid-key-123", "hash": "valid-hash-456"},
		provider.AccountConfig{},
		true,
	)
	bindingID := env.createBinding(t, &storage.ProviderBinding{
		ServerID:        serverID,
		AccountID:       accountID,
		ResourceType:    provider.ResourceTypeSolusVMVPS,
		ExternalID:      "ddrn-recover",
		PollIntervalSec: 300,
	})

	poller := provider.NewPoller(env.db, env.box, env.reg, nil).WithClock(clock.Now)

	if err := poller.SyncBindingNow(ctx, bindingID); err != nil {
		t.Fatalf("Sync 1 failed: %v", err)
	}
	clock.Advance(5 * time.Minute)
	if err := poller.SyncBindingNow(ctx, bindingID); err == nil {
		t.Fatalf("Sync 2 expected error, got nil")
	}

	bErr, err := env.db.GetProviderBinding(ctx, bindingID)
	if err != nil {
		t.Fatalf("GetProviderBinding failed: %v", err)
	}
	if bErr.LastSyncStatus != "error" || bErr.FirstErrorAt == nil {
		t.Fatalf("expected error state before recovery, got %+v", bErr)
	}

	// Third sync recovers.
	clock.Advance(5 * time.Minute)
	if err := poller.SyncBindingNow(ctx, bindingID); err != nil {
		t.Fatalf("Sync 3 recovery failed: %v", err)
	}

	bOK, err := env.db.GetProviderBinding(ctx, bindingID)
	if err != nil {
		t.Fatalf("GetProviderBinding after recovery failed: %v", err)
	}
	if bOK.LastSyncStatus != "ok" || bOK.LastSyncError != "" || bOK.FirstErrorAt != nil {
		t.Fatalf("recovery did not clear sync error state: %+v", bOK)
	}

	latest, err := env.db.GetLatestTrafficSnapshot(ctx, serverID)
	if err != nil {
		t.Fatalf("GetLatestTrafficSnapshot after recovery failed: %v", err)
	}
	if latest.UsedBytes != 820 || latest.UsedPct != 82.0 {
		t.Fatalf("expected updated snapshot after recovery, got %+v", latest)
	}
}

func TestBackfillBinding_DeduplicatesPoints(t *testing.T) {
	ctx := context.Background()
	env := newPollerTestEnv(t)
	base := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	clock := newFakeClock(base)

	callNum := 0
	adapter := &fakeAdapter{
		typ: provider.ProviderTypeTencent,
		caps: provider.ProviderCapabilities{
			SupportsDiscovery:       true,
			SupportsQuota:           true,
			SupportsBandwidthSeries: true,
		},
		bandwidthFn: func(_ context.Context, _ provider.RawCredentials, _ provider.BindingConfig, from, to time.Time) ([]provider.BandwidthPoint, error) {
			callNum++
			if callNum == 1 {
				return []provider.BandwidthPoint{
					{Timestamp: base.Add(-3 * time.Minute), RxBps: 1_000_000, TxBps: 2_000_000, Source: "tc_monitor"},
					{Timestamp: base.Add(-2 * time.Minute), RxBps: 1_500_000, TxBps: 2_500_000, Source: "tc_monitor"},
					{Timestamp: base.Add(-1 * time.Minute), RxBps: 2_000_000, TxBps: 3_000_000, Source: "tc_monitor"},
				}, nil
			}
			// Overlapping points at -2m and -1m (with updated value at -1m) plus new point at 0m.
			return []provider.BandwidthPoint{
				{Timestamp: base.Add(-2 * time.Minute), RxBps: 1_500_000, TxBps: 2_500_000, Source: "tc_monitor"},
				{Timestamp: base.Add(-1 * time.Minute), RxBps: 2_200_000, TxBps: 3_300_000, Source: "tc_monitor"},
				{Timestamp: base, RxBps: 2_800_000, TxBps: 4_000_000, Source: "tc_monitor"},
			}, nil
		},
	}
	env.reg.Register(adapter)

	serverID := env.createServer(t, "tx-lh-01")
	accountID := env.createAccount(t, provider.ProviderTypeTencent, "Tencent Main",
		map[string]string{"secret_id": "AKID-TEST-1234", "secret_key": "SK-TEST-5678"},
		provider.AccountConfig{Regions: []string{"ap-shanghai"}},
		true,
	)
	bindingID := env.createBinding(t, &storage.ProviderBinding{
		ServerID:        serverID,
		AccountID:       accountID,
		ResourceType:    provider.ResourceTypeLighthouse,
		ExternalID:      "lhins-abc123",
		Region:          "ap-shanghai",
		BillingMode:     "TRAFFIC_PACKAGE",
		PollIntervalSec: 300,
	})

	poller := provider.NewPoller(env.db, env.box, env.reg, nil).WithClock(clock.Now)

	if err := poller.BackfillBinding(ctx, bindingID, 24*time.Hour); err != nil {
		t.Fatalf("BackfillBinding 1 failed: %v", err)
	}
	if err := poller.BackfillBinding(ctx, bindingID, 24*time.Hour); err != nil {
		t.Fatalf("BackfillBinding 2 failed: %v", err)
	}

	calls := adapter.BandwidthCallHistory()
	if len(calls) != 2 {
		t.Fatalf("FetchBandwidthSeries call count = %d, want 2", len(calls))
	}
	if calls[0].to.Sub(calls[0].from) != 24*time.Hour {
		t.Fatalf("backfill window = %v, want 24h", calls[0].to.Sub(calls[0].from))
	}

	pts, err := env.db.ListBandwidthPoints(ctx, serverID, base.Add(-24*time.Hour).Unix(), base.Add(time.Minute).Unix())
	if err != nil {
		t.Fatalf("ListBandwidthPoints failed: %v", err)
	}
	if len(pts) != 4 {
		t.Fatalf("deduplicated point count = %d, want 4: %+v", len(pts), pts)
	}
	// Verify overlapping point at -1m was cleanly updated by upsert.
	if pts[2].TS != base.Add(-1*time.Minute).Unix() || pts[2].RxBps != 2_200_000 || pts[2].TxBps != 3_300_000 {
		t.Fatalf("overlapping point not upserted properly: %+v", pts[2])
	}
	if pts[3].TS != base.Unix() || pts[3].TxBps != 4_000_000 {
		t.Fatalf("newest point mismatch: %+v", pts[3])
	}
}

func TestSyncBindingNow_CVMCustomMonthlyQuotaEstimatesOutbound(t *testing.T) {
	ctx := context.Background()
	env := newPollerTestEnv(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := newFakeClock(now)

	// 100 GiB custom monthly budget.
	const customQuota = int64(100 * 1024 * 1024 * 1024)

	adapter := &fakeAdapter{
		typ: provider.ProviderTypeTencent,
		caps: provider.ProviderCapabilities{
			SupportsDiscovery:       true,
			SupportsQuota:           true,
			SupportsBandwidthSeries: true,
		},
		quotaFn: func(context.Context, provider.RawCredentials, provider.BindingConfig) (*provider.TrafficQuotaSnapshot, error) {
			// Real Tencent CVM adapter returns (nil, nil) without fabricating an official package.
			return nil, nil
		},
		bandwidthFn: func(context.Context, provider.RawCredentials, provider.BindingConfig, time.Time, time.Time) ([]provider.BandwidthPoint, error) {
			// 3 samples spaced 300s apart in the current UTC month at 80 Mbps (= 10_000_000 bytes/sec).
			// Total span = 600s -> integrated outbound bytes = 600 * 10_000_000 = 6_000_000_000 bytes.
			return []provider.BandwidthPoint{
				{Timestamp: now.Add(-10 * time.Minute), RxBps: 5_000_000, TxBps: 80_000_000, Source: "tc_monitor"},
				{Timestamp: now.Add(-5 * time.Minute), RxBps: 5_000_000, TxBps: 80_000_000, Source: "tc_monitor"},
				{Timestamp: now, RxBps: 5_000_000, TxBps: 80_000_000, Source: "tc_monitor"},
			}, nil
		},
	}
	env.reg.Register(adapter)

	serverID := env.createServer(t, "tx-cvm-budget")
	accountID := env.createAccount(t, provider.ProviderTypeTencent, "Tencent CVM",
		map[string]string{"secret_id": "AKID-CVM-1234", "secret_key": "SK-CVM-5678"},
		provider.AccountConfig{Regions: []string{"ap-guangzhou"}},
		true,
	)
	bindingID := env.createBinding(t, &storage.ProviderBinding{
		ServerID:                serverID,
		AccountID:               accountID,
		ResourceType:            provider.ResourceTypeCVM,
		ExternalID:              "ins-cvm001",
		Region:                  "ap-guangzhou",
		BillingMode:             "TRAFFIC_POSTPAID_BY_HOUR",
		CustomMonthlyQuotaBytes: customQuota,
		PollIntervalSec:         300,
	})

	// Seed previous-month bandwidth points that MUST NOT be included in December's monthly estimate.
	prevMonth := time.Date(2026, 11, 30, 23, 50, 0, 0, time.UTC)
	if err := env.db.UpsertBandwidthPoints(ctx, []storage.BandwidthPoint{
		{ServerID: serverID, BindingID: bindingID, TS: prevMonth.Unix(), RxBps: 0, TxBps: 800_000_000, Source: "tc_monitor"},
		{ServerID: serverID, BindingID: bindingID, TS: prevMonth.Add(5 * time.Minute).Unix(), RxBps: 0, TxBps: 800_000_000, Source: "tc_monitor"},
	}); err != nil {
		t.Fatalf("seed prev month points failed: %v", err)
	}

	poller := provider.NewPoller(env.db, env.box, env.reg, nil).WithClock(clock.Now)
	if err := poller.SyncBindingNow(ctx, bindingID); err != nil {
		t.Fatalf("SyncBindingNow(CVM) failed: %v", err)
	}

	snap, err := env.db.GetLatestTrafficSnapshot(ctx, serverID)
	if err != nil {
		t.Fatalf("GetLatestTrafficSnapshot(CVM) failed: %v", err)
	}
	const wantUsed = int64(6_000_000_000)
	if snap.BillingDirection != provider.BillingDirectionOutboundEstimated {
		t.Fatalf("BillingDirection = %q, want %q", snap.BillingDirection, provider.BillingDirectionOutboundEstimated)
	}
	if snap.CycleKey != "cvm-2026-12" {
		t.Fatalf("CycleKey = %q, want %q", snap.CycleKey, "cvm-2026-12")
	}
	if snap.TotalBytes != customQuota {
		t.Fatalf("TotalBytes = %d, want %d", snap.TotalBytes, customQuota)
	}
	if snap.UsedBytes != wantUsed {
		t.Fatalf("UsedBytes = %d, want %d", snap.UsedBytes, wantUsed)
	}
	if snap.FreeBytes != customQuota-wantUsed {
		t.Fatalf("FreeBytes = %d, want %d", snap.FreeBytes, customQuota-wantUsed)
	}
	wantPct := float64(wantUsed) / float64(customQuota) * 100
	if math.Abs(snap.UsedPct-wantPct) > 0.0001 {
		t.Fatalf("UsedPct = %f, want %f", snap.UsedPct, wantPct)
	}
	wantMonthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Unix()
	wantMonthEnd := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	if snap.CycleStartAt == nil || *snap.CycleStartAt != wantMonthStart {
		t.Fatalf("CycleStartAt = %v, want %d", snap.CycleStartAt, wantMonthStart)
	}
	if snap.CycleEndAt == nil || *snap.CycleEndAt != wantMonthEnd {
		t.Fatalf("CycleEndAt = %v, want %d", snap.CycleEndAt, wantMonthEnd)
	}

	// Verify CVM WITHOUT custom_monthly_quota_bytes does NOT fabricate any traffic snapshot.
	serverNoQuota := env.createServer(t, "tx-cvm-no-budget")
	bindingNoQuota := env.createBinding(t, &storage.ProviderBinding{
		ServerID:                serverNoQuota,
		AccountID:               accountID,
		ResourceType:            provider.ResourceTypeCVM,
		ExternalID:              "ins-cvm002",
		Region:                  "ap-guangzhou",
		BillingMode:             "BANDWIDTH_PREPAID",
		CustomMonthlyQuotaBytes: 0,
		PollIntervalSec:         300,
	})
	if err := poller.SyncBindingNow(ctx, bindingNoQuota); err != nil {
		t.Fatalf("SyncBindingNow(CVM no budget) failed: %v", err)
	}
	if _, err := env.db.GetLatestTrafficSnapshot(ctx, serverNoQuota); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected no fabricated snapshot for CVM without custom quota, got err=%v", err)
	}
}

func TestPoller_StartSchedulerBackoffAndManualBypass(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	env := newPollerTestEnv(t)
	clock := newFakeClock(time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))

	var (
		mu       sync.Mutex
		failNext = true
	)
	attemptCh := make(chan string, 32)

	adapter := &fakeAdapter{
		typ: provider.ProviderTypeRackNerd,
		caps: provider.ProviderCapabilities{
			SupportsQuota: true,
		},
		quotaFn: func(_ context.Context, _ provider.RawCredentials, b provider.BindingConfig) (*provider.TrafficQuotaSnapshot, error) {
			mu.Lock()
			shouldFail := failNext
			mu.Unlock()
			attemptCh <- b.ExternalID
			if shouldFail {
				return nil, errors.New("racknerd: temporary timeout")
			}
			return &provider.TrafficQuotaSnapshot{
				Timestamp:        clock.Now(),
				TotalBytes:       1000,
				UsedBytes:        100,
				FreeBytes:        900,
				UsedPct:          10,
				BillingDirection: provider.BillingDirectionBoth,
			}, nil
		},
	}
	env.reg.Register(adapter)

	enabledSrv := env.createServer(t, "rn-enabled")
	enabledAcct := env.createAccount(t, provider.ProviderTypeRackNerd, "RN-Enabled",
		map[string]string{"key": "enabled-key-123", "hash": "enabled-hash-456"},
		provider.AccountConfig{},
		true,
	)
	enabledBinding := env.createBinding(t, &storage.ProviderBinding{
		ServerID:        enabledSrv,
		AccountID:       enabledAcct,
		ResourceType:    provider.ResourceTypeSolusVMVPS,
		ExternalID:      "enabled-vps",
		PollIntervalSec: 60, // 1m poll interval -> backoff 2m -> 4m -> 8m -> 16m -> 30m -> 30m
	})

	disabledSrv := env.createServer(t, "rn-disabled")
	disabledAcct := env.createAccount(t, provider.ProviderTypeRackNerd, "RN-Disabled",
		map[string]string{"key": "disabled-key-123", "hash": "disabled-hash-456"},
		provider.AccountConfig{},
		false,
	)
	_ = env.createBinding(t, &storage.ProviderBinding{
		ServerID:        disabledSrv,
		AccountID:       disabledAcct,
		ResourceType:    provider.ResourceTypeSolusVMVPS,
		ExternalID:      "disabled-vps",
		PollIntervalSec: 60,
	})

	poller := provider.NewPoller(env.db, env.box, env.reg, nil).
		WithClock(clock.Now).
		WithTickInterval(5 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		defer close(done)
		poller.Start(ctx)
	}()

	waitAttempt := func(desc string) {
		t.Helper()
		select {
		case extID := <-attemptCh:
			if extID != "enabled-vps" {
				t.Fatalf("%s: unexpected poll for %q (disabled account must not be polled)", desc, extID)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: timed out waiting for poll attempt", desc)
		}
	}

	assertNoAttempt := func(desc string) {
		t.Helper()
		select {
		case extID := <-attemptCh:
			t.Fatalf("%s: unexpected poll for %q while in backoff/before interval", desc, extID)
		case <-time.After(35 * time.Millisecond):
		}
	}

	// 1. Initial immediate poll fails -> backoff = 2m.
	waitAttempt("initial poll (failure #1)")
	// Advance 90s (< 2m backoff, even though poll_interval_sec is 60s): must NOT poll yet.
	clock.Advance(90 * time.Second)
	assertNoAttempt("within 2m backoff")

	// 2. Reach 2m -> failure #2 -> backoff = 4m.
	clock.Advance(30 * time.Second)
	waitAttempt("retry after 2m backoff (failure #2)")
	clock.Advance(3*time.Minute + 30*time.Second)
	assertNoAttempt("within 4m backoff")

	// 3. Reach 4m -> failure #3 -> backoff = 8m.
	clock.Advance(30 * time.Second)
	waitAttempt("retry after 4m backoff (failure #3)")
	clock.Advance(8 * time.Minute)
	waitAttempt("retry after 8m backoff (failure #4)")
	clock.Advance(16 * time.Minute)
	waitAttempt("retry after 16m backoff (failure #5)")

	// Next backoff is capped at 30m (not 32m).
	clock.Advance(29 * time.Minute)
	assertNoAttempt("within 30m capped backoff")
	clock.Advance(1 * time.Minute)
	waitAttempt("retry after 30m capped backoff (failure #6)")

	// Now in another 30m backoff window; flip adapter to succeed and trigger manual SyncBindingNow.
	mu.Lock()
	failNext = false
	mu.Unlock()

	clock.Advance(1 * time.Minute)
	if err := poller.SyncBindingNow(ctx, enabledBinding); err != nil {
		t.Fatalf("manual SyncBindingNow should bypass 30m backoff and succeed: %v", err)
	}
	waitAttempt("manual SyncBindingNow bypass")

	// Backoff is now cleared: normal 60s interval resumes!
	clock.Advance(30 * time.Second)
	assertNoAttempt("within normal 60s interval after recovery")
	clock.Advance(30 * time.Second)
	waitAttempt("normal 60s scheduled poll after recovery")

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("Poller.Start did not exit cleanly after context cancellation")
	}
}

func TestSyncBindingNow_LighthouseSavesQuotaAndBandwidthSeries(t *testing.T) {
	ctx := context.Background()
	env := newPollerTestEnv(t)
	t1 := time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC)
	clock := newFakeClock(t1)

	cycleStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cycleEnd := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	adapter := &fakeAdapter{
		typ: provider.ProviderTypeTencent,
		caps: provider.ProviderCapabilities{
			SupportsDiscovery:       true,
			SupportsQuota:           true,
			SupportsBandwidthSeries: true,
		},
		quotaFn: func(context.Context, provider.RawCredentials, provider.BindingConfig) (*provider.TrafficQuotaSnapshot, error) {
			return &provider.TrafficQuotaSnapshot{
				Timestamp:        clock.Now(),
				TotalBytes:       1_000_000_000_000,
				UsedBytes:        210_000_000_000,
				FreeBytes:        790_000_000_000,
				UsedPct:          21.0,
				BillingDirection: provider.BillingDirectionOutbound,
				CycleStart:       &cycleStart,
				CycleEnd:         &cycleEnd,
				CycleKey:         "lh-lhins-sh01-2027-01-01T00:00:00Z",
			}, nil
		},
		bandwidthFn: func(_ context.Context, _ provider.RawCredentials, _ provider.BindingConfig, _, to time.Time) ([]provider.BandwidthPoint, error) {
			return []provider.BandwidthPoint{
				{Timestamp: to.Add(-2 * time.Minute), RxBps: 400_000, TxBps: 1_800_000, Source: "tc_monitor"},
				{Timestamp: to, RxBps: 500_000, TxBps: 2_100_000, Source: "tc_monitor"},
			}, nil
		},
	}
	env.reg.Register(adapter)

	serverID := env.createServer(t, "tx-sh-01")
	accountID := env.createAccount(t, provider.ProviderTypeTencent, "Tencent SH",
		map[string]string{"secret_id": "AKID-LH-1234", "secret_key": "SK-LH-5678"},
		provider.AccountConfig{Regions: []string{"ap-shanghai"}},
		true,
	)
	bindingID := env.createBinding(t, &storage.ProviderBinding{
		ServerID:        serverID,
		AccountID:       accountID,
		ResourceType:    provider.ResourceTypeLighthouse,
		ExternalID:      "lhins-sh01",
		Region:          "ap-shanghai",
		BillingMode:     "TRAFFIC_PACKAGE",
		PollIntervalSec: 300,
	})

	var notified []int64
	poller := provider.NewPoller(env.db, env.box, env.reg, func(sid int64) {
		notified = append(notified, sid)
	}).WithClock(clock.Now)

	// First sync: no LastSyncAt -> bandwidth window should be last 30m.
	if err := poller.SyncBindingNow(ctx, bindingID); err != nil {
		t.Fatalf("Sync 1 failed: %v", err)
	}
	snap, err := env.db.GetLatestTrafficSnapshot(ctx, serverID)
	if err != nil {
		t.Fatalf("GetLatestTrafficSnapshot failed: %v", err)
	}
	if snap.CycleKey != "lh-lhins-sh01-2027-01-01T00:00:00Z" || snap.BillingDirection != provider.BillingDirectionOutbound {
		t.Fatalf("unexpected Lighthouse snapshot: %+v", snap)
	}
	if snap.CycleStartAt == nil || *snap.CycleStartAt != cycleStart.Unix() || snap.CycleEndAt == nil || *snap.CycleEndAt != cycleEnd.Unix() {
		t.Fatalf("Lighthouse cycle bounds mismatch: start=%v end=%v", snap.CycleStartAt, snap.CycleEndAt)
	}

	// Second sync 5m later -> window starts at last_sync_at - 5m overlap (= 10m span).
	clock.Advance(5 * time.Minute)
	if err := poller.SyncBindingNow(ctx, bindingID); err != nil {
		t.Fatalf("Sync 2 failed: %v", err)
	}

	// Third sync after 48h offline -> bandwidth window capped at 24h.
	clock.Advance(48 * time.Hour)
	if err := poller.SyncBindingNow(ctx, bindingID); err != nil {
		t.Fatalf("Sync 3 failed: %v", err)
	}

	calls := adapter.BandwidthCallHistory()
	if len(calls) != 3 {
		t.Fatalf("bandwidth calls = %d, want 3", len(calls))
	}
	if got := calls[0].to.Sub(calls[0].from); got != 30*time.Minute {
		t.Fatalf("sync 1 bandwidth window = %v, want 30m", got)
	}
	if got := calls[1].to.Sub(calls[1].from); got != 10*time.Minute {
		t.Fatalf("sync 2 bandwidth window = %v, want 10m (5m elapsed + 5m overlap)", got)
	}
	if got := calls[2].to.Sub(calls[2].from); got != 24*time.Hour {
		t.Fatalf("sync 3 bandwidth window = %v, want 24h cap", got)
	}
	if len(notified) != 3 {
		t.Fatalf("onSync count = %d, want 3", len(notified))
	}
}

func TestBackfillBinding_UnsupportedProviderAndErrorSanitization(t *testing.T) {
	ctx := context.Background()
	env := newPollerTestEnv(t)
	clock := newFakeClock(time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC))

	rnAdapter := &fakeAdapter{
		typ: provider.ProviderTypeRackNerd,
		caps: provider.ProviderCapabilities{
			SupportsQuota:           true,
			SupportsBandwidthSeries: false,
		},
	}
	const secretKey = "TENCENT-SECRET-LEAK-CHECK-999"
	tcAdapter := &fakeAdapter{
		typ: provider.ProviderTypeTencent,
		caps: provider.ProviderCapabilities{
			SupportsBandwidthSeries: true,
		},
		bandwidthFn: func(context.Context, provider.RawCredentials, provider.BindingConfig, time.Time, time.Time) ([]provider.BandwidthPoint, error) {
			return nil, fmt.Errorf("monitor failed with secret=%s", secretKey)
		},
	}
	env.reg.Register(rnAdapter)
	env.reg.Register(tcAdapter)

	srvRN := env.createServer(t, "rn-no-series")
	acctRN := env.createAccount(t, provider.ProviderTypeRackNerd, "RN",
		map[string]string{"key": "rn-key-1234", "hash": "rn-hash-5678"},
		provider.AccountConfig{},
		true,
	)
	bindRN := env.createBinding(t, &storage.ProviderBinding{
		ServerID:        srvRN,
		AccountID:       acctRN,
		ResourceType:    provider.ResourceTypeSolusVMVPS,
		ExternalID:      "vps-1",
		PollIntervalSec: 300,
	})

	srvTC := env.createServer(t, "tc-err")
	acctTC := env.createAccount(t, provider.ProviderTypeTencent, "TC",
		map[string]string{"secret_id": "AKID-9999", "secret_key": secretKey},
		provider.AccountConfig{},
		true,
	)
	bindTC := env.createBinding(t, &storage.ProviderBinding{
		ServerID:        srvTC,
		AccountID:       acctTC,
		ResourceType:    provider.ResourceTypeLighthouse,
		ExternalID:      "lhins-err",
		Region:          "ap-shanghai",
		PollIntervalSec: 300,
	})

	poller := provider.NewPoller(env.db, env.box, env.reg, nil).WithClock(clock.Now)

	// RackNerd does not support bandwidth series -> nil no-op.
	if err := poller.BackfillBinding(ctx, bindRN, 0); err != nil {
		t.Fatalf("BackfillBinding(RackNerd) = %v, want nil", err)
	}
	if len(rnAdapter.BandwidthCallHistory()) != 0 {
		t.Fatalf("RackNerd FetchBandwidthSeries should not be called")
	}

	// Negative window must error.
	if err := poller.BackfillBinding(ctx, bindTC, -time.Hour); err == nil {
		t.Fatalf("BackfillBinding(negative window) expected error")
	}

	// Error returned by BackfillBinding must scrub secret credentials.
	err := poller.BackfillBinding(ctx, bindTC, 0)
	if err == nil {
		t.Fatalf("BackfillBinding(TC error) expected error, got nil")
	}
	if strings.Contains(err.Error(), secretKey) {
		t.Fatalf("BackfillBinding error leaked secret: %q", err.Error())
	}
	// window == 0 defaults to 24h.
	if calls := tcAdapter.BandwidthCallHistory(); len(calls) != 1 || calls[0].to.Sub(calls[0].from) != 24*time.Hour {
		t.Fatalf("expected default 24h window when window==0, got %+v", calls)
	}
}

func TestPoller_ConcurrentSyncAndBackfillRaceFree(t *testing.T) {
	ctx := context.Background()
	env := newPollerTestEnv(t)
	clock := newFakeClock(time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC))

	adapter := &fakeAdapter{
		typ: provider.ProviderTypeTencent,
		caps: provider.ProviderCapabilities{
			SupportsQuota:           true,
			SupportsBandwidthSeries: true,
		},
		quotaFn: func(context.Context, provider.RawCredentials, provider.BindingConfig) (*provider.TrafficQuotaSnapshot, error) {
			return nil, nil
		},
		bandwidthFn: func(_ context.Context, _ provider.RawCredentials, _ provider.BindingConfig, _, to time.Time) ([]provider.BandwidthPoint, error) {
			return []provider.BandwidthPoint{
				{Timestamp: to.Add(-5 * time.Minute), RxBps: 1_000_000, TxBps: 8_000_000, Source: "tc_monitor"},
				{Timestamp: to, RxBps: 1_000_000, TxBps: 8_000_000, Source: "tc_monitor"},
			}, nil
		},
	}
	env.reg.Register(adapter)

	serverID := env.createServer(t, "tx-concurrent")
	accountID := env.createAccount(t, provider.ProviderTypeTencent, "TC-Conc",
		map[string]string{"secret_id": "AKID-CONC", "secret_key": "SK-CONC-1234"},
		provider.AccountConfig{},
		true,
	)
	bindingID := env.createBinding(t, &storage.ProviderBinding{
		ServerID:                serverID,
		AccountID:               accountID,
		ResourceType:            provider.ResourceTypeCVM,
		ExternalID:              "ins-conc",
		Region:                  "ap-shanghai",
		CustomMonthlyQuotaBytes: 100 * 1024 * 1024 * 1024,
		PollIntervalSec:         300,
	})

	poller := provider.NewPoller(env.db, env.box, env.reg, func(int64) {}).WithClock(clock.Now)

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := poller.SyncBindingNow(ctx, bindingID); err != nil {
				errs <- err
			}
		}()
		go func() {
			defer wg.Done()
			if err := poller.BackfillBinding(ctx, bindingID, 6*time.Hour); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent poller operation failed: %v", err)
	}
}
