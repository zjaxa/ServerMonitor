package storage

import (
	"context"
	"database/sql"
	"time"
)

const serverColumns = `id, name, group_tag, display_ip, region, notes, agent_token_hash, agent_status, last_heartbeat_at, meta_json, created_at, updated_at`

func scanServer(scanner interface{ Scan(dest ...any) error }) (*Server, error) {
	var (
		s  Server
		hb sql.NullInt64
	)
	err := scanner.Scan(
		&s.ID, &s.Name, &s.GroupTag, &s.DisplayIP, &s.Region, &s.Notes,
		&s.AgentTokenHash, &s.AgentStatus, &hb, &s.MetaJSON, &s.CreatedAt, &s.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	s.LastHeartbeatAt = nullInt64Ptr(hb)
	return &s, nil
}

func (d *DB) CreateServer(ctx context.Context, s *Server) (int64, error) {
	now := time.Now().UTC().Unix()
	status := s.AgentStatus
	if status == "" {
		status = "never_connected"
	}
	meta := s.MetaJSON
	if meta == "" {
		meta = "{}"
	}
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO servers (name, group_tag, display_ip, region, notes, agent_token_hash, agent_status, last_heartbeat_at, meta_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.Name, s.GroupTag, s.DisplayIP, s.Region, s.Notes,
		s.AgentTokenHash, status, int64PtrToNull(s.LastHeartbeatAt), meta, now, now,
	)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	s.ID = id
	s.AgentStatus = status
	s.MetaJSON = meta
	s.CreatedAt = now
	s.UpdatedAt = now
	return id, nil
}

func (d *DB) UpdateServer(ctx context.Context, s *Server) error {
	now := time.Now().UTC().Unix()
	res, err := d.sql.ExecContext(ctx,
		`UPDATE servers SET name = ?, group_tag = ?, display_ip = ?, region = ?, notes = ?, updated_at = ? WHERE id = ?`,
		s.Name, s.GroupTag, s.DisplayIP, s.Region, s.Notes, now, s.ID,
	)
	if err != nil {
		return err
	}
	return ensureRowsAffected(res)
}

func (d *DB) DeleteServer(ctx context.Context, id int64) error {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM servers WHERE id = ?`, id)
	if err != nil {
		return err
	}
	return ensureRowsAffected(res)
}

func (d *DB) GetServer(ctx context.Context, id int64) (*Server, error) {
	row := d.sql.QueryRowContext(ctx, `SELECT `+serverColumns+` FROM servers WHERE id = ?`, id)
	return scanServer(row)
}

func (d *DB) ListServers(ctx context.Context) ([]Server, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT `+serverColumns+` FROM servers ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	servers := []Server{}
	for rows.Next() {
		s, err := scanServer(rows)
		if err != nil {
			return nil, err
		}
		servers = append(servers, *s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return servers, nil
}

func (d *DB) GetServerByTokenHash(ctx context.Context, tokenHash string) (*Server, error) {
	row := d.sql.QueryRowContext(ctx, `SELECT `+serverColumns+` FROM servers WHERE agent_token_hash = ?`, tokenHash)
	return scanServer(row)
}

func (d *DB) UpdateServerHeartbeat(ctx context.Context, id int64, status string, lastHeartbeatAt int64, metaJSON string) error {
	now := time.Now().UTC().Unix()
	res, err := d.sql.ExecContext(ctx,
		`UPDATE servers
		 SET agent_status = ?,
		     last_heartbeat_at = ?,
		     meta_json = CASE WHEN ? <> '' THEN ? ELSE meta_json END,
		     updated_at = ?
		 WHERE id = ?`,
		status, lastHeartbeatAt, metaJSON, metaJSON, now, id,
	)
	if err != nil {
		return err
	}
	return ensureRowsAffected(res)
}

func (d *DB) RotateServerToken(ctx context.Context, id int64, newTokenHash string) error {
	now := time.Now().UTC().Unix()
	res, err := d.sql.ExecContext(ctx,
		`UPDATE servers SET agent_token_hash = ?, updated_at = ? WHERE id = ?`,
		newTokenHash, now, id,
	)
	if err != nil {
		return err
	}
	return ensureRowsAffected(res)
}
