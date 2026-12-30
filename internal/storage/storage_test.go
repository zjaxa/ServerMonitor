package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "servermonitor.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(%q) failed: %v", dbPath, err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})
	return db
}

func TestOpen_CreatesAll13TablesInWALMode(t *testing.T) {
	db := openTestDB(t)

	var journalMode string
	if err := db.SQL().QueryRow("PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode failed: %v", err)
	}
	if journalMode != "wal" {
		t.Fatalf("expected journal_mode=wal, got %q", journalMode)
	}

	var foreignKeys int
	if err := db.SQL().QueryRow("PRAGMA foreign_keys;").Scan(&foreignKeys); err != nil {
		t.Fatalf("query foreign_keys failed: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("expected foreign_keys=1, got %d", foreignKeys)
	}

	var busyTimeout int
	if err := db.SQL().QueryRow("PRAGMA busy_timeout;").Scan(&busyTimeout); err != nil {
		t.Fatalf("query busy_timeout failed: %v", err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("expected busy_timeout=5000, got %d", busyTimeout)
	}

	wantTables := []string{
		"users",
		"servers",
		"provider_accounts",
		"provider_bindings",
		"agent_metrics_raw",
		"agent_metrics_rollup",
		"provider_traffic_snapshots",
		"provider_bandwidth_points",
		"alert_rules",
		"alert_states",
		"alert_events",
		"notification_channels",
		"system_settings",
		"server_traffic_quotas",
		"agent_traffic_snapshots",
	}

	rows, err := db.SQL().Query("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")
	if err != nil {
		t.Fatalf("list tables failed: %v", err)
	}
	defer rows.Close()

	got := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table name failed: %v", err)
		}
		got[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows error: %v", err)
	}

	for _, tbl := range wantTables {
		if !got[tbl] {
			t.Errorf("missing expected table %q", tbl)
		}
	}
	if len(got) != len(wantTables) {
		t.Errorf("expected exactly %d tables, got %d: %v", len(wantTables), len(got), got)
	}

	// Verify Open is idempotent on existing database.
	dbPath := filepath.Join(t.TempDir(), "idempotent.db")
	db1, err := Open(dbPath)
	if err != nil {
		t.Fatalf("first Open failed: %v", err)
	}
	if err := db1.Close(); err != nil {
		t.Fatalf("close db1 failed: %v", err)
	}
	db2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("second Open failed: %v", err)
	}
	_ = db2.Close()
}

