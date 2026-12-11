package uploads

import (
	"context"
	"fmt"
	"time"

	"go.laravel.com/db"
)

// PostgresChunkIntakeStore is the production ChunkIntakeStore. Load and Save
// run on the caller's transaction, which already holds the owning
// cloud_connections row lock, so a record is serialized with reservation
// changes. The store opens no transaction and takes no lock of its own; the
// FOR UPDATE on Load is what makes the read-modify-save sequence atomic for the
// caller.
type PostgresChunkIntakeStore struct{}

// NewPostgresChunkIntakeStore returns the production chunk intake store.
func NewPostgresChunkIntakeStore() PostgresChunkIntakeStore {
	return PostgresChunkIntakeStore{}
}

var _ ChunkIntakeStore = PostgresChunkIntakeStore{}

// chunkIntakeColumns is every persisted intake column except the surrogate id
// and the created_at/updated_at audit timestamps, which the domain record does
// not carry. The store never needs the id: a reservation has at most one intake
// (unique reservation_id), and the record's own key is the scope Load reads.
const chunkIntakeColumns = `user_id,connection_id,reservation_id,provider,name,parent_id,parent_ref,destination_ref,size_bytes,spool_token,started_at,status,manifest,lease_owner,lease_expires_at,expires_at,queued_at,claimed_at,failure_code,version`

// chunkIntakeMutableColumns is the subset Save may change. The owning keys are
// part of the record identity and only appear in the WHERE clause of an update.
// started_at is pinned with the identity too: the deadline anchor never moves.
const chunkIntakeMutableColumns = `provider,name,parent_id,parent_ref,destination_ref,size_bytes,spool_token,status,manifest,lease_owner,lease_expires_at,expires_at,queued_at,claimed_at,failure_code`

const chunkIntakeLoadSQL = `select ` + chunkIntakeColumns + ` from cloud_chunk_intakes
 where user_id=? and connection_id=? and reservation_id=? for update`

const chunkIntakeInsertSQL = `insert into cloud_chunk_intakes
 (user_id,connection_id,reservation_id,started_at,` + chunkIntakeMutableColumns + `)
 values (?,?,?,?,?,?,?,?,?,?,?,?::jsonb,?,?,?,?,?,?,?)
 returning ` + chunkIntakeColumns

const chunkIntakeMutableAssignments = `provider=?,name=?,parent_id=?,parent_ref=?,destination_ref=?,size_bytes=?,spool_token=?,status=?,manifest=?::jsonb,lease_owner=?,lease_expires_at=?,expires_at=?,queued_at=?,claimed_at=?,failure_code=?`

const chunkIntakeUpdateSQL = `update cloud_chunk_intakes set
 ` + chunkIntakeMutableAssignments + `,version=version+1,updated_at=now()
 where reservation_id=? and user_id=? and connection_id=? and version=?`

// chunkManifestRow is the stored JSON shape of one committed chunk. The domain
// entry is not JSON-tagged, so the durable manifest keeps its own explicit
// lowercase shape.
type chunkManifestRow struct {
	Index  int64 `json:"index"`
	Length int64 `json:"length"`
}

// chunkIntakeRow scans one cloud_chunk_intakes row. Manifest and the nullable
// timestamps use the database/sql scanner so the driver's jsonb and NULL
// values map directly.
type chunkIntakeRow struct {
	UserID         int64
	ConnectionID   int64
	ReservationID  int64
	Provider       string
	Name           string
	ParentID       *int64
	ParentRef      string
	DestinationRef string
	SizeBytes      int64
	SpoolToken     string
	StartedAt      time.Time
	Status         string
	Manifest       db.JSON[[]chunkManifestRow]
	LeaseOwner     string
	LeaseExpiresAt *time.Time
	ExpiresAt      time.Time
	QueuedAt       *time.Time
	ClaimedAt      *time.Time
	FailureCode    string
	Version        int64
}

// record rebuilds the domain record from its stored columns. A stored deadline
// that is not anchored to started_at is rejected: the row drifted from the
// intake contract, so the caller must fail closed rather than trust it.
func (row chunkIntakeRow) record() (ChunkIntakeRecord, error) {
	snapshot := ChunkIntakeSnapshot{
		ReservationID:  row.ReservationID,
		UserID:         row.UserID,
		ConnectionID:   row.ConnectionID,
		Provider:       row.Provider,
		Name:           row.Name,
		ParentID:       copyInt64Pointer(row.ParentID),
		ParentRef:      row.ParentRef,
		DestinationRef: row.DestinationRef,
		SizeBytes:      row.SizeBytes,
		SpoolToken:     row.SpoolToken,
		StartedAt:      row.StartedAt,
		ExpiresAt:      row.ExpiresAt,
	}
	if err := snapshot.ValidateExpiry(); err != nil {
		return ChunkIntakeRecord{}, fmt.Errorf("cloud chunk intake for reservation %d: %w", row.ReservationID, err)
	}

	record := NewChunkIntakeRecord(snapshot)
	record.Status = ChunkIntakeStatus(row.Status)
	record.Manifest = row.manifestEntries()
	record.FailureCode = row.FailureCode
	record.Version = row.Version
	if row.LeaseExpiresAt != nil {
		record.StagingLease = &ChunkStagingLease{OwnerToken: row.LeaseOwner, ExpiresAt: *row.LeaseExpiresAt}
	}
	if row.QueuedAt != nil {
		record.Handoff = &ChunkIntakeHandoff{QueuedAt: *row.QueuedAt}
	}
	if row.ClaimedAt != nil {
		record.ProviderClaim = &ChunkProviderClaim{ClaimedAt: *row.ClaimedAt}
	}

	return record, nil
}

