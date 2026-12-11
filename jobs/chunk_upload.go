package jobs

import (
	"context"
	"errors"
	"time"

	"app/services/uploads"
	"go.laravel.com/date"
)

// chunkUploadSaveTimeout bounds the terminal save of a claimed intake. The write
// already happened, so its outcome must be recorded even when the worker
// context was canceled or ran out of time.
const chunkUploadSaveTimeout = 5 * time.Second

// chunkUploadClaimRecovery is how long a claimed write may stay in the
// transferring status before the claim is treated as abandoned. The record is
// then marked unconfirmed, never re-sent: the provider call may have reached the
// provider even though its outcome was never recorded.
const chunkUploadClaimRecovery = 12 * time.Hour

var (
	// errChunkUploadUnwired reports a missing bootstrap wiring: the worker never
	// guesses a queue, connection, or spool.
	errChunkUploadUnwired = errors.New("chunk upload worker is not configured")
)

// ChunkUploadQueue is the worker's durable queue seam. NextQueued returns one
// queued intake record, and ChunkIntakeStore persists the claim and terminal
// transitions. Save is a compare-and-set on the record revision: when two
// workers hold the same queued view, their in-memory claims both succeed but
// only one save wins, so exactly one worker owns the provider write.
type ChunkUploadQueue interface {
	uploads.ChunkIntakeStore
	// NextQueued returns one intake the worker may act on: a queued intake to
	// transfer, or a transferring intake whose claim is older than the recovery
	// window. The bool is false when neither exists.
	NextQueued(ctx context.Context) (uploads.ChunkIntakeRecord, bool, error)
}

// ChunkUploadTarget is the owned write path for one claimed intake: the pinned
// reservation that authorizes exactly this write, its stream transport, and the
// private spool that holds the staged chunks.
type ChunkUploadTarget struct {
	Reservation uploads.Reservation
	Transport   uploads.StreamTransport
	Spool       *uploads.ChunkSpool
}

// ChunkUploadFactory resolves the owned connection and its stream transport for
// one claimed intake. Production wiring loads the locked connection and builds
// the transport; it must not perform a provider call.
type ChunkUploadFactory interface {
	Open(ctx context.Context, intake uploads.ChunkIntakeRecord) (ChunkUploadTarget, error)
}

// ChunkUploadWorker runs one durable chunk intake handoff at a time. A claimed
// write is never retried and no provider object is ever deleted.
type ChunkUploadWorker struct {
	Queue   ChunkUploadQueue
	Factory ChunkUploadFactory
	// Now is the clock for the provider write claim. A nil clock uses date.Now.
	Now func(context.Context) time.Time
}

// DefaultChunkUploadWorker is the process-wide worker wiring. It stays nil until
// bootstrap supplies the durable queue, the connection/transport factory, and
// the spool, so the job fails closed instead of guessing a destination.
var DefaultChunkUploadWorker *ChunkUploadWorker

// RunChunkUpload claims one queued chunk intake and performs its single provider
// write. A false claim means there was nothing to do or another worker won the
// intake; neither is an error.
func RunChunkUpload(ctx context.Context) (bool, error) {
	worker := DefaultChunkUploadWorker
	if worker == nil || worker.Queue == nil || worker.Factory == nil {
		return false, errChunkUploadUnwired
	}

	return worker.Run(ctx)
}

// Run claims and transfers one queued intake. Once the claim is saved the write
// is attempted exactly once: a transport error is recorded, never retried.
func (w *ChunkUploadWorker) Run(ctx context.Context) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	record, ok, err := w.Queue.NextQueued(ctx)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	if record.Status == uploads.ChunkIntakeTransferring {
		return true, w.recoverAbandonedClaim(ctx, record)
	}
	claimed, err := record.ClaimProviderWrite(w.now(ctx))
	if err != nil {
		// The queued view is stale: another worker already claimed the intake.
		return false, nil
	}
	if err := w.Queue.Save(ctx, claimed); err != nil {
		if errors.Is(err, uploads.ErrChunkIntakeRevision) {
			return false, nil
		}

		return false, err
	}
	// The store increments the stored revision on a successful save; the local
	// record must carry the same revision for the terminal save below.
	claimed.Version++

	return true, w.transfer(ctx, claimed)
}

