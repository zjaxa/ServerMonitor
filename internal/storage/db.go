package storage

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// DB wraps a single-connection SQLite handle configured for WAL concurrency safety.
type DB struct {
	sql *sql.DB
}

// Open opens (creating parent directories if needed) a SQLite database at dbPath,
// applies WAL/busy_timeout/foreign_keys pragmas, forces MaxOpenConns(1) to prevent
// SQLITE_BUSY under concurrent goroutines, and runs idempotent schema migrations.
func Open(dbPath string) (*DB, error) {
	if dbPath == "" {
		return nil, fmt.Errorf("storage: db path is empty")
	}

	dsn := dbPath
	if !strings.HasPrefix(dbPath, "file:") && dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0755); err != nil {
			return nil, fmt.Errorf("storage: create db directory: %w", err)
		}
		dsn = "file:" + filepath.ToSlash(dbPath)
	}

	params := url.Values{}
	params.Add("_pragma", "journal_mode(WAL)")
	params.Add("_pragma", "busy_timeout(5000)")
	params.Add("_pragma", "foreign_keys(ON)")
	params.Add("_pragma", "synchronous(NORMAL)")
	if strings.Contains(dsn, "?") {
		dsn = dsn + "&" + params.Encode()
	} else {
		dsn = dsn + "?" + params.Encode()
	}

	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("storage: open sqlite: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)

	if err := sqlDB.Ping(); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("storage: ping sqlite: %w", err)
	}

	for _, pragma := range []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA synchronous = NORMAL;",
	} {
		if _, err := sqlDB.Exec(pragma); err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("storage: exec %q: %w", pragma, err)
		}
	}

	if err := migrate(sqlDB); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("storage: migrate: %w", err)
	}

	return &DB{sql: sqlDB}, nil
}

// Close closes the underlying SQLite connection.
func (d *DB) Close() error {
	if d == nil || d.sql == nil {
		return nil
	}
	return d.sql.Close()
}

// SQL exposes the underlying *sql.DB handle.
func (d *DB) SQL() *sql.DB {
	return d.sql
}

