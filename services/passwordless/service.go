package passwordless

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"app/models"

	"github.com/go-webauthn/webauthn/webauthn"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/session"
)

var (
	ErrInvalid            = errors.New("invalid, expired, or replayed authentication proof")
	ErrUnavailable        = errors.New("authentication method unavailable")
	ErrEnrollmentRequired = errors.New("authentication method not enrolled")
	ErrAlreadyEnrolled    = errors.New("authentication method already enrolled")
)

const challengeLifetime = 5 * time.Minute

type Config struct {
	TOTPIssuer            string
	GoogleClientID        string
	GoogleClientSecret    string
	GoogleRedirectURL     string
	GoogleLinkRedirectURL string
	PasskeyRPID           string
	PasskeyRPName         string
	PasskeyOrigins        []string
}

type Service struct {
	issuer  string
	google  *googleOIDC
	passkey *webauthn.WebAuthn
}

func New(cfg Config) (*Service, error) {
	google, err := newGoogle(cfg)
	if err != nil {
		return nil, err
	}
	passkey, err := newPasskey(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.TOTPIssuer == "" {
		cfg.TOTPIssuer = "pDrive"
	}
	return &Service{issuer: cfg.TOTPIssuer, google: google, passkey: passkey}, nil
}

func (s *Service) GoogleEnabled() bool  { return s != nil && s.google != nil }
func (s *Service) PasskeyEnabled() bool { return s != nil && s.passkey != nil }

func requireOwner(ctx context.Context, user *models.User) (*models.User, error) {
	if user == nil || user.ID == 0 {
		return nil, ErrInvalid
	}
	owner, err := models.Owner(ctx)
	if err != nil {
		return nil, err
	}
	if owner == nil || owner.ID != user.ID {
		return nil, ErrInvalid
	}
	return owner, nil
}

func challengeSession(ctx context.Context) (*session.Session, error) {
	r, ok := ctx.(interface {
		HasSession() bool
		Session() *session.Session
	})
	if !ok || !r.HasSession() {
		return nil, ErrUnavailable
	}
	return r.Session(), nil
}

type challenge[T any] struct {
	Token  string `json:"token"`
	UserID int64  `json:"user_id"`
	Data   T      `json:"data"`
}

func beginChallenge[T any](ctx context.Context, key string, userID int64, value T) error {
	store, err := challengeSession(ctx)
	if err != nil {
		return err
	}
	previous, _ := store.Value[challenge[T]](key)
	token := session.NewID()
	now := date.Now(ctx)
	table := db.Table("passwordless_challenges")
	if _, err := table.WhereLe("expires_at", now).Delete(ctx); err != nil {
		return fmt.Errorf("prune factor challenges: %w", err)
	}
	if previous.Token != "" {
		if _, err := table.WhereEq("token", challengeID(store, key, previous.Token)).Delete(ctx); err != nil {
			return fmt.Errorf("replace factor challenge: %w", err)
		}
	}
	if err := table.Insert(ctx, db.Values{"token": challengeID(store, key, token), "expires_at": now.Add(challengeLifetime)}); err != nil {
		return fmt.Errorf("store factor challenge: %w", err)
	}
	store.Put(key, challenge[T]{Token: token, UserID: userID, Data: value})
	return nil
}

func consumeChallenge[T any](ctx context.Context, key string, userID int64, matches func(T) bool) (T, error) {
	var zero T
	store, err := challengeSession(ctx)
	if err != nil {
		return zero, err
	}
	c, ok := store.Value[challenge[T]](key)
	if !ok || c.UserID != userID || c.Token == "" || (matches != nil && !matches(c.Data)) {
		return zero, ErrInvalid
	}
	// Session persistence alone does not serialize duplicate requests with the same cookie.
	deleted, err := db.Table("passwordless_challenges").WhereEq("token", challengeID(store, key, c.Token)).WhereGt("expires_at", date.Now(ctx)).Delete(ctx)
	if err != nil {
		return zero, fmt.Errorf("consume factor challenge: %w", err)
	}
	store.Forget(key)
	if deleted != 1 {
		return zero, ErrInvalid
	}
	return c.Data, nil
}

func challengeID(store *session.Session, key, token string) string {
	return digest([]byte(store.ID() + ":" + key + ":" + token))
}

func digest(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}
