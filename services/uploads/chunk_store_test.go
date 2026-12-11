package uploads

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
)

// chunkIntakeKey scopes one stored intake to its owner, connection, and
// reservation, so a record can never be loaded across owners.
type chunkIntakeKey struct {
	userID        int64
	connectionID  int64
	reservationID int64
}

// fakeChunkIntakeStore is an in-memory ChunkIntakeStore. It models the caller's
// connection-row transaction: Load and Save are serialized, a failed Save
// changes nothing, and withTransaction restores every write when the callback
// fails, as Postgres rolls the transaction back.
type fakeChunkIntakeStore struct {
	mu   sync.Mutex
	rows map[chunkIntakeKey]ChunkIntakeRecord
}

func newFakeChunkIntakeStore() *fakeChunkIntakeStore {
	return &fakeChunkIntakeStore{rows: map[chunkIntakeKey]ChunkIntakeRecord{}}
}

func (f *fakeChunkIntakeStore) Load(_ context.Context, userID, connectionID, reservationID int64) (ChunkIntakeRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	record, ok := loadChunkIntakeRecord(f.rows, userID, connectionID, reservationID)

	return record, ok, nil
}

func (f *fakeChunkIntakeStore) Save(_ context.Context, record ChunkIntakeRecord) (ChunkIntakeRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return saveChunkIntakeRecord(f.rows, record)
}

// withTransaction runs one caller transaction with the store locked and
// restores every saved row when work fails.
func (f *fakeChunkIntakeStore) withTransaction(work func(ChunkIntakeStore) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	snapshot := cloneChunkIntakeRows(f.rows)
	if err := work(fakeChunkIntakeTx{rows: f.rows}); err != nil {
		f.rows = snapshot

		return err
	}

	return nil
}

// fakeChunkIntakeTx is the store view a withTransaction callback sees. It
// operates on the transaction's rows without taking the store lock again.
type fakeChunkIntakeTx struct {
	rows map[chunkIntakeKey]ChunkIntakeRecord
}

func (tx fakeChunkIntakeTx) Load(_ context.Context, userID, connectionID, reservationID int64) (ChunkIntakeRecord, bool, error) {
	record, ok := loadChunkIntakeRecord(tx.rows, userID, connectionID, reservationID)

	return record, ok, nil
}

func (tx fakeChunkIntakeTx) Save(_ context.Context, record ChunkIntakeRecord) (ChunkIntakeRecord, error) {
	return saveChunkIntakeRecord(tx.rows, record)
}

func loadChunkIntakeRecord(rows map[chunkIntakeKey]ChunkIntakeRecord, userID, connectionID, reservationID int64) (ChunkIntakeRecord, bool) {
	record, ok := rows[chunkIntakeKey{userID: userID, connectionID: connectionID, reservationID: reservationID}]

	return cloneChunkIntakeRecord(record), ok
}

func saveChunkIntakeRecord(rows map[chunkIntakeKey]ChunkIntakeRecord, record ChunkIntakeRecord) (ChunkIntakeRecord, error) {
	key, err := chunkIntakeRecordKey(record)
	if err != nil {
		return ChunkIntakeRecord{}, err
	}
	stored, exists := rows[key]
	switch {
	case exists && record.Version != stored.Version:
		return ChunkIntakeRecord{}, fmt.Errorf("%w: stored revision %d, record revision %d", ErrChunkIntakeRevision, stored.Version, record.Version)
	case !exists && record.Version != 0:
		return ChunkIntakeRecord{}, fmt.Errorf("%w: no stored record at revision %d", ErrChunkIntakeRevision, record.Version)
	}

	saved := cloneChunkIntakeRecord(record)
	saved.Version = record.Version + 1
	rows[key] = saved

	return cloneChunkIntakeRecord(saved), nil
}

