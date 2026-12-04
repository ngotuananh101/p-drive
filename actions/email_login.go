package actions

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strings"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/mail"

	"app/mails"
	"app/models"
)

const (
	EmailCodeLifetime = 5 * time.Minute
	emailCodeCooldown = 60 * time.Second
	maxOTPAttempts    = 5
)

type emailCodeState struct {
	Digest       string
	BrowserToken string
	Attempts     int
	IssuedAt     time.Time
	ExpiresAt    time.Time
	ConsumedAt   *time.Time
}

func NewLoginToken() string {
	var entropy [32]byte
	rand.Read(entropy[:])
	return hex.EncodeToString(entropy[:])
}

func RequestEmailCode(ctx context.Context, email, browserToken string) (bool, error) {
	owner, err := models.Owner(ctx)
	if err != nil || owner == nil || !strings.EqualFold(owner.Email, email) {
		return false, err
	}

	number, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return false, fmt.Errorf("generate email code: %w", err)
	}
	code := fmt.Sprintf("%06d", number.Int64())
	now := date.Now(ctx)
	_, err = db.SelectOne[int64](ctx, `insert into auth_email_codes (user_id, digest, browser_token, attempts, issued_at, expires_at)
		values (?, ?, ?, 0, ?, ?)
		on conflict (user_id) do update set digest = excluded.digest, browser_token = excluded.browser_token,
		attempts = 0, issued_at = excluded.issued_at, expires_at = excluded.expires_at, consumed_at = null
		where auth_email_codes.issued_at <= ? returning user_id`,
		owner.ID, emailDigest(ctx, browserToken, code), browserToken, now, now.Add(EmailCodeLifetime), now.Add(-emailCodeCooldown))
	if db.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store email login code: %w", err)
	}

	if err := mail.To(mail.Addr(owner.Email)).Send(ctx, mails.LoginCode{Code: code}); err != nil {
		attrs := []slog.Attr{slog.String("mailer", config.From(ctx).Mail.Mailer)}
		var smtpErr *mails.SMTPError
		if errors.As(err, &smtpErr) {
			attrs = append(attrs, slog.String("stage", smtpErr.Stage), slog.String("reason", smtpErr.Reason))
			if smtpErr.Code != 0 {
				attrs = append(attrs, slog.Int("smtp_code", smtpErr.Code))
			}
		}
		slog.LogAttrs(ctx, slog.LevelWarn, "Email sign-in code delivery failed", attrs...)
		if _, discardErr := db.Exec(ctx, "update auth_email_codes set consumed_at = ? where user_id = ? and browser_token = ?", now, owner.ID, browserToken); discardErr != nil {
			return false, fmt.Errorf("discard undelivered email code: %w", discardErr)
		}
		return false, nil
	}
	return true, nil
}

func VerifyEmailCode(ctx context.Context, browserToken, code string) (*models.User, error) {
	owner, err := models.Owner(ctx)
	if err != nil || owner == nil || browserToken == "" {
		return nil, err
	}

	return db.TransactionValue(ctx, func(ctx context.Context) (*models.User, error) {
		state, err := db.SelectOne[emailCodeState](ctx, "select digest, browser_token, attempts, issued_at, expires_at, consumed_at from auth_email_codes where user_id = ? for update", owner.ID)
		if db.IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read email login code: %w", err)
		}
		now := date.Now(ctx)
		if state.BrowserToken != browserToken || state.ConsumedAt != nil || !now.Before(state.ExpiresAt) || state.Attempts >= maxOTPAttempts {
			return nil, nil
		}

		if !hmac.Equal([]byte(state.Digest), []byte(emailDigest(ctx, browserToken, code))) {
			_, err = db.Exec(ctx, "update auth_email_codes set attempts = attempts + 1 where user_id = ?", owner.ID)
			return nil, err
		}
		if _, err := db.Exec(ctx, "update auth_email_codes set consumed_at = ? where user_id = ?", now, owner.ID); err != nil {
			return nil, err
		}
		if owner.EmailVerifiedAt == nil {
			if _, err := db.Exec(ctx, "update users set email_verified_at = ?, updated_at = ? where id = ?", now, now, owner.ID); err != nil {
				return nil, err
			}
			owner.EmailVerifiedAt = &now
		}
		return owner, nil
	})
}

func emailDigest(ctx context.Context, token, code string) string {
	key := config.From(ctx).App.Key
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte("pdrive/email-otp/v1:" + token + ":" + code))
	return hex.EncodeToString(h.Sum(nil))
}
