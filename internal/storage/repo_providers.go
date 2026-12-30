package storage

import (
	"context"
	"database/sql"
	"time"
)

const providerAccountColumns = `id, provider_type, name, credentials_enc, config_json, enabled, created_at, updated_at`

func scanProviderAccount(scanner interface{ Scan(dest ...any) error }) (*ProviderAccount, error) {
	var (
		a       ProviderAccount
		enabled int
	)
	err := scanner.Scan(&a.ID, &a.ProviderType, &a.Name, &a.CredentialsEnc, &a.ConfigJSON, &enabled, &a.CreatedAt, &a.UpdatedAt)
	if err != nil {
		return nil, err
	}
	a.Enabled = enabled != 0
	return &a, nil
}

func (d *DB) CreateProviderAccount(ctx context.Context, a *ProviderAccount) (int64, error) {
	now := time.Now().UTC().Unix()
	cfg := a.ConfigJSON
	if cfg == "" {
		cfg = "{}"
	}
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO provider_accounts (provider_type, name, credentials_enc, config_json, enabled, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		a.ProviderType, a.Name, a.CredentialsEnc, cfg, boolToInt(a.Enabled), now, now,
	)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	a.ID = id
	a.ConfigJSON = cfg
	a.CreatedAt = now
	a.UpdatedAt = now
	return id, nil
}

func (d *DB) UpdateProviderAccount(ctx context.Context, a *ProviderAccount) error {
	now := time.Now().UTC().Unix()
	cfg := a.ConfigJSON
	if cfg == "" {
		cfg = "{}"
	}
	res, err := d.sql.ExecContext(ctx,
		`UPDATE provider_accounts SET provider_type = ?, name = ?, credentials_enc = ?, config_json = ?, enabled = ?, updated_at = ? WHERE id = ?`,
		a.ProviderType, a.Name, a.CredentialsEnc, cfg, boolToInt(a.Enabled), now, a.ID,
	)
	if err != nil {
		return err
	}
	return ensureRowsAffected(res)
}

func (d *DB) DeleteProviderAccount(ctx context.Context, id int64) error {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM provider_accounts WHERE id = ?`, id)
	if err != nil {
		return err
	}
	return ensureRowsAffected(res)
}

func (d *DB) GetProviderAccount(ctx context.Context, id int64) (*ProviderAccount, error) {
	row := d.sql.QueryRowContext(ctx, `SELECT `+providerAccountColumns+` FROM provider_accounts WHERE id = ?`, id)
	return scanProviderAccount(row)
}

func (d *DB) ListProviderAccounts(ctx context.Context) ([]ProviderAccount, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT `+providerAccountColumns+` FROM provider_accounts ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	accounts := []ProviderAccount{}
	for rows.Next() {
		a, err := scanProviderAccount(rows)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return accounts, nil
}

const providerBindingColumns = `id, server_id, account_id, resource_type, external_id, region, billing_mode, custom_monthly_quota_bytes, poll_interval_sec, last_sync_at, last_sync_status, last_sync_error, first_error_at, created_at, updated_at`

func scanProviderBinding(scanner interface{ Scan(dest ...any) error }) (*ProviderBinding, error) {
	var (
		b            ProviderBinding
		lastSyncAt   sql.NullInt64
		firstErrorAt sql.NullInt64
	)
	err := scanner.Scan(
		&b.ID, &b.ServerID, &b.AccountID, &b.ResourceType, &b.ExternalID, &b.Region,
		&b.BillingMode, &b.CustomMonthlyQuotaBytes, &b.PollIntervalSec,
		&lastSyncAt, &b.LastSyncStatus, &b.LastSyncError, &firstErrorAt,
		&b.CreatedAt, &b.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	b.LastSyncAt = nullInt64Ptr(lastSyncAt)
	b.FirstErrorAt = nullInt64Ptr(firstErrorAt)
	return &b, nil
}

func (d *DB) CreateProviderBinding(ctx context.Context, b *ProviderBinding) (int64, error) {
	now := time.Now().UTC().Unix()
	pollInterval := b.PollIntervalSec
	if pollInterval <= 0 {
		pollInterval = 300
	}
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO provider_bindings (server_id, account_id, resource_type, external_id, region, billing_mode, custom_monthly_quota_bytes, poll_interval_sec, last_sync_at, last_sync_status, last_sync_error, first_error_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		b.ServerID, b.AccountID, b.ResourceType, b.ExternalID, b.Region,
		b.BillingMode, b.CustomMonthlyQuotaBytes, pollInterval,
		int64PtrToNull(b.LastSyncAt), b.LastSyncStatus, b.LastSyncError, int64PtrToNull(b.FirstErrorAt),
		now, now,
	)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	b.ID = id
	b.PollIntervalSec = pollInterval
	b.CreatedAt = now
	b.UpdatedAt = now
	return id, nil
}

func (d *DB) UpdateProviderBinding(ctx context.Context, b *ProviderBinding) error {
	now := time.Now().UTC().Unix()
	pollInterval := b.PollIntervalSec
	if pollInterval <= 0 {
		pollInterval = 300
	}
	res, err := d.sql.ExecContext(ctx,
		`UPDATE provider_bindings
		 SET server_id = ?, account_id = ?, resource_type = ?, external_id = ?, region = ?, billing_mode = ?, custom_monthly_quota_bytes = ?, poll_interval_sec = ?, updated_at = ?
		 WHERE id = ?`,
		b.ServerID, b.AccountID, b.ResourceType, b.ExternalID, b.Region,
		b.BillingMode, b.CustomMonthlyQuotaBytes, pollInterval, now, b.ID,
	)
	if err != nil {
		return err
	}
	return ensureRowsAffected(res)
}

func (d *DB) DeleteProviderBinding(ctx context.Context, id int64) error {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM provider_bindings WHERE id = ?`, id)
	if err != nil {
		return err
	}
	return ensureRowsAffected(res)
}