func chunkIntakeRecordKey(record ChunkIntakeRecord) (chunkIntakeKey, error) {
	snapshot := record.Snapshot
	if snapshot.UserID <= 0 || snapshot.ConnectionID <= 0 || snapshot.ReservationID <= 0 {
		return chunkIntakeKey{}, fmt.Errorf("%w: record is missing its owner or reservation", ErrInvalidChunkIntake)
	}
	if !record.Status.Valid() {
		return chunkIntakeKey{}, fmt.Errorf("%w: status %q is unknown", ErrInvalidChunkIntake, record.Status)
	}
	if record.Version < 0 {
		return chunkIntakeKey{}, fmt.Errorf("%w: revision cannot be negative", ErrInvalidChunkIntake)
	}

	return chunkIntakeKey{
		userID:        snapshot.UserID,
		connectionID:  snapshot.ConnectionID,
		reservationID: snapshot.ReservationID,
	}, nil
}

func cloneChunkIntakeRows(rows map[chunkIntakeKey]ChunkIntakeRecord) map[chunkIntakeKey]ChunkIntakeRecord {
	clone := make(map[chunkIntakeKey]ChunkIntakeRecord, len(rows))
	for key, record := range rows {
		clone[key] = cloneChunkIntakeRecord(record)
	}

	return clone
}

func cloneChunkIntakeRecord(record ChunkIntakeRecord) ChunkIntakeRecord {
	clone := record
	if record.Snapshot.ParentID != nil {
		parentID := *record.Snapshot.ParentID
		clone.Snapshot.ParentID = &parentID
	}
	if record.Manifest != nil {
		clone.Manifest = append([]ChunkManifestEntry(nil), record.Manifest...)
	}
	if record.StagingLease != nil {
		lease := *record.StagingLease
		clone.StagingLease = &lease
	}
	if record.Handoff != nil {
		handoff := *record.Handoff
		clone.Handoff = &handoff
	}
	if record.ProviderClaim != nil {
		claim := *record.ProviderClaim
		clone.ProviderClaim = &claim
	}

	return clone
}

func TestFakeChunkIntakeStoreSavesAndLoadsAtTheNextRevision(t *testing.T) {
	store := newFakeChunkIntakeStore()
	record := testHandoffRecord(t, 10)
	if _, err := store.Save(context.Background(), record); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	loaded, ok, err := store.Load(context.Background(), 3, 9, 7)
	if err != nil || !ok {
		t.Fatalf("Load() = ok %v, err %v", ok, err)
	}
	if loaded.Version != 1 {
		t.Fatalf("loaded revision = %d, want 1", loaded.Version)
	}
	if loaded.Status != ChunkIntakeReceiving || loaded.Snapshot.ReservationID != 7 {
		t.Fatalf("loaded record = %+v", loaded.ChunkIntake)
	}
}

func TestFakeChunkIntakeStoreLoadsOnlyTheOwnedScope(t *testing.T) {
	store := newFakeChunkIntakeStore()
	if _, err := store.Save(context.Background(), testHandoffRecord(t, 10)); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	for _, scope := range []struct {
		name                                string
		userID, connectionID, reservationID int64
	}{
		{name: "other user", userID: 4, connectionID: 9, reservationID: 7},
		{name: "other connection", userID: 3, connectionID: 10, reservationID: 7},
		{name: "other reservation", userID: 3, connectionID: 9, reservationID: 8},
	} {
		t.Run(scope.name, func(t *testing.T) {
			_, ok, err := store.Load(context.Background(), scope.userID, scope.connectionID, scope.reservationID)
			if err != nil || ok {
				t.Fatalf("Load() for %s = ok %v, err %v; want absent", scope.name, ok, err)
			}
		})
	}
}

func TestFakeChunkIntakeStoreRejectsAStaleRevision(t *testing.T) {
	store := newFakeChunkIntakeStore()
	queued := completedRecord(t, 10)
	if _, err := store.Save(context.Background(), queued); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	stale, ok, err := store.Load(context.Background(), 3, 9, 7)
	if err != nil || !ok {
		t.Fatalf("Load() = ok %v, err %v", ok, err)
	}
	if _, err := store.Save(context.Background(), stale); err != nil {
		t.Fatalf("second Save() error = %v", err)
	}

	if _, err := store.Save(context.Background(), stale); !errors.Is(err, ErrChunkIntakeRevision) {
		t.Fatalf("save of the stale revision error = %v, want ErrChunkIntakeRevision", err)
	}
	current, _, _ := store.Load(context.Background(), 3, 9, 7)
	if current.Version != 2 {
		t.Fatalf("revision after rejected save = %d, want 2", current.Version)
	}
	if current.Status != ChunkIntakeQueued || len(current.Manifest) != 1 {
		t.Fatalf("rejected save changed the record: %+v", current)
	}
}

