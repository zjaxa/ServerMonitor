package alert_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jay/servermonitor/internal/alert"
	"github.com/jay/servermonitor/internal/crypto"
	"github.com/jay/servermonitor/internal/notify"
	"github.com/jay/servermonitor/internal/storage"
)

type recordedSend struct {
	ConfigJSON []byte
	Message    notify.AlertMessage
}

type stubNotifier struct {
	mu      sync.Mutex
	typ     string
	sends   []recordedSend
	sendErr error
}

func newStubNotifier(typ string) *stubNotifier {
	return &stubNotifier{typ: typ}
}

func (s *stubNotifier) Type() string          { return s.typ }
func (s *stubNotifier) Validate([]byte) error { return nil }
func (s *stubNotifier) Send(_ context.Context, cfg []byte, msg notify.AlertMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := append([]byte(nil), cfg...)
	s.sends = append(s.sends, recordedSend{ConfigJSON: cp, Message: msg})
	return s.sendErr
}

func (s *stubNotifier) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sends)
}

func (s *stubNotifier) all() []recordedSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]recordedSend, len(s.sends))
	copy(out, s.sends)
	return out
}

func (s *stubNotifier) setErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sendErr = err
}

type testHarness struct {
	db        *storage.DB
	box       *crypto.SecretBox
	reg       *notify.Registry
	notifier  *stubNotifier
	channelID int64
	engine    *alert.Engine
}

func newTestHarness(t *testing.T) *testHarness {
	t.Helper()
	ctx := context.Background()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	box, err := crypto.NewSecretBox(key)
	if err != nil {
		t.Fatalf("crypto.NewSecretBox: %v", err)
	}

	stub := newStubNotifier("email")
	reg := notify.NewRegistry()
	reg.Register(notify.ChannelMeta{Type: "email", DisplayName: "Email", Implemented: true}, stub)

	encCfg, err := box.Encrypt([]byte(`{"host":"smtp.example.com","to_addresses":["ops@example.com"]}`))
	if err != nil {
		t.Fatalf("Encrypt channel config: %v", err)
	}
	chID, err := db.CreateNotificationChannel(ctx, &storage.NotificationChannel{
		Type:      "email",
		Name:      "Ops Email",
		ConfigEnc: encCfg,
		Enabled:   true,
	})
	if err != nil {
		t.Fatalf("CreateNotificationChannel: %v", err)
	}

	_ = db.SetSetting(ctx, "timezone", "Asia/Shanghai")
	_ = db.SetSetting(ctx, "external_url", "https://monitor.example.com")

	engine := alert.NewEngine(db, box, reg)
	return &testHarness{
		db:        db,
		box:       box,
		reg:       reg,
		notifier:  stub,
		channelID: chID,
		engine:    engine,
	}
}

func (h *testHarness) createServer(t *testing.T, name, tokenHash, status string, lastHB *int64) int64 {
	t.Helper()
	id, err := h.db.CreateServer(context.Background(), &storage.Server{
		Name:            name,
		AgentTokenHash:  tokenHash,
		AgentStatus:     status,
		LastHeartbeatAt: lastHB,
	})
	if err != nil {
		t.Fatalf("CreateServer(%s): %v", name, err)
	}
	return id
}

func (h *testHarness) createRule(t *testing.T, serverID *int64, ruleType string, enabled bool, params any) int64 {
	t.Helper()
	pBytes, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	chBytes, err := json.Marshal([]int64{h.channelID})
	if err != nil {
		t.Fatalf("marshal channels: %v", err)
	}
	id, err := h.db.CreateAlertRule(context.Background(), &storage.AlertRule{
		ServerID:       serverID,
		RuleType:       ruleType,
		Enabled:        enabled,
		ParamsJSON:     string(pBytes),
		ChannelIDsJSON: string(chBytes),
	})
	if err != nil {
		t.Fatalf("CreateAlertRule(%s): %v", ruleType, err)
	}
	return id
}

