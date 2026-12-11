package uploads

import (
	"errors"
	"testing"
	"time"
)

func mustCommitChunk(t *testing.T, record ChunkIntakeRecord, now time.Time, ownerToken string, index int64) ChunkIntakeRecord {
	t.Helper()
	length, err := ChunkLength(record.Snapshot.SizeBytes, index)
	if err != nil {
		t.Fatalf("ChunkLength(%d) error = %v", index, err)
	}
	committed, err := record.CommitChunk(now, ownerToken, index, length)
	if err != nil {
		t.Fatalf("CommitChunk(%d) error = %v", index, err)
	}

	return committed
}

func mustFinishIntake(t *testing.T, record ChunkIntakeRecord, now time.Time) ChunkIntakeRecord {
	t.Helper()
	queued, err := record.FinishIntake(now)
	if err != nil {
		t.Fatalf("FinishIntake() error = %v", err)
	}

	return queued
}

// completedRecord stages and finishes a full intake for the given size.
func completedRecord(t *testing.T, sizeBytes int64) ChunkIntakeRecord {
	t.Helper()
	record := testHandoffRecord(t, sizeBytes)
	now := testHandoffStart
	record = mustBeginStaging(t, record, now, testLeaseOwnerA)
	count, err := ChunkCount(sizeBytes)
	if err != nil {
		t.Fatalf("ChunkCount() error = %v", err)
	}
	for index := int64(0); index < count; index++ {
		record = mustCommitChunk(t, record, now, testLeaseOwnerA, index)
	}

	return mustFinishIntake(t, record, now)
}

func TestChunkFinishIntakeQueuesOneDurableHandoff(t *testing.T) {
	now := testHandoffStart
	record := testHandoffRecord(t, 10)
	record = mustBeginStaging(t, record, now, testLeaseOwnerA)
	record = mustCommitChunk(t, record, now, testLeaseOwnerA, 0)

	queued := mustFinishIntake(t, record, now)
	if queued.Status != ChunkIntakeQueued {
		t.Fatalf("status = %q, want queued", queued.Status)
	}
	if queued.StagingLease != nil {
		t.Fatal("staging lease was not released by FinishIntake")
	}
	if queued.Handoff == nil || !queued.Handoff.QueuedAt.Equal(now) {
		t.Fatalf("handoff = %+v, want queued at %v", queued.Handoff, now)
	}

	again := mustFinishIntake(t, queued, now.Add(time.Hour))
	if again.Status != ChunkIntakeQueued {
		t.Fatalf("repeat finish status = %q, want queued", again.Status)
	}
	if again.Handoff == nil || !again.Handoff.QueuedAt.Equal(now) {
		t.Fatalf("repeat finish moved the handoff time: %+v", again.Handoff)
	}
	if len(again.Manifest) != 1 {
		t.Fatalf("repeat finish changed the manifest: %+v", again.Manifest)
	}
}

