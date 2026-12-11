package uploads

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.laravel.com/db"
)

// chunkPGNow is a fixed clock for the structural store tests.
var chunkPGNow = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

// pgChunkIntakeRecord is a fully populated record: receiving intake with a
// staging lease, committed chunk, and a pinned snapshot.
func pgChunkIntakeRecord() ChunkIntakeRecord {
	parentID := int64(21)
	record := NewChunkIntakeRecord(ChunkIntakeSnapshot{
		ReservationID:  7,
		UserID:         3,
		ConnectionID:   9,
		Provider:       "s3",
		Name:           "report.bin",
		ParentID:       &parentID,
		ParentRef:      "parent-ref",
		DestinationRef: "destination-ref",
		SizeBytes:      12,
		SpoolToken:     strings.Repeat("a", 32),
		StartedAt:      chunkPGNow,
		ExpiresAt:      chunkPGNow.Add(ChunkIntakeTTL),
	})
	leaseOwner := strings.Repeat("b", 32)
	record.StagingLease = &ChunkStagingLease{OwnerToken: leaseOwner, ExpiresAt: chunkPGNow.Add(ChunkStagingLeaseTTL)}
	record.Manifest = []ChunkManifestEntry{{Index: 0, Length: 12}}
	record.Version = 3

	return record
}

// pgChunkIntakeRow is the stored form of pgChunkIntakeRecord.
func pgChunkIntakeRow() chunkIntakeRow {
	record := pgChunkIntakeRecord()
	return chunkIntakeRow{
		UserID:         record.Snapshot.UserID,
		ConnectionID:   record.Snapshot.ConnectionID,
		ReservationID:  record.Snapshot.ReservationID,
		Provider:       record.Snapshot.Provider,
		Name:           record.Snapshot.Name,
		ParentID:       copyInt64Pointer(record.Snapshot.ParentID),
		ParentRef:      record.Snapshot.ParentRef,
		DestinationRef: record.Snapshot.DestinationRef,
		SizeBytes:      record.Snapshot.SizeBytes,
		SpoolToken:     record.Snapshot.SpoolToken,
		StartedAt:      record.Snapshot.StartedAt,
		Status:         string(record.Status),
		Manifest:       chunkManifestJSON(record.Manifest),
		LeaseOwner:     record.StagingLease.OwnerToken,
		LeaseExpiresAt: &record.StagingLease.ExpiresAt,
		ExpiresAt:      record.Snapshot.ExpiresAt,
		Version:        record.Version,
	}
}

func TestPostgresChunkIntakeStoreImplementsChunkIntakeStore(t *testing.T) {
	var store ChunkIntakeStore = NewPostgresChunkIntakeStore()
	if store == nil {
		t.Fatal("NewPostgresChunkIntakeStore() returned nil")
	}
}

func TestChunkIntakeRowColumnsMatchDBFields(t *testing.T) {
	fields := db.Fields(reflect.TypeOf(chunkIntakeRow{}))
	mapped := make(map[string]bool, len(fields))
	for _, field := range fields {
		mapped[field.Column] = true
	}
	columns := strings.Split(chunkIntakeColumns, ",")
	if len(fields) != len(columns) {
		t.Fatalf("db.Fields mapped %d columns, chunkIntakeColumns has %d", len(fields), len(columns))
	}
	for _, column := range columns {
		if !mapped[column] {
			t.Errorf("chunkIntakeRow has no db field for column %q", column)
		}
	}
	for _, required := range []string{"user_id", "connection_id", "reservation_id", "manifest", "lease_expires_at", "started_at", "expires_at", "version"} {
		if !strings.Contains(chunkIntakeColumns, required) {
			t.Errorf("chunkIntakeColumns omits %q", required)
		}
	}
}

func TestChunkIntakeLoadIncludesTheStartColumn(t *testing.T) {
	for _, fragment := range []string{
		"select " + chunkIntakeColumns + " from cloud_chunk_intakes",
		"where user_id=? and connection_id=? and reservation_id=? for update",
		"started_at",
	} {
		if !strings.Contains(chunkIntakeLoadSQL, fragment) {
			t.Errorf("load query is missing %q", fragment)
		}
	}
}

