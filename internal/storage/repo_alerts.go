package storage

import (
	"context"
	"database/sql"
	"time"
)

func (d *DB) CreateAlertRule(ctx context.Context, r *AlertRule) (int64, error) {
	now := time.Now().UTC().Unix()
	params := r.ParamsJSON
	if params == "" {
		params = "{}"
	}
	channels := r.ChannelIDsJSON
	if channels == "" {
		channels = "[]"
	}
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO alert_rules (server_id, rule_type, enabled, params_json, channel_ids_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		int64PtrToNull(r.ServerID), r.RuleType, boolToInt(r.Enabled), params, channels, now, now,
	)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	r.ID = id
	r.ParamsJSON = params
	r.ChannelIDsJSON = channels
	r.CreatedAt = now
	r.UpdatedAt = now
	return id, nil
}

func (d *DB) UpdateAlertRule(ctx context.Context, r *AlertRule) error {
	now := time.Now().UTC().Unix()
	params := r.ParamsJSON
	if params == "" {
		params = "{}"
	}
	channels := r.ChannelIDsJSON
	if channels == "" {
		channels = "[]"
	}
	res, err := d.sql.ExecContext(ctx,
		`UPDATE alert_rules
		 SET server_id = ?, rule_type = ?, enabled = ?, params_json = ?, channel_ids_json = ?, updated_at = ?
		 WHERE id = ?`,
		int64PtrToNull(r.ServerID), r.RuleType, boolToInt(r.Enabled), params, channels, now, r.ID,
	)
	if err != nil {
		return err
	}
	return ensureRowsAffected(res)
}

