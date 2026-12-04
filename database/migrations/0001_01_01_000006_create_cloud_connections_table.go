package migrations

import (
	"context"

	"go.laravel.com/schema"
)

func createCloudConnectionsTable(ctx context.Context) error {
	return schema.Create(ctx, "cloud_connections", func(table *schema.Blueprint) {
		table.ID()
		table.ForeignID("user_id").References("users").CascadeOnDelete()
		table.String("provider").Length(16)
		table.Text("identity_key")
		table.String("display_name").Length(100)
		table.JSONB("settings").Default("{}")
		table.String("status").Length(24).Default("active")
		table.Timestamps()
		table.Unique("user_id", "provider", "identity_key")
		table.Check("cloud_connections_provider_check", "provider in ('google', 'onedrive', 'dropbox', 's3')")
		table.Check("cloud_connections_status_check", "status in ('active', 'reauth_required', 'disconnecting')")
		table.Check("cloud_connections_identity_check", "length(btrim(identity_key)) > 0 and octet_length(identity_key) <= 2048")
		table.Check("cloud_connections_name_check", "length(btrim(display_name)) > 0")
		table.Check("cloud_connections_settings_check", "jsonb_typeof(settings) = 'object'")
	})
}
