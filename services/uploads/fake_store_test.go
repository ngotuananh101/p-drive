package uploads

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"
)

// fakeStore is an in-memory Store. It holds the fake connection lock for the
// whole callback, mirroring the production transaction, and records lock and
// create calls so tests can pin coordination points without a database. A
// callback error restores the row snapshot, mirroring Postgres rolling back
// every write in the transaction.
type fakeStore struct {
	mu sync.Mutex

	connection Connection
	parents    map[int64]Parent
	rows       map[int64]Reservation
	nextID     int64

	folderOps bool
	createErr error
	markErr   error

	// beforeLock runs after the connection lock is acquired and before the
	// callback starts. Tests use it to advance the clock while a caller waits
	// for the lock.
	beforeLock func()
	rollbacks  int

	lockCalls   int
	createCalls int
	expireCalls int
	markCalls   []string
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		connection: Connection{ID: 12, UserID: 7, Provider: "s3", Status: "active", Settings: `{"direct_upload":true}`},
		parents:    map[int64]Parent{},
		rows:       map[int64]Reservation{},
	}
}

func (f *fakeStore) WithConnectionLock(ctx context.Context, userID, connectionID int64, fn func(context.Context, Locked) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lockCalls++
	if f.connection.ID != connectionID || f.connection.UserID != userID {
		return ErrConnectionNotFound
	}
	if f.beforeLock != nil {
		f.beforeLock()
	}
	snapshot := f.snapshot()
	if err := fn(ctx, &fakeLocked{store: f}); err != nil {
		f.restore(snapshot)

		return err
	}

	return nil
}

// fakeSnapshot is the committed state a failed callback must roll back to.
type fakeSnapshot struct {
	rows   map[int64]Reservation
	nextID int64
}

// snapshot captures committed rows so a callback error can roll them back like
// the production transaction.
func (f *fakeStore) snapshot() fakeSnapshot {
	rows := make(map[int64]Reservation, len(f.rows))
	for id, row := range f.rows {
		rows[id] = cloneReservation(row)
	}

	return fakeSnapshot{rows: rows, nextID: f.nextID}
}

// restore replaces the rows and the id sequence after a failed callback.
func (f *fakeStore) restore(snapshot fakeSnapshot) {
	f.rows = snapshot.rows
	f.nextID = snapshot.nextID
	f.rollbacks++
}

// rollbackWrites returns how many times the fake restored a snapshot after a
// failed callback.
func (f *fakeStore) rollbackWrites() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.rollbacks
}

func (f *fakeStore) reservation(id int64) (Reservation, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[id]

	return cloneReservation(row), ok
}

func (f *fakeStore) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.rows)
}

type fakeLocked struct {
	store *fakeStore
}

func (f *fakeStore) markError() error { return f.markErr }

func (l *fakeLocked) Connection() Connection { return l.store.connection }

func (l *fakeLocked) HasActiveFolderOperations(context.Context) (bool, error) {
	return l.store.folderOps, nil
}

func (l *fakeLocked) HasLivePending(_ context.Context, at time.Time) (bool, error) {
	for _, row := range l.store.rows {
		if row.ConnectionID == l.store.connection.ID && mutationBlocked(row, at) {
			return true, nil
		}
	}

	return false, nil
}

func (l *fakeLocked) ExpirePendingDestination(_ context.Context, parentID *int64, name string, at time.Time) (int64, error) {
	l.store.expireCalls++
	var count int64
	for id, row := range l.store.rows {
		if row.ConnectionID != l.store.connection.ID || row.Name != name || !sameParent(row.ParentID, parentID) || !expirable(row, at) {
			continue
		}
		row.Status = StatusExpired
		row.UpdatedAt = at
		l.store.rows[id] = row
		count++
	}

	return count, nil
}

func (l *fakeLocked) FindByIdempotencyKey(_ context.Context, key string) (Reservation, bool, error) {
	for _, row := range l.store.rows {
		if row.UserID == l.store.connection.UserID && row.ConnectionID == l.store.connection.ID && row.IdempotencyKey == key {
			return cloneReservation(row), true, nil
		}
	}

	return Reservation{}, false, nil
}

