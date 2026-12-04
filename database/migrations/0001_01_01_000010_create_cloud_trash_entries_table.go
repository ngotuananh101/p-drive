package migrations

import (
	"context"

	"go.laravel.com/schema"
)

func createCloudTrashEntriesTable(ctx context.Context) error {
	return schema.Create(ctx, "cloud_trash_entries", func(table *schema.Blueprint) {
		table.ID()
		table.ForeignID("connection_id").References("cloud_connections").CascadeOnDelete()
		// Snapshot IDs remain available even after the active index is reconciled.
		table.BigInteger("item_id").Nullable()
		table.BigInteger("original_parent_id").Nullable()
		table.Text("original_parent_ref").Nullable()
		table.Text("original_name")
		table.Text("trash_ref")
		table.String("state").Length(16).Default("moving")
		table.Timestamp("trashed_at").Nullable()
		table.Timestamp("purge_after").Nullable()
		table.JSONB("checkpoint").Nullable()
		table.String("last_error_code").Length(100).Nullable()
		table.Timestamps()
		table.Unique("connection_id", "trash_ref")
		table.Index("state", "purge_after")
		table.Check("cloud_trash_entries_state_check", "state in ('moving', 'trashed', 'restoring', 'purging', 'failed')")
		table.Check("cloud_trash_entries_retention_check", "(trashed_at is null and purge_after is null and state in ('moving', 'failed')) or (trashed_at is not null and purge_after is not null and purge_after = trashed_at + interval '7 days')")
		table.Check("cloud_trash_entries_ref_check", "octet_length(trash_ref) between 1 and 2048")
	})
}
