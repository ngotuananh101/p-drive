package migrations

import (
	"context"

	"go.laravel.com/db"
)

// cloudUploadReservationsTableSQL is the reservation schema. The expiry window
// is transport-specific: proxy uploads keep the 600 second part-URL ceiling,
// while browser multipart uploads may legitimately run for up to 24 hours.
// Keeping the two windows in one check constraint avoids a second table while
// still bounding every row independently of the service code.
const cloudUploadReservationsTableSQL = `create table cloud_upload_reservations (
 id bigserial primary key,
 user_id bigint not null references users(id) on delete cascade,
 connection_id bigint not null references cloud_connections(id) on delete cascade,
 provider text not null check (provider in ('google','onedrive','dropbox','s3')),
 transport text not null check (transport in ('proxy','multipart')),
 parent_id bigint,
 parent_ref text not null default '',
 name text not null check (octet_length(name) between 1 and 1024),
 destination_ref text not null default '',
 size_bytes bigint not null check (size_bytes between 0 and 5497558138880),
 content_type text not null check (octet_length(content_type) between 1 and 255),
 nonce text not null check (octet_length(nonce) between 32 and 128),
 idempotency_key text not null check (octet_length(idempotency_key) between 1 and 128),
 part_size bigint not null default 0 check (part_size >= 0),
 part_count integer not null default 0 check (part_count between 0 and 10000),
 provider_upload_id text not null default '' check (octet_length(provider_upload_id) <= 2048),
 initiation_attempted_at timestamptz,
 status text not null default 'pending' check (status in ('pending','completed','aborted','expired')),
 completion_attempted_at timestamptz,
 expires_at timestamptz not null,
 completed_at timestamptz,
 item_id bigint,
 failure_code text not null default '' check (octet_length(failure_code) <= 64),
 created_at timestamptz not null default now(),
 updated_at timestamptz not null default now(),
 check (expires_at >= created_at + interval '1 second'),
 check (expires_at <= created_at + case when transport = 'proxy' then interval '600 seconds' else interval '86400 seconds' end),
 check (parent_id is null or parent_id > 0),
 check (octet_length(parent_ref) <= case when provider = 's3' then 1024 else 2048 end),
 check (octet_length(destination_ref) <= 1024),
 check (transport <> 'multipart' or provider = 's3'),
 check (transport <> 'multipart' or (part_count > 0 and part_size > 0 and destination_ref <> '')),
 check (transport <> 'proxy' or (part_count = 0 and part_size = 0)),
 check (status <> 'completed' or (completed_at is not null and item_id is not null and completion_attempted_at is not null)),
 check (status <> 'aborted' or failure_code <> '')
)`

// cloudUploadReservationsPendingInitiationIndexSQL supports lookups for
// abandoned provider initiations: a pending row with a durable initiation claim
// and no known session ID must stay unknown until cancel or lazy expiry, never
// be initiated a second time.
const cloudUploadReservationsPendingInitiationIndexSQL = `create index cloud_upload_reservations_pending_initiation
 on cloud_upload_reservations(connection_id, initiation_attempted_at)
 where status = 'pending' and provider_upload_id = '' and initiation_attempted_at is not null`

// createCloudUploadReservations stores the durable destination and provenance
// for one upload attempt. A pending row reserves one destination name so two
// browsers cannot race for the same final object key; the partial unique index
// is the cross-transaction backstop behind the connection-row lock.
//
// parent_id intentionally has no foreign key. Reservations are committed before
// a provider object exists and outlive item rows: trash purge can remove the
// parent while a completed reservation keeps its parent_ref snapshot as audit.
// Referential validity is checked under the connection lock at reserve time.
func createCloudUploadReservations(ctx context.Context) error {
	_, err := db.Exec(ctx, cloudUploadReservationsTableSQL)
	if err != nil {
		return err
	}
	// One destination name per connection, including the root (null parent), may
	// be pending at a time. Expired pending rows are demoted under the connection
	// lock before a new row is inserted.
	if _, err = db.Exec(ctx, `create unique index cloud_upload_reservations_pending_destination
 on cloud_upload_reservations(connection_id, coalesce(parent_id, 0::bigint), name)
 where status = 'pending'`); err != nil {
		return err
	}
	if _, err = db.Exec(ctx, `create unique index cloud_upload_reservations_nonce_unique
 on cloud_upload_reservations(nonce)`); err != nil {
		return err
	}
	if _, err = db.Exec(ctx, `create unique index cloud_upload_reservations_idempotency_unique
 on cloud_upload_reservations(user_id, connection_id, idempotency_key)`); err != nil {
		return err
	}
	// Reconciliation scans find pending initiations whose provider session ID was
	// never attached, so an ambiguous initiation is not silently retried.
	if _, err = db.Exec(ctx, cloudUploadReservationsPendingInitiationIndexSQL); err != nil {
		return err
	}
	// Expiry sweeps and finalize predicates both filter on pending rows.
	if _, err = db.Exec(ctx, `create index cloud_upload_reservations_pending_expiry
 on cloud_upload_reservations(expires_at) where status = 'pending'`); err != nil {
		return err
	}
	if _, err = db.Exec(ctx, `create index cloud_upload_reservations_connection_status
 on cloud_upload_reservations(connection_id, status)`); err != nil {
		return err
	}
	// Future retention/pruning and reconciliation scans.
	_, err = db.Exec(ctx, `create index cloud_upload_reservations_created_at
 on cloud_upload_reservations(created_at)`)

	return err
}
