package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	"modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
)

type DashboardStore struct{ db *sql.DB }

func NewDashboardStore(db *sql.DB) DashboardStore { return DashboardStore{db: db} }

type userTx struct{ tx *sql.Tx }

func (s DashboardStore) UserTransaction(ctx context.Context, fn func(services.UserTx) error) error {
	return inTx(ctx, s.db, func(tx *sql.Tx) error { return fn(userTx{tx}) })
}

func (s DashboardStore) HasDashboardUsers(ctx context.Context) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dashboard_users)`).Scan(&exists)
	return exists, err
}

func (t userTx) AdminCount(ctx context.Context) (int, error) {
	var count int
	err := t.tx.QueryRowContext(ctx, `SELECT count(*) FROM dashboard_users WHERE role='admin'`).Scan(&count)
	return count, err
}

func (t userTx) InsertUser(ctx context.Context, user models.DashboardUser, initial bool) error {
	query := `INSERT INTO dashboard_users(username,role,password_salt,password_hash) VALUES(?,?,?,?)`
	if initial {
		query = `INSERT INTO dashboard_users(username,role,password_salt,password_hash)
			SELECT ?,?,?,? WHERE NOT EXISTS (SELECT 1 FROM dashboard_users)`
	}
	result, err := t.tx.ExecContext(ctx, query, user.Username, user.Role, user.Salt, user.Hash)
	if err != nil {
		var dbErr *sqlite.Error
		if errors.As(err, &dbErr) && (dbErr.Code() == sqlitecodes.SQLITE_CONSTRAINT_PRIMARYKEY || dbErr.Code() == sqlitecodes.SQLITE_CONSTRAINT_UNIQUE) {
			return models.ErrDashboardUserExists
		}
		return fmt.Errorf("create dashboard user: %w", err)
	}
	if initial {
		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rows == 0 {
			return models.ErrDashboardSetupDone
		}
	}
	return nil
}

func (s DashboardStore) DashboardUser(ctx context.Context, username string) (models.DashboardUser, bool, error) {
	user := models.DashboardUser{Username: username}
	err := s.db.QueryRowContext(ctx, `SELECT role,password_salt,password_hash FROM dashboard_users WHERE username=?`, username).
		Scan(&user.Role, &user.Salt, &user.Hash)
	if errors.Is(err, sql.ErrNoRows) {
		return user, false, nil
	}
	return user, err == nil, err
}

// CreateSession also discards expired sessions.
func (s DashboardStore) CreateSession(ctx context.Context, tokenHash []byte, username string, now, expires time.Time) error {
	return inTx(ctx, s.db, func(tx *sql.Tx) error {
		if err := execTx(ctx, tx, `DELETE FROM dashboard_sessions WHERE expires_at<=?`, now.Unix()); err != nil {
			return err
		}
		return execTx(ctx, tx, `INSERT INTO dashboard_sessions(token_hash,username,expires_at) VALUES(?,?,?)`,
			tokenHash, username, expires.Unix())
	})
}

func (s DashboardStore) SessionUser(ctx context.Context, tokenHash []byte, now time.Time) (models.DashboardUser, bool, error) {
	var user models.DashboardUser
	err := s.db.QueryRowContext(ctx, `SELECT u.username,u.role FROM dashboard_sessions s
		JOIN dashboard_users u ON u.username=s.username WHERE s.token_hash=? AND s.expires_at>?`,
		tokenHash, now.Unix()).Scan(&user.Username, &user.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return user, false, nil
	}
	return user, err == nil, err
}

func (s DashboardStore) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM dashboard_sessions WHERE token_hash=?`, tokenHash)
	return err
}
