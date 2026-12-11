package uploads

import (
	"errors"
	"testing"
	"time"
)

const (
	testLeaseOwnerA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testLeaseOwnerB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

var testHandoffStart = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

// testHandoffRecord builds the receiving record for a pinned proxy intake.
func testHandoffRecord(t *testing.T, sizeBytes int64) ChunkIntakeRecord {
	t.Helper()
	reservation := testIntakeReservation()
	reservation.SizeBytes = sizeBytes
	snapshot, err := NewChunkIntakeSnapshot(reservation, testSpoolToken, testHandoffStart)
	if err != nil {
		t.Fatalf("NewChunkIntakeSnapshot() error = %v", err)
	}

	return NewChunkIntakeRecord(snapshot)
}

func withStagingLease(record ChunkIntakeRecord, ownerToken string, expiresAt time.Time) ChunkIntakeRecord {
	record.StagingLease = &ChunkStagingLease{OwnerToken: ownerToken, ExpiresAt: expiresAt}

	return record
}

func withStatus(record ChunkIntakeRecord, status ChunkIntakeStatus) ChunkIntakeRecord {
	record.Status = status

	return record
}

func mustBeginStaging(t *testing.T, record ChunkIntakeRecord, now time.Time, ownerToken string) ChunkIntakeRecord {
	t.Helper()
	started, err := record.BeginStaging(now, ownerToken)
	if err != nil {
		t.Fatalf("BeginStaging() error = %v", err)
	}

	return started
}

func TestChunkStagingLeaseExpiresAtItsDeadline(t *testing.T) {
	deadline := testHandoffStart.Add(time.Minute)
	lease := ChunkStagingLease{OwnerToken: testLeaseOwnerA, ExpiresAt: deadline}

	for _, test := range []struct {
		name string
		now  time.Time
		want bool
	}{
		{name: "before", now: deadline.Add(-time.Nanosecond)},
		{name: "at deadline", now: deadline, want: true},
		{name: "after", now: deadline.Add(time.Nanosecond), want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := lease.Expired(test.now); got != test.want {
				t.Fatalf("Expired(%v) = %v, want %v", test.now, got, test.want)
			}
		})
	}
}