func TestChunkFinishIntakeRequiresExactCoverage(t *testing.T) {
	now := testHandoffStart

	t.Run("incomplete upload", func(t *testing.T) {
		if _, err := testHandoffRecord(t, 10).FinishIntake(now); !errors.Is(err, ErrChunkManifest) {
			t.Fatalf("FinishIntake() error = %v, want ErrChunkManifest", err)
		}
	})

	t.Run("missing later chunk", func(t *testing.T) {
		size := MaxChunkBytes + 10
		record := testHandoffRecord(t, size)
		record = mustBeginStaging(t, record, now, testLeaseOwnerA)
		record = mustCommitChunk(t, record, now, testLeaseOwnerA, 0)
		if _, err := record.FinishIntake(now); !errors.Is(err, ErrChunkManifest) {
			t.Fatalf("FinishIntake() error = %v, want ErrChunkManifest", err)
		}
	})

	t.Run("wrong length", func(t *testing.T) {
		record := testHandoffRecord(t, 10)
		record.Manifest = []ChunkManifestEntry{{Index: 0, Length: 9}}
		if _, err := record.FinishIntake(now); !errors.Is(err, ErrChunkManifest) {
			t.Fatalf("FinishIntake() error = %v, want ErrChunkManifest", err)
		}
	})

	t.Run("duplicate entry", func(t *testing.T) {
		record := testHandoffRecord(t, 10)
		record.Manifest = []ChunkManifestEntry{{Index: 0, Length: 10}, {Index: 0, Length: 10}}
		if _, err := record.FinishIntake(now); !errors.Is(err, ErrChunkManifest) {
			t.Fatalf("FinishIntake() error = %v, want ErrChunkManifest", err)
		}
	})

	t.Run("zero byte upload", func(t *testing.T) {
		queued := mustFinishIntake(t, testHandoffRecord(t, 0), now)
		if queued.Status != ChunkIntakeQueued || len(queued.Manifest) != 0 {
			t.Fatalf("zero byte finish = %q with %d chunks", queued.Status, len(queued.Manifest))
		}
	})

	t.Run("expired receiving intake", func(t *testing.T) {
		record := testHandoffRecord(t, 10)
		if _, err := record.FinishIntake(record.Snapshot.ExpiresAt); !errors.Is(err, ErrChunkIntakeExpired) {
			t.Fatalf("FinishIntake() error = %v, want ErrChunkIntakeExpired", err)
		}
	})

	t.Run("already transferring", func(t *testing.T) {
		record := withStatus(completedRecord(t, 10), ChunkIntakeTransferring)
		if _, err := record.FinishIntake(now); !errors.Is(err, ErrChunkIntakeState) {
			t.Fatalf("FinishIntake() error = %v, want ErrChunkIntakeState", err)
		}
	})
}

func TestChunkClaimProviderWriteHappensOnce(t *testing.T) {
	now := testHandoffStart
	queued := completedRecord(t, 10)

	claimed, err := queued.ClaimProviderWrite(now)
	if err != nil {
		t.Fatalf("ClaimProviderWrite() error = %v", err)
	}
	if claimed.Status != ChunkIntakeTransferring {
		t.Fatalf("status = %q, want transferring", claimed.Status)
	}
	if claimed.ProviderClaim == nil || !claimed.ProviderClaim.ClaimedAt.Equal(now) {
		t.Fatalf("provider claim = %+v, want claimed at %v", claimed.ProviderClaim, now)
	}

	if _, err := claimed.ClaimProviderWrite(now.Add(time.Minute)); !errors.Is(err, ErrChunkIntakeState) {
		t.Fatalf("second ClaimProviderWrite() error = %v, want ErrChunkIntakeState", err)
	}
	if _, err := testHandoffRecord(t, 10).ClaimProviderWrite(now); !errors.Is(err, ErrChunkIntakeState) {
		t.Fatalf("claim before handoff error = %v, want ErrChunkIntakeState", err)
	}

	withLease := queued
	withLease.StagingLease = &ChunkStagingLease{OwnerToken: testLeaseOwnerA, ExpiresAt: now.Add(time.Minute)}
	if _, err := withLease.ClaimProviderWrite(now); !errors.Is(err, ErrChunkIntakeState) {
		t.Fatalf("claim with a staging lease error = %v, want ErrChunkIntakeState", err)
	}
}

