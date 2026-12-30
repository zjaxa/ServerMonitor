package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	localQuotaMaxSampleDeltaSec = int64(60)
	localQuotaSnapshotEverySec  = int64(300)
)

// NormalizeLocalBillingDirection normalizes a local NIC quota billing direction.
func NormalizeLocalBillingDirection(dir string) string {
	switch strings.ToLower(strings.TrimSpace(dir)) {
	case "outbound", "tx", "local_outbound":
		return "outbound"
	case "inbound", "rx", "local_inbound":
		return "inbound"
	default:
		return "both"
	}
}

// ComputeMonthlyCycle returns the UTC monthly billing cycle (cycleKey, startUnix, endUnix)
// containing now, anchored at resetDay (1..31, clamped to the last day of shorter months).
func ComputeMonthlyCycle(now time.Time, resetDay int) (string, int64, int64) {
	if resetDay < 1 {
		resetDay = 1
	}
	if resetDay > 31 {
		resetDay = 31
	}

	u := now.UTC()
	year, month := u.Year(), u.Month()
	thisMonthAnchor := clampMonthDay(year, month, resetDay)

	var start, end time.Time
	if !u.Before(thisMonthAnchor) {
		start = thisMonthAnchor
		nextY, nextM := addMonth(year, month, 1)
		end = clampMonthDay(nextY, nextM, resetDay)
	} else {
		prevY, prevM := addMonth(year, month, -1)
		start = clampMonthDay(prevY, prevM, resetDay)
		end = thisMonthAnchor
	}

	cycleKey := fmt.Sprintf("local-%s", start.Format("2006-01-02"))
	return cycleKey, start.Unix(), end.Unix()
}

func addMonth(year int, month time.Month, delta int) (int, time.Month) {
	total := year*12 + int(month-1) + delta
	newYear := total / 12
	newMonth := total%12 + 1
	if newMonth <= 0 {
		newYear--
		newMonth += 12
	}
	return newYear, time.Month(newMonth)
}