func TestOfflineRule_IgnoresNeverConnected_FiresAt60s_RecoversAt15s(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	h.createRule(t, nil, alert.RuleTypeOffline, true, alert.OfflineParams{
		GraceSec:    60,
		RecoverySec: 15,
	})

	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	hbTS := base.Unix()

	// Never connected server must never trigger offline alerts.
	neverID := h.createServer(t, "never-agent-01", "tok-never", "never_connected", nil)
	onlineID := h.createServer(t, "ddrn0", "tok-online", "online", &hbTS)

	// At +59s: still within 60s grace window.
	if err := h.engine.EvaluateAll(ctx, base.Add(59*time.Second)); err != nil {
		t.Fatalf("EvaluateAll(+59s): %v", err)
	}
	if h.notifier.count() != 0 {
		t.Fatalf("expected 0 notifications at +59s, got %d", h.notifier.count())
	}

	// At +60s: fires offline alert for ddrn0 only (not never-agent-01).
	if err := h.engine.EvaluateAll(ctx, base.Add(60*time.Second)); err != nil {
		t.Fatalf("EvaluateAll(+60s): %v", err)
	}
	if h.notifier.count() != 1 {
		t.Fatalf("expected 1 notification at +60s, got %d", h.notifier.count())
	}
	first := h.notifier.all()[0].Message
	if first.Status != alert.StatusFiring || first.RuleType != alert.RuleTypeOffline || first.ServerName != "ddrn0" {
		t.Fatalf("unexpected firing msg: %+v", first)
	}
	if first.DashboardURL != "https://monitor.example.com/servers/2" {
		t.Errorf("DashboardURL = %q, want server detail link", first.DashboardURL)
	}
	if first.Timezone != "Asia/Shanghai" {
		t.Errorf("Timezone = %q, want Asia/Shanghai", first.Timezone)
	}

	// Repeated evaluation while still offline must not spam.
	if err := h.engine.EvaluateAll(ctx, base.Add(120*time.Second)); err != nil {
		t.Fatalf("EvaluateAll(+120s): %v", err)
	}
	if h.notifier.count() != 1 {
		t.Fatalf("expected no duplicate alert while offline, got %d", h.notifier.count())
	}

	// Agent comes back online at +180s.
	resumeAt := base.Add(180 * time.Second)
	if err := h.db.UpdateServerHeartbeat(ctx, onlineID, "online", resumeAt.Unix(), ""); err != nil {
		t.Fatalf("UpdateServerHeartbeat: %v", err)
	}
	if err := h.engine.EvaluateAll(ctx, resumeAt); err != nil {
		t.Fatalf("EvaluateAll(resume): %v", err)
	}
	if h.notifier.count() != 1 {
		t.Fatalf("should not recover immediately at 0s online, got %d", h.notifier.count())
	}

	// After 10s online (< 15s recovery window): still firing.
	t10 := resumeAt.Add(10 * time.Second)
	_ = h.db.UpdateServerHeartbeat(ctx, onlineID, "online", t10.Unix(), "")
	if err := h.engine.EvaluateAll(ctx, t10); err != nil {
		t.Fatalf("EvaluateAll(+10s online): %v", err)
	}
	if h.notifier.count() != 1 {
		t.Fatalf("should not recover at 10s online, got %d", h.notifier.count())
	}

	// After 15s online (>= 15s recovery window): sends recovery notification!
	t15 := resumeAt.Add(15 * time.Second)
	_ = h.db.UpdateServerHeartbeat(ctx, onlineID, "online", t15.Unix(), "")
	if err := h.engine.EvaluateAll(ctx, t15); err != nil {
		t.Fatalf("EvaluateAll(+15s online): %v", err)
	}
	if h.notifier.count() != 2 {
		t.Fatalf("expected recovery notification at 15s online, got %d", h.notifier.count())
	}
	rec := h.notifier.all()[1].Message
	if rec.Status != alert.StatusResolved || rec.RuleType != alert.RuleTypeOffline || rec.ServerName != "ddrn0" {
		t.Fatalf("unexpected recovery msg: %+v", rec)
	}

	// Verify audit trail in alert_events: 2 for ddrn0, 0 for never-agent-01.
	neverEvents, err := h.db.ListAlertEvents(ctx, &neverID, 10)
	if err != nil || len(neverEvents) != 0 {
		t.Fatalf("never_connected events = %v (err=%v), want 0", neverEvents, err)
	}
	events, err := h.db.ListAlertEvents(ctx, &onlineID, 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("ddrn0 events len = %d (err=%v), want 2", len(events), err)
	}
	if events[0].Status != alert.StatusResolved || events[0].NotifyStatus != "sent" {
		t.Errorf("latest event = %+v, want resolved/sent", events[0])
	}
	if events[1].Status != alert.StatusFiring || events[1].NotifyStatus != "sent" {
		t.Errorf("older event = %+v, want firing/sent", events[1])
	}
}