func (d *DB) DeleteAlertRule(ctx context.Context, id int64) error {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM alert_rules WHERE id = ?`, id)
	if err != nil {
		return err
	}
	return ensureRowsAffected(res)
}

func (d *DB) ListAlertRules(ctx context.Context) ([]AlertRule, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT id, server_id, rule_type, enabled, params_json, channel_ids_json, created_at, updated_at
		 FROM alert_rules
		 ORDER BY id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []AlertRule{}
	for rows.Next() {
		var (
			r       AlertRule
			srvID   sql.NullInt64
			enabled int
		)
		if err := rows.Scan(&r.ID, &srvID, &r.RuleType, &enabled, &r.ParamsJSON, &r.ChannelIDsJSON, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.ServerID = nullInt64Ptr(srvID)
		r.Enabled = enabled != 0
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func scanAlertState(scanner interface{ Scan(dest ...any) error }) (*AlertState, error) {
	var (
		st           AlertState
		pendingSince sql.NullInt64
		firedAt      sql.NullInt64
		lastNotified sql.NullInt64
		resolvedAt   sql.NullInt64
	)
	err := scanner.Scan(
		&st.RuleID, &st.ServerID, &st.SubKey, &st.State,
		&pendingSince, &firedAt, &lastNotified, &resolvedAt,
	)
	if err != nil {
		return nil, err
	}
	st.PendingSince = nullInt64Ptr(pendingSince)
	st.FiredAt = nullInt64Ptr(firedAt)
	st.LastNotifiedAt = nullInt64Ptr(lastNotified)
	st.ResolvedAt = nullInt64Ptr(resolvedAt)
	return &st, nil
}

func (d *DB) GetAlertState(ctx context.Context, ruleID, serverID int64, subKey string) (*AlertState, error) {
	row := d.sql.QueryRowContext(ctx,
		`SELECT rule_id, server_id, sub_key, state, pending_since, fired_at, last_notified_at, resolved_at
		 FROM alert_states
		 WHERE rule_id = ? AND server_id = ? AND sub_key = ?`,
		ruleID, serverID, subKey,
	)
	return scanAlertState(row)
}

func (d *DB) UpsertAlertState(ctx context.Context, st *AlertState) error {
	_, err := d.sql.ExecContext(ctx,
		`INSERT INTO alert_states (rule_id, server_id, sub_key, state, pending_since, fired_at, last_notified_at, resolved_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(rule_id, server_id, sub_key) DO UPDATE SET
		     state = excluded.state,
		     pending_since = excluded.pending_since,
		     fired_at = excluded.fired_at,
		     last_notified_at = excluded.last_notified_at,
		     resolved_at = excluded.resolved_at`,
		st.RuleID, st.ServerID, st.SubKey, st.State,
		int64PtrToNull(st.PendingSince), int64PtrToNull(st.FiredAt),
		int64PtrToNull(st.LastNotifiedAt), int64PtrToNull(st.ResolvedAt),
	)
	return err
}

func (d *DB) ListAlertStatesByServer(ctx context.Context, serverID int64) ([]AlertState, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT rule_id, server_id, sub_key, state, pending_since, fired_at, last_notified_at, resolved_at
		 FROM alert_states
		 WHERE server_id = ?
		 ORDER BY rule_id ASC, sub_key ASC`,
		serverID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []AlertState{}
	for rows.Next() {
		st, err := scanAlertState(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *st)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (d *DB) InsertAlertEvent(ctx context.Context, e *AlertEvent) (int64, error) {
	createdAt := e.CreatedAt
	if createdAt == 0 {
		createdAt = time.Now().UTC().Unix()
	}
	detail := e.DetailJSON
	if detail == "" {
		detail = "{}"
	}
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO alert_events (server_id, rule_type, severity, status, title, detail_json, notify_status, notify_error, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		int64PtrToNull(e.ServerID), e.RuleType, e.Severity, e.Status, e.Title,
		detail, e.NotifyStatus, e.NotifyError, createdAt,
	)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	e.ID = id
	e.DetailJSON = detail
	e.CreatedAt = createdAt
	return id, nil
}

func (d *DB) ListAlertEvents(ctx context.Context, serverID *int64, limit int) ([]AlertEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	var (
		rows *sql.Rows
		err  error
	)
	if serverID != nil {
		rows, err = d.sql.QueryContext(ctx,
			`SELECT id, server_id, rule_type, severity, status, title, detail_json, notify_status, notify_error, read_at, created_at
			 FROM alert_events
			 WHERE server_id = ?
			 ORDER BY created_at DESC, id DESC
			 LIMIT ?`,
			*serverID, limit,
		)
	} else {
		rows, err = d.sql.QueryContext(ctx,
			`SELECT id, server_id, rule_type, severity, status, title, detail_json, notify_status, notify_error, read_at, created_at
			 FROM alert_events
			 ORDER BY created_at DESC, id DESC
			 LIMIT ?`,
			limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []AlertEvent{}
	for rows.Next() {
		var (
			e      AlertEvent
			srvID  sql.NullInt64
			readAt sql.NullInt64
		)
		if err := rows.Scan(
			&e.ID, &srvID, &e.RuleType, &e.Severity, &e.Status,
			&e.Title, &e.DetailJSON, &e.NotifyStatus, &e.NotifyError, &readAt, &e.CreatedAt,
		); err != nil {
			return nil, err
		}
		e.ServerID = nullInt64Ptr(srvID)
		e.ReadAt = nullInt64Ptr(readAt)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// MarkAlertEventRead marks a single alert event as read (idempotently preserving any existing read_at).
func (d *DB) MarkAlertEventRead(ctx context.Context, id, readAt int64) error {
	if readAt <= 0 {
		readAt = time.Now().UTC().Unix()
	}
	res, err := d.sql.ExecContext(ctx,
		`UPDATE alert_events SET read_at = COALESCE(read_at, ?) WHERE id = ?`,
		readAt, id,
	)
	if err != nil {
		return err
	}
	return ensureRowsAffected(res)
}

// MarkAllAlertEventsRead marks all unread alert events (optionally scoped to serverID) as read.
func (d *DB) MarkAllAlertEventsRead(ctx context.Context, serverID *int64, readAt int64) (int64, error) {
	if readAt <= 0 {
		readAt = time.Now().UTC().Unix()
	}
	var (
		res sql.Result
		err error
	)
	if serverID != nil {
		res, err = d.sql.ExecContext(ctx,
			`UPDATE alert_events SET read_at = ? WHERE read_at IS NULL AND server_id = ?`,
			readAt, *serverID,
		)
	} else {
		res, err = d.sql.ExecContext(ctx,
			`UPDATE alert_events SET read_at = ? WHERE read_at IS NULL`,
			readAt,
		)
	}
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CountUnreadAlertEvents returns the count of alert events where read_at IS NULL.
func (d *DB) CountUnreadAlertEvents(ctx context.Context, serverID *int64) (int, error) {
	var (
		count int
		err   error
	)
	if serverID != nil {
		err = d.sql.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM alert_events WHERE read_at IS NULL AND server_id = ?`,
			*serverID,
		).Scan(&count)
	} else {
		err = d.sql.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM alert_events WHERE read_at IS NULL`,
		).Scan(&count)
	}
	return count, err
}

const notificationChannelColumns = `id, type, name, config_enc, enabled, created_at, updated_at`

func scanNotificationChannel(scanner interface{ Scan(dest ...any) error }) (*NotificationChannel, error) {
	var (
		c       NotificationChannel
		enabled int
	)
	err := scanner.Scan(&c.ID, &c.Type, &c.Name, &c.ConfigEnc, &enabled, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return nil, err
	}
	c.Enabled = enabled != 0
	return &c, nil
}

func (d *DB) CreateNotificationChannel(ctx context.Context, c *NotificationChannel) (int64, error) {
	now := time.Now().UTC().Unix()
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO notification_channels (type, name, config_enc, enabled, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		c.Type, c.Name, c.ConfigEnc, boolToInt(c.Enabled), now, now,
	)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	c.ID = id
	c.CreatedAt = now
	c.UpdatedAt = now
	return id, nil
}

func (d *DB) UpdateNotificationChannel(ctx context.Context, c *NotificationChannel) error {
	now := time.Now().UTC().Unix()
	res, err := d.sql.ExecContext(ctx,
		`UPDATE notification_channels SET type = ?, name = ?, config_enc = ?, enabled = ?, updated_at = ? WHERE id = ?`,
		c.Type, c.Name, c.ConfigEnc, boolToInt(c.Enabled), now, c.ID,
	)
	if err != nil {
		return err
	}
	return ensureRowsAffected(res)
}

func (d *DB) DeleteNotificationChannel(ctx context.Context, id int64) error {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM notification_channels WHERE id = ?`, id)
	if err != nil {
		return err
	}
	return ensureRowsAffected(res)
}

func (d *DB) GetNotificationChannel(ctx context.Context, id int64) (*NotificationChannel, error) {
	row := d.sql.QueryRowContext(ctx, `SELECT `+notificationChannelColumns+` FROM notification_channels WHERE id = ?`, id)
	return scanNotificationChannel(row)
}

func (d *DB) ListNotificationChannels(ctx context.Context) ([]NotificationChannel, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT `+notificationChannelColumns+` FROM notification_channels ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []NotificationChannel{}
	for rows.Next() {
		c, err := scanNotificationChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
