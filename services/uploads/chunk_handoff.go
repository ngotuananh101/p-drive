package uploads

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ChunkStagingLeaseTTL is how long one staging owner may keep exclusive access
// to a receiving intake. A crashed or abandoned owner can be replaced after this
// window; the same owner renews the lease by beginning staging again.
const ChunkStagingLeaseTTL = 15 * time.Minute

var (
	// ErrChunkIntakeExpired reports an operation on receiving intake past its
	// pinned 24 hour deadline.
	ErrChunkIntakeExpired = errors.New("chunk intake expired while receiving")
	// ErrChunkIntakeState reports a transition the current status does not allow.
	ErrChunkIntakeState = errors.New("chunk intake transition is not allowed in its current state")
	// ErrChunkStagingLease reports staging access held by another owner, an
	// expired lease, or a missing lease.
	ErrChunkStagingLease = errors.New("chunk staging lease does not authorize this operation")
	// ErrChunkIntakeConflict reports a chunk that does not match the pinned
	// upload or a lease that is still held.
	ErrChunkIntakeConflict = errors.New("chunk intake conflicts with this operation")
)

// ChunkStagingLease is the exclusive, expiring right to stage chunks for one
// receiving intake. Only one owner may hold it at a time.
type ChunkStagingLease struct {
	OwnerToken string
	ExpiresAt  time.Time
}

// Expired reports whether the lease stopped authorizing work at now.
func (l ChunkStagingLease) Expired(now time.Time) bool {
	return !l.ExpiresAt.After(now)
}

// ChunkIntakeHandoff records the durable handoff of a completed intake as one
// queued logical job.
type ChunkIntakeHandoff struct {
	QueuedAt time.Time
}

// ChunkProviderClaim records the one permitted provider write claim.
type ChunkProviderClaim struct {
	ClaimedAt time.Time
}

// ChunkIntakeRecord is the durable state of one proxy chunk intake: the pinned
// snapshot, status, committed chunk manifest, staging lease, handoff, provider
// claim, and terminal failure code.
//
// Transitions are pure: each returns a new record and never mutates the
// receiver, so a caller persists the result under its own row lock. They are
// not safe to race on one record; the database lock (or a store-level mutex) is
// what makes a provider write exactly once.
type ChunkIntakeRecord struct {
	ChunkIntake
	Manifest      []ChunkManifestEntry
	StagingLease  *ChunkStagingLease
	Handoff       *ChunkIntakeHandoff
	ProviderClaim *ChunkProviderClaim
	FailureCode   string
	// Version is the optimistic revision of the persisted record. See
	// ChunkIntakeStore.
	Version int64
}

// NewChunkIntakeRecord starts the record for an already pinned snapshot in the
// receiving status with no committed chunks.
func NewChunkIntakeRecord(snapshot ChunkIntakeSnapshot) ChunkIntakeRecord {
	return ChunkIntakeRecord{
		ChunkIntake: ChunkIntake{Snapshot: snapshot, Status: ChunkIntakeReceiving},
	}
}

// BeginStaging takes or renews the staging lease for one owner. Another owner's
// unexpired lease is refused; an expired lease is reclaimable. Staging is only
// possible while the intake is receiving and has not passed its pinned deadline.
func (r ChunkIntakeRecord) BeginStaging(now time.Time, ownerToken string) (ChunkIntakeRecord, error) {
	if r.Status != ChunkIntakeReceiving {
		return r, fmt.Errorf("%w: status is %q", ErrChunkIntakeState, r.Status)
	}
	if r.Expired(now) {
		return r, fmt.Errorf("%w: deadline was %v", ErrChunkIntakeExpired, r.Snapshot.ExpiresAt)
	}
	if !ValidUploadID(ownerToken) {
		return r, fmt.Errorf("%w: staging owner token is malformed", ErrInvalidChunkIntake)
	}
	if lease := r.StagingLease; lease != nil && !lease.Expired(now) && lease.OwnerToken != ownerToken {
		return r, fmt.Errorf("%w: held by another owner until %v", ErrChunkStagingLease, lease.ExpiresAt)
	}

	r.StagingLease = &ChunkStagingLease{
		OwnerToken: ownerToken,
		ExpiresAt:  now.Add(ChunkStagingLeaseTTL),
	}

	return r, nil
}