func TestTrafficQuotaRule_LatchesPerTierAndUnlocksOnNewCycleKey(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	h.createRule(t, nil, alert.RuleTypeTrafficQuota, true, alert.TrafficQuotaParams{
		Tiers: []alert.QuotaTier{
			{Percent: 80, Severity: alert.SeverityWarning},
			{Percent: 90, Severity: alert.SeverityCritical},
			{Percent: 95, Severity: alert.SeverityEmergency},
		},
	})

	serverID := h.createServer(t, "ddrn0", "tok-quota", "never_connected", nil)
	accID, err := h.db.CreateProviderAccount(ctx, &storage.ProviderAccount{
		ProviderType:   "racknerd_solusvm",
		Name:           "RackNerd",
		CredentialsEnc: "enc",
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("CreateProviderAccount: %v", err)
	}
	bindID, err := h.db.CreateProviderBinding(ctx, &storage.ProviderBinding{
		ServerID:     serverID,
		AccountID:    accID,
		ResourceType: "solusvm_vps",
		ExternalID:   "ddrn0",
	})
	if err != nil {
		t.Fatalf("CreateProviderBinding: %v", err)
	}

	const totalBytes = int64(2000 * 1024 * 1024 * 1024)
	base := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

	insertSnap := func(ts time.Time, pct float64, cycleKey string) {
		used := int64(float64(totalBytes) * pct / 100.0)
		if err := h.db.InsertTrafficSnapshot(ctx, &storage.TrafficSnapshot{
			ServerID:         serverID,
			BindingID:        bindID,
			TS:               ts.Unix(),
			TotalBytes:       totalBytes,
			UsedBytes:        used,
			FreeBytes:        totalBytes - used,
			UsedPct:          pct,
			BillingDirection: "both",
			CycleKey:         cycleKey,
		}); err != nil {
			t.Fatalf("InsertTrafficSnapshot: %v", err)
		}
	}

	// 85% -> fires 80% warning once.
	insertSnap(base, 85.0, "rn-2026-12-01T00:00:00Z")
	if err := h.engine.EvaluateAll(ctx, base); err != nil {
		t.Fatalf("eval 85%%: %v", err)
	}
	if h.notifier.count() != 1 {
		t.Fatalf("at 85%% expected 1 alert, got %d", h.notifier.count())
	}
	if got := h.notifier.all()[0].Message; got.Severity != alert.SeverityWarning || !strings.Contains(got.Threshold, "80%") {
		t.Fatalf("unexpected 80%% alert: %+v", got)
	}

	// Repeated evals at 86% in same cycle -> 0 additional alerts.
	insertSnap(base.Add(5*time.Minute), 86.0, "rn-2026-12-01T00:00:00Z")
	if err := h.engine.EvaluateAll(ctx, base.Add(5*time.Minute)); err != nil {
		t.Fatalf("eval 86%% #1: %v", err)
	}
	if err := h.engine.EvaluateAll(ctx, base.Add(10*time.Minute)); err != nil {
		t.Fatalf("eval 86%% #2: %v", err)
	}
	if h.notifier.count() != 1 {
		t.Fatalf("repeated evals at 86%% must send 0 emails, got total %d", h.notifier.count())
	}

	// 91% in same cycle -> fires 90% critical once.
	insertSnap(base.Add(15*time.Minute), 91.0, "rn-2026-12-01T00:00:00Z")
	if err := h.engine.EvaluateAll(ctx, base.Add(15*time.Minute)); err != nil {
		t.Fatalf("eval 91%%: %v", err)
	}
	if h.notifier.count() != 2 {
		t.Fatalf("at 91%% expected total 2 alerts, got %d", h.notifier.count())
	}
	if got := h.notifier.all()[1].Message; got.Severity != alert.SeverityCritical || !strings.Contains(got.Threshold, "90%") {
		t.Fatalf("unexpected 90%% alert: %+v", got)
	}

	// Cycle key changes (monthly reset) & usage hits 82% -> unlocks and fires 80% again!
	newCycleTS := base.Add(16 * 24 * time.Hour)
	insertSnap(newCycleTS, 82.0, "rn-2027-01-01T00:00:00Z")
	if err := h.engine.EvaluateAll(ctx, newCycleTS); err != nil {
		t.Fatalf("eval new cycle 82%%: %v", err)
	}
	if h.notifier.count() != 3 {
		t.Fatalf("after cycle_key change at 82%% expected total 3 alerts, got %d", h.notifier.count())
	}
	if got := h.notifier.all()[2].Message; got.Severity != alert.SeverityWarning || !strings.Contains(got.Threshold, "80%") {
		t.Fatalf("unexpected new-cycle 80%% alert: %+v", got)
	}

	// Stale firing states from previous cycle must be cleared to OK so active alert count stays accurate.
	states, err := h.db.ListAlertStatesByServer(ctx, serverID)
	if err != nil {
		t.Fatalf("ListAlertStatesByServer: %v", err)
	}
	for _, st := range states {
		if strings.HasSuffix(st.SubKey, ":cycle:rn-2026-12-01T00:00:00Z") && st.State != alert.StateOK {
			t.Errorf("stale cycle state %q = %q, want ok", st.SubKey, st.State)
		}
		if st.SubKey == "tier:80:cycle:rn-2027-01-01T00:00:00Z" && st.State != alert.StateFiring {
			t.Errorf("new cycle state %q = %q, want firing", st.SubKey, st.State)
		}
	}
}

func TestBandwidthSpikeRule_StaticDurationCooldownAndRecovery(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	staticOn := true
	h.createRule(t, nil, alert.RuleTypeBandwidthSpike, true, alert.BandwidthSpikeParams{
		Direction:           "total",
		StaticEnabled:       &staticOn,
		StaticThresholdMbps: 50,
		BaselineEnabled:     false,
		SustainedSec:        180,  // 3m
		CooldownSec:         1800, // 30m
		RecoverySec:         120,  // 2m
	})

	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	hb := base.Unix()
	serverID := h.createServer(t, "ddrn0", "tok-bw-static", "online", &hb)

	pushAndEval := func(offset time.Duration, totalMbps float64) {
		ts := base.Add(offset)
		bps := int64(totalMbps * 1_000_000)
		if err := h.db.InsertAgentMetric(ctx, &storage.AgentMetric{
			ServerID: serverID,
			TS:       ts.Unix(),
			RxBps:    bps / 2,
			TxBps:    bps - bps/2,
		}); err != nil {
			t.Fatalf("InsertAgentMetric: %v", err)
		}
		if err := h.engine.EvaluateAll(ctx, ts); err != nil {
			t.Fatalf("EvaluateAll(%v): %v", offset, err)
		}
	}

	// Short 2m spike must NOT fire.
	pushAndEval(0*time.Second, 65)
	pushAndEval(60*time.Second, 70)
	pushAndEval(120*time.Second, 68)
	pushAndEval(130*time.Second, 10) // drops before 3m
	if h.notifier.count() != 0 {
		t.Fatalf("2m spike must not fire, got %d alerts", h.notifier.count())
	}

	// Sustained 3m >= 50 Mbps spike (peaking at 88 Mbps) fires once at +3m.
	pushAndEval(200*time.Second, 60)
	pushAndEval(260*time.Second, 88)
	pushAndEval(320*time.Second, 75)
	if h.notifier.count() != 0 {
		t.Fatalf("at 2m of sustained spike expected 0 alerts, got %d", h.notifier.count())
	}
	pushAndEval(380*time.Second, 72) // 380 - 200 = 180s = 3m!
	if h.notifier.count() != 1 {
		t.Fatalf("at 3m sustained spike expected 1 alert, got %d", h.notifier.count())
	}
	if got := h.notifier.all()[0].Message; got.Status != alert.StatusFiring || got.RuleType != alert.RuleTypeBandwidthSpike {
		t.Fatalf("unexpected firing msg: %+v", got)
	}

	// Stays high during 30m cooldown (fired at 380s -> cooldown ends at 2180s) -> no repeat.
	pushAndEval(900*time.Second, 70)
	pushAndEval(1500*time.Second, 65)
	pushAndEval(2000*time.Second, 60)
	if h.notifier.count() != 1 {
		t.Fatalf("must not repeat during 30m cooldown, got %d", h.notifier.count())
	}

	// Drops below threshold for 2m -> sends recovery email containing peak Mbps (88).
	pushAndEval(2060*time.Second, 12)
	pushAndEval(2120*time.Second, 10) // 1m below -> still firing
	if h.notifier.count() != 1 {
		t.Fatalf("must not recover after only 1m below threshold, got %d", h.notifier.count())
	}
	pushAndEval(2180*time.Second, 8) // 2m below -> recovered!
	if h.notifier.count() != 2 {
		t.Fatalf("expected recovery alert after 2m below threshold, got %d", h.notifier.count())
	}
	rec := h.notifier.all()[1].Message
	if rec.Status != alert.StatusResolved || rec.RuleType != alert.RuleTypeBandwidthSpike {
		t.Fatalf("unexpected recovery msg: %+v", rec)
	}
	if !strings.Contains(rec.Summary, "88") && !strings.Contains(rec.CurrentValue, "88") {
		t.Errorf("recovery email must include peak Mbps (88), got summary=%q current=%q", rec.Summary, rec.CurrentValue)
	}
}

func TestBandwidthSpikeRule_BaselineMultiplierRespectsMinFloor(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	staticOff := false
	h.createRule(t, nil, alert.RuleTypeBandwidthSpike, true, alert.BandwidthSpikeParams{
		Direction:          "total",
		StaticEnabled:      &staticOff,
		BaselineEnabled:    true,
		BaselineMultiplier: 3.0,
		BaselineMinMbps:    10.0,
		SustainedSec:       180,
		CooldownSec:        1800,
		RecoverySec:        120,
	})

	base := time.Date(2026, 12, 30, 14, 0, 0, 0, time.UTC)
	hb := base.Unix()
	serverID := h.createServer(t, "baseline-vps", "tok-bw-base", "online", &hb)

	// Populate 24h baseline with median 0.1 Mbps (100,000 bps).
	for i := 1; i <= 20; i++ {
		ts := base.Add(-time.Duration(i) * time.Hour)
		if err := h.db.InsertAgentMetric(ctx, &storage.AgentMetric{
			ServerID: serverID,
			TS:       ts.Unix(),
			RxBps:    50_000,
			TxBps:    50_000,
		}); err != nil {
			t.Fatalf("seed baseline: %v", err)
		}
	}

	pushAndEval := func(offset time.Duration, totalMbps float64) {
		ts := base.Add(offset)
		bps := int64(totalMbps * 1_000_000)
		_ = h.db.InsertAgentMetric(ctx, &storage.AgentMetric{
			ServerID: serverID,
			TS:       ts.Unix(),
			RxBps:    bps / 2,
			TxBps:    bps - bps/2,
		})
		if err := h.engine.EvaluateAll(ctx, ts); err != nil {
			t.Fatalf("EvaluateAll(%v): %v", offset, err)
		}
	}

	// Jumping to 0.5 Mbps (5x median, but below 10 Mbps min floor) for 4m must NOT alert.
	pushAndEval(0*time.Second, 0.5)
	pushAndEval(60*time.Second, 0.5)
	pushAndEval(120*time.Second, 0.5)
	pushAndEval(240*time.Second, 0.5)
	if h.notifier.count() != 0 {
		t.Fatalf("0.5 Mbps is below 10 Mbps floor and must not alert, got %d", h.notifier.count())
	}

	// Jumping to 15 Mbps (>= 3x median AND >= 10 Mbps floor) for 3m MUST fire.
	pushAndEval(300*time.Second, 15.0)
	pushAndEval(360*time.Second, 15.0)
	pushAndEval(420*time.Second, 15.0)
	if h.notifier.count() != 0 {
		t.Fatalf("at 2m of 15 Mbps spike expected 0 alerts, got %d", h.notifier.count())
	}
	pushAndEval(480*time.Second, 15.0) // 480 - 300 = 180s = 3m!
	if h.notifier.count() != 1 {
		t.Fatalf("at 3m of 15 Mbps spike expected 1 alert, got %d", h.notifier.count())
	}
}

func TestBandwidthSpikeRule_FallsBackToProviderMonitorWhenNoAgent(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	staticOn := true
	h.createRule(t, nil, alert.RuleTypeBandwidthSpike, true, alert.BandwidthSpikeParams{
		Direction:           "auto", // auto -> outbound for tc_lighthouse
		StaticEnabled:       &staticOn,
		StaticThresholdMbps: 50,
		SustainedSec:        180,
		CooldownSec:         1800,
		RecoverySec:         120,
	})

	// Server has NO agent installed (never_connected, zero rows in agent_metrics_raw).
	serverID := h.createServer(t, "tx-sh-01", "tok-no-agent", "never_connected", nil)
	accID, _ := h.db.CreateProviderAccount(ctx, &storage.ProviderAccount{
		ProviderType:   "tencent_cloud",
		Name:           "Tencent",
		CredentialsEnc: "enc",
		Enabled:        true,
	})
	bindID, _ := h.db.CreateProviderBinding(ctx, &storage.ProviderBinding{
		ServerID:     serverID,
		AccountID:    accID,
		ResourceType: "tc_lighthouse",
		ExternalID:   "lhins-sh01",
		Region:       "ap-shanghai",
	})

	base := time.Date(2026, 12, 30, 16, 0, 0, 0, time.UTC)

	// Inbound high (80 Mbps) with low outbound (5 Mbps) must NOT trigger outbound Lighthouse rule.
	if err := h.db.UpsertBandwidthPoints(ctx, []storage.BandwidthPoint{
		{ServerID: serverID, BindingID: bindID, TS: base.Unix(), RxBps: 80_000_000, TxBps: 5_000_000, Source: "tc_monitor"},
		{ServerID: serverID, BindingID: bindID, TS: base.Add(180 * time.Second).Unix(), RxBps: 80_000_000, TxBps: 5_000_000, Source: "tc_monitor"},
	}); err != nil {
		t.Fatalf("UpsertBandwidthPoints: %v", err)
	}
	_ = h.engine.EvaluateAll(ctx, base)
	_ = h.engine.EvaluateAll(ctx, base.Add(180*time.Second))
	if h.notifier.count() != 0 {
		t.Fatalf("inbound-only traffic should not trigger Lighthouse outbound spike, got %d", h.notifier.count())
	}

	// Outbound 60 Mbps sustained for 3m via provider_bandwidth_points MUST fire!
	start := base.Add(5 * time.Minute)
	if err := h.db.UpsertBandwidthPoints(ctx, []storage.BandwidthPoint{
		{ServerID: serverID, BindingID: bindID, TS: start.Unix(), RxBps: 2_000_000, TxBps: 60_000_000, Source: "tc_monitor"},
		{ServerID: serverID, BindingID: bindID, TS: start.Add(60 * time.Second).Unix(), RxBps: 2_000_000, TxBps: 62_000_000, Source: "tc_monitor"},
		{ServerID: serverID, BindingID: bindID, TS: start.Add(120 * time.Second).Unix(), RxBps: 2_000_000, TxBps: 64_000_000, Source: "tc_monitor"},
		{ServerID: serverID, BindingID: bindID, TS: start.Add(180 * time.Second).Unix(), RxBps: 2_000_000, TxBps: 66_000_000, Source: "tc_monitor"},
	}); err != nil {
		t.Fatalf("UpsertBandwidthPoints outbound: %v", err)
	}
	_ = h.engine.EvaluateAll(ctx, start)
	_ = h.engine.EvaluateAll(ctx, start.Add(120*time.Second))
	if h.notifier.count() != 0 {
		t.Fatalf("at 2m expected 0 alerts, got %d", h.notifier.count())
	}
	if err := h.engine.EvaluateAll(ctx, start.Add(180*time.Second)); err != nil {
		t.Fatalf("EvaluateAll(3m): %v", err)
	}
	if h.notifier.count() != 1 {
		t.Fatalf("expected 1 alert from provider_bandwidth_points fallback at 3m, got %d", h.notifier.count())
	}
}

func TestProviderSyncErrorRule_FiresAfterOneHourContinuousFailure(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	h.createRule(t, nil, alert.RuleTypeProviderSyncError, true, alert.ProviderSyncErrorParams{
		DurationSec: 3600,
	})

	serverID := h.createServer(t, "ddrn0", "tok-sync-err", "never_connected", nil)
	accID, _ := h.db.CreateProviderAccount(ctx, &storage.ProviderAccount{
		ProviderType:   "racknerd_solusvm",
		Name:           "RackNerd",
		CredentialsEnc: "enc",
		Enabled:        true,
	})
	bindID, _ := h.db.CreateProviderBinding(ctx, &storage.ProviderBinding{
		ServerID:     serverID,
		AccountID:    accID,
		ResourceType: "solusvm_vps",
		ExternalID:   "ddrn0",
	})

	t0 := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)

	// First sync failure at t0 sets first_error_at = t0.
	if err := h.db.UpdateBindingSyncStatus(ctx, bindID, t0.Unix(), "error", "panel returned HTTP 502"); err != nil {
		t.Fatalf("UpdateBindingSyncStatus(error #1): %v", err)
	}

	// Continuous failure at +45m preserves first_error_at -> NO alert yet.
	t45 := t0.Add(45 * time.Minute)
	_ = h.db.UpdateBindingSyncStatus(ctx, bindID, t45.Unix(), "error", "panel returned HTTP 502")
	if err := h.engine.EvaluateAll(ctx, t45); err != nil {
		t.Fatalf("EvaluateAll(+45m): %v", err)
	}
	if h.notifier.count() != 0 {
		t.Fatalf("45m failure must not alert, got %d", h.notifier.count())
	}

	// Continuous failure at +65m -> fires ONCE.
	t65 := t0.Add(65 * time.Minute)
	_ = h.db.UpdateBindingSyncStatus(ctx, bindID, t65.Unix(), "error", "panel returned HTTP 502")
	if err := h.engine.EvaluateAll(ctx, t65); err != nil {
		t.Fatalf("EvaluateAll(+65m): %v", err)
	}
	if h.notifier.count() != 1 {
		t.Fatalf("65m continuous failure must fire once, got %d", h.notifier.count())
	}
	if got := h.notifier.all()[0].Message; got.Status != alert.StatusFiring || got.RuleType != alert.RuleTypeProviderSyncError {
		t.Fatalf("unexpected sync error alert: %+v", got)
	}

	// Still failing at +80m -> must NOT repeat.
	t80 := t0.Add(80 * time.Minute)
	_ = h.db.UpdateBindingSyncStatus(ctx, bindID, t80.Unix(), "error", "panel returned HTTP 502")
	if err := h.engine.EvaluateAll(ctx, t80); err != nil {
		t.Fatalf("EvaluateAll(+80m): %v", err)
	}
	if h.notifier.count() != 1 {
		t.Fatalf("still-failing sync must not repeat alert, got %d", h.notifier.count())
	}

	// Next sync OK clears first_error_at -> resolves!
	t85 := t0.Add(85 * time.Minute)
	if err := h.db.UpdateBindingSyncStatus(ctx, bindID, t85.Unix(), "ok", ""); err != nil {
		t.Fatalf("UpdateBindingSyncStatus(ok): %v", err)
	}
	if err := h.engine.EvaluateAll(ctx, t85); err != nil {
		t.Fatalf("EvaluateAll(+85m ok): %v", err)
	}
	if h.notifier.count() != 2 {
		t.Fatalf("sync recovery must send resolved alert, got %d", h.notifier.count())
	}
	if got := h.notifier.all()[1].Message; got.Status != alert.StatusResolved || got.RuleType != alert.RuleTypeProviderSyncError {
		t.Fatalf("unexpected sync recovery alert: %+v", got)
	}
}

