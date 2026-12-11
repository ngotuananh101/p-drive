package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"app/services/uploads"
)

var (
	chunkUploadStart               = time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	chunkUploadNow                 = chunkUploadStart.Add(time.Hour)
	chunkUploadToken               = "0123456789abcdef0123456789abcdef"
	chunkUploadReservationID int64 = 7
	chunkUploadBody                = "data"
)

// chunkUploadReservation is the pinned reservation the factory resolves for the
// intake our fixtures record. It authorizes exactly the write the worker makes.
func chunkUploadReservation(size int64) uploads.Reservation {
	completed := chunkUploadStart.Add(5 * time.Minute)

	return uploads.Reservation{
		ID:                  7,
		UserID:              3,
		ConnectionID:        9,
		Provider:            "s3",
		Transport:           uploads.TransportProxy,
		Name:                "clip.bin",
		DestinationRef:      "files-bucket/clip.bin",
		SizeBytes:           size,
		ContentType:         "application/octet-stream",
		Nonce:               "nonce-7",
		Status:              uploads.StatusPending,
		CompletionAttempted: &completed,
		ExpiresAt:           chunkUploadStart.Add(10 * time.Minute),
		CreatedAt:           chunkUploadStart,
		UpdatedAt:           chunkUploadStart,
	}
}

// queuedChunkUpload builds the durable queued intake the worker will claim.
// The manifest already exactly covers the pinned size, as the handoff requires.
func queuedChunkUpload(t *testing.T, size int64) uploads.ChunkIntakeRecord {
	t.Helper()
	snapshot, err := uploads.NewChunkIntakeSnapshot(chunkUploadReservation(size), chunkUploadToken, chunkUploadStart)
	if err != nil {
		t.Fatalf("NewChunkIntakeSnapshot() error = %v", err)
	}
	record := uploads.NewChunkIntakeRecord(snapshot)
	count, err := uploads.ChunkCount(size)
	if err != nil {
		t.Fatalf("ChunkCount() error = %v", err)
	}
	for index := int64(0); index < count; index++ {
		length, err := uploads.ChunkLength(size, index)
		if err != nil {
			t.Fatalf("ChunkLength(%d) error = %v", index, err)
		}
		record.Manifest = append(record.Manifest, uploads.ChunkManifestEntry{Index: index, Length: length})
	}
	record, err = record.FinishIntake(chunkUploadStart.Add(time.Minute))
	if err != nil {
		t.Fatalf("FinishIntake() error = %v", err)
	}
	record.Version = 1

	return record
}