// manifestEntries converts the stored chunks in commit order.
func (row chunkIntakeRow) manifestEntries() []ChunkManifestEntry {
	if len(row.Manifest.V) == 0 {
		return nil
	}
	entries := make([]ChunkManifestEntry, len(row.Manifest.V))
	for i, entry := range row.Manifest.V {
		entries[i] = ChunkManifestEntry{Index: entry.Index, Length: entry.Length}
	}

	return entries
}

// chunkIntakeMutableValues returns the mutable column values in
// chunkIntakeMutableColumns order. A missing lease, handoff, or claim maps to
// the null/empty form the table expects, and an empty manifest maps to '[]' so
// the jsonb array check always holds.
func chunkIntakeMutableValues(record ChunkIntakeRecord) []any {
	leaseOwner := ""
	var leaseExpiresAt *time.Time
	if lease := record.StagingLease; lease != nil {
		leaseOwner = lease.OwnerToken
		expiresAt := lease.ExpiresAt
		leaseExpiresAt = &expiresAt
	}
	var queuedAt *time.Time
	if handoff := record.Handoff; handoff != nil {
		queued := handoff.QueuedAt
		queuedAt = &queued
	}
	var claimedAt *time.Time
	if claim := record.ProviderClaim; claim != nil {
		claimed := claim.ClaimedAt
		claimedAt = &claimed
	}

	return []any{
		record.Snapshot.Provider,
		record.Snapshot.Name,
		optionalParent(record.Snapshot.ParentID),
		record.Snapshot.ParentRef,
		record.Snapshot.DestinationRef,
		record.Snapshot.SizeBytes,
		record.Snapshot.SpoolToken,
		string(record.Status),
		chunkManifestJSON(record.Manifest),
		leaseOwner,
		leaseExpiresAt,
		record.Snapshot.ExpiresAt,
		queuedAt,
		claimedAt,
		record.FailureCode,
	}
}

// chunkManifestJSON encodes the committed chunks for the jsonb column. An empty
// manifest is an empty array, never SQL NULL.
func chunkManifestJSON(entries []ChunkManifestEntry) db.JSON[[]chunkManifestRow] {
	rows := make([]chunkManifestRow, 0, len(entries))
	for _, entry := range entries {
		rows = append(rows, chunkManifestRow{Index: entry.Index, Length: entry.Length})
	}

	return db.NewJSON(rows)
}

// Load reads the intake record for one owned reservation and locks it for the
// caller's transaction. A missing row is not an error: the bool reports that no
// intake was started for the reservation.
func (PostgresChunkIntakeStore) Load(ctx context.Context, userID, connectionID, reservationID int64) (ChunkIntakeRecord, bool, error) {
	row, err := db.SelectOne[chunkIntakeRow](ctx, chunkIntakeLoadSQL, userID, connectionID, reservationID)
	if db.IsNotFound(err) {
		return ChunkIntakeRecord{}, false, nil
	}
	if err != nil {
		return ChunkIntakeRecord{}, false, err
	}
	record, err := row.record()
	if err != nil {
		return ChunkIntakeRecord{}, false, err
	}

	return record, true, nil
}

// Save persists the record at its current revision. A record at revision zero
// is a new intake and is inserted; anything else is a compare-and-set, and a
// stale revision leaves the stored row untouched and returns
// ErrChunkIntakeRevision.
func (store PostgresChunkIntakeStore) Save(ctx context.Context, record ChunkIntakeRecord) (ChunkIntakeRecord, error) {
	if record.Version == 0 {
		return store.Create(ctx, record)
	}
	values := append(chunkIntakeMutableValues(record),
		record.Snapshot.ReservationID, record.Snapshot.UserID, record.Snapshot.ConnectionID, record.Version)
	result, err := db.Exec(ctx, chunkIntakeUpdateSQL, values...)
	if err != nil {
		return ChunkIntakeRecord{}, err
	}
	affected, err := result.RowsAffected()
	if err := chunkIntakeRevision(affected, err); err != nil {
		return ChunkIntakeRecord{}, err
	}
	record.Version++

	return record, nil
}

// Create inserts a new intake at its first revision and returns the stored
// record. The unique reservation key makes a second create a revision conflict
// rather than a second intake.
func (store PostgresChunkIntakeStore) Create(ctx context.Context, record ChunkIntakeRecord) (ChunkIntakeRecord, error) {
	values := append([]any{
		record.Snapshot.UserID, record.Snapshot.ConnectionID, record.Snapshot.ReservationID, record.Snapshot.StartedAt,
	}, chunkIntakeMutableValues(record)...)
	row, err := db.SelectOne[chunkIntakeRow](ctx, chunkIntakeInsertSQL, values...)
	if db.IsUniqueViolation(err) {
		return ChunkIntakeRecord{}, fmt.Errorf("%w: reservation %d already has an intake", ErrChunkIntakeRevision, record.Snapshot.ReservationID)
	}
	if err != nil {
		return ChunkIntakeRecord{}, err
	}

	return row.record()
}

// chunkIntakeRevision reports the optimistic revision conflict of an update
// that matched no row. A statement error is returned unchanged.
func chunkIntakeRevision(affected int64, err error) error {
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrChunkIntakeRevision
	}

	return nil
}