func TestPerServerRuleOverride_SupersedesGlobalDefault(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	// Global offline rule: grace = 60s.
	h.createRule(t, nil, alert.RuleTypeOffline, true, alert.OfflineParams{GraceSec: 60, RecoverySec: 15})

	base := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	hb := base.Unix()

	srvDefault := h.createServer(t, "srv-default", "tok-def", "online", &hb)
	srvOverride := h.createServer(t, "srv-override", "tok-ovr", "online", &hb)
	srvMuted := h.createServer(t, "srv-muted", "tok-mute", "online", &hb)

	// Per-server override for srv-override: grace = 120s.
	h.createRule(t, &srvOverride, alert.RuleTypeOffline, true, alert.OfflineParams{GraceSec: 120, RecoverySec: 15})
	// Per-server disabled override for srv-muted: suppresses global offline rule completely.
	h.createRule(t, &srvMuted, alert.RuleTypeOffline, false, alert.OfflineParams{GraceSec: 60, RecoverySec: 15})

	// At +70s: srv-default fires, srv-override & srv-muted do NOT fire.
	if err := h.engine.EvaluateAll(ctx, base.Add(70*time.Second)); err != nil {
		t.Fatalf("EvaluateAll(+70s): %v", err)
	}
	if h.notifier.count() != 1 || h.notifier.all()[0].Message.ServerName != "srv-default" {
		t.Fatalf("at +70s expected only srv-default to fire, got %+v", h.notifier.all())
	}

	// At +120s: srv-override fires; srv-muted still suppressed.
	if err := h.engine.EvaluateAll(ctx, base.Add(120*time.Second)); err != nil {
		t.Fatalf("EvaluateAll(+120s): %v", err)
	}
	if h.notifier.count() != 2 || h.notifier.all()[1].Message.ServerName != "srv-override" {
		t.Fatalf("at +120s expected srv-override to fire (and srv-muted suppressed), got %+v", h.notifier.all())
	}

	// Verify EvaluateServer works directly for a single server without touching others.
	_ = srvDefault
	if err := h.engine.EvaluateServer(ctx, srvMuted, base.Add(300*time.Second)); err != nil {
		t.Fatalf("EvaluateServer(srvMuted): %v", err)
	}
	if h.notifier.count() != 2 {
		t.Fatalf("srv-muted must remain suppressed, got %d alerts", h.notifier.count())
	}
}