func cloneChunkUploadRecord(record uploads.ChunkIntakeRecord) uploads.ChunkIntakeRecord {
	clone := record
	if record.Snapshot.ParentID != nil {
		parentID := *record.Snapshot.ParentID
		clone.Snapshot.ParentID = &parentID
	}
	clone.Manifest = append([]uploads.ChunkManifestEntry(nil), record.Manifest...)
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

// fakeChunkUploadStore is the worker's in-memory queue. pending models the
// intake rows one claim scan returns; Save is a compare-and-set on Version, so
// two workers holding the same scan both claim locally but only one save wins.
type fakeChunkUploadStore struct {
	mu sync.Mutex

	rows    map[int64]uploads.ChunkIntakeRecord
	pending []uploads.ChunkIntakeRecord

	nextErr error
	saveErr error

	loads         int
	saveAttempts  int
	saveConflicts int
	verifiedSaves int
}

func newFakeChunkUploadStore(record uploads.ChunkIntakeRecord, workers int) *fakeChunkUploadStore {
	store := &fakeChunkUploadStore{rows: map[int64]uploads.ChunkIntakeRecord{}}
	store.rows[record.Snapshot.ReservationID] = cloneChunkUploadRecord(record)
	for range workers {
		store.pending = append(store.pending, cloneChunkUploadRecord(record))
	}

	return store
}

func (f *fakeChunkUploadStore) NextQueued(context.Context) (uploads.ChunkIntakeRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nextErr != nil {
		return uploads.ChunkIntakeRecord{}, false, f.nextErr
	}
	if len(f.pending) == 0 {
		return uploads.ChunkIntakeRecord{}, false, nil
	}
	record := f.pending[0]
	f.pending = f.pending[1:]

	return record, true, nil
}

func (f *fakeChunkUploadStore) Load(_ context.Context, userID, connectionID, reservationID int64) (uploads.ChunkIntakeRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loads++
	record, ok := f.rows[reservationID]
	if !ok || record.Snapshot.UserID != userID || record.Snapshot.ConnectionID != connectionID {
		return uploads.ChunkIntakeRecord{}, false, nil
	}

	return cloneChunkUploadRecord(record), true, nil
}

func (f *fakeChunkUploadStore) Save(_ context.Context, record uploads.ChunkIntakeRecord) (uploads.ChunkIntakeRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveAttempts++
	if f.saveErr != nil {
		return uploads.ChunkIntakeRecord{}, f.saveErr
	}
	id := record.Snapshot.ReservationID
	stored, exists := f.rows[id]
	if exists && record.Version != stored.Version {
		f.saveConflicts++

		return uploads.ChunkIntakeRecord{}, fmt.Errorf("%w: stored revision %d, saved revision %d", uploads.ErrChunkIntakeRevision, stored.Version, record.Version)
	}
	if !exists && record.Version != 0 {
		f.saveConflicts++

		return uploads.ChunkIntakeRecord{}, fmt.Errorf("%w: no stored record at revision %d", uploads.ErrChunkIntakeRevision, record.Version)
	}
	saved := cloneChunkUploadRecord(record)
	saved.Version = record.Version + 1
	if saved.Status == uploads.ChunkIntakeVerified {
		f.verifiedSaves++
	}
	f.rows[id] = saved

	return cloneChunkUploadRecord(saved), nil
}

func (f *fakeChunkUploadStore) stored(t *testing.T, reservationID int64) uploads.ChunkIntakeRecord {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	record, ok := f.rows[reservationID]
	if !ok {
		t.Fatalf("no stored intake for reservation %d", reservationID)
	}

	return cloneChunkUploadRecord(record)
}

func (f *fakeChunkUploadStore) conflicts() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.saveConflicts
}

// fakeChunkUploadTransport is the injected stream transport. It records the
// pinned reservation it received and, on success, consumes the reader so the
// body the worker produced can be asserted.
type fakeChunkUploadTransport struct {
	mu sync.Mutex

	writeErr    error
	writes      int
	body        []byte
	reservation uploads.Reservation
}

var _ uploads.StreamTransport = (*fakeChunkUploadTransport)(nil)

func (f *fakeChunkUploadTransport) Kind() uploads.TransportKind { return uploads.TransportProxy }

func (f *fakeChunkUploadTransport) Write(_ context.Context, reservation uploads.Reservation, body io.Reader) (uploads.ObjectMetadata, error) {
	f.mu.Lock()
	f.writes++
	f.reservation = reservation
	writeErr := f.writeErr
	f.mu.Unlock()
	if writeErr != nil {
		return uploads.ObjectMetadata{}, writeErr
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return uploads.ObjectMetadata{}, err
	}
	f.mu.Lock()
	f.body = data
	f.mu.Unlock()

	return uploads.ObjectMetadata{
		SizeBytes:   reservation.SizeBytes,
		ContentType: reservation.ContentType,
		Nonce:       reservation.Nonce,
		ProviderRef: reservation.DestinationRef,
	}, nil
}

func (f *fakeChunkUploadTransport) Stat(context.Context, uploads.Reservation) (uploads.ObjectMetadata, error) {
	return uploads.ObjectMetadata{}, errors.New("stat is not used by the chunk worker")
}

func (f *fakeChunkUploadTransport) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.writes
}

func (f *fakeChunkUploadTransport) writtenBody() string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return string(f.body)
}

func (f *fakeChunkUploadTransport) writtenReservation() uploads.Reservation {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.reservation
}

type fakeChunkUploadFactory struct {
	mu sync.Mutex

	target ChunkUploadTarget
	err    error
	calls  int
}

var _ ChunkUploadFactory = (*fakeChunkUploadFactory)(nil)

func (f *fakeChunkUploadFactory) Open(context.Context, uploads.ChunkIntakeRecord) (ChunkUploadTarget, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++

	return f.target, f.err
}

func (f *fakeChunkUploadFactory) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.calls
}

type chunkUploadHarness struct {
	root      string
	store     *fakeChunkUploadStore
	factory   *fakeChunkUploadFactory
	transport *fakeChunkUploadTransport
}

