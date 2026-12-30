package alert

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/jay/servermonitor/internal/crypto"
	"github.com/jay/servermonitor/internal/notify"
	"github.com/jay/servermonitor/internal/storage"
)

const (
	defaultEvalInterval     = 15 * time.Second
	agentFreshnessWindowSec = int64(120)
	providerFreshnessWinSec = int64(900)
	baselineLookbackSec     = int64(24 * 3600)
	defaultDisplayTimezone  = "Asia/Shanghai"
)

type statePeakKey struct {
	ruleID   int64
	serverID int64
}

// Engine evaluates alert rules against persisted server/provider telemetry,
// maintains alert state machines in SQLite, dispatches notifications, and writes audit events.
type Engine struct {
	db           *storage.DB
	box          *crypto.SecretBox
	notifiers    *notify.Registry
	evalInterval time.Duration

	mu       sync.Mutex
	peakMbps map[statePeakKey]float64
}

// NewEngine constructs an Alert Engine wired to storage, credential decryption, and notification dispatch.
func NewEngine(db *storage.DB, box *crypto.SecretBox, notifiers *notify.Registry) *Engine {
	return &Engine{
		db:           db,
		box:          box,
		notifiers:    notifiers,
		evalInterval: defaultEvalInterval,
		peakMbps:     make(map[statePeakKey]float64),
	}
}

// Start runs periodic alert evaluation every 15 seconds until ctx is canceled.
func (e *Engine) Start(ctx context.Context) {
	interval := e.evalInterval
	if interval <= 0 {
		interval = defaultEvalInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			_ = e.EvaluateAll(ctx, now.UTC())
		}
	}
}

type evalSettings struct {
	timezone    string
	externalURL string
}