func (l *fakeLocked) FindPendingDestination(_ context.Context, parentID *int64, name string, at time.Time) (Reservation, bool, error) {
	ids := make([]int64, 0, len(l.store.rows))
	for id := range l.store.rows {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		row := l.store.rows[id]
		if row.ConnectionID == l.store.connection.ID && row.Name == name && sameParent(row.ParentID, parentID) && mutationBlocked(row, at) {
			return cloneReservation(row), true, nil
		}
	}

	return Reservation{}, false, nil
}

func (l *fakeLocked) ParentSnapshot(_ context.Context, parentID int64) (Parent, error) {
	parent, ok := l.store.parents[parentID]
	if !ok {
		return Parent{}, ErrParentNotFound
	}

	return parent, nil
}

func (l *fakeLocked) CreateReservation(_ context.Context, reservation Reservation) (Reservation, error) {
	l.store.createCalls++
	if l.store.createErr != nil {
		return Reservation{}, l.store.createErr
	}
	for _, row := range l.store.rows {
		if reservation.IdempotencyKey != "" && row.UserID == reservation.UserID && row.ConnectionID == reservation.ConnectionID && row.IdempotencyKey == reservation.IdempotencyKey {
			return Reservation{}, ErrUniqueConflict
		}
		if row.Nonce == reservation.Nonce {
			return Reservation{}, ErrUniqueConflict
		}
		if row.ConnectionID == reservation.ConnectionID && row.Status == StatusPending && row.Name == reservation.Name && sameParent(row.ParentID, reservation.ParentID) {
			return Reservation{}, ErrUniqueConflict
		}
	}
	l.store.nextID++
	reservation.ID = l.store.nextID
	if reservation.Status == "" {
		reservation.Status = StatusPending
	}
	l.store.rows[reservation.ID] = cloneReservation(reservation)

	return cloneReservation(reservation), nil
}

func (l *fakeLocked) FindReservation(_ context.Context, id int64) (Reservation, error) {
	row, ok := l.store.rows[id]
	if !ok || row.ConnectionID != l.store.connection.ID {
		return Reservation{}, ErrReservationNotFound
	}

	return cloneReservation(row), nil
}

func (l *fakeLocked) MarkInitiationAttempted(_ context.Context, id int64, at time.Time) (bool, error) {
	if err := l.store.markError(); err != nil {
		return false, err
	}
	row, ok := l.store.rows[id]
	if !ok || row.Status != StatusPending || row.InitiationAttemptedAt != nil || !row.ExpiresAt.After(at) {
		return false, nil
	}
	initiatedAt := at
	row.InitiationAttemptedAt = &initiatedAt
	row.UpdatedAt = at
	l.store.rows[id] = row
	l.store.markCalls = append(l.store.markCalls, "initiation")

	return true, nil
}

func (l *fakeLocked) MarkMultipartSession(_ context.Context, id int64, sessionID string, initiatedAt, at time.Time) (bool, error) {
	if err := l.store.markError(); err != nil {
		return false, err
	}
	row, ok := l.store.rows[id]
	if !ok || row.Status != StatusPending || row.ProviderUploadID != "" ||
		row.InitiationAttemptedAt == nil || !row.InitiationAttemptedAt.Equal(initiatedAt) {
		return false, nil
	}
	row.ProviderUploadID = sessionID
	row.UpdatedAt = at
	l.store.rows[id] = row
	l.store.markCalls = append(l.store.markCalls, "session")

	return true, nil
}

func (l *fakeLocked) MarkCompletionAttempted(_ context.Context, id int64, at time.Time) (bool, error) {
	if err := l.store.markError(); err != nil {
		return false, err
	}
	row, ok := l.store.rows[id]
	if !ok || row.Status != StatusPending || row.CompletionAttempted != nil || !row.ExpiresAt.After(at) {
		return false, nil
	}
	attemptedAt := at
	row.CompletionAttempted = &attemptedAt
	row.UpdatedAt = at
	l.store.rows[id] = row
	l.store.markCalls = append(l.store.markCalls, "attempt")

	return true, nil
}

func (l *fakeLocked) MarkCompleted(_ context.Context, id int64, itemID int64, at time.Time) (bool, error) {
	if err := l.store.markError(); err != nil {
		return false, err
	}
	row, ok := l.store.rows[id]
	if !ok || row.Status != StatusPending || row.CompletionAttempted == nil {
		return false, nil
	}
	completedAt := at
	row.Status = StatusCompleted
	row.CompletedAt = &completedAt
	row.ItemID = &itemID
	row.UpdatedAt = at
	l.store.rows[id] = row
	l.store.markCalls = append(l.store.markCalls, "completed")

	return true, nil
}