// newChunkUploadHarness wires one worker against fakes. sizes above zero stage
// exactly one chunk holding chunkUploadBody; every test uses that one chunk.
func newChunkUploadHarness(t *testing.T, size int64, workers int) *chunkUploadHarness {
	t.Helper()

	return newChunkUploadHarnessForRecord(t, queuedChunkUpload(t, size), workers)
}

func newChunkUploadHarnessForRecord(t *testing.T, record uploads.ChunkIntakeRecord, workers int) *chunkUploadHarness {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatalf("chmod spool root: %v", err)
	}
	spool, err := uploads.NewChunkSpool(root)
	if err != nil {
		t.Fatalf("NewChunkSpool() error = %v", err)
	}
	t.Cleanup(func() { _ = spool.Close() })
	if record.Snapshot.SizeBytes > 0 {
		sum := sha256.Sum256([]byte(chunkUploadBody))
		if _, err := spool.Stage(context.Background(), uploads.StageChunkRequest{
			UploadID:  chunkUploadToken,
			SizeBytes: record.Snapshot.SizeBytes,
			Index:     0,
			SHA256:    hex.EncodeToString(sum[:]),
			Body:      strings.NewReader(chunkUploadBody),
		}); err != nil {
			t.Fatalf("Stage() error = %v", err)
		}
	}
	transport := &fakeChunkUploadTransport{}
	store := newFakeChunkUploadStore(record, workers)
	factory := &fakeChunkUploadFactory{target: ChunkUploadTarget{
		Reservation: chunkUploadReservation(record.Snapshot.SizeBytes),
		Transport:   transport,
		Spool:       spool,
	}}
	previous := DefaultChunkUploadWorker
	DefaultChunkUploadWorker = &ChunkUploadWorker{
		Queue:   store,
		Factory: factory,
		Now:     func(context.Context) time.Time { return chunkUploadNow },
	}
	t.Cleanup(func() { DefaultChunkUploadWorker = previous })

	return &chunkUploadHarness{root: root, store: store, factory: factory, transport: transport}
}

func TestRunChunkUploadRecordsTheProviderOutcome(t *testing.T) {
	cases := []struct {
		name       string
		writeErr   error
		wantStatus uploads.ChunkIntakeStatus
		wantCode   string
	}{
		{name: "verified success", writeErr: nil, wantStatus: uploads.ChunkIntakeVerified},
		{name: "ambiguous outcome", writeErr: fmt.Errorf("%w: response lost", uploads.ErrAmbiguousOutcome), wantStatus: uploads.ChunkIntakeUnconfirmed},
		{name: "unknown provider error", writeErr: errors.New("provider connection dropped"), wantStatus: uploads.ChunkIntakeUnconfirmed},
		{name: "definitive failure", writeErr: uploads.ErrDestinationConflict, wantStatus: uploads.ChunkIntakeFailed, wantCode: "conflict"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			harness := newChunkUploadHarness(t, 4, 1)
			harness.transport.writeErr = tc.writeErr

			claimed, err := RunChunkUpload(context.Background())
			if err != nil {
				t.Fatalf("RunChunkUpload() error = %v", err)
			}
			if !claimed {
				t.Fatal("RunChunkUpload() claimed = false, want true")
			}
			stored := harness.store.stored(t, chunkUploadReservationID)
			if stored.Status != tc.wantStatus {
				t.Fatalf("status = %q, want %q", stored.Status, tc.wantStatus)
			}
			if stored.FailureCode != tc.wantCode {
				t.Fatalf("failure code = %q, want %q", stored.FailureCode, tc.wantCode)
			}
			if stored.ProviderClaim == nil {
				t.Fatal("provider claim was not persisted")
			}
			if got := harness.transport.writeCount(); got != 1 {
				t.Fatalf("provider writes = %d, want exactly 1", got)
			}
		})
	}
}