// CommitChunk records one exact staged chunk in the manifest. Only the current
// lease owner may commit, and only with the exact length the pinned size
// requires for the index. Repeating the same chunk is an idempotent success;
// resizing it is a conflict. The manifest may be committed in any chunk order.
func (r ChunkIntakeRecord) CommitChunk(now time.Time, ownerToken string, index, length int64) (ChunkIntakeRecord, error) {
	if r.Status != ChunkIntakeReceiving {
		return r, fmt.Errorf("%w: status is %q", ErrChunkIntakeState, r.Status)
	}
	if err := r.authorizeStaging(now, ownerToken); err != nil {
		return r, err
	}

	expected, err := ChunkLength(r.Snapshot.SizeBytes, index)
	if err != nil {
		return r, fmt.Errorf("%w: %v", ErrChunkIntakeConflict, err)
	}
	if length != expected {
		return r, fmt.Errorf("%w: chunk %d is %d bytes, expected %d", ErrChunkIntakeConflict, index, length, expected)
	}
	if staged, ok := r.manifestLength(index); ok {
		if staged == length {
			return r, nil
		}

		return r, fmt.Errorf("%w: chunk %d was staged with %d bytes, not %d", ErrChunkIntakeConflict, index, staged, length)
	}

	manifest := make([]ChunkManifestEntry, len(r.Manifest), len(r.Manifest)+1)
	copy(manifest, r.Manifest)
	r.Manifest = append(manifest, ChunkManifestEntry{Index: index, Length: length})

	return r, nil
}

// AbortStaging releases the current lease without handing the intake off. The
// lease must still be unexpired and owned by the caller.
func (r ChunkIntakeRecord) AbortStaging(now time.Time, ownerToken string) (ChunkIntakeRecord, error) {
	if r.Status != ChunkIntakeReceiving {
		return r, fmt.Errorf("%w: status is %q", ErrChunkIntakeState, r.Status)
	}
	if err := r.authorizeStaging(now, ownerToken); err != nil {
		return r, err
	}

	r.StagingLease = nil

	return r, nil
}

// FinishIntake verifies that the committed chunks exactly cover the pinned
// size, clears staging, and hands the intake off as one queued job. An empty
// upload is complete with no chunks. Finishing an already queued record is an
// idempotent success that keeps its original handoff time.
func (r ChunkIntakeRecord) FinishIntake(now time.Time) (ChunkIntakeRecord, error) {
	switch r.Status {
	case ChunkIntakeReceiving:
		if r.Expired(now) {
			return r, fmt.Errorf("%w: deadline was %v", ErrChunkIntakeExpired, r.Snapshot.ExpiresAt)
		}
	case ChunkIntakeQueued:
		return r, VerifyChunkManifest(r.Snapshot.SizeBytes, r.Manifest)
	default:
		return r, fmt.Errorf("%w: finish from %q", ErrChunkIntakeState, r.Status)
	}
	if err := VerifyChunkManifest(r.Snapshot.SizeBytes, r.Manifest); err != nil {
		return r, err
	}

	r.Status = ChunkIntakeQueued
	r.StagingLease = nil
	r.Handoff = &ChunkIntakeHandoff{QueuedAt: now}

	return r, nil
}

// ClaimProviderWrite moves a queued intake to transferring and records the one
// permitted provider write. A second claim, a claim before handoff, and a
// claim after any other status are refused. An expired staging lease never
// authorizes this claim: handoff must have released staging first.
func (r ChunkIntakeRecord) ClaimProviderWrite(now time.Time) (ChunkIntakeRecord, error) {
	if r.Status != ChunkIntakeQueued {
		return r, fmt.Errorf("%w: provider write claim from %q", ErrChunkIntakeState, r.Status)
	}
	if r.StagingLease != nil {
		return r, fmt.Errorf("%w: staging lease is still present", ErrChunkIntakeState)
	}

	r.Status = ChunkIntakeTransferring
	r.ProviderClaim = &ChunkProviderClaim{ClaimedAt: now}

	return r, nil
}