func migrate(sqlDB *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS servers (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			group_tag TEXT NOT NULL DEFAULT '',
			display_ip TEXT NOT NULL DEFAULT '',
			region TEXT NOT NULL DEFAULT '',
			notes TEXT NOT NULL DEFAULT '',
			agent_token_hash TEXT NOT NULL UNIQUE,
			agent_status TEXT NOT NULL DEFAULT 'never_connected',
			last_heartbeat_at INTEGER,
			meta_json TEXT NOT NULL DEFAULT '{}',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS provider_accounts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			provider_type TEXT NOT NULL,
			name TEXT NOT NULL,
			credentials_enc TEXT NOT NULL,
			config_json TEXT NOT NULL DEFAULT '{}',
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS provider_bindings (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id INTEGER NOT NULL,
			account_id INTEGER NOT NULL,
			resource_type TEXT NOT NULL,
			external_id TEXT NOT NULL,
			region TEXT NOT NULL DEFAULT '',
			billing_mode TEXT NOT NULL DEFAULT '',
			custom_monthly_quota_bytes INTEGER NOT NULL DEFAULT 0,
			poll_interval_sec INTEGER NOT NULL DEFAULT 300,
			last_sync_at INTEGER,
			last_sync_status TEXT NOT NULL DEFAULT '',
			last_sync_error TEXT NOT NULL DEFAULT '',
			first_error_at INTEGER,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE,
			FOREIGN KEY (account_id) REFERENCES provider_accounts(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_provider_bindings_server_id ON provider_bindings(server_id);`,
		`CREATE INDEX IF NOT EXISTS idx_provider_bindings_account_id ON provider_bindings(account_id);`,
		`CREATE TABLE IF NOT EXISTS agent_metrics_raw (
			server_id INTEGER NOT NULL,
			ts INTEGER NOT NULL,
			cpu_pct REAL NOT NULL,
			mem_used_bytes INTEGER NOT NULL,
			mem_total_bytes INTEGER NOT NULL,
			disk_used_bytes INTEGER NOT NULL,
			disk_total_bytes INTEGER NOT NULL,
			load1 REAL NOT NULL DEFAULT 0,
			rx_bps INTEGER NOT NULL,
			tx_bps INTEGER NOT NULL,
			uptime_sec INTEGER NOT NULL DEFAULT 0,
			FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_agent_metrics_raw_server_ts ON agent_metrics_raw(server_id, ts);`,
		`CREATE TABLE IF NOT EXISTS agent_metrics_rollup (
			server_id INTEGER NOT NULL,
			granularity TEXT NOT NULL,
			ts INTEGER NOT NULL,
			cpu_avg REAL NOT NULL,
			cpu_max REAL NOT NULL,
			mem_pct_avg REAL NOT NULL,
			disk_pct_avg REAL NOT NULL,
			rx_bps_avg REAL NOT NULL,
			rx_bps_max INTEGER NOT NULL,
			tx_bps_avg REAL NOT NULL,
			tx_bps_max INTEGER NOT NULL,
			UNIQUE(server_id, granularity, ts),
			FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_agent_metrics_rollup_server_ts ON agent_metrics_rollup(server_id, ts);`,
		`CREATE TABLE IF NOT EXISTS provider_traffic_snapshots (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id INTEGER NOT NULL,
			binding_id INTEGER NOT NULL,
			ts INTEGER NOT NULL,
			total_bytes INTEGER NOT NULL,
			used_bytes INTEGER NOT NULL,
			free_bytes INTEGER NOT NULL,
			used_pct REAL NOT NULL,
			billing_direction TEXT NOT NULL,
			cycle_start_at INTEGER,
			cycle_end_at INTEGER,
			cycle_key TEXT NOT NULL DEFAULT '',
			FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE,
			FOREIGN KEY (binding_id) REFERENCES provider_bindings(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_provider_traffic_snapshots_server_ts ON provider_traffic_snapshots(server_id, ts);`,
		`CREATE TABLE IF NOT EXISTS provider_bandwidth_points (
			server_id INTEGER NOT NULL,
			binding_id INTEGER NOT NULL,
			ts INTEGER NOT NULL,
			rx_bps INTEGER NOT NULL,
			tx_bps INTEGER NOT NULL,
			source TEXT NOT NULL,
			UNIQUE(server_id, binding_id, ts, source),
			FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE,
			FOREIGN KEY (binding_id) REFERENCES provider_bindings(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_provider_bandwidth_points_server_ts ON provider_bandwidth_points(server_id, ts);`,
		`CREATE TABLE IF NOT EXISTS alert_rules (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id INTEGER,
			rule_type TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			params_json TEXT NOT NULL DEFAULT '{}',
			channel_ids_json TEXT NOT NULL DEFAULT '[]',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS alert_states (
			rule_id INTEGER NOT NULL,
			server_id INTEGER NOT NULL,
			sub_key TEXT NOT NULL,
			state TEXT NOT NULL,
			pending_since INTEGER,
			fired_at INTEGER,
			last_notified_at INTEGER,
			resolved_at INTEGER,
			PRIMARY KEY (rule_id, server_id, sub_key),
			FOREIGN KEY (rule_id) REFERENCES alert_rules(id) ON DELETE CASCADE,
			FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS alert_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id INTEGER,
			rule_type TEXT NOT NULL,
			severity TEXT NOT NULL,
			status TEXT NOT NULL,
			title TEXT NOT NULL,
			detail_json TEXT NOT NULL DEFAULT '{}',
			notify_status TEXT NOT NULL DEFAULT '',
			notify_error TEXT NOT NULL DEFAULT '',
			read_at INTEGER,
			created_at INTEGER NOT NULL,
			FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_alert_events_server_created ON alert_events(server_id, created_at);`,
		`CREATE INDEX IF NOT EXISTS idx_alert_events_created ON alert_events(created_at);`,
		`CREATE TABLE IF NOT EXISTS notification_channels (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			type TEXT NOT NULL,
			name TEXT NOT NULL,
			config_enc TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS system_settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS server_traffic_quotas (
			server_id INTEGER PRIMARY KEY,
			enabled INTEGER NOT NULL DEFAULT 0,
			monthly_limit_bytes INTEGER NOT NULL DEFAULT 0,
			billing_direction TEXT NOT NULL DEFAULT 'both',
			reset_day INTEGER NOT NULL DEFAULT 1,
			baseline_used_bytes INTEGER NOT NULL DEFAULT 0,
			baseline_cycle_key TEXT NOT NULL DEFAULT '',
			cycle_key TEXT NOT NULL DEFAULT '',
			cycle_start_at INTEGER NOT NULL DEFAULT 0,
			cycle_end_at INTEGER NOT NULL DEFAULT 0,
			accumulated_bytes INTEGER NOT NULL DEFAULT 0,
			last_sample_ts INTEGER NOT NULL DEFAULT 0,
			last_snapshot_ts INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL,
			FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS agent_traffic_snapshots (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id INTEGER NOT NULL,
			ts INTEGER NOT NULL,
			total_bytes INTEGER NOT NULL,
			used_bytes INTEGER NOT NULL,
			free_bytes INTEGER NOT NULL,
			used_pct REAL NOT NULL,
			billing_direction TEXT NOT NULL,
			cycle_start_at INTEGER,
			cycle_end_at INTEGER,
			cycle_key TEXT NOT NULL DEFAULT '',
			FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_agent_traffic_snapshots_server_ts ON agent_traffic_snapshots(server_id, ts);`,
	}

	tx, err := sqlDB.Begin()
	if err != nil {
		return err
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(stmt); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("exec DDL failed: %w", err)
		}
	}
	if err := ensureColumn(tx, "alert_events", "read_at", "INTEGER"); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("migrate alert_events.read_at failed: %w", err)
	}
	return tx.Commit()
}

func ensureColumn(tx *sql.Tx, table, column, colDef string) error {
	rows, err := tx.Query(fmt.Sprintf(`PRAGMA table_info(%s);`, table))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return err
		}
		if strings.EqualFold(name, column) {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = tx.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s;`, table, column, colDef))
	return err
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullInt64Ptr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func int64PtrToNull(p *int64) sql.NullInt64 {
	if p == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *p, Valid: true}
}

func ensureRowsAffected(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}