func (w *ChunkUploadWorker) transfer(ctx context.Context, record uploads.ChunkIntakeRecord) error {
	// A claim persisted, but no provider call has started yet; a canceled worker
	// can still fail this intake definitively.
	if err := ctx.Err(); err != nil {
		return w.release(ctx, record, chunkUploadFailureCode(err))
	}
	target, err := w.Factory.Open(ctx, record)
	if err != nil {
		return w.release(ctx, record, chunkUploadFailureCode(err))
	}
	// The factory may only return the pinned write path. Anything else is a
	// redirection and fails before the provider is touched.
	if target.Transport == nil || !chunkUploadTargetMatches(record.Snapshot, target.Reservation) {
		return w.markFailed(ctx, record, "conflict")
	}
	body, err := uploads.NewChunkReader(ctx, target.Spool, record.Snapshot.SpoolToken, record.Snapshot.SizeBytes)
	if err != nil {
		return w.release(ctx, record, chunkUploadFailureCode(err))
	}
	writeErr := func() error {
		defer body.Close()
		_, err := target.Transport.Write(ctx, target.Reservation, body)

		return err
	}()
	switch {
	case writeErr == nil:
		return w.markVerified(ctx, record)
	case chunkUploadAmbiguous(writeErr):
		return w.markUnconfirmed(ctx, record)
	default:
		return w.markFailed(ctx, record, chunkUploadFailureCode(writeErr))
	}
}

// release returns a claim to the queue when nothing reached the provider. The
// handoff survives a shutdown or a resolution failure instead of being failed.
func (w *ChunkUploadWorker) release(ctx context.Context, record uploads.ChunkIntakeRecord, code string) error {
	released, err := record.ReleaseProviderClaim()
	if err != nil {
		return w.markFailed(ctx, record, code)
	}

	return w.save(ctx, released)
}

// recoverAbandonedClaim records the ambiguous outcome of a claim whose worker
// stopped. The provider may have accepted the write, so it is never re-sent.
func (w *ChunkUploadWorker) recoverAbandonedClaim(ctx context.Context, record uploads.ChunkIntakeRecord) error {
	claim := record.ProviderClaim
	if claim != nil && w.now(ctx).Sub(claim.ClaimedAt) < chunkUploadClaimRecovery {
		return nil
	}

	return w.markUnconfirmed(ctx, record)
}

func (w *ChunkUploadWorker) markVerified(ctx context.Context, record uploads.ChunkIntakeRecord) error {
	verified, err := record.MarkVerified()
	if err != nil {
		return err
	}

	return w.save(ctx, verified)
}

func (w *ChunkUploadWorker) markUnconfirmed(ctx context.Context, record uploads.ChunkIntakeRecord) error {
	unconfirmed, err := record.MarkUnconfirmed()
	if err != nil {
		return err
	}

	return w.save(ctx, unconfirmed)
}

func (w *ChunkUploadWorker) markFailed(ctx context.Context, record uploads.ChunkIntakeRecord, code string) error {
	failed, err := record.MarkFailed(code)
	if err != nil {
		return err
	}

	return w.save(ctx, failed)
}

// save persists a terminal transition even when the worker context was
// canceled mid-write; a crashed job must not leave a claimed intake without its
// outcome.
func (w *ChunkUploadWorker) save(ctx context.Context, record uploads.ChunkIntakeRecord) error {
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), chunkUploadSaveTimeout)
	defer cancel()

	return w.Queue.Save(saveCtx, record)
}

func (w *ChunkUploadWorker) now(ctx context.Context) time.Time {
	if w.Now == nil {
		return date.Now(ctx).UTC()
	}

	return w.Now(ctx).UTC()
}