func (l *fakeLocked) MarkAborted(_ context.Context, id int64, reason string, at time.Time) (bool, error) {
	if err := l.store.markError(); err != nil {
		return false, err
	}
	row, ok := l.store.rows[id]
	if !ok || row.Status != StatusPending {
		return false, nil
	}
	row.Status = StatusAborted
	row.FailureCode = reason
	row.UpdatedAt = at
	l.store.rows[id] = row
	l.store.markCalls = append(l.store.markCalls, "aborted")

	return true, nil
}

func (l *fakeLocked) MarkExpired(_ context.Context, id int64, at time.Time) (bool, error) {
	if err := l.store.markError(); err != nil {
		return false, err
	}
	row, ok := l.store.rows[id]
	if !ok || row.Status != StatusPending {
		return false, nil
	}
	row.Status = StatusExpired
	row.UpdatedAt = at
	l.store.rows[id] = row
	l.store.markCalls = append(l.store.markCalls, "expired")

	return true, nil
}

func (l *fakeLocked) ExpireStale(_ context.Context, at time.Time) (int64, error) {
	l.store.expireCalls++
	var count int64
	for id, row := range l.store.rows {
		if row.ConnectionID != l.store.connection.ID || !expirable(row, at) {
			continue
		}
		row.Status = StatusExpired
		row.UpdatedAt = at
		l.store.rows[id] = row
		count++
	}

	return count, nil
}

func cloneReservation(row Reservation) Reservation {
	clone := row
	if row.ParentID != nil {
		parentID := *row.ParentID
		clone.ParentID = &parentID
	}
	if row.InitiationAttemptedAt != nil {
		initiatedAt := *row.InitiationAttemptedAt
		clone.InitiationAttemptedAt = &initiatedAt
	}
	if row.CompletionAttempted != nil {
		attemptedAt := *row.CompletionAttempted
		clone.CompletionAttempted = &attemptedAt
	}
	if row.CompletedAt != nil {
		completedAt := *row.CompletedAt
		clone.CompletedAt = &completedAt
	}
	if row.ItemID != nil {
		itemID := *row.ItemID
		clone.ItemID = &itemID
	}

	return clone
}

func TestFakeStoreRollsBackWritesOnCallbackError(t *testing.T) {
	store := newFakeStore()
	boom := errors.New("transaction aborted")
	err := store.WithConnectionLock(context.Background(), 7, 12, func(_ context.Context, tx Locked) error {
		if _, err := tx.CreateReservation(context.Background(), Reservation{
			UserID: 7, ConnectionID: 12, Provider: "s3", Transport: TransportProxy,
			Name: "rolled-back.txt", ContentType: "text/plain", Nonce: "nonce", IdempotencyKey: "rolled-back",
			Status: StatusPending, ExpiresAt: testNow.Add(time.Minute), CreatedAt: testNow, UpdatedAt: testNow,
		}); err != nil {
			return err
		}

		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("WithConnectionLock() error = %v, want the callback error", err)
	}
	if store.count() != 0 {
		t.Fatalf("rows after rollback = %d, want 0", store.count())
	}
	if store.nextID != 0 {
		t.Errorf("nextID after rollback = %d, want the snapshot value", store.nextID)
	}
	if store.rollbackWrites() != 1 {
		t.Errorf("rollbacks = %d, want 1", store.rollbackWrites())
	}
}

func TestFakeStoreKeepsWritesAfterSuccessfulCallback(t *testing.T) {
	store := newFakeStore()
	err := store.WithConnectionLock(context.Background(), 7, 12, func(_ context.Context, tx Locked) error {
		_, err := tx.CreateReservation(context.Background(), Reservation{
			UserID: 7, ConnectionID: 12, Provider: "s3", Transport: TransportProxy,
			Name: "kept.txt", ContentType: "text/plain", Nonce: "nonce", IdempotencyKey: "kept",
			Status: StatusPending, ExpiresAt: testNow.Add(time.Minute), CreatedAt: testNow, UpdatedAt: testNow,
		})

		return err
	})
	if err != nil || store.count() != 1 {
		t.Fatalf("committed rows = %d, err = %v; want 1, nil", store.count(), err)
	}
	if store.rollbackWrites() != 0 {
		t.Errorf("rollbacks = %d, want 0", store.rollbackWrites())
	}
}