func TestDefaultGlobalRules_AndNotifyFailureAuditRecording(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	defaults := alert.DefaultGlobalRules()
	if len(defaults) != 4 {
		t.Fatalf("DefaultGlobalRules() len = %d, want 4", len(defaults))
	}
	seenTypes := map[string]string{}
	for _, r := range defaults {
		if r.ServerID != nil {
			t.Errorf("default rule %s must have nil ServerID", r.RuleType)
		}
		if !r.Enabled {
			t.Errorf("default rule %s must be enabled", r.RuleType)
		}
		seenTypes[r.RuleType] = r.ParamsJSON
	}
	for _, want := range []string{alert.RuleTypeOffline, alert.RuleTypeTrafficQuota, alert.RuleTypeBandwidthSpike, alert.RuleTypeProviderSyncError} {
		if _, ok := seenTypes[want]; !ok {
			t.Errorf("DefaultGlobalRules missing %q", want)
		}
	}
	if !strings.Contains(seenTypes[alert.RuleTypeTrafficQuota], `[80,90,95]`) {
		t.Errorf("default traffic_quota params = %s, want numeric [80,90,95] for UI compatibility", seenTypes[alert.RuleTypeTrafficQuota])
	}
	if !strings.Contains(seenTypes[alert.RuleTypeBandwidthSpike], `"min_floor_mbps":10`) {
		t.Errorf("default bandwidth_spike params = %s, want min_floor_mbps:10", seenTypes[alert.RuleTypeBandwidthSpike])
	}
	if !strings.Contains(seenTypes[alert.RuleTypeProviderSyncError], `"continuous_error_sec":3600`) {
		t.Errorf("default provider_sync_error params = %s, want continuous_error_sec:3600", seenTypes[alert.RuleTypeProviderSyncError])
	}

	// Verify SeedDefaultRules is idempotent.
	if err := alert.SeedDefaultRules(ctx, h.db); err != nil {
		t.Fatalf("SeedDefaultRules #1: %v", err)
	}
	if err := alert.SeedDefaultRules(ctx, h.db); err != nil {
		t.Fatalf("SeedDefaultRules #2: %v", err)
	}
	seeded, err := h.db.ListAlertRules(ctx)
	if err != nil || len(seeded) != 4 {
		t.Fatalf("seeded rules len = %d (err=%v), want 4", len(seeded), err)
	}

	// Verify failed notification delivery is faithfully recorded in alert_events.
	h.notifier.setErr(errors.New("smtp connection refused"))
	h.createRule(t, nil, alert.RuleTypeOffline, true, alert.OfflineParams{GraceSec: 60, RecoverySec: 15})

	base := time.Date(2026, 12, 30, 18, 0, 0, 0, time.UTC)
	hb := base.Unix()
	srvID := h.createServer(t, "fail-notify-srv", "tok-fail-notify", "online", &hb)

	if err := h.engine.EvaluateServer(ctx, srvID, base.Add(60*time.Second)); err != nil {
		t.Fatalf("EvaluateServer should not abort on delivery error: %v", err)
	}
	events, err := h.db.ListAlertEvents(ctx, &srvID, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("expected 1 audit event, got %d (err=%v)", len(events), err)
	}
	if events[0].NotifyStatus != "failed" || !strings.Contains(events[0].NotifyError, "smtp connection refused") {
		t.Fatalf("event = %+v, want notify_status=failed with error", events[0])
	}

	// Verify concurrent EvaluateAll and EvaluateServer are race-free.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = h.engine.EvaluateAll(ctx, base.Add(90*time.Second))
		}()
		go func() {
			defer wg.Done()
			_ = h.engine.EvaluateServer(ctx, srvID, base.Add(90*time.Second))
		}()
	}
	wg.Wait()

	// Verify Start cancels cleanly on context cancellation.
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		h.engine.Start(runCtx)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("Engine.Start did not exit promptly after context cancel")
	}
}

