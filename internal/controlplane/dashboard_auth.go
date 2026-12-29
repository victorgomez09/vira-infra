package controlplane

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"time"

	"golang.org/x/crypto/argon2"
	"modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
)

var dashboardUsername = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

const dashboardSessionLifetime = 12 * time.Hour

func passwordHash(password, salt []byte) []byte {
	return argon2.IDKey(password, salt, 1, 64*1024, 4, 32)
}

var errDashboardSetupComplete = errors.New("dashboard setup already complete")
var errDashboardUserExists = errors.New("dashboard user already exists")

func (s *Store) dashboardSetupRequired(ctx context.Context) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dashboard_users)`).Scan(&exists)
	return !exists, err
}

// CreateDashboardUser creates a user for local administration or an authorized administrator.
func (s *Store) CreateDashboardUser(ctx context.Context, username, role string, password []byte) error {
	return s.createDashboardUser(ctx, username, role, password, false)
}

func (s *Store) createDashboardUser(ctx context.Context, username, role string, password []byte, initial bool) error {
	if !dashboardUsername.MatchString(username) || (role != "admin" && role != "viewer") {
		return errors.New("invalid username or role")
	}
	if len(password) < 12 || len(password) > 1024 {
		return errors.New("password must be 12 to 1024 bytes")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return fmt.Errorf("generate password salt: %w", err)
	}
	hash := passwordHash(password, salt)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if role != "admin" {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM dashboard_users WHERE role='admin'`).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			return errors.New("create an administrator before creating other users")
		}
	}
	query := `INSERT INTO dashboard_users(username,role,password_salt,password_hash) VALUES(?,?,?,?)`
	if initial {
		query = `INSERT INTO dashboard_users(username,role,password_salt,password_hash)
			SELECT ?,?,?,? WHERE NOT EXISTS (SELECT 1 FROM dashboard_users)`
	}
	result, err := tx.ExecContext(ctx, query, username, role, salt, hash)
	if err != nil {
		var dbErr *sqlite.Error
		if errors.As(err, &dbErr) && (dbErr.Code() == sqlitecodes.SQLITE_CONSTRAINT_PRIMARYKEY || dbErr.Code() == sqlitecodes.SQLITE_CONSTRAINT_UNIQUE) {
			return errDashboardUserExists
		}
		return fmt.Errorf("create dashboard user: %w", err)
	}
	if initial {
		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rows == 0 {
			return errDashboardSetupComplete
		}
	}
	return tx.Commit()
}

func (s *Store) dashboardLogin(ctx context.Context, username string, password []byte) (string, string, error) {
	var salt, expected []byte
	var role string
	err := s.db.QueryRowContext(ctx, `SELECT role,password_salt,password_hash FROM dashboard_users WHERE username=?`, username).Scan(&role, &salt, &expected)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	if errors.Is(err, sql.ErrNoRows) {
		salt = make([]byte, 16)
		expected = make([]byte, 32)
	}
	actual := passwordHash(password, salt)
	if subtle.ConstantTimeCompare(actual, expected) != 1 || role == "" {
		return "", "", errDashboardCredentials
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	hash := sha256.Sum256([]byte(token))
	now := time.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM dashboard_sessions WHERE expires_at<=?`, now.Unix()); err != nil {
		return "", "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO dashboard_sessions(token_hash,username,expires_at) VALUES(?,?,?)`,
		hash[:], username, now.Add(dashboardSessionLifetime).Unix()); err != nil {
		return "", "", err
	}
	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	return token, role, nil
}

var errDashboardCredentials = errors.New("invalid username or password")

func (s *Store) dashboardSession(ctx context.Context, token string) (string, string, error) {
	if len(token) != 43 {
		return "", "", errDashboardCredentials
	}
	hash := sha256.Sum256([]byte(token))
	var username, role string
	err := s.db.QueryRowContext(ctx, `SELECT u.username,u.role FROM dashboard_sessions s
		JOIN dashboard_users u ON u.username=s.username WHERE s.token_hash=? AND s.expires_at>?`,
		hash[:], time.Now().Unix()).Scan(&username, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", errDashboardCredentials
	}
	return username, role, err
}

func (s *Store) dashboardLogout(ctx context.Context, token string) error {
	hash := sha256.Sum256([]byte(token))
	_, err := s.db.ExecContext(ctx, `DELETE FROM dashboard_sessions WHERE token_hash=?`, hash[:])
	return err
}
