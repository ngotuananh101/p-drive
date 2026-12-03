package migrations

import (
	"context"

	"go.laravel.com/schema"
)

func createPasswordlessTables(ctx context.Context) error {
	if err := schema.Create(ctx, "passwordless_totp", func(table *schema.Blueprint) {
		table.ForeignID("user_id").Constrained().CascadeOnDelete()
		table.Primary("user_id")
		table.Text("secret")
		table.BigInteger("last_step")
	}); err != nil {
		return err
	}
	if err := schema.Create(ctx, "passwordless_google", func(table *schema.Blueprint) {
		table.ForeignID("user_id").Constrained().CascadeOnDelete()
		table.Primary("user_id")
		table.String("subject").Unique()
	}); err != nil {
		return err
	}
	if err := schema.Create(ctx, "passwordless_passkey_users", func(table *schema.Blueprint) {
		table.ForeignID("user_id").Constrained().CascadeOnDelete()
		table.Primary("user_id")
		table.String("handle").Length(64).Unique()
	}); err != nil {
		return err
	}
	if err := schema.Create(ctx, "passwordless_passkeys", func(table *schema.Blueprint) {
		table.String("credential_id").Length(64).Primary()
		table.ForeignID("user_id").Constrained().CascadeOnDelete()
		table.Index("user_id")
		table.String("label").Length(100)
		table.Text("credential")
		table.BigInteger("version")
	}); err != nil {
		return err
	}
	return schema.Create(ctx, "passwordless_challenges", func(table *schema.Blueprint) {
		table.String("token").Length(64).Primary()
		table.Timestamp("expires_at").Index()
	})
}