// EvaluateAll evaluates all enabled alert rules across every registered server at deterministic time now.
func (e *Engine) EvaluateAll(ctx context.Context, now time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	nowUTC := now.UTC()
	servers, err := e.db.ListServers(ctx)
	if err != nil {
		return fmt.Errorf("alert: list servers: %w", err)
	}
	allRules, err := e.db.ListAlertRules(ctx)
	if err != nil {
		return fmt.Errorf("alert: list rules: %w", err)
	}
	settings := e.loadSettings(ctx)

	var errs []error
	for i := range servers {
		if err := e.evaluateServerLocked(ctx, &servers[i], allRules, settings, nowUTC); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// EvaluateServer evaluates all enabled alert rules for a single server at deterministic time now.
func (e *Engine) EvaluateServer(ctx context.Context, serverID int64, now time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	nowUTC := now.UTC()
	server, err := e.db.GetServer(ctx, serverID)
	if err != nil {
		return fmt.Errorf("alert: get server %d: %w", serverID, err)
	}
	allRules, err := e.db.ListAlertRules(ctx)
	if err != nil {
		return fmt.Errorf("alert: list rules: %w", err)
	}
	settings := e.loadSettings(ctx)
	return e.evaluateServerLocked(ctx, server, allRules, settings, nowUTC)
}

func (e *Engine) loadSettings(ctx context.Context) evalSettings {
	s := evalSettings{timezone: defaultDisplayTimezone}
	all, err := e.db.GetAllSettings(ctx)
	if err != nil {
		return s
	}
	if tz := strings.TrimSpace(all["timezone"]); tz != "" {
		s.timezone = tz
	}
	if u := strings.TrimSpace(all["external_url"]); u != "" {
		s.externalURL = strings.TrimRight(u, "/")
	} else if u := strings.TrimSpace(all["dashboard_url"]); u != "" {
		s.externalURL = strings.TrimRight(u, "/")
	}
	return s
}

func (e *Engine) evaluateServerLocked(
	ctx context.Context,
	server *storage.Server,
	allRules []storage.AlertRule,
	settings evalSettings,
	now time.Time,
) error {
	resolved := resolveRulesForServer(allRules, server.ID)
	if len(resolved) == 0 {
		return nil
	}

	bindings, err := e.db.ListBindingsByServer(ctx, server.ID)
	if err != nil {
		return fmt.Errorf("alert: list bindings for server %d: %w", server.ID, err)
	}
	providerLabel := e.resolveProviderLabel(ctx, bindings)

	evalOrder := []string{
		RuleTypeOffline,
		RuleTypeTrafficQuota,
		RuleTypeBandwidthSpike,
		RuleTypeProviderSyncError,
	}

	var errs []error
	for _, ruleType := range evalOrder {
		rule, ok := resolved[ruleType]
		if !ok || !rule.Enabled {
			continue
		}
		var evalErr error
		switch ruleType {
		case RuleTypeOffline:
			evalErr = e.evalOffline(ctx, server, providerLabel, rule, settings, now)
		case RuleTypeTrafficQuota:
			evalErr = e.evalTrafficQuota(ctx, server, providerLabel, rule, settings, now)
		case RuleTypeBandwidthSpike:
			evalErr = e.evalBandwidthSpike(ctx, server, bindings, providerLabel, rule, settings, now)
		case RuleTypeProviderSyncError:
			evalErr = e.evalProviderSyncError(ctx, server, bindings, providerLabel, rule, settings, now)
		}
		if evalErr != nil {
			errs = append(errs, evalErr)
		}
	}
	return errors.Join(errs...)
}

func (e *Engine) resolveProviderLabel(ctx context.Context, bindings []storage.ProviderBinding) string {
	if len(bindings) == 0 {
		return "仅主机 Agent"
	}
	labels := make([]string, 0, len(bindings))
	seen := make(map[string]struct{}, len(bindings))
	for _, b := range bindings {
		var label string
		switch b.ResourceType {
		case "solusvm_vps":
			label = "RackNerd"
		case "tc_lighthouse":
			label = "腾讯云 轻量应用服务器"
		case "tc_cvm":
			label = "腾讯云 CVM"
		default:
			if acc, err := e.db.GetProviderAccount(ctx, b.AccountID); err == nil && acc.Name != "" {
				label = acc.Name
			} else {
				label = b.ResourceType
			}
		}
		if _, dup := seen[label]; !dup && label != "" {
			seen[label] = struct{}{}
			labels = append(labels, label)
		}
	}
	if len(labels) == 0 {
		return "仅主机 Agent"
	}
	return strings.Join(labels, " / ")
}

func (e *Engine) getOrInitState(ctx context.Context, ruleID, serverID int64, subKey string) (*storage.AlertState, error) {
	st, err := e.db.GetAlertState(ctx, ruleID, serverID, subKey)
	if err == nil {
		return st, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return &storage.AlertState{
			RuleID:   ruleID,
			ServerID: serverID,
			SubKey:   subKey,
			State:    StateOK,
		}, nil
	}
	return nil, err
}

func (e *Engine) evalOffline(
	ctx context.Context,
	server *storage.Server,
	providerLabel string,
	rule storage.AlertRule,
	settings evalSettings,
	now time.Time,
) error {
	// Never fire offline alerts for machines whose agent has never connected.
	if server.AgentStatus == "never_connected" || server.LastHeartbeatAt == nil {
		return nil
	}

	params := parseOfflineParams(rule.ParamsJSON)
	nowUnix := now.Unix()
	hbAge := nowUnix - *server.LastHeartbeatAt
	isStale := hbAge >= int64(params.GraceSec)

	st, err := e.getOrInitState(ctx, rule.ID, server.ID, "default")
	if err != nil {
		return fmt.Errorf("alert: offline get state: %w", err)
	}

	if isStale {
		if server.AgentStatus == "online" {
			_ = e.db.UpdateServerHeartbeat(ctx, server.ID, "offline", *server.LastHeartbeatAt, "")
		}
		if st.State != StateFiring {
			st.State = StateFiring
			st.PendingSince = nil
			st.FiredAt = &nowUnix
			st.LastNotifiedAt = &nowUnix
			st.ResolvedAt = nil
			if err := e.db.UpsertAlertState(ctx, st); err != nil {
				return fmt.Errorf("alert: offline upsert firing: %w", err)
			}

			msg := notify.AlertMessage{
				Severity:      SeverityCritical,
				Status:        StatusFiring,
				RuleType:      RuleTypeOffline,
				ServerName:    server.Name,
				ProviderLabel: providerLabel,
				Title:         fmt.Sprintf("%s 节点已离线", server.Name),
				Summary:       fmt.Sprintf("主机已超过 %s 未上报心跳，判定为离线状态。", formatDurationSec(hbAge)),
				CurrentValue:  fmt.Sprintf("失联 %s", formatDurationSec(hbAge)),
				Threshold:     fmt.Sprintf("离线宽限 %d 秒", params.GraceSec),
				OccurredAt:    now,
				Timezone:      settings.timezone,
				DashboardURL:  serverDashboardURL(settings.externalURL, server.ID),
			}
			detail := map[string]any{
				"last_heartbeat_at": *server.LastHeartbeatAt,
				"heartbeat_age_sec": hbAge,
				"grace_sec":         params.GraceSec,
			}
			return e.dispatchAndAudit(ctx, server.ID, rule, msg, detail, now)
		}

		// Still offline; cancel any transient recovery confirmation timer.
		if st.PendingSince != nil {
			st.PendingSince = nil
			return e.db.UpsertAlertState(ctx, st)
		}
		return nil
	}

	// Heartbeat is fresh (online).
	if st.State == StateFiring {
		if st.PendingSince == nil {
			st.PendingSince = &nowUnix
			return e.db.UpsertAlertState(ctx, st)
		}
		if nowUnix-*st.PendingSince >= int64(params.RecoverySec) {
			var offlineDur int64
			if st.FiredAt != nil {
				offlineDur = nowUnix - *st.FiredAt
			}
			st.State = StateOK
			st.PendingSince = nil
			st.ResolvedAt = &nowUnix
			if err := e.db.UpsertAlertState(ctx, st); err != nil {
				return fmt.Errorf("alert: offline upsert resolved: %w", err)
			}

			msg := notify.AlertMessage{
				Severity:      SeverityCritical,
				Status:        StatusResolved,
				RuleType:      RuleTypeOffline,
				ServerName:    server.Name,
				ProviderLabel: providerLabel,
				Title:         fmt.Sprintf("%s 节点已恢复在线", server.Name),
				Summary:       fmt.Sprintf("主机心跳已恢复并稳定在线 %d 秒，本次累计离线 %s。", params.RecoverySec, formatDurationSec(offlineDur)),
				CurrentValue:  "在线",
				Threshold:     fmt.Sprintf("恢复确认 %d 秒", params.RecoverySec),
				OccurredAt:    now,
				Timezone:      settings.timezone,
				DashboardURL:  serverDashboardURL(settings.externalURL, server.ID),
			}
			detail := map[string]any{
				"offline_duration_sec": offlineDur,
				"recovery_sec":         params.RecoverySec,
			}
			return e.dispatchAndAudit(ctx, server.ID, rule, msg, detail, now)
		}
		return nil
	}

	if st.State == StatePending {
		st.State = StateOK
		st.PendingSince = nil
		return e.db.UpsertAlertState(ctx, st)
	}
	return nil
}

func (e *Engine) evalTrafficQuota(
	ctx context.Context,
	server *storage.Server,
	providerLabel string,
	rule storage.AlertRule,
	settings evalSettings,
	now time.Time,
) error {
	nowUnix := now.Unix()
	snap, err := e.latestTrafficSnapshotAt(ctx, server.ID, nowUnix)
	if err != nil {
		return fmt.Errorf("alert: get latest traffic snapshot: %w", err)
	}
	if snap == nil {
		return nil
	}

	usedPct := snap.UsedPct
	if usedPct == 0 && snap.TotalBytes > 0 && snap.UsedBytes > 0 {
		usedPct = float64(snap.UsedBytes) / float64(snap.TotalBytes) * 100.0
	}
	if snap.TotalBytes <= 0 && usedPct <= 0 {
		return nil
	}

	cycleKey := strings.TrimSpace(snap.CycleKey)
	if cycleKey == "" {
		cycleKey = fmt.Sprintf("default-%s", now.UTC().Format("2006-01"))
	}

	// Silently clear stale firing states from previous billing cycles so active alert counts stay accurate.
	if existingStates, err := e.db.ListAlertStatesByServer(ctx, server.ID); err == nil {
		cycleSuffix := ":cycle:" + cycleKey
		for i := range existingStates {
			s := existingStates[i]
			if s.RuleID == rule.ID && s.State == StateFiring && strings.HasPrefix(s.SubKey, "tier:") && !strings.HasSuffix(s.SubKey, cycleSuffix) {
				s.State = StateOK
				s.ResolvedAt = &nowUnix
				_ = e.db.UpsertAlertState(ctx, &s)
			}
		}
	}

	tiers := parseTrafficQuotaParams(rule.ParamsJSON)
	var newlyCrossed []QuotaTier

	for _, tier := range tiers {
		if usedPct < tier.Percent {
			continue
		}
		subKey := fmt.Sprintf("tier:%s:cycle:%s", formatTierKey(tier.Percent), cycleKey)
		st, err := e.getOrInitState(ctx, rule.ID, server.ID, subKey)
		if err != nil {
			return fmt.Errorf("alert: quota get state: %w", err)
		}
		if st.State == StateFiring {
			// Already latched for this (server_id, tier, cycle_key).
			continue
		}

		st.State = StateFiring
		st.PendingSince = nil
		st.FiredAt = &nowUnix
		st.LastNotifiedAt = &nowUnix
		st.ResolvedAt = nil
		if err := e.db.UpsertAlertState(ctx, st); err != nil {
			return fmt.Errorf("alert: quota upsert state: %w", err)
		}
		newlyCrossed = append(newlyCrossed, tier)
	}

	if len(newlyCrossed) == 0 {
		return nil
	}

	// Emit one alert for the highest newly crossed tier so initial high-usage syncs never storm.
	top := newlyCrossed[len(newlyCrossed)-1]
	tierLabel := formatTierKey(top.Percent) + "%"
	quotaDesc := fmt.Sprintf("%.1f%% (%s / %s)", usedPct, formatBytes(snap.UsedBytes), formatBytes(snap.TotalBytes))
	if snap.BillingDirection == "outbound_estimated" {
		quotaDesc += " [估算]"
	}

	msg := notify.AlertMessage{
		Severity:      top.Severity,
		Status:        StatusFiring,
		RuleType:      RuleTypeTrafficQuota,
		ServerName:    server.Name,
		ProviderLabel: providerLabel,
		Title:         fmt.Sprintf("%s 流量已达 %.1f%% (%s / %s)", server.Name, usedPct, formatBytes(snap.UsedBytes), formatBytes(snap.TotalBytes)),
		Summary:       fmt.Sprintf("当前计费周期 (%s) 流量已超过 %s 阈值，剩余 %s。", cycleKey, tierLabel, formatBytes(snap.FreeBytes)),
		CurrentValue:  quotaDesc,
		Threshold:     tierLabel,
		OccurredAt:    now,
		Timezone:      settings.timezone,
		DashboardURL:  serverDashboardURL(settings.externalURL, server.ID),
	}
	detail := map[string]any{
		"tier_percent":      top.Percent,
		"used_pct":          usedPct,
		"used_bytes":        snap.UsedBytes,
		"total_bytes":       snap.TotalBytes,
		"free_bytes":        snap.FreeBytes,
		"cycle_key":         cycleKey,
		"billing_direction": snap.BillingDirection,
	}
	return e.dispatchAndAudit(ctx, server.ID, rule, msg, detail, now)
}

func (e *Engine) evalBandwidthSpike(
	ctx context.Context,
	server *storage.Server,
	bindings []storage.ProviderBinding,
	providerLabel string,
	rule storage.AlertRule,
	settings evalSettings,
	now time.Time,
) error {
	params := parseBandwidthSpikeParams(rule.ParamsJSON)
	staticEnabled := params.StaticEnabled != nil && *params.StaticEnabled
	if !staticEnabled && !params.BaselineEnabled {
		return nil
	}

	direction := resolveBandwidthDirection(params.Direction, bindings)
	nowUnix := now.Unix()

	currentMbps, source, ok, err := e.currentBandwidthMbps(ctx, server.ID, direction, nowUnix)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}

	staticBreached := staticEnabled && currentMbps >= params.StaticThresholdMbps

	var (
		baselineBreached bool
		baselineMedian   float64
		hasBaseline      bool
	)
	if params.BaselineEnabled {
		baselineMedian, hasBaseline, err = e.baselineBandwidthMedianMbps(ctx, server.ID, source, direction, nowUnix, int64(params.SustainedSec))
		if err != nil {
			return err
		}
		if hasBaseline && currentMbps >= params.BaselineMinMbps && currentMbps >= baselineMedian*params.BaselineMultiplier {
			baselineBreached = true
		}
	}

	breached := staticBreached || baselineBreached
	thresholdDesc := describeBandwidthThreshold(params, staticEnabled, baselineMedian, hasBaseline, direction)

	st, err := e.getOrInitState(ctx, rule.ID, server.ID, "default")
	if err != nil {
		return fmt.Errorf("alert: bandwidth get state: %w", err)
	}
	peakKey := statePeakKey{ruleID: rule.ID, serverID: server.ID}

	switch st.State {
	case StateOK:
		if breached {
			st.State = StatePending
			st.PendingSince = &nowUnix
			st.FiredAt = nil
			st.ResolvedAt = nil
			e.peakMbps[peakKey] = currentMbps
			return e.db.UpsertAlertState(ctx, st)
		}
		delete(e.peakMbps, peakKey)
		return nil

	case StatePending:
		if !breached {
			st.State = StateOK
			st.PendingSince = nil
			delete(e.peakMbps, peakKey)
			return e.db.UpsertAlertState(ctx, st)
		}

		if currentMbps > e.peakMbps[peakKey] {
			e.peakMbps[peakKey] = currentMbps
		}
		if st.PendingSince != nil && nowUnix-*st.PendingSince >= int64(params.SustainedSec) {
			st.State = StateFiring
			st.PendingSince = nil
			st.FiredAt = &nowUnix
			st.LastNotifiedAt = &nowUnix
			st.ResolvedAt = nil
			if err := e.db.UpsertAlertState(ctx, st); err != nil {
				return fmt.Errorf("alert: bandwidth upsert firing: %w", err)
			}

			msg := notify.AlertMessage{
				Severity:      SeverityWarning,
				Status:        StatusFiring,
				RuleType:      RuleTypeBandwidthSpike,
				ServerName:    server.Name,
				ProviderLabel: providerLabel,
				Title:         fmt.Sprintf("%s 带宽异常飙升 (%.2f Mbps)", server.Name, currentMbps),
				Summary:       fmt.Sprintf("带宽速率（%s，来源：%s）已连续 %s 超过阈值。", directionLabel(direction), sourceLabel(source), formatDurationSec(int64(params.SustainedSec))),
				CurrentValue:  fmt.Sprintf("%.2f Mbps", currentMbps),
				Threshold:     thresholdDesc,
				OccurredAt:    now,
				Timezone:      settings.timezone,
				DashboardURL:  serverDashboardURL(settings.externalURL, server.ID),
			}
			detail := map[string]any{
				"current_mbps":    currentMbps,
				"peak_mbps":       e.peakMbps[peakKey],
				"direction":       direction,
				"source":          source,
				"static_breached": staticBreached,
				"baseline_breach": baselineBreached,
				"baseline_median": baselineMedian,
				"sustained_sec":   params.SustainedSec,
			}
			return e.dispatchAndAudit(ctx, server.ID, rule, msg, detail, now)
		}
		return nil

	case StateFiring:
		if breached {
			if currentMbps > e.peakMbps[peakKey] {
				e.peakMbps[peakKey] = currentMbps
			}
			stateDirty := false
			if st.PendingSince != nil {
				st.PendingSince = nil
				stateDirty = true
			}
			if st.LastNotifiedAt != nil && nowUnix-*st.LastNotifiedAt >= int64(params.CooldownSec) {
				st.LastNotifiedAt = &nowUnix
				if err := e.db.UpsertAlertState(ctx, st); err != nil {
					return fmt.Errorf("alert: bandwidth upsert reminder: %w", err)
				}
				msg := notify.AlertMessage{
					Severity:      SeverityWarning,
					Status:        StatusFiring,
					RuleType:      RuleTypeBandwidthSpike,
					ServerName:    server.Name,
					ProviderLabel: providerLabel,
					Title:         fmt.Sprintf("%s 带宽持续高位 (%.2f Mbps)", server.Name, currentMbps),
					Summary:       fmt.Sprintf("带宽速率（%s，来源：%s）在冷却期后仍持续高于阈值。", directionLabel(direction), sourceLabel(source)),
					CurrentValue:  fmt.Sprintf("%.2f Mbps", currentMbps),
					Threshold:     thresholdDesc,
					OccurredAt:    now,
					Timezone:      settings.timezone,
					DashboardURL:  serverDashboardURL(settings.externalURL, server.ID),
				}
				detail := map[string]any{
					"current_mbps": currentMbps,
					"peak_mbps":    e.peakMbps[peakKey],
					"direction":    direction,
					"source":       source,
					"reminder":     true,
				}
				return e.dispatchAndAudit(ctx, server.ID, rule, msg, detail, now)
			}
			if stateDirty {
				return e.db.UpsertAlertState(ctx, st)
			}
			return nil
		}

		// Rate dropped below threshold; require continuous RecoverySec before resolving.
		if st.PendingSince == nil {
			st.PendingSince = &nowUnix
			return e.db.UpsertAlertState(ctx, st)
		}
		if nowUnix-*st.PendingSince >= int64(params.RecoverySec) {
			var spikeStart int64
			var durationSec int64
			if st.FiredAt != nil {
				durationSec = nowUnix - *st.FiredAt
				spikeStart = *st.FiredAt - int64(params.SustainedSec)
				if spikeStart < 0 {
					spikeStart = 0
				}
			}
			peak := e.peakMbps[peakKey]
			if dbPeak, err := e.queryPeakBandwidthMbps(ctx, server.ID, source, direction, spikeStart, nowUnix); err == nil && dbPeak > peak {
				peak = dbPeak
			}
			if currentMbps > peak {
				peak = currentMbps
			}

			st.State = StateOK
			st.PendingSince = nil
			st.ResolvedAt = &nowUnix
			delete(e.peakMbps, peakKey)
			if err := e.db.UpsertAlertState(ctx, st); err != nil {
				return fmt.Errorf("alert: bandwidth upsert resolved: %w", err)
			}

			msg := notify.AlertMessage{
				Severity:      SeverityWarning,
				Status:        StatusResolved,
				RuleType:      RuleTypeBandwidthSpike,
				ServerName:    server.Name,
				ProviderLabel: providerLabel,
				Title:         fmt.Sprintf("%s 带宽已恢复正常", server.Name),
				Summary:       fmt.Sprintf("带宽速率已连续 %s 回落至阈值以下，期间峰值速率 %.2f Mbps，持续时长 %s。", formatDurationSec(int64(params.RecoverySec)), peak, formatDurationSec(durationSec)),
				CurrentValue:  fmt.Sprintf("%.2f Mbps (峰值 %.2f Mbps)", currentMbps, peak),
				Threshold:     thresholdDesc,
				OccurredAt:    now,
				Timezone:      settings.timezone,
				DashboardURL:  serverDashboardURL(settings.externalURL, server.ID),
			}
			detail := map[string]any{
				"current_mbps": currentMbps,
				"peak_mbps":    peak,
				"duration_sec": durationSec,
				"direction":    direction,
				"source":       source,
			}
			return e.dispatchAndAudit(ctx, server.ID, rule, msg, detail, now)
		}
		return nil
	}

	return nil
}

func (e *Engine) currentBandwidthMbps(ctx context.Context, serverID int64, direction string, nowUnix int64) (mbps float64, source string, ok bool, err error) {
	// Prefer fresh Agent real-time NIC rate.
	agentMetrics, err := e.db.ListAgentMetricsRaw(ctx, serverID, nowUnix-agentFreshnessWindowSec, nowUnix)
	if err != nil {
		return 0, "", false, fmt.Errorf("alert: list recent agent metrics: %w", err)
	}
	if len(agentMetrics) > 0 {
		latest := agentMetrics[len(agentMetrics)-1]
		return rateMbps(latest.RxBps, latest.TxBps, direction), "agent", true, nil
	}

	// Fallback to provider cloud-monitor bandwidth points when Agent is absent or stale.
	providerPts, err := e.db.ListBandwidthPoints(ctx, serverID, nowUnix-providerFreshnessWinSec, nowUnix)
	if err != nil {
		return 0, "", false, fmt.Errorf("alert: list recent provider bandwidth points: %w", err)
	}
	if len(providerPts) > 0 {
		latest := providerPts[len(providerPts)-1]
		return rateMbps(latest.RxBps, latest.TxBps, direction), "provider", true, nil
	}
	return 0, "", false, nil
}

func (e *Engine) baselineBandwidthMedianMbps(
	ctx context.Context,
	serverID int64,
	source, direction string,
	nowUnix, sustainedSec int64,
) (float64, bool, error) {
	fromTS := nowUnix - baselineLookbackSec
	toTS := nowUnix - sustainedSec - 1
	if toTS < fromTS {
		toTS = nowUnix - 1
	}

	var samples []float64
	if source == "agent" {
		// Try 5m rollups, then 1m rollups, then raw metrics so both rolled-up production DBs and fresh/raw DBs work.
		if roll5m, err := e.db.ListAgentMetricsRollup(ctx, serverID, "5m", fromTS, toTS); err == nil && len(roll5m) > 0 {
			for _, r := range roll5m {
				samples = append(samples, rateMbpsFloat(r.RxBpsAvg, r.TxBpsAvg, direction))
			}
		} else if roll1m, err := e.db.ListAgentMetricsRollup(ctx, serverID, "1m", fromTS, toTS); err == nil && len(roll1m) > 0 {
			for _, r := range roll1m {
				samples = append(samples, rateMbpsFloat(r.RxBpsAvg, r.TxBpsAvg, direction))
			}
		} else {
			raw, err := e.db.ListAgentMetricsRaw(ctx, serverID, fromTS, toTS)
			if err != nil {
				return 0, false, fmt.Errorf("alert: list agent baseline metrics: %w", err)
			}
			for _, m := range raw {
				samples = append(samples, rateMbps(m.RxBps, m.TxBps, direction))
			}
		}
	} else {
		pts, err := e.db.ListBandwidthPoints(ctx, serverID, fromTS, toTS)
		if err != nil {
			return 0, false, fmt.Errorf("alert: list provider baseline points: %w", err)
		}
		for _, p := range pts {
			samples = append(samples, rateMbps(p.RxBps, p.TxBps, direction))
		}
	}

	med, ok := computeMedian(samples)
	return med, ok, nil
}

func (e *Engine) queryPeakBandwidthMbps(ctx context.Context, serverID int64, source, direction string, fromTS, toTS int64) (float64, error) {
	var peak float64
	if source == "agent" {
		raw, err := e.db.ListAgentMetricsRaw(ctx, serverID, fromTS, toTS)
		if err != nil {
			return 0, err
		}
		for _, m := range raw {
			if v := rateMbps(m.RxBps, m.TxBps, direction); v > peak {
				peak = v
			}
		}
		return peak, nil
	}
	pts, err := e.db.ListBandwidthPoints(ctx, serverID, fromTS, toTS)
	if err != nil {
		return 0, err
	}
	for _, p := range pts {
		if v := rateMbps(p.RxBps, p.TxBps, direction); v > peak {
			peak = v
		}
	}
	return peak, nil
}

func describeBandwidthThreshold(
	params BandwidthSpikeParams,
	staticEnabled bool,
	baselineMedian float64,
	hasBaseline bool,
	direction string,
) string {
	var parts []string
	if staticEnabled {
		parts = append(parts, fmt.Sprintf("静态 >= %.1f Mbps", params.StaticThresholdMbps))
	}
	if params.BaselineEnabled {
		if hasBaseline {
			eff := math.Max(baselineMedian*params.BaselineMultiplier, params.BaselineMinMbps)
			parts = append(parts, fmt.Sprintf("基线 %.1fx (中位数 %.2f Mbps, 门槛 >= %.1f Mbps, 生效 %.2f Mbps)", params.BaselineMultiplier, baselineMedian, params.BaselineMinMbps, eff))
		} else {
			parts = append(parts, fmt.Sprintf("基线 %.1fx (门槛 >= %.1f Mbps)", params.BaselineMultiplier, params.BaselineMinMbps))
		}
	}
	return fmt.Sprintf("%s · %s", directionLabel(direction), strings.Join(parts, " 或 "))
}

func (e *Engine) latestTrafficSnapshotAt(ctx context.Context, serverID, nowUnix int64) (*storage.TrafficSnapshot, error) {
	latest, err := e.db.GetLatestTrafficSnapshot(ctx, serverID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if latest.TS <= nowUnix {
		return latest, nil
	}
	snaps, err := e.db.ListTrafficSnapshots(ctx, serverID, 0, nowUnix)
	if err != nil {
		return nil, err
	}
	if len(snaps) == 0 {
		return nil, nil
	}
	s := snaps[len(snaps)-1]
	return &s, nil
}

func directionLabel(dir string) string {
	switch dir {
	case "outbound":
		return "出站 TX"
	case "inbound":
		return "入站 RX"
	default:
		return "总计 RX+TX"
	}
}

func sourceLabel(src string) string {
	if src == "provider" {
		return "运营商云监控"
	}
	return "本机 Agent"
}

func (e *Engine) evalProviderSyncError(
	ctx context.Context,
	server *storage.Server,
	bindings []storage.ProviderBinding,
	providerLabel string,
	rule storage.AlertRule,
	settings evalSettings,
	now time.Time,
) error {
	params := parseProviderSyncErrorParams(rule.ParamsJSON)
	nowUnix := now.Unix()

	activeBindingKeys := make(map[string]struct{}, len(bindings))
	for _, b := range bindings {
		activeBindingKeys[fmt.Sprintf("binding:%d", b.ID)] = struct{}{}
	}
	if existingStates, err := e.db.ListAlertStatesByServer(ctx, server.ID); err == nil {
		for i := range existingStates {
			s := existingStates[i]
			if s.RuleID == rule.ID && s.State != StateOK && strings.HasPrefix(s.SubKey, "binding:") {
				if _, exists := activeBindingKeys[s.SubKey]; !exists {
					s.State = StateOK
					s.PendingSince = nil
					s.ResolvedAt = &nowUnix
					_ = e.db.UpsertAlertState(ctx, &s)
				}
			}
		}
	}
	if len(bindings) == 0 {
		return nil
	}

	for _, b := range bindings {
		subKey := fmt.Sprintf("binding:%d", b.ID)
		st, err := e.getOrInitState(ctx, rule.ID, server.ID, subKey)
		if err != nil {
			return fmt.Errorf("alert: sync_error get state: %w", err)
		}

		inError := strings.EqualFold(strings.TrimSpace(b.LastSyncStatus), "error") && b.FirstErrorAt != nil
		if inError {
			errDur := nowUnix - *b.FirstErrorAt
			if errDur >= int64(params.DurationSec) {
				if st.State != StateFiring {
					st.State = StateFiring
					st.PendingSince = nil
					st.FiredAt = &nowUnix
					st.LastNotifiedAt = &nowUnix
					st.ResolvedAt = nil
					if err := e.db.UpsertAlertState(ctx, st); err != nil {
						return fmt.Errorf("alert: sync_error upsert firing: %w", err)
					}

					errText := strings.TrimSpace(b.LastSyncError)
					if errText == "" {
						errText = "未知同步错误"
					}
					msg := notify.AlertMessage{
						Severity:      SeverityWarning,
						Status:        StatusFiring,
						RuleType:      RuleTypeProviderSyncError,
						ServerName:    server.Name,
						ProviderLabel: providerLabel,
						Title:         fmt.Sprintf("%s 运营商 API 同步连续失败", server.Name),
						Summary:       fmt.Sprintf("绑定资源 %s (%s) 已连续同步失败 %s，最近错误：%s。", b.ExternalID, b.ResourceType, formatDurationSec(errDur), errText),
						CurrentValue:  fmt.Sprintf("连续失败 %s", formatDurationSec(errDur)),
						Threshold:     fmt.Sprintf("连续失败 >= %s", formatDurationSec(int64(params.DurationSec))),
						OccurredAt:    now,
						Timezone:      settings.timezone,
						DashboardURL:  serverDashboardURL(settings.externalURL, server.ID),
					}
					detail := map[string]any{
						"binding_id":     b.ID,
						"resource_type":  b.ResourceType,
						"external_id":    b.ExternalID,
						"first_error_at": *b.FirstErrorAt,
						"error_duration": errDur,
						"last_error":     errText,
					}
					if err := e.dispatchAndAudit(ctx, server.ID, rule, msg, detail, now); err != nil {
						return err
					}
				}
			} else {
				st.State = StatePending
				st.PendingSince = b.FirstErrorAt
				if err := e.db.UpsertAlertState(ctx, st); err != nil {
					return fmt.Errorf("alert: sync_error upsert pending: %w", err)
				}
			}
			continue
		}

		// Sync recovered / healthy.
		if st.State == StateFiring {
			var failDur int64
			if st.FiredAt != nil {
				failDur = nowUnix - *st.FiredAt
			}
			st.State = StateOK
			st.PendingSince = nil
			st.ResolvedAt = &nowUnix
			if err := e.db.UpsertAlertState(ctx, st); err != nil {
				return fmt.Errorf("alert: sync_error upsert resolved: %w", err)
			}

			msg := notify.AlertMessage{
				Severity:      SeverityWarning,
				Status:        StatusResolved,
				RuleType:      RuleTypeProviderSyncError,
				ServerName:    server.Name,
				ProviderLabel: providerLabel,
				Title:         fmt.Sprintf("%s 运营商 API 同步已恢复", server.Name),
				Summary:       fmt.Sprintf("绑定资源 %s (%s) 已恢复正常同步。", b.ExternalID, b.ResourceType),
				CurrentValue:  "同步正常",
				Threshold:     fmt.Sprintf("连续失败 >= %s", formatDurationSec(int64(params.DurationSec))),
				OccurredAt:    now,
				Timezone:      settings.timezone,
				DashboardURL:  serverDashboardURL(settings.externalURL, server.ID),
			}
			detail := map[string]any{
				"binding_id":     b.ID,
				"resource_type":  b.ResourceType,
				"external_id":    b.ExternalID,
				"alert_duration": failDur,
			}
			if err := e.dispatchAndAudit(ctx, server.ID, rule, msg, detail, now); err != nil {
				return err
			}
		} else if st.State == StatePending {
			st.State = StateOK
			st.PendingSince = nil
			if err := e.db.UpsertAlertState(ctx, st); err != nil {
				return fmt.Errorf("alert: sync_error reset pending: %w", err)
			}
		}
	}
	return nil
}

func (e *Engine) dispatchAndAudit(
	ctx context.Context,
	serverID int64,
	rule storage.AlertRule,
	msg notify.AlertMessage,
	detail map[string]any,
	now time.Time,
) error {
	notifyStatus, notifyErr := e.dispatchChannels(ctx, rule.ChannelIDsJSON, msg)

	detailBytes, err := json.Marshal(detail)
	if err != nil {
		detailBytes = []byte("{}")
	}

	srvID := serverID
	_, err = e.db.InsertAlertEvent(ctx, &storage.AlertEvent{
		ServerID:     &srvID,
		RuleType:     rule.RuleType,
		Severity:     msg.Severity,
		Status:       msg.Status,
		Title:        msg.Title,
		DetailJSON:   string(detailBytes),
		NotifyStatus: notifyStatus,
		NotifyError:  notifyErr,
		CreatedAt:    now.Unix(),
	})
	if err != nil {
		return fmt.Errorf("alert: insert alert event: %w", err)
	}
	return nil
}

func (e *Engine) dispatchChannels(ctx context.Context, channelIDsJSON string, msg notify.AlertMessage) (status string, errSummary string) {
	channelIDs := parseChannelIDs(channelIDsJSON)
	if len(channelIDs) == 0 || e.notifiers == nil {
		return "skipped", ""
	}

	var (
		attempted int
		succeeded int
		errMsgs   []string
	)

	for _, chID := range channelIDs {
		ch, err := e.db.GetNotificationChannel(ctx, chID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			attempted++
			errMsgs = append(errMsgs, fmt.Sprintf("channel#%d: load failed", chID))
			continue
		}
		if !ch.Enabled {
			continue
		}

		attempted++
		if e.box == nil {
			errMsgs = append(errMsgs, fmt.Sprintf("%s(%d): secretbox unavailable", ch.Name, ch.ID))
			continue
		}
		plainCfg, err := e.box.Decrypt(ch.ConfigEnc)
		if err != nil {
			errMsgs = append(errMsgs, fmt.Sprintf("%s(%d): decrypt config failed", ch.Name, ch.ID))
			continue
		}
		if err := e.notifiers.Send(ctx, ch.Type, plainCfg, msg); err != nil {
			errMsgs = append(errMsgs, fmt.Sprintf("%s(%d): %s", ch.Name, ch.ID, err.Error()))
			continue
		}
		succeeded++
	}

	if attempted == 0 {
		return "skipped", ""
	}
	if len(errMsgs) == 0 {
		return "sent", ""
	}
	if succeeded > 0 {
		return "partial", strings.Join(errMsgs, "; ")
	}
	return "failed", strings.Join(errMsgs, "; ")
}

func serverDashboardURL(externalURL string, serverID int64) string {
	base := strings.TrimRight(strings.TrimSpace(externalURL), "/")
	if base == "" {
		return ""
	}
	return fmt.Sprintf("%s/servers/%d", base, serverID)
}
