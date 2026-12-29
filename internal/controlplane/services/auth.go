package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"golang.org/x/crypto/argon2"
)

var dashboardUsername = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

const SessionLifetime = 12 * time.Hour

type UserTx interface {
	AdminCount(context.Context) (int, error)
	// InsertUser only inserts the initial user when no other user exists.
	InsertUser(ctx context.Context, user models.DashboardUser, initial bool) error
}

type AuthRepository interface {
	HasDashboardUsers(context.Context) (bool, error)
	UserTransaction(context.Context, func(UserTx) error) error
	DashboardUser(ctx context.Context, username string) (models.DashboardUser, bool, error)
	CreateSession(ctx context.Context, tokenHash []byte, username string, now, expires time.Time) error
	SessionUser(ctx context.Context, tokenHash []byte, now time.Time) (models.DashboardUser, bool, error)
	DeleteSession(ctx context.Context, tokenHash []byte) error
}

type Auth struct {
	repo AuthRepository
}

func NewAuth(repo AuthRepository) Auth {
	return Auth{repo: repo}
}

func ValidUsername(username string) bool { return dashboardUsername.MatchString(username) }

func ValidNewPassword(length int) bool { return length >= 12 && length <= 1024 }

func ValidRole(role string) bool { return role == "admin" || role == "viewer" }

func passwordHash(password, salt []byte) []byte {
	return argon2.IDKey(password, salt, 1, 64*1024, 4, 32)
}

func (s Auth) SetupRequired(ctx context.Context) (bool, error) {
	exists, err := s.repo.HasDashboardUsers(ctx)
	return !exists, err
}

// CreateUser creates a user; initial restricts creation to the first administrator.
func (s Auth) CreateUser(ctx context.Context, username, role string, password []byte, initial bool) error {
	if !ValidUsername(username) || !ValidRole(role) {
		return errors.New("invalid username or role")
	}
	if !ValidNewPassword(len(password)) {
		return errors.New("password must be 12 to 1024 bytes")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return fmt.Errorf("generate password salt: %w", err)
	}
	user := models.DashboardUser{Username: username, Role: role, Salt: salt, Hash: passwordHash(password, salt)}
	return s.repo.UserTransaction(ctx, func(tx UserTx) error {
		if role != "admin" {
			count, err := tx.AdminCount(ctx)
			if err != nil {
				return err
			}
			if count == 0 {
				return errors.New("create an administrator before creating other users")
			}
		}
		return tx.InsertUser(ctx, user, initial)
	})
}

func (s Auth) Login(ctx context.Context, username string, password []byte) (token, role string, err error) {
	user, found, err := s.repo.DashboardUser(ctx, username)
	if err != nil {
		return "", "", err
	}
	if !found {
		// Hash anyway so unknown users are not distinguishable by timing.
		user = models.DashboardUser{Salt: make([]byte, 16), Hash: make([]byte, 32)}
	}
	actual := passwordHash(password, user.Salt)
	if subtle.ConstantTimeCompare(actual, user.Hash) != 1 || user.Role == "" {
		return "", "", models.ErrDashboardCredentials
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(raw)
	hash := sha256.Sum256([]byte(token))
	now := time.Now()
	if err := s.repo.CreateSession(ctx, hash[:], username, now, now.Add(SessionLifetime)); err != nil {
		return "", "", err
	}
	return token, user.Role, nil
}

func (s Auth) Session(ctx context.Context, token string) (username, role string, err error) {
	if len(token) != 43 {
		return "", "", models.ErrDashboardCredentials
	}
	hash := sha256.Sum256([]byte(token))
	user, found, err := s.repo.SessionUser(ctx, hash[:], time.Now())
	if err != nil {
		return "", "", err
	}
	if !found {
		return "", "", models.ErrDashboardCredentials
	}
	return user.Username, user.Role, nil
}

func (s Auth) Logout(ctx context.Context, token string) error {
	hash := sha256.Sum256([]byte(token))
	return s.repo.DeleteSession(ctx, hash[:])
}