func TestChunkIntakeTerminalTransitions(t *testing.T) {
	now := testHandoffStart
	transferring, err := completedRecord(t, 10).ClaimProviderWrite(now)
	if err != nil {
		t.Fatalf("ClaimProviderWrite() error = %v", err)
	}

	verified, err := transferring.MarkVerified()
	if err != nil || verified.Status != ChunkIntakeVerified {
		t.Fatalf("MarkVerified() = %q, %v", verified.Status, err)
	}
	if _, err := completedRecord(t, 10).MarkVerified(); !errors.Is(err, ErrChunkIntakeState) {
		t.Fatalf("verify before claim error = %v, want ErrChunkIntakeState", err)
	}
	if _, err := verified.MarkFailed("provider_failure"); !errors.Is(err, ErrChunkIntakeState) {
		t.Fatalf("fail after verify error = %v, want ErrChunkIntakeState", err)
	}

	unconfirmed, err := transferring.MarkUnconfirmed()
	if err != nil || unconfirmed.Status != ChunkIntakeUnconfirmed {
		t.Fatalf("MarkUnconfirmed() = %q, %v", unconfirmed.Status, err)
	}
	if _, err := completedRecord(t, 10).MarkUnconfirmed(); !errors.Is(err, ErrChunkIntakeState) {
		t.Fatalf("unconfirmed before claim error = %v, want ErrChunkIntakeState", err)
	}

	for _, status := range []ChunkIntakeStatus{ChunkIntakeReceiving, ChunkIntakeQueued, ChunkIntakeTransferring, ChunkIntakeUnconfirmed} {
		record := withStatus(completedRecord(t, 10), status)
		failed, err := record.MarkFailed("provider_failure")
		if err != nil || failed.Status != ChunkIntakeFailed || failed.FailureCode != "provider_failure" {
			t.Fatalf("MarkFailed() from %q = %q/%q, %v", status, failed.Status, failed.FailureCode, err)
		}
	}
	if _, err := completedRecord(t, 10).MarkFailed("  "); !errors.Is(err, ErrInvalidChunkIntake) {
		t.Fatalf("empty failure code error = %v, want ErrInvalidChunkIntake", err)
	}
}

func TestChunkIntakeCancelOnlyBeforeTheProviderClaim(t *testing.T) {
	now := testHandoffStart
	record := testHandoffRecord(t, 10)
	record = mustBeginStaging(t, record, now, testLeaseOwnerA)

	cancelled, err := record.Cancel(now)
	if err != nil || cancelled.Status != ChunkIntakeCancelled || cancelled.StagingLease != nil {
		t.Fatalf("Cancel() = %q lease=%+v, %v", cancelled.Status, cancelled.StagingLease, err)
	}

	claimed, err := completedRecord(t, 10).ClaimProviderWrite(now)
	if err != nil {
		t.Fatalf("ClaimProviderWrite() error = %v", err)
	}
	if _, err := claimed.Cancel(now); !errors.Is(err, ErrChunkIntakeState) {
		t.Fatalf("cancel after claim error = %v, want ErrChunkIntakeState", err)
	}

	expired := testHandoffRecord(t, 10)
	if _, err := expired.Cancel(expired.Snapshot.ExpiresAt); !errors.Is(err, ErrChunkIntakeExpired) {
		t.Fatalf("cancel after expiry error = %v, want ErrChunkIntakeExpired", err)
	}
}

func TestChunkReleaseProviderClaimReturnsOnlyAnUnstartedWrite(t *testing.T) {
	now := testHandoffStart
	claimed, err := completedRecord(t, 10).ClaimProviderWrite(now)
	if err != nil {
		t.Fatalf("ClaimProviderWrite() error = %v", err)
	}

	released, err := claimed.ReleaseProviderClaim()
	if err != nil {
		t.Fatalf("ReleaseProviderClaim() error = %v", err)
	}
	if released.Status != ChunkIntakeQueued || released.ProviderClaim != nil {
		t.Fatalf("released record = %q claim=%+v, want queued without a claim", released.Status, released.ProviderClaim)
	}

	// Releasing is only for the window before the provider call, so a queued or
	// terminal record must refuse it.
	for _, record := range []ChunkIntakeRecord{completedRecord(t, 10), released} {
		if _, err := record.ReleaseProviderClaim(); !errors.Is(err, ErrChunkIntakeState) {
			t.Fatalf("release from %q error = %v, want ErrChunkIntakeState", record.Status, err)
		}
	}
}
