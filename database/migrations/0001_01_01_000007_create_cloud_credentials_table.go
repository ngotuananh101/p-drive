package migrations

import (
	"context"

	"go.laravel.com/schema"
)

func createCloudCredentialsTable(ctx context.Context) error {
	return schema.Create(ctx, "cloud_credentials", func(table *schema.Blueprint) {
		table.ForeignID("connection_id").References("cloud_connections").CascadeOnDelete()
		table.Primary("connection_id")
		table.Binary("encrypted_payload")
		table.Timestamp("expires_at").Nullable()
		table.Timestamps()
		table.Check("cloud_credentials_payload_check", "octet_length(encrypted_payload) > 0")
	})
}