// chunkUploadTargetMatches reports whether the resolved reservation still pins
// exactly the destination the intake snapshotted.
func chunkUploadTargetMatches(snapshot uploads.ChunkIntakeSnapshot, reservation uploads.Reservation) bool {
	return reservation.Transport == uploads.TransportProxy &&
		reservation.ID == snapshot.ReservationID &&
		reservation.UserID == snapshot.UserID &&
		reservation.ConnectionID == snapshot.ConnectionID &&
		reservation.Provider == snapshot.Provider &&
		reservation.Name == snapshot.Name &&
		reservation.SizeBytes == snapshot.SizeBytes &&
		reservation.DestinationRef == snapshot.DestinationRef &&
		chunkUploadParentIDMatches(reservation.ParentID, snapshot.ParentID)
}

func chunkUploadParentIDMatches(left, right *int64) bool {
	switch {
	case left == nil && right == nil:
		return true
	case left == nil || right == nil:
		return false
	default:
		return *left == *right
	}
}

// chunkUploadAmbiguous reports whether a failed claimed write may still have
// reached the provider. Only a provably definitive failure may be failed;
// everything else stays unconfirmed and is never automatically re-sent.
func chunkUploadAmbiguous(err error) bool {
	if errors.Is(err, uploads.ErrAmbiguousOutcome) {
		return true
	}
	switch {
	case errors.Is(err, uploads.ErrConditionalWriteUnsupported),
		errors.Is(err, uploads.ErrDestinationConflict),
		errors.Is(err, uploads.ErrCompletionRejected),
		errors.Is(err, uploads.ErrProviderObjectNotFound),
		errors.Is(err, uploads.ErrMetadataMismatch),
		errors.Is(err, uploads.ErrPartMismatch),
		errors.Is(err, uploads.ErrInvalidReservation),
		errors.Is(err, uploads.ErrUnsupportedTransport),
		errors.Is(err, uploads.ErrCompletionNotAllowed),
		errors.Is(err, uploads.ErrReservationExpired),
		errors.Is(err, uploads.ErrReservationCompleted),
		errors.Is(err, uploads.ErrReservationAborted),
		errors.Is(err, uploads.ErrInvalidChunk),
		errors.Is(err, uploads.ErrChunkLength),
		errors.Is(err, uploads.ErrChunkStorage),
		errors.Is(err, uploads.ErrChunkNotFound),
		errors.Is(err, uploads.ErrChunkReaderClosed),
		errors.Is(err, context.Canceled),
		errors.Is(err, context.DeadlineExceeded):
		return false
	}

	return true
}

// chunkUploadFailureCode maps a failure to the durable code stored on the
// intake. The code is a bounded diagnostic, never a retry signal.
func chunkUploadFailureCode(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, uploads.ErrDestinationConflict),
		errors.Is(err, uploads.ErrChunkIntakeRevision):
		return "conflict"
	case errors.Is(err, uploads.ErrInvalidChunk):
		return "invalid_chunk"
	case errors.Is(err, uploads.ErrConditionalWriteUnsupported):
		return "conditional_unsupported"
	case errors.Is(err, uploads.ErrCompletionRejected):
		return "completion_rejected"
	case errors.Is(err, uploads.ErrProviderObjectNotFound):
		return "object_not_found"
	case errors.Is(err, uploads.ErrMetadataMismatch):
		return "metadata_mismatch"
	case errors.Is(err, uploads.ErrPartMismatch),
		errors.Is(err, uploads.ErrChunkLength):
		return "part_mismatch"
	case errors.Is(err, uploads.ErrInvalidReservation),
		errors.Is(err, uploads.ErrUnsupportedTransport):
		return "invalid_reservation"
	case errors.Is(err, uploads.ErrChunkStorage), errors.Is(err, uploads.ErrChunkReaderClosed):
		return "storage_unavailable"
	case errors.Is(err, uploads.ErrChunkNotFound):
		return "chunk_missing"
	case errors.Is(err, uploads.ErrReservationExpired):
		return "expired"
	default:
		return "failure"
	}
}