func TestChunkBeginStaging(t *testing.T) {
	start := testHandoffStart
	ttl := ChunkStagingLeaseTTL
	heldUntil := start.Add(ttl)

	for _, test := range []struct {
		name        string
		record      ChunkIntakeRecord
		now         time.Time
		owner       string
		wantErr     error
		wantOwner   string
		wantExpires time.Time
	}{
		{
			name:        "acquires a free lease",
			record:      testHandoffRecord(t, MaxChunkBytes),
			now:         start,
			owner:       testLeaseOwnerA,
			wantOwner:   testLeaseOwnerA,
			wantExpires: start.Add(ttl),
		},
		{
			name:        "same owner renews the lease",
			record:      withStagingLease(testHandoffRecord(t, MaxChunkBytes), testLeaseOwnerA, start.Add(time.Minute)),
			now:         start.Add(5 * time.Minute),
			owner:       testLeaseOwnerA,
			wantOwner:   testLeaseOwnerA,
			wantExpires: start.Add(5 * time.Minute).Add(ttl),
		},
		{
			name:    "refuses another live owner",
			record:  withStagingLease(testHandoffRecord(t, MaxChunkBytes), testLeaseOwnerA, heldUntil),
			now:     start.Add(time.Minute),
			owner:   testLeaseOwnerB,
			wantErr: ErrChunkStagingLease,
		},
		{
			name:        "reclaims exactly at expiry",
			record:      withStagingLease(testHandoffRecord(t, MaxChunkBytes), testLeaseOwnerA, heldUntil),
			now:         heldUntil,
			owner:       testLeaseOwnerB,
			wantOwner:   testLeaseOwnerB,
			wantExpires: heldUntil.Add(ttl),
		},
		{
			name:    "refuses after status leaves receiving",
			record:  withStatus(testHandoffRecord(t, MaxChunkBytes), ChunkIntakeQueued),
			now:     start,
			owner:   testLeaseOwnerA,
			wantErr: ErrChunkIntakeState,
		},
		{
			name:    "refuses an expired intake",
			record:  testHandoffRecord(t, MaxChunkBytes),
			now:     start.Add(ChunkIntakeTTL),
			owner:   testLeaseOwnerA,
			wantErr: ErrChunkIntakeExpired,
		},
		{
			name:    "refuses a malformed owner token",
			record:  testHandoffRecord(t, MaxChunkBytes),
			now:     start,
			owner:   "not-a-token",
			wantErr: ErrInvalidChunkIntake,
		},
		{
			name:    "refuses an empty owner token",
			record:  testHandoffRecord(t, MaxChunkBytes),
			now:     start,
			owner:   "",
			wantErr: ErrInvalidChunkIntake,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := test.record
			got, err := test.record.BeginStaging(test.now, test.owner)
			if test.wantErr != nil {
				if !errors.Is(err, test.wantErr) {
					t.Fatalf("BeginStaging() error = %v, want %v", err, test.wantErr)
				}
				if got.StagingLease != before.StagingLease {
					t.Fatalf("BeginStaging() changed the lease on refusal: %+v", got.StagingLease)
				}

				return
			}
			if err != nil {
				t.Fatalf("BeginStaging() error = %v", err)
			}
			if got.StagingLease == nil {
				t.Fatal("BeginStaging() returned no lease")
			}
			if got.StagingLease.OwnerToken != test.wantOwner {
				t.Fatalf("lease owner = %q, want %q", got.StagingLease.OwnerToken, test.wantOwner)
			}
			if !got.StagingLease.ExpiresAt.Equal(test.wantExpires) {
				t.Fatalf("lease expiry = %v, want %v", got.StagingLease.ExpiresAt, test.wantExpires)
			}
			// The transition must return a new record, not mutate the receiver.
			if before.StagingLease == got.StagingLease {
				t.Fatal("BeginStaging() mutated the receiver lease")
			}
		})
	}
}

