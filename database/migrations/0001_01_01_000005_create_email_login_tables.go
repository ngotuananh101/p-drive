package migrations

import (
	"context"

	"go.laravel.com/schema"
)

func createEmailLoginTables(ctx context.Context) error {
	if err := schema.Create(ctx, "auth_email_codes", func(table *schema.Blueprint) {
		table.ForeignID("user_id").Constrained().CascadeOnDelete()
		table.Primary("user_id")
		table.String("digest").Length(64)
		table.String("browser_token").Length(64)
		table.Integer("attempts")
		table.Timestamp("issued_at")
		table.Timestamp("expires_at")
		table.Timestamp("consumed_at").Nullable()
	}); err != nil {
		return err
	}

	return schema.Create(ctx, "auth_pending_logins", func(table *schema.Blueprint) {
		table.String("browser_token").Length(64).Primary()
		table.ForeignID("user_id").Constrained().CascadeOnDelete()
		table.Timestamp("expires_at")
		table.Integer("attempts")
	})
}
