package actions

import (
	"context"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"

	"app/models"
)

const pendingLoginLifetime = 5 * time.Minute

func BeginPendingLogin(ctx context.Context, owner *models.User) (string, error) {
	token := NewLoginToken()
	now := date.Now(ctx)
	err := db.Transaction(ctx, func(ctx context.Context) error {
		if _, err := db.Exec(ctx, "delete from auth_pending_logins where expires_at <= ?", now); err != nil {
			return err
		}
		_, err := db.Exec(ctx, "insert into auth_pending_logins (browser_token, user_id, expires_at, attempts) values (?, ?, ?, 0)", token, owner.ID, now.Add(pendingLoginLifetime))
		return err
	})
	return token, err
}

func CompletePendingLogin(ctx context.Context, token string, verify func(context.Context, *models.User) (bool, error)) (*models.User, error) {
	if token == "" {
		return nil, nil
	}
	return db.TransactionValue(ctx, func(ctx context.Context) (*models.User, error) {
		pending, err := db.SelectOne[struct {
			UserID    int64
			ExpiresAt time.Time
			Attempts  int
		}](ctx, "select user_id, expires_at, attempts from auth_pending_logins where browser_token = ? for update", token)
		if db.IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if !date.Now(ctx).Before(pending.ExpiresAt) || pending.Attempts >= maxOTPAttempts {
			return nil, nil
		}
		owner, err := models.Owner(ctx)
		if err != nil || owner == nil || owner.ID != pending.UserID {
			return nil, err
		}
		valid, err := verify(ctx, owner)
		if err != nil {
			return nil, err
		}
		if !valid {
			_, err = db.Exec(ctx, "update auth_pending_logins set attempts = attempts + 1 where browser_token = ?", token)
			return nil, err
		}
		if _, err = db.Exec(ctx, "delete from auth_pending_logins where browser_token = ?", token); err != nil {
			return nil, err
		}
		return owner, nil
	})
}
