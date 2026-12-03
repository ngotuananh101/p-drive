package migrations

import (
	"context"

	"go.laravel.com/db"
)

func enforceSingleOwner(ctx context.Context) error {
	_, err := db.Exec(ctx, "create unique index users_single_owner_unique on users ((1))")
	return err
}