func TestFrontendJSONParamSchemas_QuotaTiersMinFloorAndContinuousErrorSec(t *testing.T) {
	ctx := context.Background()
	h := newTestHarness(t)

	chBytes, _ := json.Marshal([]int64{h.channelID})
	createRawRule := func(ruleType, rawParams string) {
		if _, err := h.db.CreateAlertRule(ctx, &storage.AlertRule{
			ServerID:       nil,
			RuleType:       ruleType,
			Enabled:        true,
			ParamsJSON:     rawParams,
			ChannelIDsJSON: string(chBytes),
		}); err != nil {
			t.Fatalf("CreateAlertRule(%s): %v", ruleType, err)
		}
	}

	// 1. Frontend traffic_quota payload: {"tiers":[75,85]} (numeric array)
	createRawRule(alert.RuleTypeTrafficQuota, `{"tiers":[75,85]}`)
	// 2. Frontend bandwidth_spike payload: {"min_floor_mbps":20,...}
	createRawRule(alert.RuleTypeBandwidthSpike, `{
		"direction":"total",
		"static_enabled":false,
		"baseline_enabled":true,
		"baseline_multiplier":3,
		"min_floor_mbps":20,
		"sustained_sec":180,
		"cooldown_sec":1800,
		"recovery_sec":120
	}`)
	// 3. Frontend provider_sync_error payload: {"continuous_error_sec":1800}
	createRawRule(alert.RuleTypeProviderSyncError, `{"continuous_error_sec":1800}`)

	base := time.Date(2026, 12, 30, 20, 0, 0, 0, time.UTC)
	hb := base.Unix()
	serverID := h.createServer(t, "ui-schema-vps", "tok-ui-schema", "online", &hb)
	accID, _ := h.db.CreateProviderAccount(ctx, &storage.ProviderAccount{
		ProviderType:   "racknerd_solusvm",
		Name:           "RackNerd",
		CredentialsEnc: "enc",
		Enabled:        true,
	})
	bindID, _ := h.db.CreateProviderBinding(ctx, &storage.ProviderBinding{
		ServerID:     serverID,
		AccountID:    accID,
		ResourceType: "solusvm_vps",
		ExternalID:   "ui-vps",
	})

	// Test #1: 76% crosses custom numeric tier 75% (would NOT cross default 80%).
	_ = h.db.InsertTrafficSnapshot(ctx, &storage.TrafficSnapshot{
		ServerID:         serverID,
		BindingID:        bindID,
		TS:               base.Unix(),
		TotalBytes:       1000 * 1024 * 1024 * 1024,
		UsedBytes:        760 * 1024 * 1024 * 1024,
		FreeBytes:        240 * 1024 * 1024 * 1024,
		UsedPct:          76.0,
		BillingDirection: "both",
		CycleKey:         "rn-ui-1",
	})
	if err := h.engine.EvaluateServer(ctx, serverID, base); err != nil {
		t.Fatalf("EvaluateServer(quota 76%%): %v", err)
	}
	if h.notifier.count() != 1 || !strings.Contains(h.notifier.all()[0].Message.Threshold, "75%") {
		t.Fatalf("expected 75%% quota alert from numeric tiers [75,85], got %+v", h.notifier.all())
	}

	// Test #2: Seed 24h baseline median 0.5 Mbps; 15 Mbps (>10 default floor, <20 min_floor_mbps) must NOT fire;
	// 25 Mbps (>=20 min_floor_mbps & >=3x median) sustained 3m MUST fire.
	for i := 1; i <= 10; i++ {
		_ = h.db.InsertAgentMetric(ctx, &storage.AgentMetric{
			ServerID: serverID,
			TS:       base.Add(-time.Duration(i) * time.Hour).Unix(),
			RxBps:    250_000,
			TxBps:    250_000,
		})
	}
	pushBW := func(offset time.Duration, mbps float64) {
		ts := base.Add(offset)
		bps := int64(mbps * 1_000_000)
		_ = h.db.InsertAgentMetric(ctx, &storage.AgentMetric{
			ServerID: serverID,
			TS:       ts.Unix(),
			RxBps:    bps / 2,
			TxBps:    bps - bps/2,
		})
		if err := h.engine.EvaluateServer(ctx, serverID, ts); err != nil {
			t.Fatalf("EvaluateServer(bw %v): %v", offset, err)
		}
	}
	pushBW(10*time.Second, 15.0)
	pushBW(190*time.Second, 15.0)
	if h.notifier.count() != 1 {
		t.Fatalf("15 Mbps is below min_floor_mbps=20 and must not fire, got total %d alerts", h.notifier.count())
	}
	pushBW(300*time.Second, 25.0)
	pushBW(480*time.Second, 25.0)
	if h.notifier.count() != 2 || h.notifier.all()[1].Message.RuleType != alert.RuleTypeBandwidthSpike {
		t.Fatalf("25 Mbps sustained 3m must fire bandwidth_spike with min_floor_mbps=20, got %+v", h.notifier.all())
	}

	// Test #3: continuous_error_sec=1800 (30m) fires at 35m (would NOT fire under default 3600s).
	errStart := base.Add(10 * time.Minute)
	_ = h.db.UpdateBindingSyncStatus(ctx, bindID, errStart.Unix(), "error", "timeout")
	if err := h.engine.EvaluateServer(ctx, serverID, errStart.Add(20*time.Minute)); err != nil {
		t.Fatalf("EvaluateServer(sync +20m): %v", err)
	}
	if h.notifier.count() != 2 {
		t.Fatalf("20m failure (<30m continuous_error_sec) must not fire, got %d", h.notifier.count())
	}
	if err := h.engine.EvaluateServer(ctx, serverID, errStart.Add(35*time.Minute)); err != nil {
		t.Fatalf("EvaluateServer(sync +35m): %v", err)
	}
	if h.notifier.count() != 3 || h.notifier.all()[2].Message.RuleType != alert.RuleTypeProviderSyncError {
		t.Fatalf("35m failure (>=30m continuous_error_sec) must fire provider_sync_error, got %+v", h.notifier.all())
	}
}
