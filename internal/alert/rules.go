package alert

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/jay/servermonitor/internal/storage"
)

const (
	RuleTypeOffline           = "offline"
	RuleTypeTrafficQuota      = "traffic_quota"
	RuleTypeBandwidthSpike    = "bandwidth_spike"
	RuleTypeProviderSyncError = "provider_sync_error"

	StateOK      = "ok"
	StatePending = "pending"
	StateFiring  = "firing"

	StatusFiring   = "firing"
	StatusResolved = "resolved"

	SeverityInfo      = "info"
	SeverityWarning   = "warning"
	SeverityCritical  = "critical"
	SeverityEmergency = "emergency"
)

// OfflineParams configures the server offline detection rule.
type OfflineParams struct {
	GraceSec    int `json:"grace_sec"`
	RecoverySec int `json:"recovery_sec"`
}

// QuotaTier defines one percentage threshold and its alert severity.
type QuotaTier struct {
	Percent  float64 `json:"percent"`
	Severity string  `json:"severity"`
}

// TrafficQuotaParams configures multi-tier traffic quota alerting.
// JSON "tiers" accepts both numeric arrays (e.g. [80, 90, 95] from the Web UI)
// and QuotaTier object arrays (e.g. [{"percent":80,"severity":"warning"}]).
type TrafficQuotaParams struct {
	Tiers      []QuotaTier `json:"tiers,omitempty"`
	Thresholds []float64   `json:"thresholds,omitempty"`
}