func TestChunkIntakeCreateIncludesTheStartColumnOnce(t *testing.T) {
	identity := "(user_id,connection_id,reservation_id,started_at," + chunkIntakeMutableColumns + ")"
	for _, fragment := range []string{
		"insert into cloud_chunk_intakes",
		identity,
		"returning " + chunkIntakeColumns,
	} {
		if !strings.Contains(chunkIntakeInsertSQL, fragment) {
			t.Errorf("create query is missing %q", fragment)
		}
	}
	// started_at is pinned with the identity, so Save never rewrites it.
	if strings.Contains(chunkIntakeMutableColumns, "started_at") {
		t.Error("mutable columns must not rewrite the deadline anchor")
	}
	if strings.Contains(chunkIntakeUpdateSQL, "started_at") {
		t.Error("update query must not rewrite the deadline anchor")
	}
}

func TestChunkIntakeLoadLocksOneOwnedReservation(t *testing.T) {
	for _, fragment := range []string{
		"select " + chunkIntakeColumns + " from cloud_chunk_intakes",
		"where user_id=? and connection_id=? and reservation_id=? for update",
	} {
		if !strings.Contains(chunkIntakeLoadSQL, fragment) {
			t.Errorf("load query is missing %q", fragment)
		}
	}
	if strings.Contains(chunkIntakeLoadSQL, "insert into") || strings.Contains(chunkIntakeLoadSQL, "update cloud_chunk_intakes") {
		t.Fatal("load query must only read the record")
	}
}

func TestChunkIntakeSaveIsAVersionCompareAndSet(t *testing.T) {
	for _, fragment := range []string{
		"update cloud_chunk_intakes set",
		"version=version+1",
		"updated_at=now()",
		"manifest=?::jsonb",
		"where reservation_id=? and user_id=? and connection_id=? and version=?",
	} {
		if !strings.Contains(chunkIntakeUpdateSQL, fragment) {
			t.Errorf("save query is missing %q", fragment)
		}
	}
	// The update binds the mutable columns first, then the owning scope and the
	// revision it compare-and-sets. A mismatch would only surface with a real
	// database, so the placeholder count is asserted here.
	placeholders := strings.Count(chunkIntakeUpdateSQL, "?")
	want := len(chunkIntakeMutableValues(pgChunkIntakeRecord())) + 4
	if placeholders != want {
		t.Errorf("save query has %d placeholders, binds %d values", placeholders, want)
	}
}

func TestChunkIntakeCreateReturnsTheStoredColumns(t *testing.T) {
	for _, fragment := range []string{
		"insert into cloud_chunk_intakes",
		"(user_id,connection_id,reservation_id,started_at," + chunkIntakeMutableColumns + ")",
		"returning " + chunkIntakeColumns,
		"?::jsonb",
	} {
		if !strings.Contains(chunkIntakeInsertSQL, fragment) {
			t.Errorf("create query is missing %q", fragment)
		}
	}
	placeholders := strings.Count(chunkIntakeInsertSQL, "?")
	want := len(chunkIntakeMutableValues(pgChunkIntakeRecord())) + 4
	if placeholders != want {
		t.Errorf("create query has %d placeholders, binds %d values", placeholders, want)
	}
}

func TestChunkIntakeRevisionReportsAZeroRowUpdate(t *testing.T) {
	if err := chunkIntakeRevision(0, nil); !errors.Is(err, ErrChunkIntakeRevision) {
		t.Fatalf("zero rows error = %v, want ErrChunkIntakeRevision", err)
	}
	if err := chunkIntakeRevision(1, nil); err != nil {
		t.Fatalf("one updated row error = %v, want nil", err)
	}
	boom := errors.New("update failed")
	if err := chunkIntakeRevision(0, boom); !errors.Is(err, boom) {
		t.Fatalf("statement error = %v, want the statement error", err)
	}
}