func TestFakeChunkIntakeStoreCreatesOnlyAtRevisionZero(t *testing.T) {
	store := newFakeChunkIntakeStore()
	record := testHandoffRecord(t, 10)
	record.Version = 4
	if _, err := store.Save(context.Background(), record); !errors.Is(err, ErrChunkIntakeRevision) {
		t.Fatalf("create at revision 4 error = %v, want ErrChunkIntakeRevision", err)
	}
	if _, ok, _ := store.Load(context.Background(), 3, 9, 7); ok {
		t.Fatal("rejected create persisted a record")
	}
}

func TestFakeChunkIntakeStoreRollsBackAFailedTransaction(t *testing.T) {
	store := newFakeChunkIntakeStore()
	if _, err := store.Save(context.Background(), testHandoffRecord(t, 10)); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	boom := errors.New("transaction aborted")
	err := store.withTransaction(func(tx ChunkIntakeStore) error {
		record, _, _ := tx.Load(context.Background(), 3, 9, 7)
		record = mustBeginStaging(t, record, testHandoffStart, testLeaseOwnerA)
		record, err := record.CommitChunk(testHandoffStart, testLeaseOwnerA, 0, 10)
		if err != nil {
			return err
		}
		if _, err := tx.Save(context.Background(), record); err != nil {
			return err
		}

		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("withTransaction() error = %v, want the callback error", err)
	}
	loaded, _, _ := store.Load(context.Background(), 3, 9, 7)
	if loaded.Version != 1 || len(loaded.Manifest) != 0 || loaded.StagingLease != nil {
		t.Fatalf("transaction rollback kept writes: %+v", loaded)
	}
}

func TestFakeChunkIntakeStoreSerializesConcurrentSaves(t *testing.T) {
	store := newFakeChunkIntakeStore()
	if _, err := store.Save(context.Background(), testHandoffRecord(t, 10)); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	// Load every contender before any Save so they all hold the same revision.
	records := make([]ChunkIntakeRecord, 8)
	for i := range records {
		record, ok, err := store.Load(context.Background(), 3, 9, 7)
		if err != nil || !ok {
			t.Fatalf("Load() = ok %v, err %v", ok, err)
		}
		records[i] = record
	}
	start := make(chan struct{})
	errs := make(chan error, len(records))
	var wg sync.WaitGroup
	for _, record := range records {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, saveErr := store.Save(context.Background(), record)
			errs <- saveErr
		}()
	}
	close(start)
	wg.Wait()
	close(errs)

	winners, conflicts := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			winners++
		case errors.Is(err, ErrChunkIntakeRevision):
			conflicts++
		default:
			t.Fatalf("unexpected Save() error = %v", err)
		}
	}
	if winners != 1 || conflicts != 7 {
		t.Fatalf("concurrent saves: %d winners, %d conflicts; want 1 and 7", winners, conflicts)
	}
}

func TestChunkIntakeStoreSaveReturnsTheStoredRevision(t *testing.T) {
	store := newFakeChunkIntakeStore()
	ctx := context.Background()
	record := testHandoffRecord(t, 10)

	created, err := store.Save(ctx, record)
	if err != nil {
		t.Fatalf("first Save() error = %v", err)
	}
	if created.Version != 1 {
		t.Fatalf("created revision = %d, want 1", created.Version)
	}

	updated, err := store.Save(ctx, created)
	if err != nil {
		t.Fatalf("second Save() error = %v", err)
	}
	if updated.Version != 2 {
		t.Fatalf("updated revision = %d, want 2", updated.Version)
	}
	// The returned record must be usable directly for the next transition.
	if _, err := store.Save(ctx, updated); err != nil {
		t.Fatalf("chained Save() error = %v", err)
	}
}