// UnmarshalJSON supports both numeric tier arrays and QuotaTier object arrays in "tiers".
func (p *TrafficQuotaParams) UnmarshalJSON(data []byte) error {
	var raw struct {
		Tiers      json.RawMessage `json:"tiers"`
		Thresholds []float64       `json:"thresholds"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	p.Thresholds = raw.Thresholds
	p.Tiers = nil

	trimmed := strings.TrimSpace(string(raw.Tiers))
	if trimmed == "" || trimmed == "null" {
		return nil
	}

	var nums []float64
	if err := json.Unmarshal(raw.Tiers, &nums); err == nil {
		p.Tiers = make([]QuotaTier, 0, len(nums))
		for _, n := range nums {
			p.Tiers = append(p.Tiers, QuotaTier{
				Percent:  n,
				Severity: defaultQuotaSeverity(n),
			})
		}
		return nil
	}

	var objs []QuotaTier
	if err := json.Unmarshal(raw.Tiers, &objs); err != nil {
		return err
	}
	p.Tiers = objs
	return nil
}

// BandwidthSpikeParams configures static and/or 24h-baseline bandwidth spike detection.
type BandwidthSpikeParams struct {
	Direction           string  `json:"direction"` // "auto" | "total" | "outbound" | "inbound"
	StaticEnabled       *bool   `json:"static_enabled,omitempty"`
	StaticThresholdMbps float64 `json:"static_threshold_mbps"`
	BaselineEnabled     bool    `json:"baseline_enabled"`
	BaselineMultiplier  float64 `json:"baseline_multiplier"`
	BaselineMinMbps     float64 `json:"baseline_min_mbps,omitempty"`
	MinFloorMbps        float64 `json:"min_floor_mbps,omitempty"`
	SustainedSec        int     `json:"sustained_sec"`
	CooldownSec         int     `json:"cooldown_sec"`
	RecoverySec         int     `json:"recovery_sec"`
}

// ProviderSyncErrorParams configures continuous provider API sync failure alerting.
type ProviderSyncErrorParams struct {
	DurationSec        int `json:"duration_sec,omitempty"`
	ContinuousErrorSec int `json:"continuous_error_sec,omitempty"`
}

// DefaultGlobalRules returns the 4 default global alert rules per spec §5.5,
// formatted in the canonical JSON shape consumed by both the engine and Web UI.
func DefaultGlobalRules() []storage.AlertRule {
	staticEnabled := true
	mustJSON := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			return "{}"
		}
		return string(b)
	}

	return []storage.AlertRule{
		{
			ServerID: nil,
			RuleType: RuleTypeOffline,
			Enabled:  true,
			ParamsJSON: mustJSON(OfflineParams{
				GraceSec:    60,
				RecoverySec: 15,
			}),
			ChannelIDsJSON: "[]",
		},
		{
			ServerID:       nil,
			RuleType:       RuleTypeTrafficQuota,
			Enabled:        true,
			ParamsJSON:     mustJSON(map[string]any{"tiers": []int{80, 90, 95}}),
			ChannelIDsJSON: "[]",
		},
		{
			ServerID: nil,
			RuleType: RuleTypeBandwidthSpike,
			Enabled:  true,
			ParamsJSON: mustJSON(BandwidthSpikeParams{
				Direction:           "auto",
				StaticEnabled:       &staticEnabled,
				StaticThresholdMbps: 50,
				BaselineEnabled:     false,
				BaselineMultiplier:  3,
				MinFloorMbps:        10,
				SustainedSec:        180,
				CooldownSec:         1800,
				RecoverySec:         120,
			}),
			ChannelIDsJSON: "[]",
		},
		{
			ServerID: nil,
			RuleType: RuleTypeProviderSyncError,
			Enabled:  true,
			ParamsJSON: mustJSON(ProviderSyncErrorParams{
				ContinuousErrorSec: 3600,
			}),
			ChannelIDsJSON: "[]",
		},
	}
}

// SeedDefaultRules inserts DefaultGlobalRules if the alert_rules table is currently empty.
func SeedDefaultRules(ctx context.Context, db *storage.DB) error {
	existing, err := db.ListAlertRules(ctx)
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		return nil
	}
	for _, r := range DefaultGlobalRules() {
		rule := r
		if _, err := db.CreateAlertRule(ctx, &rule); err != nil {
			return err
		}
	}
	return nil
}

func parseOfflineParams(raw string) OfflineParams {
	p := OfflineParams{
		GraceSec:    60,
		RecoverySec: 15,
	}
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &p)
	}
	if p.GraceSec <= 0 {
		p.GraceSec = 60
	}
	if p.RecoverySec <= 0 {
		p.RecoverySec = 15
	}
	return p
}

func parseTrafficQuotaParams(raw string) []QuotaTier {
	var p TrafficQuotaParams
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &p)
	}

	tiers := make([]QuotaTier, 0, len(p.Tiers)+len(p.Thresholds))
	if len(p.Tiers) > 0 {
		for _, t := range p.Tiers {
			if t.Percent <= 0 || math.IsNaN(t.Percent) || math.IsInf(t.Percent, 0) {
				continue
			}
			sev := strings.TrimSpace(t.Severity)
			if sev == "" {
				sev = defaultQuotaSeverity(t.Percent)
			}
			tiers = append(tiers, QuotaTier{Percent: t.Percent, Severity: sev})
		}
	} else if len(p.Thresholds) > 0 {
		for _, pct := range p.Thresholds {
			if pct <= 0 || math.IsNaN(pct) || math.IsInf(pct, 0) {
				continue
			}
			tiers = append(tiers, QuotaTier{Percent: pct, Severity: defaultQuotaSeverity(pct)})
		}
	}

	if len(tiers) == 0 {
		return []QuotaTier{
			{Percent: 80, Severity: SeverityWarning},
			{Percent: 90, Severity: SeverityCritical},
			{Percent: 95, Severity: SeverityEmergency},
		}
	}

	sort.Slice(tiers, func(i, j int) bool { return tiers[i].Percent < tiers[j].Percent })
	dedup := make([]QuotaTier, 0, len(tiers))
	for _, t := range tiers {
		if len(dedup) > 0 && dedup[len(dedup)-1].Percent == t.Percent {
			dedup[len(dedup)-1] = t
			continue
		}
		dedup = append(dedup, t)
	}
	return dedup
}

func defaultQuotaSeverity(pct float64) string {
	switch {
	case pct >= 95:
		return SeverityEmergency
	case pct >= 90:
		return SeverityCritical
	default:
		return SeverityWarning
	}
}

func parseBandwidthSpikeParams(raw string) BandwidthSpikeParams {
	p := BandwidthSpikeParams{
		Direction:           "auto",
		StaticThresholdMbps: 50,
		BaselineEnabled:     false,
		BaselineMultiplier:  3,
		SustainedSec:        180,
		CooldownSec:         1800,
		RecoverySec:         120,
	}
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &p)
	}
	if p.StaticEnabled == nil {
		defaultOn := true
		p.StaticEnabled = &defaultOn
	}
	p.Direction = strings.ToLower(strings.TrimSpace(p.Direction))
	if p.Direction == "" {
		p.Direction = "auto"
	}
	if p.StaticThresholdMbps <= 0 {
		p.StaticThresholdMbps = 50
	}
	if p.BaselineMultiplier <= 0 {
		p.BaselineMultiplier = 3
	}
	// Accept both baseline_min_mbps and frontend min_floor_mbps before defaulting to 10 Mbps.
	switch {
	case p.BaselineMinMbps > 0 && p.MinFloorMbps <= 0:
		p.MinFloorMbps = p.BaselineMinMbps
	case p.MinFloorMbps > 0 && p.BaselineMinMbps <= 0:
		p.BaselineMinMbps = p.MinFloorMbps
	case p.BaselineMinMbps <= 0 && p.MinFloorMbps <= 0:
		p.BaselineMinMbps = 10
		p.MinFloorMbps = 10
	}
	if p.SustainedSec <= 0 {
		p.SustainedSec = 180
	}
	if p.CooldownSec <= 0 {
		p.CooldownSec = 1800
	}
	if p.RecoverySec <= 0 {
		p.RecoverySec = 120
	}
	return p
}

func parseProviderSyncErrorParams(raw string) ProviderSyncErrorParams {
	var p ProviderSyncErrorParams
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &p)
	}
	// Accept both duration_sec and frontend continuous_error_sec before defaulting to 3600s.
	switch {
	case p.DurationSec > 0 && p.ContinuousErrorSec <= 0:
		p.ContinuousErrorSec = p.DurationSec
	case p.ContinuousErrorSec > 0 && p.DurationSec <= 0:
		p.DurationSec = p.ContinuousErrorSec
	case p.DurationSec <= 0 && p.ContinuousErrorSec <= 0:
		p.DurationSec = 3600
		p.ContinuousErrorSec = 3600
	}
	return p
}

// resolveRulesForServer resolves effective alert rules for serverID.
// Any server-specific rule supersedes the global default of the same rule_type,
// even when the server-specific rule has Enabled == false.
func resolveRulesForServer(allRules []storage.AlertRule, serverID int64) map[string]storage.AlertRule {
	resolved := make(map[string]storage.AlertRule, 4)
	for _, r := range allRules {
		if r.ServerID == nil {
			resolved[r.RuleType] = r
		}
	}
	for _, r := range allRules {
		if r.ServerID != nil && *r.ServerID == serverID {
			resolved[r.RuleType] = r
		}
	}
	return resolved
}

func parseChannelIDs(raw string) []int64 {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" {
		return nil
	}
	var ids []int64
	if err := json.Unmarshal([]byte(trimmed), &ids); err != nil {
		return nil
	}
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func resolveBandwidthDirection(configured string, bindings []storage.ProviderBinding) string {
	switch strings.ToLower(strings.TrimSpace(configured)) {
	case "total", "outbound", "inbound":
		return strings.ToLower(strings.TrimSpace(configured))
	}
	for _, b := range bindings {
		if b.ResourceType == "tc_lighthouse" || b.ResourceType == "tc_cvm" {
			return "outbound"
		}
	}
	return "total"
}

func rateMbps(rxBps, txBps int64, direction string) float64 {
	switch direction {
	case "outbound":
		return float64(txBps) / 1_000_000.0
	case "inbound":
		return float64(rxBps) / 1_000_000.0
	default:
		return float64(rxBps+txBps) / 1_000_000.0
	}
}

func rateMbpsFloat(rxBps, txBps float64, direction string) float64 {
	switch direction {
	case "outbound":
		return txBps / 1_000_000.0
	case "inbound":
		return rxBps / 1_000_000.0
	default:
		return (rxBps + txBps) / 1_000_000.0
	}
}

func computeMedian(values []float64) (float64, bool) {
	if len(values) == 0 {
		return 0, false
	}
	cp := make([]float64, len(values))
	copy(cp, values)
	sort.Float64s(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[mid], true
	}
	return (cp[mid-1] + cp[mid]) / 2.0, true
}

func formatTierKey(pct float64) string {
	return strconv.FormatFloat(pct, 'f', -1, 64)
}

func formatBytes(b int64) string {
	const (
		kb = 1024.0
		mb = kb * 1024
		gb = mb * 1024
		tb = gb * 1024
	)
	v := float64(b)
	switch {
	case math.Abs(v) >= tb:
		return fmt.Sprintf("%.2f TB", v/tb)
	case math.Abs(v) >= gb:
		return fmt.Sprintf("%.2f GB", v/gb)
	case math.Abs(v) >= mb:
		return fmt.Sprintf("%.2f MB", v/mb)
	case math.Abs(v) >= kb:
		return fmt.Sprintf("%.2f KB", v/kb)
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func formatDurationSec(sec int64) string {
	if sec < 0 {
		sec = 0
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	switch {
	case h > 0 && m > 0:
		return fmt.Sprintf("%d 小时 %d 分钟", h, m)
	case h > 0:
		return fmt.Sprintf("%d 小时", h)
	case m > 0 && s > 0:
		return fmt.Sprintf("%d 分钟 %d 秒", m, s)
	case m > 0:
		return fmt.Sprintf("%d 分钟", m)
	default:
		return fmt.Sprintf("%d 秒", s)
	}
}
