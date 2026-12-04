package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"yuancheng/v1/shared"

	_ "modernc.org/sqlite"
)

type Store struct {
	db *sql.DB
}

type OwnerAccount struct {
	Username     string
	PasswordHash string
	CreatedAt    time.Time
}

type StoredDevice struct {
	shared.DeviceInfo
	OwnerUsername string
	SecretHash    string
}

func Open(dbPath string) (*Store, error) {
	if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS users (
	username TEXT PRIMARY KEY,
	password_hash TEXT NOT NULL,
	created_at DATETIME NOT NULL
);

CREATE TABLE IF NOT EXISTS devices (
	device_id TEXT PRIMARY KEY,
	owner_username TEXT NOT NULL DEFAULT 'owner',
	device_name TEXT NOT NULL,
	device_type TEXT NOT NULL,
	os TEXT NOT NULL,
	secret_hash TEXT NOT NULL,
	authorized INTEGER NOT NULL DEFAULT 1,
	last_seen_at DATETIME NOT NULL,
	network_type TEXT NOT NULL DEFAULT 'unknown',
	ipv4_available INTEGER NOT NULL DEFAULT 0,
	ipv6_available INTEGER NOT NULL DEFAULT 0,
	public_ip TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS diagnostics (
	session_id TEXT PRIMARY KEY,
	source_device_id TEXT NOT NULL,
	target_device_id TEXT NOT NULL,
	ice_final_state TEXT NOT NULL,
	error_code TEXT NOT NULL DEFAULT '',
	media_via_server INTEGER NOT NULL DEFAULT 0,
	report_json TEXT NOT NULL,
	created_at DATETIME NOT NULL
);`
	if _, err := s.db.Exec(schema); err != nil {
		return err
	}
	// Best-effort migration if upgrading an older v1 DB
	_, _ = s.db.Exec(`ALTER TABLE devices ADD COLUMN owner_username TEXT NOT NULL DEFAULT 'owner'`)
	return nil
}

func (s *Store) GetUser(username string) (*OwnerAccount, error) {
	row := s.db.QueryRow(`SELECT username, password_hash, created_at FROM users WHERE username = ?`, username)
	var acc OwnerAccount
	if err := row.Scan(&acc.Username, &acc.PasswordHash, &acc.CreatedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return &acc, nil
}

func (s *Store) CreateUser(username, passwordHash string) error {
	_, err := s.db.Exec(`
		INSERT INTO users (username, password_hash, created_at)
		VALUES (?, ?, ?)
	`, username, passwordHash, time.Now().UTC())
	return err
}

func (s *Store) UpsertOwner(username, passwordHash string) error {
	_, err := s.db.Exec(`
		INSERT INTO users (username, password_hash, created_at)
		VALUES (?, ?, ?)
		ON CONFLICT(username) DO UPDATE SET password_hash=excluded.password_hash
	`, username, passwordHash, time.Now().UTC())
	return err
}

func (s *Store) GetDevice(deviceID string) (*StoredDevice, error) {
	row := s.db.QueryRow(`
		SELECT device_id, owner_username, device_name, device_type, os, secret_hash, authorized,
		       last_seen_at, network_type, ipv4_available, ipv6_available, public_ip
		FROM devices WHERE device_id = ?
	`, deviceID)
	var d StoredDevice
	var authInt, ipv4Int, ipv6Int int
	err := row.Scan(
		&d.DeviceID, &d.OwnerUsername, &d.DeviceName, &d.DeviceType, &d.OS, &d.SecretHash, &authInt,
		&d.LastSeenAt, &d.NetworkType, &ipv4Int, &ipv6Int, &d.PublicIP,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	d.Authorized = authInt == 1
	d.IPv4Available = ipv4Int == 1
	d.IPv6Available = ipv6Int == 1
	return &d, nil
}

func (s *Store) UpsertDevice(d StoredDevice) error {
	authInt := 0
	if d.Authorized {
		authInt = 1
	}
	ipv4Int := 0
	if d.IPv4Available {
		ipv4Int = 1
	}
	ipv6Int := 0
	if d.IPv6Available {
		ipv6Int = 1
	}
	if d.OwnerUsername == "" {
		d.OwnerUsername = "owner"
	}
	_, err := s.db.Exec(`
		INSERT INTO devices (
			device_id, owner_username, device_name, device_type, os, secret_hash, authorized,
			last_seen_at, network_type, ipv4_available, ipv6_available, public_ip
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(device_id) DO UPDATE SET
			owner_username=excluded.owner_username,
			device_name=excluded.device_name,
			device_type=excluded.device_type,
			os=excluded.os,
			last_seen_at=excluded.last_seen_at,
			network_type=excluded.network_type,
			ipv4_available=excluded.ipv4_available,
			ipv6_available=excluded.ipv6_available,
			public_ip=excluded.public_ip
	`, d.DeviceID, d.OwnerUsername, d.DeviceName, d.DeviceType, d.OS, d.SecretHash, authInt,
		d.LastSeenAt.UTC(), d.NetworkType, ipv4Int, ipv6Int, d.PublicIP)
	return err
}

func (s *Store) SetDeviceAuthorization(username, deviceID string, authorized bool) error {
	val := 0
	if authorized {
		val = 1
	}
	res, err := s.db.Exec(`UPDATE devices SET authorized = ? WHERE device_id = ? AND owner_username = ?`, val, deviceID, username)
	if err != nil {
		return err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return fmt.Errorf("device %s not found", deviceID)
	}
	return nil
}

func (s *Store) ListDevicesByUser(username string) ([]shared.DeviceInfo, error) {
	rows, err := s.db.Query(`
		SELECT device_id, device_name, device_type, os, authorized,
		       last_seen_at, network_type, ipv4_available, ipv6_available, public_ip
		FROM devices WHERE owner_username = ? ORDER BY last_seen_at DESC
	`, username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []shared.DeviceInfo
	for rows.Next() {
		var d shared.DeviceInfo
		var authInt, ipv4Int, ipv6Int int
		if err := rows.Scan(
			&d.DeviceID, &d.DeviceName, &d.DeviceType, &d.OS, &authInt,
			&d.LastSeenAt, &d.NetworkType, &ipv4Int, &ipv6Int, &d.PublicIP,
		); err != nil {
			return nil, err
		}
		d.Authorized = authInt == 1
		d.IPv4Available = ipv4Int == 1
		d.IPv6Available = ipv6Int == 1
		list = append(list, d)
	}
	return list, rows.Err()
}

func (s *Store) SaveDiagnostic(report shared.DiagnosticReport) error {
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	viaServer := 0
	if report.MediaViaServer {
		viaServer = 1
	}
	_, err = s.db.Exec(`
		INSERT INTO diagnostics (
			session_id, source_device_id, target_device_id, ice_final_state,
			error_code, media_via_server, report_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET
			ice_final_state=excluded.ice_final_state,
			error_code=excluded.error_code,
			media_via_server=excluded.media_via_server,
			report_json=excluded.report_json
	`, report.SessionID, report.SourceDeviceID, report.TargetDeviceID, report.IceFinalState,
		string(report.ErrorCode), viaServer, string(raw), time.Now().UTC())
	return err
}

func (s *Store) ListDiagnostics(limit int) ([]shared.DiagnosticReport, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.db.Query(`SELECT report_json FROM diagnostics ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []shared.DiagnosticReport
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var rep shared.DiagnosticReport
		if err := json.Unmarshal([]byte(raw), &rep); err == nil {
			out = append(out, rep)
		}
	}
	return out, rows.Err()
}