func (d *DB) GetProviderBinding(ctx context.Context, id int64) (*ProviderBinding, error) {
	row := d.sql.QueryRowContext(ctx, `SELECT `+providerBindingColumns+` FROM provider_bindings WHERE id = ?`, id)
	return scanProviderBinding(row)
}

func (d *DB) ListProviderBindings(ctx context.Context) ([]ProviderBinding, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT `+providerBindingColumns+` FROM provider_bindings ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanProviderBindings(rows)
}

func (d *DB) ListBindingsByServer(ctx context.Context, serverID int64) ([]ProviderBinding, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT `+providerBindingColumns+` FROM provider_bindings WHERE server_id = ? ORDER BY id ASC`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanProviderBindings(rows)
}

func scanProviderBindings(rows *sql.Rows) ([]ProviderBinding, error) {
	bindings := []ProviderBinding{}
	for rows.Next() {
		b, err := scanProviderBinding(rows)
		if err != nil {
			return nil, err
		}
		bindings = append(bindings, *b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return bindings, nil
}

// UpdateBindingSyncStatus records the latest sync outcome while preserving all other binding fields.
// On transition from non-error to "error", first_error_at is set to syncAt; across consecutive errors
// it is preserved; on return to "ok" it is cleared to NULL.
func (d *DB) UpdateBindingSyncStatus(ctx context.Context, id int64, syncAt int64, status, errMsg string) error {
	now := time.Now().UTC().Unix()
	res, err := d.sql.ExecContext(ctx,
		`UPDATE provider_bindings
		 SET last_sync_at = ?,
		     last_sync_status = ?,
		     last_sync_error = ?,
		     first_error_at = CASE
		         WHEN ? = 'error' THEN COALESCE(first_error_at, ?)
		         WHEN ? = 'ok' THEN NULL
		         ELSE first_error_at
		     END,
		     updated_at = ?
		 WHERE id = ?`,
		syncAt, status, errMsg, status, syncAt, status, now, id,
	)
	if err != nil {
		return err
	}
	return ensureRowsAffected(res)
}