func TestChunkIntakeRowRebuildsTheRecord(t *testing.T) {
	row := pgChunkIntakeRow()
	record, err := row.record()
	if err != nil {
		t.Fatalf("record() error = %v", err)
	}
	if record.Version != 3 || record.Status != ChunkIntakeReceiving {
		t.Fatalf("record = version %d, status %q; want 3, receiving", record.Version, record.Status)
	}
	if record.Snapshot.ReservationID != 7 || record.Snapshot.UserID != 3 || record.Snapshot.ConnectionID != 9 {
		t.Fatalf("record lost its owner scope: %+v", record.Snapshot)
	}
	if !record.Snapshot.StartedAt.Equal(chunkPGNow) || !record.Snapshot.ExpiresAt.Equal(chunkPGNow.Add(ChunkIntakeTTL)) {
		t.Fatalf("record lost its anchored deadline: start %v, expiry %v", record.Snapshot.StartedAt, record.Snapshot.ExpiresAt)
	}
	if record.Snapshot.ParentID == nil || *record.Snapshot.ParentID != 21 || record.Snapshot.Provider != "s3" {
		t.Fatalf("record lost its pinned identity: %+v", record.Snapshot)
	}
	if len(record.Manifest) != 1 || record.Manifest[0] != (ChunkManifestEntry{Index: 0, Length: 12}) {
		t.Fatalf("manifest = %+v, want the committed chunk", record.Manifest)
	}
	if record.StagingLease == nil || record.StagingLease.OwnerToken != strings.Repeat("b", 32) {
		t.Fatalf("record lost its staging lease: %+v", record.StagingLease)
	}
	if !record.StagingLease.ExpiresAt.Equal(chunkPGNow.Add(ChunkStagingLeaseTTL)) {
		t.Errorf("lease expiry = %v", record.StagingLease.ExpiresAt)
	}
	// The stored pointer is copied, so later mutation cannot redirect the record.
	*row.ParentID = 99
	if *record.Snapshot.ParentID != 21 {
		t.Fatal("record shares the stored parent pointer")
	}
}

func TestChunkIntakeRecordRebuildsHandoffAndClaim(t *testing.T) {
	queuedAt := chunkPGNow.Add(-time.Minute)
	claimedAt := chunkPGNow
	row := chunkIntakeRow{
		Status:    string(ChunkIntakeTransferring),
		Manifest:  chunkManifestJSON(nil),
		QueuedAt:  &queuedAt,
		ClaimedAt: &claimedAt,
		StartedAt: chunkPGNow.Add(-ChunkIntakeTTL),
		ExpiresAt: chunkPGNow,
	}
	record, err := row.record()
	if err != nil {
		t.Fatalf("record() error = %v", err)
	}
	if record.Handoff == nil || !record.Handoff.QueuedAt.Equal(chunkPGNow.Add(-time.Minute)) {
		t.Fatalf("handoff = %+v", record.Handoff)
	}
	if record.ProviderClaim == nil || !record.ProviderClaim.ClaimedAt.Equal(chunkPGNow) {
		t.Fatalf("provider claim = %+v", record.ProviderClaim)
	}
	if record.StagingLease != nil {
		t.Fatalf("queued/transferring record has a staging lease: %+v", record.StagingLease)
	}
	if record.Manifest != nil {
		t.Fatalf("empty manifest = %+v, want nil entries", record.Manifest)
	}
}

func TestChunkIntakeRowRejectsADeadlineOutsideTheIntakeEnvelope(t *testing.T) {
	for _, test := range []struct {
		name      string
		startedAt time.Time
		expiresAt time.Time
	}{
		{name: "deadline after the ceiling", startedAt: chunkPGNow, expiresAt: chunkPGNow.Add(ChunkIntakeTTL + time.Second)},
		{name: "deadline at the start", startedAt: chunkPGNow, expiresAt: chunkPGNow},
		{name: "deadline before the start", startedAt: chunkPGNow, expiresAt: chunkPGNow.Add(-time.Second)},
		{name: "missing start", expiresAt: chunkPGNow.Add(ChunkIntakeTTL)},
	} {
		t.Run(test.name, func(t *testing.T) {
			row := pgChunkIntakeRow()
			row.StartedAt = test.startedAt
			row.ExpiresAt = test.expiresAt
			if _, err := row.record(); !errors.Is(err, ErrInvalidChunkIntake) {
				t.Fatalf("record() error = %v, want ErrInvalidChunkIntake", err)
			}
		})
	}
}