func clampMonthDay(year int, month time.Month, day int) time.Time {
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if day > lastDay {
		day = lastDay
	}
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

// GetLocalTrafficQuota returns the local NIC monthly quota configuration for serverID.
func (d *DB) GetLocalTrafficQuota(ctx context.Context, serverID int64) (*ServerTrafficQuota, error) {
	var (
		q       ServerTrafficQuota
		enabled int
	)
	err := d.sql.QueryRowContext(ctx,
		`SELECT server_id, enabled, monthly_limit_bytes, billing_direction, reset_day,
		        baseline_used_bytes, baseline_cycle_key, cycle_key, cycle_start_at, cycle_end_at,
		        accumulated_bytes, last_sample_ts, last_snapshot_ts, updated_at
		 FROM server_traffic_quotas
		 WHERE server_id = ?`,
		serverID,
	).Scan(
		&q.ServerID, &enabled, &q.MonthlyLimitBytes, &q.BillingDirection, &q.ResetDay,
		&q.BaselineUsedBytes, &q.BaselineCycleKey, &q.CycleKey, &q.CycleStartAt, &q.CycleEndAt,
		&q.AccumulatedBytes, &q.LastSampleTS, &q.LastSnapshotTS, &q.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	q.Enabled = enabled != 0
	return &q, nil
}

// UpsertLocalTrafficQuota saves or updates local NIC monthly quota settings for a server.
// When resetAccumulated is true (e.g., user explicitly updated the starting baseline used amount),
// accumulated_bytes resets to 0 for the current cycle and baseline applies from now forward.
func (d *DB) UpsertLocalTrafficQuota(
	ctx context.Context,
	cfg *ServerTrafficQuota,
	resetAccumulated bool,
	now time.Time,
) (*ServerTrafficQuota, error) {
	if cfg == nil || cfg.ServerID <= 0 {
		return nil, errors.New("storage: valid server_id is required")
	}
	nowUTC := now.UTC()
	nowUnix := nowUTC.Unix()

	dir := NormalizeLocalBillingDirection(cfg.BillingDirection)
	resetDay := cfg.ResetDay
	if resetDay < 1 {
		resetDay = 1
	}
	if resetDay > 31 {
		resetDay = 31
	}
	limitBytes := cfg.MonthlyLimitBytes
	if limitBytes < 0 {
		limitBytes = 0
	}
	baselineBytes := cfg.BaselineUsedBytes
	if baselineBytes < 0 {
		baselineBytes = 0
	}

	cycleKey, cycleStart, cycleEnd := ComputeMonthlyCycle(nowUTC, resetDay)

	existing, err := d.GetLocalTrafficQuota(ctx, cfg.ServerID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	accum := int64(0)
	lastSampleTS := nowUnix
	if existing != nil && !resetAccumulated && existing.CycleKey == cycleKey {
		accum = existing.AccumulatedBytes
		if existing.LastSampleTS > 0 {
			lastSampleTS = existing.LastSampleTS
		}
	}

	next := &ServerTrafficQuota{
		ServerID:          cfg.ServerID,
		Enabled:           cfg.Enabled,
		MonthlyLimitBytes: limitBytes,
		BillingDirection:  dir,
		ResetDay:          resetDay,
		BaselineUsedBytes: baselineBytes,
		BaselineCycleKey:  cycleKey,
		CycleKey:          cycleKey,
		CycleStartAt:      cycleStart,
		CycleEndAt:        cycleEnd,
		AccumulatedBytes:  accum,
		LastSampleTS:      lastSampleTS,
		LastSnapshotTS:    0,
		UpdatedAt:         nowUnix,
	}

	if next.Enabled && next.MonthlyLimitBytes > 0 {
		next.LastSnapshotTS = nowUnix
	}

	_, err = d.sql.ExecContext(ctx,
		`INSERT INTO server_traffic_quotas (
			server_id, enabled, monthly_limit_bytes, billing_direction, reset_day,
			baseline_used_bytes, baseline_cycle_key, cycle_key, cycle_start_at, cycle_end_at,
			accumulated_bytes, last_sample_ts, last_snapshot_ts, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(server_id) DO UPDATE SET
			enabled = excluded.enabled,
			monthly_limit_bytes = excluded.monthly_limit_bytes,
			billing_direction = excluded.billing_direction,
			reset_day = excluded.reset_day,
			baseline_used_bytes = excluded.baseline_used_bytes,
			baseline_cycle_key = excluded.baseline_cycle_key,
			cycle_key = excluded.cycle_key,
			cycle_start_at = excluded.cycle_start_at,
			cycle_end_at = excluded.cycle_end_at,
			accumulated_bytes = excluded.accumulated_bytes,
			last_sample_ts = excluded.last_sample_ts,
			last_snapshot_ts = excluded.last_snapshot_ts,
			updated_at = excluded.updated_at`,
		next.ServerID, boolToInt(next.Enabled), next.MonthlyLimitBytes, next.BillingDirection, next.ResetDay,
		next.BaselineUsedBytes, next.BaselineCycleKey, next.CycleKey, next.CycleStartAt, next.CycleEndAt,
		next.AccumulatedBytes, next.LastSampleTS, next.LastSnapshotTS, next.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	if next.Enabled && next.MonthlyLimitBytes > 0 {
		snap := buildLocalTrafficSnapshot(next, nowUnix)
		if err := d.insertAgentTrafficSnapshot(ctx, snap); err != nil {
			return nil, err
		}
	}

	return next, nil
}

// RecordAgentTrafficSample integrates a newly ingested Agent NIC rate sample into
// server_traffic_quotas (when enabled) and records periodic snapshots in agent_traffic_snapshots.
func (d *DB) RecordAgentTrafficSample(ctx context.Context, serverID, sampleTS, rxBps, txBps int64) error {
	q, err := d.GetLocalTrafficQuota(ctx, serverID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if !q.Enabled || q.MonthlyLimitBytes <= 0 {
		return nil
	}
	if sampleTS <= 0 {
		sampleTS = time.Now().UTC().Unix()
	}

	// Ignore out-of-order or duplicate timestamps.
	if q.LastSampleTS > 0 && sampleTS <= q.LastSampleTS {
		return nil
	}

	cycleKey, cycleStart, cycleEnd := ComputeMonthlyCycle(time.Unix(sampleTS, 0).UTC(), q.ResetDay)
	rolledOver := false
	if q.CycleKey != cycleKey {
		rolledOver = true
		q.CycleKey = cycleKey
		q.CycleStartAt = cycleStart
		q.CycleEndAt = cycleEnd
		q.AccumulatedBytes = 0
		if q.BaselineCycleKey != cycleKey {
			q.BaselineUsedBytes = 0
		}
		q.LastSnapshotTS = 0
	}

	if q.LastSampleTS > 0 && !rolledOver {
		dt := sampleTS - q.LastSampleTS
		if dt > localQuotaMaxSampleDeltaSec {
			dt = localQuotaMaxSampleDeltaSec
		}
		if dt > 0 {
			rateBps := selectRateBps(q.BillingDirection, rxBps, txBps)
			if rateBps > 0 {
				deltaBytes := int64(math.Round(float64(rateBps) * float64(dt) / 8.0))
				if deltaBytes > 0 {
					q.AccumulatedBytes += deltaBytes
				}
			}
		}
	}

	q.LastSampleTS = sampleTS
	q.UpdatedAt = sampleTS

	writeSnapshot := rolledOver || q.LastSnapshotTS == 0 || (sampleTS-q.LastSnapshotTS) >= localQuotaSnapshotEverySec
	if writeSnapshot {
		q.LastSnapshotTS = sampleTS
	}

	_, err = d.sql.ExecContext(ctx,
		`UPDATE server_traffic_quotas
		 SET baseline_used_bytes = ?,
		     cycle_key = ?,
		     cycle_start_at = ?,
		     cycle_end_at = ?,
		     accumulated_bytes = ?,
		     last_sample_ts = ?,
		     last_snapshot_ts = ?,
		     updated_at = ?
		 WHERE server_id = ?`,
		q.BaselineUsedBytes, q.CycleKey, q.CycleStartAt, q.CycleEndAt,
		q.AccumulatedBytes, q.LastSampleTS, q.LastSnapshotTS, q.UpdatedAt, q.ServerID,
	)
	if err != nil {
		return err
	}

	if writeSnapshot {
		snap := buildLocalTrafficSnapshot(q, sampleTS)
		if err := d.insertAgentTrafficSnapshot(ctx, snap); err != nil {
			return err
		}
	}
	return nil
}

// GetEffectiveLatestTrafficSnapshot returns the latest official provider traffic snapshot when present;
// otherwise, if local NIC monthly traffic quota is enabled for the server, returns the current live local snapshot.
func (d *DB) GetEffectiveLatestTrafficSnapshot(ctx context.Context, serverID int64) (*TrafficSnapshot, error) {
	official, err := d.GetLatestTrafficSnapshot(ctx, serverID)
	if err == nil {
		return official, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	q, err := d.GetLocalTrafficQuota(ctx, serverID)
	if err != nil {
		return nil, err
	}
	if !q.Enabled || q.MonthlyLimitBytes <= 0 {
		return nil, sql.ErrNoRows
	}

	nowUnix := time.Now().UTC().Unix()
	evalUnix := nowUnix
	if q.LastSampleTS > evalUnix {
		evalUnix = q.LastSampleTS
	}
	cycleKey, cycleStart, cycleEnd := ComputeMonthlyCycle(time.Unix(evalUnix, 0).UTC(), q.ResetDay)
	if q.CycleKey != cycleKey {
		qCopy := *q
		qCopy.CycleKey = cycleKey
		qCopy.CycleStartAt = cycleStart
		qCopy.CycleEndAt = cycleEnd
		qCopy.AccumulatedBytes = 0
		if qCopy.BaselineCycleKey != cycleKey {
			qCopy.BaselineUsedBytes = 0
		}
		return buildLocalTrafficSnapshot(&qCopy, evalUnix), nil
	}

	ts := q.LastSampleTS
	if ts <= 0 {
		ts = q.UpdatedAt
	}
	if ts <= 0 {
		ts = evalUnix
	}
	return buildLocalTrafficSnapshot(q, ts), nil
}

// GetEffectiveLatestTrafficSnapshotAt returns the latest effective traffic snapshot at or before nowUnix.
// Official provider_traffic_snapshots always take precedence whenever any official snapshot exists.
func (d *DB) GetEffectiveLatestTrafficSnapshotAt(ctx context.Context, serverID, nowUnix int64) (*TrafficSnapshot, error) {
	official, err := d.GetLatestTrafficSnapshot(ctx, serverID)
	if err == nil {
		if official.TS <= nowUnix {
			return official, nil
		}
		snaps, listErr := d.ListTrafficSnapshots(ctx, serverID, 0, nowUnix)
		if listErr != nil {
			return nil, listErr
		}
		if len(snaps) > 0 {
			s := snaps[len(snaps)-1]
			return &s, nil
		}
		// Official snapshots exist (only newer than nowUnix); do not fall back to local.
		return nil, sql.ErrNoRows
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	q, err := d.GetLocalTrafficQuota(ctx, serverID)
	if err != nil {
		return nil, err
	}
	if !q.Enabled || q.MonthlyLimitBytes <= 0 {
		return nil, sql.ErrNoRows
	}

	// If querying historical time before live state, check stored agent_traffic_snapshots first.
	if q.LastSampleTS > nowUnix {
		snaps, listErr := d.ListAgentTrafficSnapshots(ctx, serverID, 0, nowUnix)
		if listErr != nil {
			return nil, listErr
		}
		if len(snaps) > 0 {
			s := snaps[len(snaps)-1]
			return &s, nil
		}
		return nil, sql.ErrNoRows
	}

	// Ensure rollover is reflected even if no new sample has arrived since midnight rollover.
	evalTime := time.Unix(nowUnix, 0).UTC()
	cycleKey, cycleStart, cycleEnd := ComputeMonthlyCycle(evalTime, q.ResetDay)
	if q.CycleKey != cycleKey {
		qCopy := *q
		qCopy.CycleKey = cycleKey
		qCopy.CycleStartAt = cycleStart
		qCopy.CycleEndAt = cycleEnd
		qCopy.AccumulatedBytes = 0
		if qCopy.BaselineCycleKey != cycleKey {
			qCopy.BaselineUsedBytes = 0
		}
		return buildLocalTrafficSnapshot(&qCopy, nowUnix), nil
	}

	ts := q.LastSampleTS
	if ts <= 0 {
		ts = q.UpdatedAt
	}
	if ts <= 0 {
		ts = nowUnix
	}
	return buildLocalTrafficSnapshot(q, ts), nil
}

// ListEffectiveTrafficSnapshots returns official provider_traffic_snapshots if the server has any
// official snapshots; otherwise returns agent_traffic_snapshots when local NIC quota is enabled.
func (d *DB) ListEffectiveTrafficSnapshots(ctx context.Context, serverID, fromTS, toTS int64) ([]TrafficSnapshot, error) {
	_, err := d.GetLatestTrafficSnapshot(ctx, serverID)
	if err == nil {
		return d.ListTrafficSnapshots(ctx, serverID, fromTS, toTS)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	q, err := d.GetLocalTrafficQuota(ctx, serverID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return []TrafficSnapshot{}, nil
		}
		return nil, err
	}
	if !q.Enabled || q.MonthlyLimitBytes <= 0 {
		return []TrafficSnapshot{}, nil
	}

	snaps, err := d.ListAgentTrafficSnapshots(ctx, serverID, fromTS, toTS)
	if err != nil {
		return nil, err
	}
	// Always append the live reading if within [fromTS, toTS] and newer than the last persisted snapshot.
	nowTS := q.LastSampleTS
	if nowTS <= 0 {
		nowTS = q.UpdatedAt
	}
	if nowTS >= fromTS && nowTS <= toTS {
		if len(snaps) == 0 || snaps[len(snaps)-1].TS < nowTS {
			snaps = append(snaps, *buildLocalTrafficSnapshot(q, nowTS))
		}
	}
	return snaps, nil
}

// ListAgentTrafficSnapshots returns stored local NIC quota snapshots within [fromTS, toTS].
func (d *DB) ListAgentTrafficSnapshots(ctx context.Context, serverID, fromTS, toTS int64) ([]TrafficSnapshot, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT id, server_id, ts, total_bytes, used_bytes, free_bytes, used_pct, billing_direction, cycle_start_at, cycle_end_at, cycle_key
		 FROM agent_traffic_snapshots
		 WHERE server_id = ? AND ts >= ? AND ts <= ?
		 ORDER BY ts ASC, id ASC`,
		serverID, fromTS, toTS,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []TrafficSnapshot{}
	for rows.Next() {
		var (
			s          TrafficSnapshot
			cycleStart sql.NullInt64
			cycleEnd   sql.NullInt64
		)
		if err := rows.Scan(
			&s.ID, &s.ServerID, &s.TS, &s.TotalBytes, &s.UsedBytes, &s.FreeBytes,
			&s.UsedPct, &s.BillingDirection, &cycleStart, &cycleEnd, &s.CycleKey,
		); err != nil {
			return nil, err
		}
		s.CycleStartAt = nullInt64Ptr(cycleStart)
		s.CycleEndAt = nullInt64Ptr(cycleEnd)
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (d *DB) insertAgentTrafficSnapshot(ctx context.Context, s *TrafficSnapshot) error {
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO agent_traffic_snapshots (server_id, ts, total_bytes, used_bytes, free_bytes, used_pct, billing_direction, cycle_start_at, cycle_end_at, cycle_key)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.ServerID, s.TS, s.TotalBytes, s.UsedBytes, s.FreeBytes,
		s.UsedPct, s.BillingDirection, int64PtrToNull(s.CycleStartAt), int64PtrToNull(s.CycleEndAt), s.CycleKey,
	)
	if err != nil {
		return err
	}
	if id, err := res.LastInsertId(); err == nil {
		s.ID = id
	}
	return nil
}

func selectRateBps(dir string, rxBps, txBps int64) int64 {
	if rxBps < 0 {
		rxBps = 0
	}
	if txBps < 0 {
		txBps = 0
	}
	switch NormalizeLocalBillingDirection(dir) {
	case "outbound":
		return txBps
	case "inbound":
		return rxBps
	default:
		return rxBps + txBps
	}
}

func buildLocalTrafficSnapshot(q *ServerTrafficQuota, ts int64) *TrafficSnapshot {
	used := q.AccumulatedBytes
	if q.BaselineCycleKey == q.CycleKey && q.BaselineUsedBytes > 0 {
		used += q.BaselineUsedBytes
	}
	if used < 0 {
		used = 0
	}
	total := q.MonthlyLimitBytes
	free := total - used
	if free < 0 {
		free = 0
	}
	var pct float64
	if total > 0 {
		pct = float64(used) / float64(total) * 100.0
	}
	var startPtr, endPtr *int64
	if q.CycleStartAt > 0 {
		v := q.CycleStartAt
		startPtr = &v
	}
	if q.CycleEndAt > 0 {
		v := q.CycleEndAt
		endPtr = &v
	}
	return &TrafficSnapshot{
		ServerID:         q.ServerID,
		BindingID:        0,
		TS:               ts,
		TotalBytes:       total,
		UsedBytes:        used,
		FreeBytes:        free,
		UsedPct:          pct,
		BillingDirection: "local_" + NormalizeLocalBillingDirection(q.BillingDirection),
		CycleStartAt:     startPtr,
		CycleEndAt:       endPtr,
		CycleKey:         q.CycleKey,
	}
}