func TestRunChunkUploadMarksVerifiedOnceWithThePinnedWrite(t *testing.T) {
	harness := newChunkUploadHarness(t, 4, 1)

	claimed, err := RunChunkUpload(context.Background())
	if err != nil || !claimed {
		t.Fatalf("RunChunkUpload() = %v, %v; want true, nil", claimed, err)
	}
	stored := harness.store.stored(t, chunkUploadReservationID)
	if stored.Status != uploads.ChunkIntakeVerified {
		t.Fatalf("status = %q, want verified", stored.Status)
	}
	if got := harness.store.verifiedSaves; got != 1 {
		t.Fatalf("verified saves = %d, want exactly 1", got)
	}
	if got := harness.transport.writeCount(); got != 1 {
		t.Fatalf("provider writes = %d, want exactly 1", got)
	}
	if got := harness.transport.writtenBody(); got != chunkUploadBody {
		t.Fatalf("streamed body = %q, want %q", got, chunkUploadBody)
	}
	written := harness.transport.writtenReservation()
	if written.Name != "clip.bin" || written.SizeBytes != 4 || written.ContentType != "application/octet-stream" || written.DestinationRef != "files-bucket/clip.bin" {
		t.Fatalf("written reservation = %+v, want the pinned destination, name, content type, and size", written)
	}
}

func TestRunChunkUploadNeverRetriesAnAmbiguousWrite(t *testing.T) {
	harness := newChunkUploadHarness(t, 4, 1)
	harness.transport.writeErr = fmt.Errorf("%w: connection reset", uploads.ErrAmbiguousOutcome)

	if claimed, err := RunChunkUpload(context.Background()); err != nil || !claimed {
		t.Fatalf("RunChunkUpload() = %v, %v; want true, nil", claimed, err)
	}
	if stored := harness.store.stored(t, chunkUploadReservationID); stored.Status != uploads.ChunkIntakeUnconfirmed {
		t.Fatalf("status = %q, want unconfirmed", stored.Status)
	}
	claimed, err := RunChunkUpload(context.Background())
	if err != nil || claimed {
		t.Fatalf("second RunChunkUpload() = %v, %v; want false, nil", claimed, err)
	}
	if got := harness.transport.writeCount(); got != 1 {
		t.Fatalf("provider writes = %d, want the ambiguous write to stay un-retried", got)
	}
}

func TestRunChunkUploadClaimsTheProviderWriteOnce(t *testing.T) {
	harness := newChunkUploadHarness(t, 4, 2)

	first, err := RunChunkUpload(context.Background())
	if err != nil || !first {
		t.Fatalf("first RunChunkUpload() = %v, %v; want true, nil", first, err)
	}
	second, err := RunChunkUpload(context.Background())
	if err != nil {
		t.Fatalf("second RunChunkUpload() error = %v", err)
	}
	if second {
		t.Fatal("second RunChunkUpload() claimed = true, want false for the losing worker")
	}
	stored := harness.store.stored(t, chunkUploadReservationID)
	if stored.Status != uploads.ChunkIntakeVerified {
		t.Fatalf("status = %q, want the winner's verified state", stored.Status)
	}
	if got := harness.store.conflicts(); got != 1 {
		t.Fatalf("revision conflicts = %d, want exactly 1 losing claim", got)
	}
	if got := harness.store.verifiedSaves; got != 1 {
		t.Fatalf("verified saves = %d, want exactly 1", got)
	}
	if got := harness.transport.writeCount(); got != 1 {
		t.Fatalf("provider writes = %d, want exactly 1", got)
	}
}