// TestChunkIntakeRowToleratesADriftedEarlierDeadline pins the queue-scan
// recovery: NextQueued decodes every candidate row through record(), so a row
// whose deadline drifted earlier than started_at+ChunkIntakeTTL must still
// decode. Rejecting it would poison the whole queue forever.
func TestChunkIntakeRowToleratesADriftedEarlierDeadline(t *testing.T) {
	row := pgChunkIntakeRow()
	row.Status = string(ChunkIntakeQueued)
	row.QueuedAt = &chunkPGNow
	row.LeaseOwner, row.LeaseExpiresAt = "", nil
	row.ExpiresAt = row.StartedAt.Add(time.Hour)

	record, err := row.record()
	if err != nil {
		t.Fatalf("record() error = %v, want a drifted earlier deadline to load", err)
	}
	if !record.Snapshot.ExpiresAt.Equal(chunkPGNow.Add(time.Hour)) {
		t.Fatalf("loaded deadline = %v, want the drifted earlier %v", record.Snapshot.ExpiresAt, chunkPGNow.Add(time.Hour))
	}
	if record.Status != ChunkIntakeQueued || !record.Snapshot.StartedAt.Equal(chunkPGNow) {
		t.Fatalf("loaded record = %+v", record.ChunkIntake)
	}
}

func TestChunkIntakeMutableValuesMapTheOptionalState(t *testing.T) {
	record := pgChunkIntakeRecord()
	handoffAt := chunkPGNow
	claimAt := chunkPGNow.Add(time.Second)
	record.Handoff = &ChunkIntakeHandoff{QueuedAt: handoffAt}
	record.ProviderClaim = &ChunkProviderClaim{ClaimedAt: claimAt}

	values := chunkIntakeMutableValues(record)
	want := strings.Split(chunkIntakeMutableColumns, ",")
	if len(values) != len(want) {
		t.Fatalf("mutable values = %d, columns = %d", len(values), len(want))
	}
	manifest, ok := values[8].(db.JSON[[]chunkManifestRow])
	encoded, err := manifest.Value()
	if !ok || err != nil || encoded != `[{"index":0,"length":12}]` {
		t.Errorf("manifest value = %v, err %v", encoded, err)
	}
	if owner, ok := values[9].(string); !ok || owner != strings.Repeat("b", 32) {
		t.Errorf("lease owner value = %#v", values[9])
	}
	if queued, ok := values[12].(*time.Time); !ok || !queued.Equal(handoffAt) {
		t.Errorf("queued_at value = %#v", values[12])
	}
	if claimed, ok := values[13].(*time.Time); !ok || !claimed.Equal(claimAt) {
		t.Errorf("claimed_at value = %#v", values[13])
	}

	// A record without lease, handoff, or claim binds the null/empty form.
	bare := NewChunkIntakeRecord(pgChunkIntakeRecord().Snapshot)
	bareValues := chunkIntakeMutableValues(bare)
	if bareValues[9] != "" {
		t.Errorf("missing lease owner = %#v, want empty", bareValues[9])
	}
	if bareValues[10] != (*time.Time)(nil) {
		t.Errorf("missing lease expiry = %#v, want nil", bareValues[10])
	}
	if bareValues[12] != (*time.Time)(nil) || bareValues[13] != (*time.Time)(nil) {
		t.Errorf("missing handoff/claim = %#v/%#v, want nil", bareValues[12], bareValues[13])
	}
}

func TestChunkManifestJSONAlwaysEncodesAnArray(t *testing.T) {
	empty, err := chunkManifestJSON(nil).Value()
	if err != nil || empty != "[]" {
		t.Fatalf("empty manifest = %v, err %v; want []", empty, err)
	}
	encoded, err := chunkManifestJSON([]ChunkManifestEntry{{Index: 1, Length: 4}, {Index: 0, Length: 8}}).Value()
	if err != nil || encoded != `[{"index":1,"length":4},{"index":0,"length":8}]` {
		t.Fatalf("manifest = %v, err %v", encoded, err)
	}
}
