package migrations

import (
	"context"

	"go.laravel.com/schema"
)

func createCloudSyncStatesTable(ctx context.Context) error {
	return schema.Create(ctx, "cloud_sync_states", func(table *schema.Blueprint) {
		table.ForeignID("connection_id").References("cloud_connections").CascadeOnDelete()
		table.Primary("connection_id")
		table.String("status").Length(16).Default("pending")
		table.BigInteger("scan_generation").Default(0)
		table.JSONB("checkpoint").Nullable()
		table.Text("change_cursor").Nullable()
		table.Timestamp("started_at").Nullable()
		table.Timestamp("last_success_at").Nullable()
		table.String("last_error_code").Length(100).Nullable()
		table.Timestamps()
		table.Check("cloud_sync_states_status_check", "status in ('pending', 'scanning', 'synced', 'failed')")
		table.Check("cloud_sync_states_generation_check", "scan_generation >= 0")
	})
}
