package migrations

import (
	"context"

	"go.laravel.com/schema"
)

func createCloudItemsTable(ctx context.Context) error {
	return schema.Create(ctx, "cloud_items", func(table *schema.Blueprint) {
		table.ID()
		table.ForeignID("connection_id").References("cloud_connections").CascadeOnDelete()
		table.ForeignID("parent_id").Nullable()
		table.Text("provider_ref")
		table.String("kind").Length(8)
		table.Text("name")
		table.Text("mime_type").Nullable()
		table.BigInteger("size_bytes").Nullable()
		table.Timestamp("remote_modified_at").Nullable()
		table.Timestamp("indexed_at").UseCurrent()
		table.BigInteger("last_seen_generation").Default(0)
		table.Unique("connection_id", "kind", "provider_ref").Name("cloud_items_remote_identity_unique")
		table.Unique("connection_id", "id")
		table.Foreign("connection_id", "parent_id").References("cloud_items", "connection_id", "id").NoActionOnDelete()
		table.Index("connection_id", "parent_id")
		table.Index("connection_id", "last_seen_generation")
		table.Check("cloud_items_kind_check", "kind in ('file', 'folder')")
		table.Check("cloud_items_provider_ref_check", "octet_length(provider_ref) between 1 and 2048")
		table.Check("cloud_items_size_check", "size_bytes is null or size_bytes >= 0")
		table.Check("cloud_items_generation_check", "last_seen_generation >= 0")
		table.Check("cloud_items_parent_check", "parent_id is null or parent_id <> id")
	})
}
