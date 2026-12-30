package storage

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

func (d *DB) InsertAgentMetric(ctx context.Context, m *AgentMetric) error {
	_, err := d.sql.ExecContext(ctx,
		`INSERT INTO agent_metrics_raw (server_id, ts, cpu_pct, mem_used_bytes, mem_total_bytes, disk_used_bytes, disk_total_bytes, load1, rx_bps, tx_bps, uptime_sec)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ServerID, m.TS, m.CPUPct, m.MemUsedBytes, m.MemTotalBytes,
		m.DiskUsedBytes, m.DiskTotalBytes, m.Load1, m.RxBps, m.TxBps, m.UptimeSec,
	)
	return err
}

func (d *DB) ListAgentMetricsRaw(ctx context.Context, serverID, fromTS, toTS int64) ([]AgentMetric, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT server_id, ts, cpu_pct, mem_used_bytes, mem_total_bytes, disk_used_bytes, disk_total_bytes, load1, rx_bps, tx_bps, uptime_sec
		 FROM agent_metrics_raw
		 WHERE server_id = ? AND ts >= ? AND ts <= ?
		 ORDER BY ts ASC`,
		serverID, fromTS, toTS,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []AgentMetric{}
	for rows.Next() {
		var m AgentMetric
		if err := rows.Scan(
			&m.ServerID, &m.TS, &m.CPUPct, &m.MemUsedBytes, &m.MemTotalBytes,
			&m.DiskUsedBytes, &m.DiskTotalBytes, &m.Load1, &m.RxBps, &m.TxBps, &m.UptimeSec,
		); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (d *DB) GetLatestAgentMetric(ctx context.Context, serverID int64) (*AgentMetric, error) {
	var m AgentMetric
	err := d.sql.QueryRowContext(ctx,
		`SELECT server_id, ts, cpu_pct, mem_used_bytes, mem_total_bytes, disk_used_bytes, disk_total_bytes, load1, rx_bps, tx_bps, uptime_sec
		 FROM agent_metrics_raw
		 WHERE server_id = ?
		 ORDER BY ts DESC, rowid DESC
		 LIMIT 1`,
		serverID,
	).Scan(
		&m.ServerID, &m.TS, &m.CPUPct, &m.MemUsedBytes, &m.MemTotalBytes,
		&m.DiskUsedBytes, &m.DiskTotalBytes, &m.Load1, &m.RxBps, &m.TxBps, &m.UptimeSec,
	)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (d *DB) UpsertAgentRollup(ctx context.Context, r *AgentRollup) error {
	_, err := d.sql.ExecContext(ctx,
		`INSERT INTO agent_metrics_rollup (server_id, granularity, ts, cpu_avg, cpu_max, mem_pct_avg, disk_pct_avg, rx_bps_avg, rx_bps_max, tx_bps_avg, tx_bps_max)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(server_id, granularity, ts) DO UPDATE SET
		     cpu_avg = excluded.cpu_avg,
		     cpu_max = excluded.cpu_max,
		     mem_pct_avg = excluded.mem_pct_avg,
		     disk_pct_avg = excluded.disk_pct_avg,
		     rx_bps_avg = excluded.rx_bps_avg,
		     rx_bps_max = excluded.rx_bps_max,
		     tx_bps_avg = excluded.tx_bps_avg,
		     tx_bps_max = excluded.tx_bps_max`,
		r.ServerID, r.Granularity, r.TS, r.CPUAvg, r.CPUMax,
		r.MemPctAvg, r.DiskPctAvg, r.RxBpsAvg, r.RxBpsMax, r.TxBpsAvg, r.TxBpsMax,
	)
	return err
}

func (d *DB) ListAgentMetricsRollup(ctx context.Context, serverID int64, granularity string, fromTS, toTS int64) ([]AgentRollup, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT server_id, granularity, ts, cpu_avg, cpu_max, mem_pct_avg, disk_pct_avg, rx_bps_avg, rx_bps_max, tx_bps_avg, tx_bps_max
		 FROM agent_metrics_rollup
		 WHERE server_id = ? AND granularity = ? AND ts >= ? AND ts <= ?
		 ORDER BY ts ASC`,
		serverID, granularity, fromTS, toTS,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []AgentRollup{}
	for rows.Next() {
		var r AgentRollup
		if err := rows.Scan(
			&r.ServerID, &r.Granularity, &r.TS, &r.CPUAvg, &r.CPUMax,
			&r.MemPctAvg, &r.DiskPctAvg, &r.RxBpsAvg, &r.RxBpsMax, &r.TxBpsAvg, &r.TxBpsMax,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (d *DB) InsertTrafficSnapshot(ctx context.Context, s *TrafficSnapshot) error {
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO provider_traffic_snapshots (server_id, binding_id, ts, total_bytes, used_bytes, free_bytes, used_pct, billing_direction, cycle_start_at, cycle_end_at, cycle_key)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.ServerID, s.BindingID, s.TS, s.TotalBytes, s.UsedBytes, s.FreeBytes,
		s.UsedPct, s.BillingDirection, int64PtrToNull(s.CycleStartAt), int64PtrToNull(s.CycleEndAt), s.CycleKey,
	)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err == nil {
		s.ID = id
	}
	return nil
}

func scanTrafficSnapshot(scanner interface{ Scan(dest ...any) error }) (*TrafficSnapshot, error) {
	var (
		s          TrafficSnapshot
		cycleStart sql.NullInt64
		cycleEnd   sql.NullInt64
	)
	err := scanner.Scan(
		&s.ID, &s.ServerID, &s.BindingID, &s.TS, &s.TotalBytes, &s.UsedBytes, &s.FreeBytes,
		&s.UsedPct, &s.BillingDirection, &cycleStart, &cycleEnd, &s.CycleKey,
	)
	if err != nil {
		return nil, err
	}
	s.CycleStartAt = nullInt64Ptr(cycleStart)
	s.CycleEndAt = nullInt64Ptr(cycleEnd)
	return &s, nil
}

func (d *DB) GetLatestTrafficSnapshot(ctx context.Context, serverID int64) (*TrafficSnapshot, error) {
	row := d.sql.QueryRowContext(ctx,
		`SELECT id, server_id, binding_id, ts, total_bytes, used_bytes, free_bytes, used_pct, billing_direction, cycle_start_at, cycle_end_at, cycle_key
		 FROM provider_traffic_snapshots
		 WHERE server_id = ?
		 ORDER BY ts DESC, id DESC
		 LIMIT 1`,
		serverID,
	)
	return scanTrafficSnapshot(row)
}

func (d *DB) ListTrafficSnapshots(ctx context.Context, serverID, fromTS, toTS int64) ([]TrafficSnapshot, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT id, server_id, binding_id, ts, total_bytes, used_bytes, free_bytes, used_pct, billing_direction, cycle_start_at, cycle_end_at, cycle_key
		 FROM provider_traffic_snapshots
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
		s, err := scanTrafficSnapshot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (d *DB) UpsertBandwidthPoints(ctx context.Context, points []BandwidthPoint) error {
	if len(points) == 0 {
		return nil
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO provider_bandwidth_points (server_id, binding_id, ts, rx_bps, tx_bps, source)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(server_id, binding_id, ts, source) DO UPDATE SET
		     rx_bps = excluded.rx_bps,
		     tx_bps = excluded.tx_bps`,
	)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer stmt.Close()

	for _, p := range points {
		if _, err := stmt.ExecContext(ctx, p.ServerID, p.BindingID, p.TS, p.RxBps, p.TxBps, p.Source); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) ListBandwidthPoints(ctx context.Context, serverID, fromTS, toTS int64) ([]BandwidthPoint, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT server_id, binding_id, ts, rx_bps, tx_bps, source
		 FROM provider_bandwidth_points
		 WHERE server_id = ? AND ts >= ? AND ts <= ?
		 ORDER BY ts ASC`,
		serverID, fromTS, toTS,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []BandwidthPoint{}
	for rows.Next() {
		var p BandwidthPoint
		if err := rows.Scan(&p.ServerID, &p.BindingID, &p.TS, &p.RxBps, &p.TxBps, &p.Source); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// RunRollupAndRetention prunes expired raw metrics, rolls surviving raw metrics into 1m/5m/1h
// buckets, and enforces retention windows: raw=48h, 1m=7d, 5m=30d, 1h=365d, traffic snapshots=365d.
func (d *DB) RunRollupAndRetention(ctx context.Context, now time.Time) error {
	nowUTC := now.UTC()
	cutoff48h := nowUTC.Add(-48 * time.Hour).Unix()
	cutoff7d := nowUTC.Add(-7 * 24 * time.Hour).Unix()
	cutoff30d := nowUTC.Add(-30 * 24 * time.Hour).Unix()
	cutoff365d := nowUTC.Add(-365 * 24 * time.Hour).Unix()

	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM agent_metrics_raw WHERE ts < ?`, cutoff48h); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("storage: prune raw metrics: %w", err)
	}

	buckets := []struct {
		granularity string
		seconds     int64
	}{
		{"1m", 60},
		{"5m", 300},
		{"1h", 3600},
	}
	for _, b := range buckets {
		// Guard against shrinking an existing bucket that straddles cutoff48h after earlier raw rows aged out.
		minOverwriteBucket := ((cutoff48h + b.seconds - 1) / b.seconds) * b.seconds
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO agent_metrics_rollup (
				server_id, granularity, ts,
				cpu_avg, cpu_max,
				mem_pct_avg, disk_pct_avg,
				rx_bps_avg, rx_bps_max,
				tx_bps_avg, tx_bps_max
			)
			SELECT
				server_id,
				?,
				(ts / ?) * ? AS bucket_ts,
				AVG(cpu_pct),
				MAX(cpu_pct),
				AVG(CASE WHEN mem_total_bytes > 0 THEN (mem_used_bytes * 100.0) / mem_total_bytes ELSE 0.0 END),
				AVG(CASE WHEN disk_total_bytes > 0 THEN (disk_used_bytes * 100.0) / disk_total_bytes ELSE 0.0 END),
				AVG(rx_bps),
				MAX(rx_bps),
				AVG(tx_bps),
				MAX(tx_bps)
			FROM agent_metrics_raw
			GROUP BY server_id, bucket_ts
			ON CONFLICT(server_id, granularity, ts) DO UPDATE SET
				cpu_avg = excluded.cpu_avg,
				cpu_max = excluded.cpu_max,
				mem_pct_avg = excluded.mem_pct_avg,
				disk_pct_avg = excluded.disk_pct_avg,
				rx_bps_avg = excluded.rx_bps_avg,
				rx_bps_max = excluded.rx_bps_max,
				tx_bps_avg = excluded.tx_bps_avg,
				tx_bps_max = excluded.tx_bps_max
			WHERE excluded.ts >= ?`,
			b.granularity, b.seconds, b.seconds, minOverwriteBucket,
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("storage: rollup %s: %w", b.granularity, err)
		}
	}

	pruneStmts := []struct {
		query string
		args  []any
	}{
		{`DELETE FROM agent_metrics_rollup WHERE granularity = '1m' AND ts < ?`, []any{cutoff7d}},
		{`DELETE FROM agent_metrics_rollup WHERE granularity = '5m' AND ts < ?`, []any{cutoff30d}},
		{`DELETE FROM agent_metrics_rollup WHERE granularity = '1h' AND ts < ?`, []any{cutoff365d}},
		{`DELETE FROM provider_traffic_snapshots WHERE ts < ?`, []any{cutoff365d}},
		{`DELETE FROM agent_traffic_snapshots WHERE ts < ?`, []any{cutoff365d}},
		{`DELETE FROM provider_bandwidth_points WHERE ts < ?`, []any{cutoff365d}},
	}
	for _, p := range pruneStmts {
		if _, err := tx.ExecContext(ctx, p.query, p.args...); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("storage: prune retention: %w", err)
		}
	}

	return tx.Commit()
}
