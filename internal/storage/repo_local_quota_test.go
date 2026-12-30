package storage_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/jay/servermonitor/internal/storage"
)

func TestComputeMonthlyCycle_ClampsShortMonths(t *testing.T) {
	// Reset day 31 in Feb 2026 (non-leap): Feb 15 belongs to Jan 31 .. Feb 28.
	key, start, end := storage.ComputeMonthlyCycle(time.Date(2026, 2, 15, 12, 0, 0, 0, time.UTC), 31)
	if key != "local-2026-01-31" {
		t.Fatalf("cycleKey = %q, want local-2026-01-31", key)
	}
	if start != time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("start = %d, want 2026-01-31T00:00:00Z", start)
	}
	if end != time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("end = %d, want 2026-02-28T00:00:00Z", end)
	}

	// On Feb 28 00:00 UTC, new cycle starts Feb 28 .. Mar 31.
	key2, start2, end2 := storage.ComputeMonthlyCycle(time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC), 31)
	if key2 != "local-2026-02-28" {
		t.Fatalf("cycleKey2 = %q, want local-2026-02-28", key2)
	}
	if start2 != time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("start2 = %d", start2)
	}
	if end2 != time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("end2 = %d", end2)
	}
}

func TestLocalTrafficQuota_AccumulatesClampsGapAndRollsOver(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(filepath.Join(t.TempDir(), "local_quota.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	srv := &storage.Server{Name: "ddrn0", AgentTokenHash: "tok-local-1"}
	srvID, err := db.CreateServer(ctx, srv)
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}

	t0 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	const gib = int64(1024 * 1024 * 1024)
	_, err = db.UpsertLocalTrafficQuota(ctx, &storage.ServerTrafficQuota{
		ServerID:          srvID,
		Enabled:           true,
		MonthlyLimitBytes: 2000 * gib,
		BillingDirection:  "both",
		ResetDay:          1,
		BaselineUsedBytes: 1000 * gib,
	}, true, t0)
	if err != nil {
		t.Fatalf("UpsertLocalTrafficQuota: %v", err)
	}

	// Sample 10s later at 80 Mbps total (40 Mbps RX + 40 Mbps TX) => 10_000_000 bytes * 10 = 100_000_000 bytes.
	if err := db.RecordAgentTrafficSample(ctx, srvID, t0.Unix()+10, 40_000_000, 40_000_000); err != nil {
		t.Fatalf("RecordAgentTrafficSample(1): %v", err)
	}
	// Simulate 2-hour outage gap (should clamp dt to 60s max): 8 Mbps total * 60s / 8 = 60_000_000 bytes.
	if err := db.RecordAgentTrafficSample(ctx, srvID, t0.Unix()+7210, 4_000_000, 4_000_000); err != nil {
		t.Fatalf("RecordAgentTrafficSample(2): %v", err)
	}

	snap, err := db.GetEffectiveLatestTrafficSnapshotAt(ctx, srvID, t0.Unix()+7210)
	if err != nil {
		t.Fatalf("GetEffectiveLatestTrafficSnapshotAt: %v", err)
	}
	wantUsed := 1000*gib + 160_000_000
	if snap.UsedBytes != wantUsed {
		t.Fatalf("UsedBytes = %d, want %d", snap.UsedBytes, wantUsed)
	}
	if snap.BillingDirection != "local_both" {
		t.Fatalf("BillingDirection = %q, want local_both", snap.BillingDirection)
	}
	if snap.CycleKey != "local-2026-12-01" {
		t.Fatalf("CycleKey = %q, want local-2026-12-01", snap.CycleKey)
	}

	// Next month rollover (2027-01-01 00:01 UTC): baseline & accumulated reset to 0.
	tNext := time.Date(2027, 1, 1, 0, 1, 0, 0, time.UTC)
	if err := db.RecordAgentTrafficSample(ctx, srvID, tNext.Unix(), 8_000_000, 8_000_000); err != nil {
		t.Fatalf("RecordAgentTrafficSample(rollover): %v", err)
	}
	if err := db.RecordAgentTrafficSample(ctx, srvID, tNext.Unix()+5, 8_000_000, 8_000_000); err != nil {
		t.Fatalf("RecordAgentTrafficSample(post-rollover): %v", err)
	}

	snap2, err := db.GetEffectiveLatestTrafficSnapshotAt(ctx, srvID, tNext.Unix()+5)
	if err != nil {
		t.Fatalf("GetEffectiveLatestTrafficSnapshotAt(post-rollover): %v", err)
	}
	if snap2.CycleKey != "local-2027-01-01" {
		t.Fatalf("CycleKey after rollover = %q, want local-2027-01-01", snap2.CycleKey)
	}
	// 16 Mbps * 5s / 8 = 10_000_000 bytes (baseline cleared!).
	if snap2.UsedBytes != 10_000_000 {
		t.Fatalf("UsedBytes after rollover = %d, want 10000000", snap2.UsedBytes)
	}
}

func TestEffectiveTrafficSnapshot_OfficialAlwaysTakesPrecedenceOverLocal(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(filepath.Join(t.TempDir(), "precedence.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	srvID, err := db.CreateServer(ctx, &storage.Server{Name: "ddrn0", AgentTokenHash: "tok-prec"})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	acctID, err := db.CreateProviderAccount(ctx, &storage.ProviderAccount{
		ProviderType:   "racknerd_solusvm",
		Name:           "rn",
		CredentialsEnc: "enc",
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("CreateProviderAccount: %v", err)
	}
	bindID, err := db.CreateProviderBinding(ctx, &storage.ProviderBinding{
		ServerID:     srvID,
		AccountID:    acctID,
		ResourceType: "solusvm_vps",
		ExternalID:   "462849",
	})
	if err != nil {
		t.Fatalf("CreateProviderBinding: %v", err)
	}

	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	_, err = db.UpsertLocalTrafficQuota(ctx, &storage.ServerTrafficQuota{
		ServerID:          srvID,
		Enabled:           true,
		MonthlyLimitBytes: 2000_000_000_000,
		BillingDirection:  "both",
		ResetDay:          1,
		BaselineUsedBytes: 1500_000_000_000,
	}, true, now)
	if err != nil {
		t.Fatalf("UpsertLocalTrafficQuota: %v", err)
	}

	// Before any official snapshot arrives, local NIC quota is returned.
	before, err := db.GetEffectiveLatestTrafficSnapshotAt(ctx, srvID, now.Unix()+60)
	if err != nil {
		t.Fatalf("before official: %v", err)
	}
	if before.BillingDirection != "local_both" {
		t.Fatalf("before.BillingDirection = %q, want local_both", before.BillingDirection)
	}

	// Once official RackNerd snapshot arrives, official immediately takes precedence.
	if err := db.InsertTrafficSnapshot(ctx, &storage.TrafficSnapshot{
		ServerID:         srvID,
		BindingID:        bindID,
		TS:               now.Unix() + 10,
		TotalBytes:       2147483648000,
		UsedBytes:        1814194185830,
		FreeBytes:        333289462170,
		UsedPct:          84.48,
		BillingDirection: "both",
		CycleKey:         "rn-2026-12-30T08:00:10Z",
	}); err != nil {
		t.Fatalf("InsertTrafficSnapshot: %v", err)
	}

	after, err := db.GetEffectiveLatestTrafficSnapshotAt(ctx, srvID, now.Unix()+60)
	if err != nil {
		t.Fatalf("after official: %v", err)
	}
	if after.BillingDirection != "both" || after.UsedBytes != 1814194185830 {
		t.Fatalf("expected official snapshot to take precedence, got %+v", after)
	}

	series, err := db.ListEffectiveTrafficSnapshots(ctx, srvID, now.Unix()-60, now.Unix()+60)
	if err != nil {
		t.Fatalf("ListEffectiveTrafficSnapshots: %v", err)
	}
	if len(series) != 1 || series[0].BillingDirection != "both" {
		t.Fatalf("expected official series only, got %+v", series)
	}
}
