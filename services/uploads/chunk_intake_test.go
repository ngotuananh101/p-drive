package uploads

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

// testIntakeReservation is a valid proxy reservation used to pin an intake.
func testIntakeReservation() Reservation {
	parent := int64(42)

	return Reservation{
		ID:             7,
		UserID:         3,
		ConnectionID:   9,
		Provider:       "s3",
		Transport:      TransportProxy,
		ParentID:       &parent,
		ParentRef:      "folder-ref",
		Name:           "file.bin",
		DestinationRef: "folder-ref/file.bin",
		SizeBytes:      3*MaxChunkBytes + 5,
		ExpiresAt:      time.Date(2026, 12, 11, 10, 10, 0, 0, time.UTC),
	}
}

const testSpoolToken = "0123456789abcdef0123456789abcdef"

func TestChunkIntakeSnapshotPinsReservationIdentity(t *testing.T) {
	reservation := testIntakeReservation()
	startedAt := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	snapshot, err := NewChunkIntakeSnapshot(reservation, testSpoolToken, startedAt)
	if err != nil {
		t.Fatalf("NewChunkIntakeSnapshot() error = %v", err)
	}

	if snapshot.ReservationID != reservation.ID ||
		snapshot.UserID != reservation.UserID ||
		snapshot.ConnectionID != reservation.ConnectionID ||
		snapshot.Provider != reservation.Provider ||
		snapshot.Name != reservation.Name ||
		snapshot.ParentRef != reservation.ParentRef ||
		snapshot.DestinationRef != reservation.DestinationRef ||
		snapshot.SizeBytes != reservation.SizeBytes ||
		snapshot.SpoolToken != testSpoolToken {
		t.Fatalf("snapshot did not pin the reservation identity: %+v", snapshot)
	}
	if snapshot.ParentID == nil || *snapshot.ParentID != *reservation.ParentID {
		t.Fatalf("snapshot parent ID = %v, want %d", snapshot.ParentID, *reservation.ParentID)
	}
	if !snapshot.ExpiresAt.Equal(startedAt.Add(ChunkIntakeTTL)) {
		t.Fatalf("snapshot expiry = %v, want %v", snapshot.ExpiresAt, startedAt.Add(ChunkIntakeTTL))
	}
	if !snapshot.ExpiresAt.Equal(startedAt.Add(24 * time.Hour)) {
		t.Fatalf("snapshot expiry = %v, want the 24 hour ceiling", snapshot.ExpiresAt)
	}
	if !snapshot.StartedAt.Equal(startedAt) {
		t.Fatalf("snapshot start = %v, want the reservation start %v", snapshot.StartedAt, startedAt)
	}
	if err := snapshot.ValidateExpiry(); err != nil {
		t.Fatalf("snapshot expiry is not anchored to its start: %v", err)
	}

	// The snapshot owns its parent pointer, so later mutation of the
	// reservation cannot change the pinned destination.
	*reservation.ParentID = 99
	if *snapshot.ParentID != 42 {
		t.Fatalf("snapshot parent ID changed with the reservation: %d", *snapshot.ParentID)
	}
	if snapshot.ExpiresAt.Equal(reservation.ExpiresAt) {
		t.Fatalf("intake expiry must not be the short reservation window")
	}
}

func TestChunkIntakeSnapshotAllowsAZeroByteUpload(t *testing.T) {
	reservation := testIntakeReservation()
	reservation.SizeBytes = 0

	snapshot, err := NewChunkIntakeSnapshot(reservation, testSpoolToken, time.Now())
	if err != nil {
		t.Fatalf("NewChunkIntakeSnapshot() for a zero-byte upload error = %v", err)
	}
	if snapshot.SizeBytes != 0 {
		t.Fatalf("snapshot size = %d, want 0", snapshot.SizeBytes)
	}
}