func TestRunChunkUploadZeroByteUploadDoesNotTouchTheSpool(t *testing.T) {
	harness := newChunkUploadHarness(t, 0, 1)

	claimed, err := RunChunkUpload(context.Background())
	if err != nil || !claimed {
		t.Fatalf("RunChunkUpload() = %v, %v; want true, nil", claimed, err)
	}
	if stored := harness.store.stored(t, chunkUploadReservationID); stored.Status != uploads.ChunkIntakeVerified {
		t.Fatalf("status = %q, want verified", stored.Status)
	}
	if got := harness.transport.writtenBody(); got != "" {
		t.Fatalf("streamed body = %q, want an empty body", got)
	}
	if got := harness.transport.writeCount(); got != 1 {
		t.Fatalf("provider writes = %d, want exactly 1", got)
	}
	entries, err := os.ReadDir(harness.root)
	if err != nil {
		t.Fatalf("read spool root: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("spool entries = %d, want the zero-byte upload to leave the spool untouched", len(entries))
	}
}

func TestRunChunkUploadRequeuesWhenTheChunkReaderIsUnavailable(t *testing.T) {
	record := queuedChunkUpload(t, 4)
	record.Snapshot.SpoolToken = "not-a-spool-token"
	harness := newChunkUploadHarnessForRecord(t, record, 1)

	claimed, err := RunChunkUpload(context.Background())
	if err != nil || !claimed {
		t.Fatalf("RunChunkUpload() = %v, %v; want true, nil", claimed, err)
	}
	stored := harness.store.stored(t, chunkUploadReservationID)
	// Nothing reached the provider, so the handoff survives for another attempt
	// instead of being consumed as a failure.
	if stored.Status != uploads.ChunkIntakeQueued || stored.ProviderClaim != nil {
		t.Fatalf("status = %q claim = %+v, want queued without a claim", stored.Status, stored.ProviderClaim)
	}
	if got := harness.transport.writeCount(); got != 0 {
		t.Fatalf("provider writes = %d, want no provider call", got)
	}
	if got := harness.factory.callCount(); got != 1 {
		t.Fatalf("factory calls = %d, want the owned transport resolved once", got)
	}
}

func TestRunChunkUploadCallsTheProviderAtMostOncePerIntake(t *testing.T) {
	cases := []struct {
		name     string
		writeErr error
	}{
		{name: "verified", writeErr: nil},
		{name: "ambiguous", writeErr: fmt.Errorf("%w: lost", uploads.ErrAmbiguousOutcome)},
		{name: "definitive", writeErr: uploads.ErrPartMismatch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			harness := newChunkUploadHarness(t, 4, 1)
			harness.transport.writeErr = tc.writeErr
			for range 3 {
				if _, err := RunChunkUpload(context.Background()); err != nil {
					t.Fatalf("RunChunkUpload() error = %v", err)
				}
			}
			if got := harness.transport.writeCount(); got > 1 {
				t.Fatalf("provider writes = %d, want at most 1 per intake", got)
			}
		})
	}
}

func TestRunChunkUploadFailsClosedWithoutWiring(t *testing.T) {
	previous := DefaultChunkUploadWorker
	DefaultChunkUploadWorker = nil
	t.Cleanup(func() { DefaultChunkUploadWorker = previous })
	if claimed, err := RunChunkUpload(context.Background()); err == nil || claimed {
		t.Fatalf("RunChunkUpload() = %v, %v; want false and an unwired error", claimed, err)
	}
}

func TestRunChunkUploadRecoversAnAbandonedClaimAsUnconfirmed(t *testing.T) {
	record := queuedChunkUpload(t, 4)
	record.Status = uploads.ChunkIntakeTransferring
	record.ProviderClaim = &uploads.ChunkProviderClaim{ClaimedAt: chunkUploadNow.Add(-13 * time.Hour)}
	harness := newChunkUploadHarnessForRecord(t, record, 1)

	claimed, err := RunChunkUpload(context.Background())
	if err != nil || !claimed {
		t.Fatalf("RunChunkUpload() = %v, %v; want true, nil", claimed, err)
	}
	stored := harness.store.stored(t, chunkUploadReservationID)
	// The abandoned worker may have reached the provider, so recovery records an
	// unconfirmed outcome and never re-sends the file.
	if stored.Status != uploads.ChunkIntakeUnconfirmed {
		t.Fatalf("status = %q, want unconfirmed", stored.Status)
	}
	if got := harness.transport.writeCount(); got != 0 {
		t.Fatalf("provider writes = %d, want no provider call during recovery", got)
	}
}

func TestRunChunkUploadLeavesAFreshClaimToItsWorker(t *testing.T) {
	record := queuedChunkUpload(t, 4)
	record.Status = uploads.ChunkIntakeTransferring
	record.ProviderClaim = &uploads.ChunkProviderClaim{ClaimedAt: chunkUploadNow.Add(-time.Hour)}
	harness := newChunkUploadHarnessForRecord(t, record, 1)

	claimed, err := RunChunkUpload(context.Background())
	if err != nil || !claimed {
		t.Fatalf("RunChunkUpload() = %v, %v; want true, nil", claimed, err)
	}
	stored := harness.store.stored(t, chunkUploadReservationID)
	if stored.Status != uploads.ChunkIntakeTransferring {
		t.Fatalf("status = %q, want transferring", stored.Status)
	}
	if got := harness.transport.writeCount(); got != 0 {
		t.Fatalf("provider writes = %d, want the active worker to keep ownership", got)
	}
}
