package migrations

import (
	"context"

	"go.laravel.com/db"
)

// cloudChunkIntakesTableSQL is the durable state of one proxy chunk intake.
// The row pins the reservation identity when the intake starts, so a later
// reservation or parent change cannot redirect staged chunks. manifest is the
// exact set of committed chunks and must cover size_bytes before handoff.
//
// started_at is the reservation start the 24 hour deadline is anchored to, not
// the row creation time: a retried or recreated row must never shift the
// window that holds abandoned chunks. created_at stays for audit only. The
// deadline checks allow the exact ceiling and any earlier deadline, never a
// longer one; the domain validator in services/uploads enforces the same
// envelope, so a row that drifted earlier stays loadable and a row beyond the
// ceiling fails closed at Load instead of poisoning the queue.
//
// status is the domain state machine: receiving accepts chunks and is the only
// status that expires; queued, transferring, and unconfirmed retain chunks
// indefinitely; verified, cancelled, and failed are terminal and release them.
// version is the optimistic revision the store compare-and-sets, so a stale
// writer never overwrites a newer handoff or provider claim.
//
// The spool token is an opaque 128-bit hex name for the staged chunks and is
// never a path fragment here: the spool resolves it below its own root.
const cloudChunkIntakesTableSQL = `create table cloud_chunk_intakes (
 id bigserial primary key,
 user_id bigint not null references users(id) on delete cascade,
 connection_id bigint not null references cloud_connections(id) on delete cascade,
 reservation_id bigint not null references cloud_upload_reservations(id) on delete cascade,
 provider text not null check (provider in ('google','onedrive','dropbox','s3')),
 name text not null check (octet_length(name) between 1 and 1024),
 parent_id bigint,
 parent_ref text not null default '',
 destination_ref text not null default '',
 size_bytes bigint not null check (size_bytes between 0 and 5497558138880),
 spool_token text not null check (octet_length(spool_token) between 32 and 128),
 status text not null default 'receiving' check (status in ('receiving','queued','transferring','verified','cancelled','failed','unconfirmed')),
 manifest jsonb not null default '[]' check (jsonb_typeof(manifest) = 'array'),
 lease_owner text not null default '' check (octet_length(lease_owner) <= 128),
 lease_expires_at timestamptz,
 started_at timestamptz not null,
 expires_at timestamptz not null,
 queued_at timestamptz,
 claimed_at timestamptz,
 failure_code text not null default '' check (octet_length(failure_code) <= 64),
 version bigint not null default 1 check (version > 0),
 created_at timestamptz not null default now(),
 updated_at timestamptz not null default now(),
 unique (reservation_id),
 check (parent_id is null or parent_id > 0),
 check (octet_length(parent_ref) <= case when provider = 's3' then 1024 else 2048 end),
 check (octet_length(destination_ref) <= 1024),
 check (expires_at > started_at),
 check (expires_at <= started_at + interval '86400 seconds'),
 check (lease_owner <> '' or lease_expires_at is null),
 check (lease_owner = '' or lease_expires_at is not null),
 check (status <> 'receiving' or queued_at is null),
 check (status <> 'queued' or queued_at is not null),
 check (status not in ('transferring','verified','unconfirmed') or claimed_at is not null),
 check (status <> 'failed' or failure_code <> '')
)`

// cloudChunkIntakesQueuedClaimIndexSQL supports the durable handoff claim: the
// worker takes the oldest queued intake, so the scan reads queued_at,id in
// order and skips rows locked by another worker.
const cloudChunkIntakesQueuedClaimIndexSQL = `create index cloud_chunk_intakes_queued_claim
 on cloud_chunk_intakes(queued_at, id)
 where status = 'queued'`

// cloudChunkIntakesReceivingExpiryIndexSQL supports expiry sweeps for abandoned
// receiving intake. Only receiving rows expire; queued, transferring, and
// unconfirmed rows outlive their reservation on purpose.
const cloudChunkIntakesReceivingExpiryIndexSQL = `create index cloud_chunk_intakes_receiving_expiry
 on cloud_chunk_intakes(expires_at)
 where status = 'receiving'`

// createCloudChunkIntakes stores one durable proxy intake per reservation. The
// unique reservation_id is the across-transaction backstop behind the
// cloud_connections row lock that serializes intake writes with reservation
// changes; a reservation may have at most one intake for its whole life.
//
// Referential actions cascade from the owning user, connection, and
// reservation: deleting any of them removes the intake and its durable state.
// parent_id intentionally has no foreign key, mirroring reservations: the
// parent item may be trashed or purged after the intake is handed off, and the
// parent_ref snapshot stays for audit.
func createCloudChunkIntakes(ctx context.Context) error {
	if _, err := db.Exec(ctx, cloudChunkIntakesTableSQL); err != nil {
		return err
	}
	if _, err := db.Exec(ctx, cloudChunkIntakesQueuedClaimIndexSQL); err != nil {
		return err
	}
	_, err := db.Exec(ctx, cloudChunkIntakesReceivingExpiryIndexSQL)

	return err
}
