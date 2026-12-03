package passwordless

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"time"

	"app/models"

	"go.laravel.com/crypt"
	"go.laravel.com/date"
	"go.laravel.com/db"
)

const (
	totpChallenge = "passwordless.totp_setup"
	totpPeriod    = 30
)

var totpEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

type TOTPEnrollment struct {
	Secret string `json:"secret"`
	URI    string `json:"uri"`
}

type totpRecord struct {
	Secret   string `db:"secret"`
	LastStep int64  `db:"last_step"`
}

func (s *Service) HasTOTP(ctx context.Context, user *models.User) (bool, error) {
	if user == nil || user.ID == 0 {
		return false, ErrInvalid
	}
	return db.Table("passwordless_totp").WhereEq("user_id", user.ID).Exists(ctx)
}

func (s *Service) BeginTOTP(ctx context.Context, user *models.User) (TOTPEnrollment, error) {
	owner, err := requireOwner(ctx, user)
	if err != nil {
		return TOTPEnrollment{}, err
	}
	active, err := s.HasTOTP(ctx, owner)
	if err != nil {
		return TOTPEnrollment{}, err
	}
	if active {
		return TOTPEnrollment{}, ErrAlreadyEnrolled
	}

	var key [20]byte
	rand.Read(key[:])
	secret := totpEncoding.EncodeToString(key[:])
	encrypted, err := crypt.EncryptString(ctx, secret)
	if err != nil {
		return TOTPEnrollment{}, fmt.Errorf("encrypt TOTP secret: %w", err)
	}
	if err := beginChallenge(ctx, totpChallenge, owner.ID, encrypted); err != nil {
		return TOTPEnrollment{}, err
	}

	uri := (&url.URL{Scheme: "otpauth", Host: "totp", Path: "/" + s.issuer + ":" + owner.Email,
		RawQuery: url.Values{"secret": {secret}, "issuer": {s.issuer}, "algorithm": {"SHA1"}, "digits": {"6"}, "period": {"30"}}.Encode()}).String()
	return TOTPEnrollment{Secret: secret, URI: uri}, nil
}

func (s *Service) ConfirmTOTP(ctx context.Context, user *models.User, code string) error {
	owner, err := requireOwner(ctx, user)
	if err != nil {
		return err
	}
	ciphertext, err := consumeChallenge[string](ctx, totpChallenge, owner.ID, nil)
	if err != nil {
		return err
	}
	step, err := matchTOTP(ctx, ciphertext, code)
	if err != nil {
		return err
	}

	inserted, err := db.Table("passwordless_totp").InsertOrIgnore(ctx, db.Values{"user_id": owner.ID, "secret": ciphertext, "last_step": step})
	if err != nil {
		return fmt.Errorf("activate TOTP: %w", err)
	}
	if inserted != 1 {
		return ErrAlreadyEnrolled
	}
	return nil
}

func (s *Service) VerifyTOTP(ctx context.Context, user *models.User, code string) error {
	owner, err := requireOwner(ctx, user)
	if err != nil {
		return err
	}
	query := db.Table("passwordless_totp").WhereEq("user_id", owner.ID)
	record, err := query.First[totpRecord](ctx)
	if db.IsNotFound(err) {
		return ErrEnrollmentRequired
	}
	if err != nil {
		return fmt.Errorf("read TOTP credential: %w", err)
	}
	step, err := matchTOTP(ctx, record.Secret, code)
	if err != nil {
		return err
	}
	if step <= record.LastStep {
		return ErrInvalid
	}

	updated, err := query.WhereEq("secret", record.Secret).WhereLt("last_step", step).Update(ctx, db.Values{"last_step": step})
	if err != nil {
		return fmt.Errorf("consume TOTP step: %w", err)
	}
	if updated != 1 {
		return ErrInvalid
	}
	return nil
}

func matchTOTP(ctx context.Context, encrypted, code string) (int64, error) {
	secret, err := crypt.DecryptString(ctx, encrypted)
	if err != nil {
		return 0, fmt.Errorf("decrypt TOTP secret: %w", err)
	}
	key, err := totpEncoding.DecodeString(secret)
	if err != nil || len(key) != 20 {
		return 0, fmt.Errorf("malformed stored TOTP secret")
	}
	step, ok := totpStep(key, code, date.Now(ctx))
	if !ok {
		return 0, ErrInvalid
	}
	return step, nil
}

func totpStep(key []byte, code string, now time.Time) (int64, bool) {
	if len(code) != 6 {
		return 0, false
	}
	for _, c := range code {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	current := now.Unix() / totpPeriod
	matched := int64(-1)
	for step := max(current-1, 0); step <= current+1; step++ {
		if subtle.ConstantTimeCompare([]byte(code), []byte(hotpCode(key, uint64(step)))) == 1 {
			matched = step
		}
	}
	return matched, matched >= 0
}

func hotpCode(key []byte, step uint64) string {
	var message [8]byte
	binary.BigEndian.PutUint64(message[:], step)
	mac := hmac.New(sha1.New, key)
	mac.Write(message[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	truncated := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", truncated%1_000_000)
}