// MarkVerified records a verified provider object. Only a claimed,
// transferring intake may be verified.
func (r ChunkIntakeRecord) MarkVerified() (ChunkIntakeRecord, error) {
	if r.Status != ChunkIntakeTransferring {
		return r, fmt.Errorf("%w: verified from %q", ErrChunkIntakeState, r.Status)
	}

	r.Status = ChunkIntakeVerified

	return r, nil
}

// MarkFailed records a terminal failure with a non-empty code. Non-terminal
// intake may fail, including unconfirmed intake that reconciliation resolved as
// failed. Terminal intake stays terminal.
func (r ChunkIntakeRecord) MarkFailed(code string) (ChunkIntakeRecord, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return r, fmt.Errorf("%w: failure code is required", ErrInvalidChunkIntake)
	}
	switch r.Status {
	case ChunkIntakeReceiving, ChunkIntakeQueued, ChunkIntakeTransferring, ChunkIntakeUnconfirmed:
	default:
		return r, fmt.Errorf("%w: failure from %q", ErrChunkIntakeState, r.Status)
	}

	r.Status = ChunkIntakeFailed
	r.FailureCode = code
	r.StagingLease = nil

	return r, nil
}

// MarkUnconfirmed records an ambiguous provider outcome after a claimed write.
// The intake stays visible for reconciliation and is never automatically
// re-sent.
func (r ChunkIntakeRecord) MarkUnconfirmed() (ChunkIntakeRecord, error) {
	if r.Status != ChunkIntakeTransferring {
		return r, fmt.Errorf("%w: unconfirmed from %q", ErrChunkIntakeState, r.Status)
	}

	r.Status = ChunkIntakeUnconfirmed

	return r, nil
}

// Cancel records a local cancel before any provider write claim. Once a write
// can be in flight, cancellation cannot promise remote deletion.
func (r ChunkIntakeRecord) Cancel(now time.Time) (ChunkIntakeRecord, error) {
	if !r.Status.Cancellable() {
		return r, fmt.Errorf("%w: cancel from %q", ErrChunkIntakeState, r.Status)
	}
	if r.ProviderClaim != nil {
		return r, fmt.Errorf("%w: cancel after a provider write claim", ErrChunkIntakeState)
	}
	if r.Expired(now) {
		return r, fmt.Errorf("%w: deadline was %v", ErrChunkIntakeExpired, r.Snapshot.ExpiresAt)
	}

	r.Status = ChunkIntakeCancelled
	r.StagingLease = nil

	return r, nil
}

// ReleaseProviderClaim returns a claimed but not yet started write to the queue.
// It exists only for the window between saving the claim and the first provider
// call: a canceled context or a resolution failure there must not consume the
// handoff. Once a provider call has been attempted the record must stay terminal
// (verified, unconfirmed, or failed), so callers never release after Write.
func (r ChunkIntakeRecord) ReleaseProviderClaim() (ChunkIntakeRecord, error) {
	if r.Status != ChunkIntakeTransferring || r.ProviderClaim == nil {
		return r, fmt.Errorf("%w: status is %q", ErrChunkIntakeState, r.Status)
	}

	r.Status = ChunkIntakeQueued
	r.ProviderClaim = nil

	return r, nil
}

func (r ChunkIntakeRecord) authorizeStaging(now time.Time, ownerToken string) error {
	lease := r.StagingLease
	switch {
	case lease == nil:
		return fmt.Errorf("%w: no active staging lease", ErrChunkStagingLease)
	case lease.OwnerToken != ownerToken:
		return fmt.Errorf("%w: lease is held by another owner", ErrChunkStagingLease)
	case lease.Expired(now):
		return fmt.Errorf("%w: lease expired at %v", ErrChunkStagingLease, lease.ExpiresAt)
	}

	return nil
}

func (r ChunkIntakeRecord) manifestLength(index int64) (int64, bool) {
	for _, entry := range r.Manifest {
		if entry.Index == index {
			return entry.Length, true
		}
	}

	return 0, false
}