func TestChunkIntakeSnapshotExpiryIsAnchoredToTheStart(t *testing.T) {
	startedAt := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	for _, test := range []struct {
		name      string
		startedAt time.Time
		expiresAt time.Time
		wantErr   bool
	}{
		{name: "exact 24 hour ceiling", startedAt: startedAt, expiresAt: startedAt.Add(ChunkIntakeTTL)},
		// The migration allows any earlier deadline, so a drift earlier must
		// load instead of failing the queue scan forever.
		{name: "earlier deadline", startedAt: startedAt, expiresAt: startedAt.Add(10 * time.Minute)},
		{name: "one second before the ceiling", startedAt: startedAt, expiresAt: startedAt.Add(ChunkIntakeTTL - time.Second)},
		{name: "deadline at the start", startedAt: startedAt, expiresAt: startedAt, wantErr: true},
		{name: "deadline before the start", startedAt: startedAt, expiresAt: startedAt.Add(-time.Second), wantErr: true},
		{name: "longer window", startedAt: startedAt, expiresAt: startedAt.Add(ChunkIntakeTTL + time.Second), wantErr: true},
		{name: "deadline from an earlier start", startedAt: startedAt.Add(-time.Hour), expiresAt: startedAt.Add(ChunkIntakeTTL), wantErr: true},
		{name: "missing start", expiresAt: startedAt.Add(ChunkIntakeTTL), wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			snapshot := ChunkIntakeSnapshot{StartedAt: test.startedAt, ExpiresAt: test.expiresAt}
			err := snapshot.ValidateExpiry()
			if test.wantErr {
				if !errors.Is(err, ErrInvalidChunkIntake) {
					t.Fatalf("ValidateExpiry() error = %v, want ErrInvalidChunkIntake", err)
				}

				return
			}
			if err != nil {
				t.Fatalf("ValidateExpiry() error = %v", err)
			}
		})
	}
}

func TestChunkIntakeSnapshotRejectsInvalidIdentity(t *testing.T) {
	startedAt := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	for _, test := range []struct {
		name       string
		mutate     func(*Reservation)
		spoolToken string
		startedAt  *time.Time
	}{
		{name: "missing reservation", mutate: func(r *Reservation) { r.ID = 0 }},
		{name: "missing user", mutate: func(r *Reservation) { r.UserID = 0 }},
		{name: "missing connection", mutate: func(r *Reservation) { r.ConnectionID = 0 }},
		{name: "missing provider", mutate: func(r *Reservation) { r.Provider = "" }},
		{name: "padded provider", mutate: func(r *Reservation) { r.Provider = "  " }},
		{name: "invalid name", mutate: func(r *Reservation) { r.Name = "../file.bin" }},
		{name: "name too long", mutate: func(r *Reservation) { r.Name = strings.Repeat("a", MaxNameBytes+1) }},
		{name: "negative size", mutate: func(r *Reservation) { r.SizeBytes = -1 }},
		{name: "multipart transport", mutate: func(r *Reservation) { r.Transport = TransportMultipart }},
		{name: "unknown transport", mutate: func(r *Reservation) { r.Transport = TransportKind("other") }},
		{name: "uppercase spool token", spoolToken: strings.ToUpper(testSpoolToken)},
		{name: "short spool token", spoolToken: testSpoolToken[:31]},
		{name: "path spool token", spoolToken: strings.Repeat("../", 16)},
		{name: "missing start time", startedAt: &time.Time{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			reservation := testIntakeReservation()
			if test.mutate != nil {
				test.mutate(&reservation)
			}
			token := testSpoolToken
			if test.spoolToken != "" {
				token = test.spoolToken
			}
			start := startedAt
			if test.startedAt != nil {
				start = *test.startedAt
			}

			if _, err := NewChunkIntakeSnapshot(reservation, token, start); !errors.Is(err, ErrInvalidChunkIntake) {
				t.Fatalf("NewChunkIntakeSnapshot() error = %v, want ErrInvalidChunkIntake", err)
			}
		})
	}
}