func TestServerAndProviderCRUD_CascadeAndSyncStatus(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	// Auth and settings smoke check.
	count, err := db.CountUsers(ctx)
	if err != nil || count != 0 {
		t.Fatalf("CountUsers = (%d, %v), want (0, nil)", count, err)
	}
	userID, err := db.CreateUser(ctx, "admin", "$2a$10$hash")
	if err != nil || userID <= 0 {
		t.Fatalf("CreateUser = (%d, %v)", userID, err)
	}
	u, err := db.GetUserByUsername(ctx, "admin")
	if err != nil || u.PasswordHash != "$2a$10$hash" {
		t.Fatalf("GetUserByUsername = (%+v, %v)", u, err)
	}
	if err := db.SetSetting(ctx, "timezone", "Asia/Shanghai"); err != nil {
		t.Fatalf("SetSetting failed: %v", err)
	}
	tz, err := db.GetSetting(ctx, "timezone")
	if err != nil || tz != "Asia/Shanghai" {
		t.Fatalf("GetSetting = (%q, %v)", tz, err)
	}
	allSettings, err := db.GetAllSettings(ctx)
	if err != nil || allSettings["timezone"] != "Asia/Shanghai" {
		t.Fatalf("GetAllSettings = (%v, %v)", allSettings, err)
	}

	// Create server.
	srv := &Server{
		Name:           "ddrn0",
		GroupTag:       "prod",
		DisplayIP:      "192.3.81.206",
		Region:         "New York",
		Notes:          "RackNerd KVM",
		AgentTokenHash: "sha256-token-1",
		AgentStatus:    "never_connected",
		MetaJSON:       "{}",
	}
	srvID, err := db.CreateServer(ctx, srv)
	if err != nil {
		t.Fatalf("CreateServer failed: %v", err)
	}
	gotSrv, err := db.GetServerByTokenHash(ctx, "sha256-token-1")
	if err != nil || gotSrv.ID != srvID {
		t.Fatalf("GetServerByTokenHash = (%+v, %v)", gotSrv, err)
	}
	hb := time.Unix(1700000100, 0).UTC().Unix()
	if err := db.UpdateServerHeartbeat(ctx, srvID, "online", hb, `{"os":"Ubuntu 18.04"}`); err != nil {
		t.Fatalf("UpdateServerHeartbeat failed: %v", err)
	}
	gotSrv, err = db.GetServer(ctx, srvID)
	if err != nil || gotSrv.AgentStatus != "online" || gotSrv.LastHeartbeatAt == nil || *gotSrv.LastHeartbeatAt != hb {
		t.Fatalf("GetServer after heartbeat = (%+v, %v)", gotSrv, err)
	}
	if err := db.RotateServerToken(ctx, srvID, "sha256-token-2"); err != nil {
		t.Fatalf("RotateServerToken failed: %v", err)
	}
	if _, err := db.GetServerByTokenHash(ctx, "sha256-token-1"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected old token hash not found, got %v", err)
	}

	// Create provider account & binding.
	acct := &ProviderAccount{
		ProviderType:   "racknerd_solusvm",
		Name:           "RackNerd NY",
		CredentialsEnc: "enc-payload",
		ConfigJSON:     `{"panel_url":"https://ctrl.racknerd.com"}`,
		Enabled:        true,
	}
	acctID, err := db.CreateProviderAccount(ctx, acct)
	if err != nil {
		t.Fatalf("CreateProviderAccount failed: %v", err)
	}
	binding := &ProviderBinding{
		ServerID:                srvID,
		AccountID:               acctID,
		ResourceType:            "solusvm_vps",
		ExternalID:              "vserver-1",
		Region:                  "New York",
		BillingMode:             "monthly_quota",
		CustomMonthlyQuotaBytes: 0,
		PollIntervalSec:         300,
	}
	bindID, err := db.CreateProviderBinding(ctx, binding)
	if err != nil {
		t.Fatalf("CreateProviderBinding failed: %v", err)
	}

	// Transition non-error -> error sets first_error_at = t1.
	t1 := int64(1700001000)
	if err := db.UpdateBindingSyncStatus(ctx, bindID, t1, "error", "HTTP 502"); err != nil {
		t.Fatalf("UpdateBindingSyncStatus error 1 failed: %v", err)
	}
	gotBind, err := db.GetProviderBinding(ctx, bindID)
	if err != nil {
		t.Fatalf("GetProviderBinding failed: %v", err)
	}
	if gotBind.ExternalID != "vserver-1" || gotBind.Region != "New York" || gotBind.PollIntervalSec != 300 {
		t.Fatalf("UpdateBindingSyncStatus clobbered binding fields: %+v", gotBind)
	}
	if gotBind.LastSyncStatus != "error" || gotBind.LastSyncError != "HTTP 502" {
		t.Fatalf("unexpected sync status: %+v", gotBind)
	}
	if gotBind.FirstErrorAt == nil || *gotBind.FirstErrorAt != t1 {
		t.Fatalf("expected FirstErrorAt=%d, got %v", t1, gotBind.FirstErrorAt)
	}

	// Consecutive error preserves first_error_at = t1 while updating last_sync_at = t2.
	t2 := int64(1700004700)
	if err := db.UpdateBindingSyncStatus(ctx, bindID, t2, "error", "HTTP 503"); err != nil {
		t.Fatalf("UpdateBindingSyncStatus error 2 failed: %v", err)
	}
	gotBind, err = db.GetProviderBinding(ctx, bindID)
	if err != nil {
		t.Fatalf("GetProviderBinding failed: %v", err)
	}
	if gotBind.FirstErrorAt == nil || *gotBind.FirstErrorAt != t1 {
		t.Fatalf("expected FirstErrorAt preserved at %d, got %v", t1, gotBind.FirstErrorAt)
	}
	if gotBind.LastSyncAt == nil || *gotBind.LastSyncAt != t2 || gotBind.LastSyncError != "HTTP 503" {
		t.Fatalf("expected LastSyncAt=%d and error updated, got %+v", t2, gotBind)
	}

	// Transition error -> ok clears first_error_at to NULL and clears last_sync_error.
	t3 := int64(1700005000)
	if err := db.UpdateBindingSyncStatus(ctx, bindID, t3, "ok", ""); err != nil {
		t.Fatalf("UpdateBindingSyncStatus ok failed: %v", err)
	}
	gotBind, err = db.GetProviderBinding(ctx, bindID)
	if err != nil {
		t.Fatalf("GetProviderBinding failed: %v", err)
	}
	if gotBind.FirstErrorAt != nil {
		t.Fatalf("expected FirstErrorAt cleared (nil), got %v", *gotBind.FirstErrorAt)
	}
	if gotBind.LastSyncStatus != "ok" || gotBind.LastSyncError != "" {
		t.Fatalf("expected ok status and empty error, got %+v", gotBind)
	}

	// Alerts & notification channels CRUD.
	chID, err := db.CreateNotificationChannel(ctx, &NotificationChannel{
		Type:      "email",
		Name:      "Ops SMTP",
		ConfigEnc: "enc-smtp",
		Enabled:   true,
	})
	if err != nil || chID <= 0 {
		t.Fatalf("CreateNotificationChannel = (%d, %v)", chID, err)
	}
	ruleID, err := db.CreateAlertRule(ctx, &AlertRule{
		ServerID:       &srvID,
		RuleType:       "offline",
		Enabled:        true,
		ParamsJSON:     `{"grace_sec":60}`,
		ChannelIDsJSON: `[1]`,
	})
	if err != nil || ruleID <= 0 {
		t.Fatalf("CreateAlertRule = (%d, %v)", ruleID, err)
	}
	pendingSince := t1
	if err := db.UpsertAlertState(ctx, &AlertState{
		RuleID:       ruleID,
		ServerID:     srvID,
		SubKey:       "default",
		State:        "pending",
		PendingSince: &pendingSince,
	}); err != nil {
		t.Fatalf("UpsertAlertState failed: %v", err)
	}
	st, err := db.GetAlertState(ctx, ruleID, srvID, "default")
	if err != nil || st.State != "pending" || st.PendingSince == nil || *st.PendingSince != t1 {
		t.Fatalf("GetAlertState = (%+v, %v)", st, err)
	}
	if _, err := db.InsertAlertEvent(ctx, &AlertEvent{
		ServerID:     &srvID,
		RuleType:     "offline",
		Severity:     "critical",
		Status:       "firing",
		Title:        "ddrn0 offline",
		DetailJSON:   "{}",
		NotifyStatus: "sent",
		CreatedAt:    t1,
	}); err != nil {
		t.Fatalf("InsertAlertEvent failed: %v", err)
	}

	// DeleteServer must cascade bindings, alert rules, alert states, alert events.
	if err := db.DeleteServer(ctx, srvID); err != nil {
		t.Fatalf("DeleteServer failed: %v", err)
	}
	bindings, err := db.ListBindingsByServer(ctx, srvID)
	if err != nil {
		t.Fatalf("ListBindingsByServer failed: %v", err)
	}
	if len(bindings) != 0 {
		t.Fatalf("expected bindings cascaded on DeleteServer, got %d", len(bindings))
	}
	states, err := db.ListAlertStatesByServer(ctx, srvID)
	if err != nil {
		t.Fatalf("ListAlertStatesByServer failed: %v", err)
	}
	if len(states) != 0 {
		t.Fatalf("expected alert_states cascaded on DeleteServer, got %d", len(states))
	}
	events, err := db.ListAlertEvents(ctx, &srvID, 10)
	if err != nil {
		t.Fatalf("ListAlertEvents failed: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("expected alert_events cascaded on DeleteServer, got %d", len(events))
	}
}

func TestRunRollupAndRetention_DownsamplesAndPrunesBySpec(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	srvID, err := db.CreateServer(ctx, &Server{
		Name:           "node-1",
		AgentTokenHash: "hash-rollup",
		AgentStatus:    "online",
		MetaJSON:       "{}",
	})
	if err != nil {
		t.Fatalf("CreateServer failed: %v", err)
	}
	acctID, err := db.CreateProviderAccount(ctx, &ProviderAccount{
		ProviderType:   "racknerd_solusvm",
		Name:           "RN",
		CredentialsEnc: "enc",
		ConfigJSON:     "{}",
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("CreateProviderAccount failed: %v", err)
	}
	bindID, err := db.CreateProviderBinding(ctx, &ProviderBinding{
		ServerID:        srvID,
		AccountID:       acctID,
		ResourceType:    "solusvm_vps",
		ExternalID:      "1",
		PollIntervalSec: 300,
	})
	if err != nil {
		t.Fatalf("CreateProviderBinding failed: %v", err)
	}

	now := time.Unix(1700000000, 0).UTC().Truncate(time.Hour)
	oldRawTS := now.Add(-50 * time.Hour).Unix()
	recentBase := now.Add(-2 * time.Hour).Unix()

	// Insert raw metric at now-50h (must be pruned).
	if err := db.InsertAgentMetric(ctx, &AgentMetric{
		ServerID: srvID, TS: oldRawTS, CPUPct: 90,
		MemUsedBytes: 500, MemTotalBytes: 1000,
		DiskUsedBytes: 250, DiskTotalBytes: 1000,
		RxBps: 100, TxBps: 200,
	}); err != nil {
		t.Fatalf("insert old raw failed: %v", err)
	}

	// Insert two raw metrics in the same 1m bucket at now-2h (must be kept and rolled up into 1m/5m/1h).
	for _, m := range []AgentMetric{
		{
			ServerID: srvID, TS: recentBase + 10, CPUPct: 20,
			MemUsedBytes: 400, MemTotalBytes: 1000,
			DiskUsedBytes: 500, DiskTotalBytes: 1000,
			RxBps: 1000, TxBps: 2000,
		},
		{
			ServerID: srvID, TS: recentBase + 20, CPUPct: 40,
			MemUsedBytes: 600, MemTotalBytes: 1000,
			DiskUsedBytes: 500, DiskTotalBytes: 1000,
			RxBps: 3000, TxBps: 6000,
		},
	} {
		if err := db.InsertAgentMetric(ctx, &m); err != nil {
			t.Fatalf("insert recent raw failed: %v", err)
		}
	}

	// Seed old rollups beyond retention (7d/30d/365d) and within retention.
	seedRollups := []AgentRollup{
		{ServerID: srvID, Granularity: "1m", TS: now.Add(-8 * 24 * time.Hour).Unix(), CPUAvg: 1},
		{ServerID: srvID, Granularity: "1m", TS: now.Add(-6 * 24 * time.Hour).Unix(), CPUAvg: 2},
		{ServerID: srvID, Granularity: "5m", TS: now.Add(-31 * 24 * time.Hour).Unix(), CPUAvg: 3},
		{ServerID: srvID, Granularity: "5m", TS: now.Add(-29 * 24 * time.Hour).Unix(), CPUAvg: 4},
		{ServerID: srvID, Granularity: "1h", TS: now.Add(-366 * 24 * time.Hour).Unix(), CPUAvg: 5},
		{ServerID: srvID, Granularity: "1h", TS: now.Add(-364 * 24 * time.Hour).Unix(), CPUAvg: 6},
	}
	for i := range seedRollups {
		if err := db.UpsertAgentRollup(ctx, &seedRollups[i]); err != nil {
			t.Fatalf("seed rollup %d failed: %v", i, err)
		}
	}

	// Seed traffic snapshots at now-300d (kept) and now-400d (pruned).
	if err := db.InsertTrafficSnapshot(ctx, &TrafficSnapshot{
		ServerID: srvID, BindingID: bindID, TS: now.Add(-400 * 24 * time.Hour).Unix(),
		TotalBytes: 1000, UsedBytes: 100, FreeBytes: 900, UsedPct: 10, BillingDirection: "both", CycleKey: "old",
	}); err != nil {
		t.Fatalf("insert old snapshot failed: %v", err)
	}
	keptSnapTS := now.Add(-300 * 24 * time.Hour).Unix()
	if err := db.InsertTrafficSnapshot(ctx, &TrafficSnapshot{
		ServerID: srvID, BindingID: bindID, TS: keptSnapTS,
		TotalBytes: 1000, UsedBytes: 500, FreeBytes: 500, UsedPct: 50, BillingDirection: "both", CycleKey: "kept",
	}); err != nil {
		t.Fatalf("insert kept snapshot failed: %v", err)
	}

	if err := db.RunRollupAndRetention(ctx, now); err != nil {
		t.Fatalf("RunRollupAndRetention failed: %v", err)
	}

	// Check raw metrics: only recent 2 points kept.
	raws, err := db.ListAgentMetricsRaw(ctx, srvID, 0, now.Unix())
	if err != nil {
		t.Fatalf("ListAgentMetricsRaw failed: %v", err)
	}
	if len(raws) != 2 {
		t.Fatalf("expected 2 raw metrics kept, got %d", len(raws))
	}

	// Check rollups for 1m, 5m, 1h: old beyond retention pruned, recent kept + new rollup bucket computed accurately.
	for _, tc := range []struct {
		gran      string
		wantCount int
	}{
		{"1m", 2}, // now-6d seeded + now-2h rolled up
		{"5m", 2}, // now-29d seeded + now-2h rolled up
		{"1h", 2}, // now-364d seeded + now-2h rolled up
	} {
		list, err := db.ListAgentMetricsRollup(ctx, srvID, tc.gran, 0, now.Unix())
		if err != nil {
			t.Fatalf("ListAgentMetricsRollup(%s) failed: %v", tc.gran, err)
		}
		if len(list) != tc.wantCount {
			t.Fatalf("granularity %s: expected %d rows, got %d (%+v)", tc.gran, tc.wantCount, len(list), list)
		}
		rolled := list[len(list)-1]
		if rolled.TS != recentBase {
			t.Fatalf("granularity %s: expected bucket ts=%d, got %d", tc.gran, recentBase, rolled.TS)
		}
		if rolled.CPUAvg != 30 || rolled.CPUMax != 40 {
			t.Fatalf("granularity %s: expected cpu avg=30 max=40, got avg=%v max=%v", tc.gran, rolled.CPUAvg, rolled.CPUMax)
		}
		if rolled.MemPctAvg != 50 || rolled.DiskPctAvg != 50 {
			t.Fatalf("granularity %s: expected mem=50 disk=50, got mem=%v disk=%v", tc.gran, rolled.MemPctAvg, rolled.DiskPctAvg)
		}
		if rolled.RxBpsAvg != 2000 || rolled.RxBpsMax != 3000 || rolled.TxBpsAvg != 4000 || rolled.TxBpsMax != 6000 {
			t.Fatalf("granularity %s: unexpected bps rollup: %+v", tc.gran, rolled)
		}
	}

	// Check traffic snapshots: only now-300d kept.
	snaps, err := db.ListTrafficSnapshots(ctx, srvID, 0, now.Unix())
	if err != nil {
		t.Fatalf("ListTrafficSnapshots failed: %v", err)
	}
	if len(snaps) != 1 || snaps[0].TS != keptSnapTS {
		t.Fatalf("expected 1 snapshot at %d, got %+v", keptSnapTS, snaps)
	}
}

func TestConcurrentWritesAndReads_NoSQLiteBusy(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	srvID, err := db.CreateServer(ctx, &Server{
		Name:           "busy-test",
		AgentTokenHash: "hash-busy",
		AgentStatus:    "online",
		MetaJSON:       "{}",
	})
	if err != nil {
		t.Fatalf("CreateServer failed: %v", err)
	}
	acctID, err := db.CreateProviderAccount(ctx, &ProviderAccount{
		ProviderType:   "racknerd_solusvm",
		Name:           "RN",
		CredentialsEnc: "enc",
		ConfigJSON:     "{}",
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("CreateProviderAccount failed: %v", err)
	}
	bindID, err := db.CreateProviderBinding(ctx, &ProviderBinding{
		ServerID:        srvID,
		AccountID:       acctID,
		ResourceType:    "solusvm_vps",
		ExternalID:      "1",
		PollIntervalSec: 300,
	})
	if err != nil {
		t.Fatalf("CreateProviderBinding failed: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	errCh := make(chan error, 200)
	var wg sync.WaitGroup

	for g := 0; g < 10; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				ts := now.Add(time.Duration(i) * time.Second).Unix()
				switch worker % 4 {
				case 0, 1:
					if err := db.InsertAgentMetric(ctx, &AgentMetric{
						ServerID: srvID, TS: ts, CPUPct: float64(i),
						MemUsedBytes: 100, MemTotalBytes: 1000,
						DiskUsedBytes: 200, DiskTotalBytes: 1000,
						RxBps: int64(worker * 1000), TxBps: int64(i * 500),
					}); err != nil {
						errCh <- err
						return
					}
				case 2:
					if err := db.InsertTrafficSnapshot(ctx, &TrafficSnapshot{
						ServerID: srvID, BindingID: bindID, TS: ts,
						TotalBytes: 1000, UsedBytes: int64(i * 10), FreeBytes: int64(1000 - i*10),
						UsedPct: float64(i), BillingDirection: "both", CycleKey: "c1",
					}); err != nil {
						errCh <- err
						return
					}
					if err := db.RunRollupAndRetention(ctx, now.Add(time.Duration(i)*time.Second)); err != nil {
						errCh <- err
						return
					}
				case 3:
					if _, err := db.GetLatestAgentMetric(ctx, srvID); err != nil && !errors.Is(err, sql.ErrNoRows) {
						errCh <- err
						return
					}
					if _, err := db.GetLatestTrafficSnapshot(ctx, srvID); err != nil && !errors.Is(err, sql.ErrNoRows) {
						errCh <- err
						return
					}
				}
			}
		}(g)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent DB operation failed: %v", err)
	}
}

func TestAlertEvents_MarkReadAndUnreadCountAndLegacyMigration(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy_alerts.db")

	// Simulate an existing database created before alert_events.read_at existed.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	_, err = rawDB.Exec(`CREATE TABLE alert_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		server_id INTEGER,
		rule_type TEXT NOT NULL,
		severity TEXT NOT NULL,
		status TEXT NOT NULL,
		title TEXT NOT NULL,
		detail_json TEXT NOT NULL DEFAULT '{}',
		notify_status TEXT NOT NULL DEFAULT '',
		notify_error TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL
	);`)
	if err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	_ = rawDB.Close()

	// Open runs ensureColumn migration idempotently.
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}
	defer db.Close()

	s1, err := db.CreateServer(ctx, &Server{Name: "srv-1", AgentTokenHash: "h-r1"})
	if err != nil {
		t.Fatalf("CreateServer s1: %v", err)
	}
	s2, err := db.CreateServer(ctx, &Server{Name: "srv-2", AgentTokenHash: "h-r2"})
	if err != nil {
		t.Fatalf("CreateServer s2: %v", err)
	}

	e1, err := db.InsertAlertEvent(ctx, &AlertEvent{ServerID: &s1, RuleType: "offline", Severity: "critical", Status: "firing", Title: "s1 offline"})
	if err != nil {
		t.Fatalf("InsertAlertEvent e1: %v", err)
	}
	_, err = db.InsertAlertEvent(ctx, &AlertEvent{ServerID: &s1, RuleType: "traffic_quota", Severity: "warning", Status: "firing", Title: "s1 80%"})
	if err != nil {
		t.Fatalf("InsertAlertEvent e2: %v", err)
	}
	_, err = db.InsertAlertEvent(ctx, &AlertEvent{ServerID: &s2, RuleType: "offline", Severity: "critical", Status: "firing", Title: "s2 offline"})
	if err != nil {
		t.Fatalf("InsertAlertEvent e3: %v", err)
	}

	totalUnread, err := db.CountUnreadAlertEvents(ctx, nil)
	if err != nil || totalUnread != 3 {
		t.Fatalf("CountUnreadAlertEvents(all) = %d, %v; want 3", totalUnread, err)
	}

	// Mark single event read (idempotent on second call).
	if err := db.MarkAlertEventRead(ctx, e1, 1700000100); err != nil {
		t.Fatalf("MarkAlertEventRead: %v", err)
	}
	if err := db.MarkAlertEventRead(ctx, e1, 1700000200); err != nil {
		t.Fatalf("MarkAlertEventRead idempotent: %v", err)
	}
	if err := db.MarkAlertEventRead(ctx, 999999, 1700000200); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("MarkAlertEventRead missing = %v, want sql.ErrNoRows", err)
	}

	s1Unread, err := db.CountUnreadAlertEvents(ctx, &s1)
	if err != nil || s1Unread != 1 {
		t.Fatalf("CountUnreadAlertEvents(s1) = %d, %v; want 1", s1Unread, err)
	}

	// Mark all unread for s1 only.
	marked, err := db.MarkAllAlertEventsRead(ctx, &s1, 1700000300)
	if err != nil || marked != 1 {
		t.Fatalf("MarkAllAlertEventsRead(s1) = %d, %v; want 1", marked, err)
	}
	totalUnread, err = db.CountUnreadAlertEvents(ctx, nil)
	if err != nil || totalUnread != 1 {
		t.Fatalf("CountUnreadAlertEvents(all after s1) = %d, %v; want 1", totalUnread, err)
	}

	// Mark all remaining globally.
	markedAll, err := db.MarkAllAlertEventsRead(ctx, nil, 1700000400)
	if err != nil || markedAll != 1 {
		t.Fatalf("MarkAllAlertEventsRead(all) = %d, %v; want 1", markedAll, err)
	}
	totalUnread, err = db.CountUnreadAlertEvents(ctx, nil)
	if err != nil || totalUnread != 0 {
		t.Fatalf("CountUnreadAlertEvents(all final) = %d, %v; want 0", totalUnread, err)
	}

	// Verify e1 preserved its original read_at timestamp (COALESCE).
	events, err := db.ListAlertEvents(ctx, &s1, 10)
	if err != nil {
		t.Fatalf("ListAlertEvents: %v", err)
	}
	for _, ev := range events {
		if ev.ID == e1 {
			if ev.ReadAt == nil || *ev.ReadAt != 1700000100 {
				t.Fatalf("e1 ReadAt = %v, want 1700000100", ev.ReadAt)
			}
		}
	}
}
