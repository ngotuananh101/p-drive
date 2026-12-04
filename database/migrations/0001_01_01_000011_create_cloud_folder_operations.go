package migrations

import (
	"context"
	"go.laravel.com/db"
)

func createCloudFolderOperations(ctx context.Context) error {
	_, err := db.Exec(ctx, `create table cloud_folder_operations (
 id bigserial primary key,
 connection_id bigint not null references cloud_connections(id) on delete cascade,
 connection_settings jsonb not null,
 item_id bigint,
 trash_id bigint,
 destination_parent_id bigint,
 action text not null check (action in ('move','trash','permanent','restore')),
 name text not null,
 source_ref text not null,
 destination_ref text not null default '',
 state text not null default 'queued' check (state in ('queued','running','done','failed','partial')),
 phase text not null default 'preparing',
 completed integer not null default 0,
 total integer not null default 0,
 error_code text,
 created_at timestamptz not null default now(),
 updated_at timestamptz not null default now()
 )`)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `create unique index cloud_folder_operations_active on cloud_folder_operations(connection_id) where state in ('queued','running')`)
	return err
}