func TestChunkManifestRequiresExactCoverage(t *testing.T) {
	emptyManifest := []ChunkManifestEntry(nil)
	shortLast := []ChunkManifestEntry{
		{Index: 0, Length: MaxChunkBytes},
		{Index: 1, Length: 5},
	}

	for _, test := range []struct {
		name    string
		size    int64
		entries []ChunkManifestEntry
		wantErr bool
	}{
		{name: "empty upload has no chunks", size: 0, entries: emptyManifest},
		{name: "empty upload accepts an empty slice", size: 0, entries: []ChunkManifestEntry{}},
		{name: "one byte", size: 1, entries: []ChunkManifestEntry{{Index: 0, Length: 1}}},
		{name: "exact chunk boundary", size: MaxChunkBytes, entries: []ChunkManifestEntry{{Index: 0, Length: MaxChunkBytes}}},
		{name: "two chunks unordered", size: MaxChunkBytes + 5, entries: []ChunkManifestEntry{
			{Index: 1, Length: 5},
			{Index: 0, Length: MaxChunkBytes},
		}},
		{name: "three chunks unordered", size: 2*MaxChunkBytes + 7, entries: []ChunkManifestEntry{
			{Index: 2, Length: 7},
			{Index: 0, Length: MaxChunkBytes},
			{Index: 1, Length: MaxChunkBytes},
		}},
		{name: "empty upload with a chunk", size: 0, entries: []ChunkManifestEntry{{Index: 0, Length: 0}}, wantErr: true},
		{name: "missing last chunk", size: MaxChunkBytes + 5, entries: []ChunkManifestEntry{{Index: 0, Length: MaxChunkBytes}}, wantErr: true},
		{name: "missing first chunk", size: MaxChunkBytes + 5, entries: []ChunkManifestEntry{{Index: 1, Length: 5}}, wantErr: true},
		{name: "duplicate index", size: MaxChunkBytes + 5, entries: []ChunkManifestEntry{
			{Index: 0, Length: MaxChunkBytes},
			{Index: 0, Length: MaxChunkBytes},
		}, wantErr: true},
		{name: "index outside the upload", size: 1, entries: []ChunkManifestEntry{{Index: 1, Length: 1}}, wantErr: true},
		{name: "negative index", size: 1, entries: []ChunkManifestEntry{{Index: -1, Length: 1}}, wantErr: true},
		{name: "short non-final chunk", size: MaxChunkBytes + 5, entries: []ChunkManifestEntry{
			{Index: 0, Length: MaxChunkBytes - 1},
			{Index: 1, Length: 6},
		}, wantErr: true},
		{name: "long final chunk", size: MaxChunkBytes + 5, entries: []ChunkManifestEntry{
			{Index: 0, Length: MaxChunkBytes},
			{Index: 1, Length: 6},
		}, wantErr: true},
		{name: "short final chunk", size: MaxChunkBytes + 6, entries: shortLast, wantErr: true},
		{name: "chunk length zero", size: 1, entries: []ChunkManifestEntry{{Index: 0, Length: 0}}, wantErr: true},
		{name: "negative size", size: -1, entries: nil, wantErr: true},
		{name: "huge pinned size needs no huge allocation", size: math.MaxInt64, entries: nil, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := VerifyChunkManifest(test.size, test.entries)
			if test.wantErr {
				if !errors.Is(err, ErrChunkManifest) {
					t.Fatalf("VerifyChunkManifest() error = %v, want ErrChunkManifest", err)
				}

				return
			}
			if err != nil {
				t.Fatalf("VerifyChunkManifest() error = %v", err)
			}
		})
	}
}

func TestChunkIntakeStatusesAreTypedAndClosed(t *testing.T) {
	for _, test := range []struct {
		status     ChunkIntakeStatus
		wantValid  bool
		wantTerm   bool
		wantCancel bool
	}{
		{status: ChunkIntakeReceiving, wantValid: true, wantCancel: true},
		{status: ChunkIntakeQueued, wantValid: true, wantCancel: true},
		{status: ChunkIntakeTransferring, wantValid: true},
		{status: ChunkIntakeVerified, wantValid: true, wantTerm: true},
		{status: ChunkIntakeCancelled, wantValid: true, wantTerm: true},
		{status: ChunkIntakeFailed, wantValid: true, wantTerm: true},
		{status: ChunkIntakeUnconfirmed, wantValid: true},
		{status: ChunkIntakeStatus("")},
		{status: ChunkIntakeStatus("done")},
	} {
		t.Run(string(test.status), func(t *testing.T) {
			if got := test.status.Valid(); got != test.wantValid {
				t.Fatalf("%q.Valid() = %v, want %v", test.status, got, test.wantValid)
			}
			if got := test.status.Terminal(); got != test.wantTerm {
				t.Fatalf("%q.Terminal() = %v, want %v", test.status, got, test.wantTerm)
			}
			if got := test.status.Cancellable(); got != test.wantCancel {
				t.Fatalf("%q.Cancellable() = %v, want %v", test.status, got, test.wantCancel)
			}
		})
	}
}