func TestChunkCommitChunk(t *testing.T) {
	const size = 3*MaxChunkBytes + 5 // four chunks: 0..2 full, 3 has 5 bytes.

	begin := func(t *testing.T) ChunkIntakeRecord {
		t.Helper()

		return mustBeginStaging(t, testHandoffRecord(t, size), testHandoffStart, testLeaseOwnerA)
	}

	for _, test := range []struct {
		name        string
		record      func(*testing.T) ChunkIntakeRecord
		now         time.Time
		owner       string
		index       int64
		length      int64
		wantErr     error
		wantEntries int
		wantAdded   int
	}{
		{
			name:        "commits the first full chunk",
			record:      begin,
			now:         testHandoffStart.Add(time.Minute),
			owner:       testLeaseOwnerA,
			index:       0,
			length:      MaxChunkBytes,
			wantEntries: 1,
			wantAdded:   1,
		},
		{
			name:        "commits the short final chunk",
			record:      begin,
			now:         testHandoffStart.Add(time.Minute),
			owner:       testLeaseOwnerA,
			index:       3,
			length:      5,
			wantEntries: 1,
			wantAdded:   1,
		},
		{
			name: "repeats an identical chunk idempotently",
			record: func(t *testing.T) ChunkIntakeRecord {
				record, err := begin(t).CommitChunk(testHandoffStart, testLeaseOwnerA, 0, MaxChunkBytes)
				if err != nil {
					t.Fatalf("CommitChunk() error = %v", err)
				}

				return record
			},
			now:         testHandoffStart.Add(time.Minute),
			owner:       testLeaseOwnerA,
			index:       0,
			length:      MaxChunkBytes,
			wantEntries: 1,
		},
		{
			name: "conflicts on a resized chunk",
			record: func(t *testing.T) ChunkIntakeRecord {
				record, err := begin(t).CommitChunk(testHandoffStart, testLeaseOwnerA, 0, MaxChunkBytes)
				if err != nil {
					t.Fatalf("CommitChunk() error = %v", err)
				}

				return record
			},
			now:         testHandoffStart.Add(time.Minute),
			owner:       testLeaseOwnerA,
			index:       0,
			length:      MaxChunkBytes - 1,
			wantErr:     ErrChunkIntakeConflict,
			wantEntries: 1,
		},
		{
			name:    "conflicts on a wrong final length",
			record:  begin,
			now:     testHandoffStart.Add(time.Minute),
			owner:   testLeaseOwnerA,
			index:   3,
			length:  6,
			wantErr: ErrChunkIntakeConflict,
		},
		{
			name:    "conflicts on an index outside the upload",
			record:  begin,
			now:     testHandoffStart.Add(time.Minute),
			owner:   testLeaseOwnerA,
			index:   4,
			length:  MaxChunkBytes,
			wantErr: ErrChunkIntakeConflict,
		},
		{
			name:    "conflicts on a negative index",
			record:  begin,
			now:     testHandoffStart.Add(time.Minute),
			owner:   testLeaseOwnerA,
			index:   -1,
			length:  MaxChunkBytes,
			wantErr: ErrChunkIntakeConflict,
		},
		{
			name:    "refuses another owner",
			record:  begin,
			now:     testHandoffStart.Add(time.Minute),
			owner:   testLeaseOwnerB,
			index:   0,
			length:  MaxChunkBytes,
			wantErr: ErrChunkStagingLease,
		},
		{
			name:    "refuses an expired lease",
			record:  begin,
			now:     testHandoffStart.Add(ChunkStagingLeaseTTL),
			owner:   testLeaseOwnerA,
			index:   0,
			length:  MaxChunkBytes,
			wantErr: ErrChunkStagingLease,
		},
		{
			name:    "refuses without a lease",
			record:  func(t *testing.T) ChunkIntakeRecord { return testHandoffRecord(t, size) },
			now:     testHandoffStart,
			owner:   testLeaseOwnerA,
			index:   0,
			length:  MaxChunkBytes,
			wantErr: ErrChunkStagingLease,
		},
		{
			name:    "refuses after status leaves receiving",
			record:  func(t *testing.T) ChunkIntakeRecord { return withStatus(begin(t), ChunkIntakeQueued) },
			now:     testHandoffStart.Add(time.Minute),
			owner:   testLeaseOwnerA,
			index:   0,
			length:  MaxChunkBytes,
			wantErr: ErrChunkIntakeState,
		},
		{
			name: "refuses a chunk for a zero byte upload",
			record: func(t *testing.T) ChunkIntakeRecord {
				return mustBeginStaging(t, testHandoffRecord(t, 0), testHandoffStart, testLeaseOwnerA)
			},
			now:     testHandoffStart.Add(time.Minute),
			owner:   testLeaseOwnerA,
			index:   0,
			length:  0,
			wantErr: ErrChunkIntakeConflict,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			record := test.record(t)
			before := record
			got, err := record.CommitChunk(test.now, test.owner, test.index, test.length)
			if test.wantErr != nil {
				if !errors.Is(err, test.wantErr) {
					t.Fatalf("CommitChunk() error = %v, want %v", err, test.wantErr)
				}
				if len(got.Manifest) != len(before.Manifest) {
					t.Fatalf("CommitChunk() changed the manifest on refusal: %+v", got.Manifest)
				}

				return
			}
			if err != nil {
				t.Fatalf("CommitChunk() error = %v", err)
			}
			if len(got.Manifest) != test.wantEntries {
				t.Fatalf("manifest = %+v, want %d entries", got.Manifest, test.wantEntries)
			}
			if length, ok := got.manifestLength(test.index); !ok || length != test.length {
				t.Fatalf("manifest entry for chunk %d = %d, %v; want %d, true", test.index, length, ok, test.length)
			}
			if len(got.Manifest) != len(before.Manifest)+test.wantAdded {
				t.Fatalf("manifest grew from %d to %d entries, want +%d", len(before.Manifest), len(got.Manifest), test.wantAdded)
			}
		})
	}
}

func TestChunkAbortStaging(t *testing.T) {
	start := testHandoffStart
	expires := start.Add(ChunkStagingLeaseTTL)

	for _, test := range []struct {
		name    string
		record  ChunkIntakeRecord
		now     time.Time
		owner   string
		wantErr error
	}{
		{
			name:   "releases the owner's lease",
			record: withStagingLease(testHandoffRecord(t, MaxChunkBytes), testLeaseOwnerA, expires),
			now:    start.Add(time.Minute),
			owner:  testLeaseOwnerA,
		},
		{
			name:    "refuses another owner",
			record:  withStagingLease(testHandoffRecord(t, MaxChunkBytes), testLeaseOwnerA, expires),
			now:     start.Add(time.Minute),
			owner:   testLeaseOwnerB,
			wantErr: ErrChunkStagingLease,
		},
		{
			name:    "refuses an expired lease",
			record:  withStagingLease(testHandoffRecord(t, MaxChunkBytes), testLeaseOwnerA, expires),
			now:     expires,
			owner:   testLeaseOwnerA,
			wantErr: ErrChunkStagingLease,
		},
		{
			name:    "refuses without a lease",
			record:  testHandoffRecord(t, MaxChunkBytes),
			now:     start,
			owner:   testLeaseOwnerA,
			wantErr: ErrChunkStagingLease,
		},
		{
			name:    "refuses after status leaves receiving",
			record:  withStatus(withStagingLease(testHandoffRecord(t, MaxChunkBytes), testLeaseOwnerA, expires), ChunkIntakeQueued),
			now:     start.Add(time.Minute),
			owner:   testLeaseOwnerA,
			wantErr: ErrChunkIntakeState,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := test.record
			got, err := test.record.AbortStaging(test.now, test.owner)
			if test.wantErr != nil {
				if !errors.Is(err, test.wantErr) {
					t.Fatalf("AbortStaging() error = %v, want %v", err, test.wantErr)
				}
				if got.StagingLease != before.StagingLease {
					t.Fatal("AbortStaging() changed the lease on refusal")
				}

				return
			}
			if err != nil {
				t.Fatalf("AbortStaging() error = %v", err)
			}
			if got.StagingLease != nil {
				t.Fatalf("AbortStaging() left lease %+v", got.StagingLease)
			}
			if got.Status != ChunkIntakeReceiving {
				t.Fatalf("AbortStaging() status = %q, want receiving", got.Status)
			}
			if before.StagingLease == nil {
				t.Fatal("AbortStaging() mutated the receiver lease")
			}
		})
	}
}

func TestChunkAbortStagingLetsTheNextOwnerBegin(t *testing.T) {
	start := testHandoffStart
	record := withStagingLease(testHandoffRecord(t, MaxChunkBytes), testLeaseOwnerA, start.Add(ChunkStagingLeaseTTL))

	aborted, err := record.AbortStaging(start.Add(time.Minute), testLeaseOwnerA)
	if err != nil {
		t.Fatalf("AbortStaging() error = %v", err)
	}
	reclaimed, err := aborted.BeginStaging(start.Add(2*time.Minute), testLeaseOwnerB)
	if err != nil {
		t.Fatalf("BeginStaging() after abort error = %v", err)
	}
	if reclaimed.StagingLease == nil || reclaimed.StagingLease.OwnerToken != testLeaseOwnerB {
		t.Fatalf("lease after abort = %+v, want owner %q", reclaimed.StagingLease, testLeaseOwnerB)
	}
	if _, err := aborted.CommitChunk(start.Add(2*time.Minute), testLeaseOwnerA, 0, MaxChunkBytes); !errors.Is(err, ErrChunkStagingLease) {
		t.Fatalf("CommitChunk() after abort error = %v, want ErrChunkStagingLease", err)
	}
}