func TestChunkIntakeOnlyReceivingExpires(t *testing.T) {
	expiresAt := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	for _, test := range []struct {
		status ChunkIntakeStatus
		now    time.Time
		want   bool
	}{
		{status: ChunkIntakeReceiving, now: expiresAt.Add(-time.Nanosecond)},
		{status: ChunkIntakeReceiving, now: expiresAt, want: true},
		{status: ChunkIntakeReceiving, now: expiresAt.Add(time.Hour), want: true},
		{status: ChunkIntakeQueued, now: expiresAt.Add(1000 * time.Hour)},
		{status: ChunkIntakeTransferring, now: expiresAt.Add(1000 * time.Hour)},
		{status: ChunkIntakeVerified, now: expiresAt.Add(1000 * time.Hour)},
		{status: ChunkIntakeUnconfirmed, now: expiresAt.Add(1000 * time.Hour)},
		{status: ChunkIntakeCancelled, now: expiresAt.Add(1000 * time.Hour)},
		{status: ChunkIntakeFailed, now: expiresAt.Add(1000 * time.Hour)},
		{status: ChunkIntakeStatus("done"), now: expiresAt.Add(1000 * time.Hour)},
	} {
		t.Run(string(test.status), func(t *testing.T) {
			intake := ChunkIntake{
				Snapshot: ChunkIntakeSnapshot{ExpiresAt: expiresAt},
				Status:   test.status,
			}
			if got := intake.Expired(test.now); got != test.want {
				t.Fatalf("%q intake.Expired(%v) = %v, want %v", test.status, test.now, got, test.want)
			}
		})
	}

	intake := ChunkIntake{Status: ChunkIntakeReceiving}
	if intake.Expired(time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("receiving intake with no pinned expiry must not expire")
	}
}

func TestChunkIntakeRetainsChunksUntilTerminalHandling(t *testing.T) {
	expiresAt := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	longAfter := expiresAt.Add(1000 * time.Hour)

	for _, test := range []struct {
		status ChunkIntakeStatus
		now    time.Time
		want   bool
	}{
		{status: ChunkIntakeReceiving, now: expiresAt.Add(-time.Nanosecond), want: true},
		{status: ChunkIntakeReceiving, now: expiresAt},
		{status: ChunkIntakeReceiving, now: longAfter},
		{status: ChunkIntakeQueued, now: longAfter, want: true},
		{status: ChunkIntakeTransferring, now: longAfter, want: true},
		{status: ChunkIntakeUnconfirmed, now: longAfter, want: true},
		{status: ChunkIntakeVerified, now: longAfter},
		{status: ChunkIntakeCancelled, now: longAfter},
		{status: ChunkIntakeFailed, now: longAfter},
		// An unreadable status must fail closed: never discard chunks.
		{status: ChunkIntakeStatus("done"), now: longAfter, want: true},
	} {
		t.Run(string(test.status), func(t *testing.T) {
			intake := ChunkIntake{
				Snapshot: ChunkIntakeSnapshot{ExpiresAt: expiresAt},
				Status:   test.status,
			}
			if got := intake.RetainsChunks(test.now); got != test.want {
				t.Fatalf("%q intake.RetainsChunks(%v) = %v, want %v", test.status, test.now, got, test.want)
			}
			if intake.RetainsChunks(test.now) && intake.Expired(test.now) {
				t.Fatalf("%q intake expired and retained chunks at once", test.status)
			}
		})
	}
}
