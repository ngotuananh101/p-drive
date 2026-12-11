package cloudfiles

import (
	"context"
	"errors"
	"net/http"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/models"
	"app/services/uploads"
)

// ChunkFinish durably hands one completed proxy chunk intake to the queue and
// reports its status. It performs no provider work: finishing is only a
// compare-and-set on the intake record. The routes stay unmounted until the
// store and the reservation reader are wired.
//
// A local cancel route is deliberately deferred: the spool has no release
// operation yet, so cancel could not promise to discard the staged chunks.
type ChunkFinish struct {
	store        uploads.ChunkIntakeStore
	reservations ChunkReservationResolver
	now          func(context.Context) time.Time
	// transactions runs one unit of work in the caller's transaction. It is a
	// field so tests can run the same work without a database; production always
	// uses db.TransactionValue.
	transactions chunkTransaction
}

// chunkTransaction runs one unit of work in the caller's transaction. The work
// returns its own safe failure response for domain refusals and an error for
// infrastructure failures. It is a function type so tests can run the same work
// without a database; production always uses db.TransactionValue.
type chunkTransaction func(context.Context, func(context.Context) (*web.Response, error)) (*web.Response, error)

func NewChunkFinish(store uploads.ChunkIntakeStore, reservations ChunkReservationResolver) *ChunkFinish {
	return &ChunkFinish{
		store:        store,
		reservations: reservations,
		now:          date.Now,
		transactions: func(ctx context.Context, work func(context.Context) (*web.Response, error)) (*web.Response, error) {
			return db.TransactionValue(ctx, work)
		},
	}
}

type chunkFinishView struct {
	Status string `json:"status"`
}

type chunkStatusView struct {
	Status         string `json:"status"`
	ChunksReceived int64  `json:"chunks_received"`
	ChunksRequired int64  `json:"chunks_required"`
	ExpiresAtMS    int64  `json:"expires_at_ms"`
}

// Finish accepts the JSON body {} and hands a fully staged intake off as one
// queued job. Repeating it is idempotent once the intake is queued.
func (h *ChunkFinish) Finish(r *web.Request) *web.Response {
	if h == nil || h.store == nil || h.reservations == nil || h.now == nil {
		return chunkIntakeFailure(errChunkStorageUnavailable)
	}
	if !r.IsJSON() {
		return safeFailure("unsupported_media_type", http.StatusUnsupportedMediaType).WithHeader("Cache-Control", "no-store")
	}
	if _, err := r.JSON[struct{}](); err != nil {
		return safeFailure("invalid_request", http.StatusBadRequest).WithHeader("Cache-Control", "no-store")
	}
	reservation, failure := h.authorize(r)
	if failure != nil {
		return failure
	}
	now := h.now(r).UTC()

	// The record is read and written inside the caller's transaction so the
	// store's row lock stays effective while the pinned reservation is checked.
	// A concurrent finisher still loses the compare-and-set; retry it a bounded
	// number of times, and let a repeat that sees queued return the same handoff.
	response, err := h.transact(r, func(ctx context.Context) (*web.Response, error) {
		for range 3 {
			record, ok, err := h.store.Load(ctx, reservation.UserID, reservation.ConnectionID, reservation.ID)
			if err != nil {
				return nil, err
			}
			if !ok || !chunkIntakeRecordMatches(record, reservation) {
				return chunkIntakeFailure(uploads.ErrReservationNotFound), nil
			}
			switch record.Status {
			case uploads.ChunkIntakeReceiving:
				if err := chunkIntakeReservationError(reservation); err != nil {
					return chunkIntakeFailure(err), nil
				}
			case uploads.ChunkIntakeQueued:
				// Already handed off: a repeated finish must not bump the revision,
				// because that would invalidate a worker's claim compare-and-set.
				return uploadResponse(chunkFinishView{Status: string(record.Status)}), nil
			default:
				return chunkIntakeStatusFailure(record.Status), nil
			}
			finished, err := record.FinishIntake(now)
			if err != nil {
				return chunkIntakeFailure(err), nil
			}
			stored, err := h.store.Save(ctx, finished)
			if err != nil {
				if errors.Is(err, uploads.ErrChunkIntakeRevision) {
					continue
				}

				return nil, err
			}

			return uploadResponse(chunkFinishView{Status: string(stored.Status)}), nil
		}

		return chunkIntakeFailure(uploads.ErrChunkIntakeRevision), nil
	})
	if err != nil {
		return chunkIntakeFailure(err)
	}

	return response
}

// transact runs the finish work in the caller's transaction.
func (h *ChunkFinish) transact(ctx context.Context, work func(context.Context) (*web.Response, error)) (*web.Response, error) {
	if h.transactions == nil {
		return db.TransactionValue(ctx, work)
	}

	return h.transactions(ctx, work)
}

// Status reports the durable status view of one owned chunk intake. It is
// read-only and never expires a queued handoff.
func (h *ChunkFinish) Status(r *web.Request) *web.Response {
	if h == nil || h.store == nil || h.reservations == nil {
		return chunkIntakeFailure(errChunkStorageUnavailable)
	}
	reservation, failure := h.authorize(r)
	if failure != nil {
		return failure
	}
	record, ok, err := h.store.Load(r, reservation.UserID, reservation.ConnectionID, reservation.ID)
	if err != nil {
		return chunkIntakeFailure(err)
	}
	if !ok || !chunkIntakeRecordMatches(record, reservation) {
		return chunkIntakeFailure(uploads.ErrReservationNotFound)
	}
	required, err := uploads.ChunkCount(record.Snapshot.SizeBytes)
	if err != nil {
		return chunkIntakeFailure(err)
	}

	return uploadResponse(chunkStatusView{
		Status:         string(record.Status),
		ChunksReceived: int64(len(record.Manifest)),
		ChunksRequired: required,
		ExpiresAtMS:    record.Snapshot.ExpiresAt.UnixMilli(),
	})
}

// authorize resolves the owned proxy reservation for this request. The record is
// only reachable through a reservation the authenticated user actually owns.
func (h *ChunkFinish) authorize(r *web.Request) (ChunkReservation, *web.Response) {
	userID := models.CurrentUser(r).ID
	connectionID, ok := uploadConnectionID(r)
	if !ok {
		return ChunkReservation{}, chunkIntakeFailure(uploads.ErrConnectionNotFound)
	}
	reservationID, ok := uploadReservationID(r)
	if !ok {
		return ChunkReservation{}, chunkIntakeFailure(uploads.ErrReservationNotFound)
	}
	reservation, err := h.reservations.ResolveChunk(r, userID, connectionID, reservationID)
	if err != nil {
		return ChunkReservation{}, chunkIntakeFailure(err)
	}
	if reservation.UserID != userID || reservation.ConnectionID != connectionID || reservation.ID != reservationID {
		return ChunkReservation{}, chunkIntakeFailure(uploads.ErrReservationNotFound)
	}
	if reservation.Transport != uploads.TransportProxy {
		return ChunkReservation{}, chunkIntakeFailure(uploads.ErrUnsupportedTransport)
	}

	return reservation, nil
}

// chunkIntakeReservationError requires a receiving intake's reservation to still
// permit the handoff. The reservation's own short window and its time-based
// expiry demotion are deliberately not consulted: the stored intake record's
// pinned 24 hour deadline (checked by FinishIntake) is what bounds receiving and
// the handoff. Only a non-time terminal action on the reservation stops it.
func chunkIntakeReservationError(reservation ChunkReservation) error {
	switch reservation.Status {
	case uploads.StatusCompleted:
		return uploads.ErrReservationCompleted
	case uploads.StatusAborted:
		return uploads.ErrReservationAborted
	}

	return nil
}

func chunkIntakeRecordMatches(record uploads.ChunkIntakeRecord, reservation ChunkReservation) bool {
	snapshot := record.Snapshot

	return snapshot.ReservationID == reservation.ID &&
		snapshot.UserID == reservation.UserID &&
		snapshot.ConnectionID == reservation.ConnectionID &&
		snapshot.Provider == reservation.Provider &&
		snapshot.SizeBytes == reservation.SizeBytes
}

func chunkIntakeStatusFailure(status uploads.ChunkIntakeStatus) *web.Response {
	switch status {
	case uploads.ChunkIntakeTransferring, uploads.ChunkIntakeUnconfirmed:
		return safeFailure("already_claimed", http.StatusConflict).WithHeader("Cache-Control", "no-store")
	case uploads.ChunkIntakeVerified:
		return safeFailure("verified", http.StatusGone).WithHeader("Cache-Control", "no-store")
	case uploads.ChunkIntakeCancelled:
		return safeFailure("cancelled", http.StatusGone).WithHeader("Cache-Control", "no-store")
	case uploads.ChunkIntakeFailed:
		return safeFailure("failed", http.StatusGone).WithHeader("Cache-Control", "no-store")
	default:
		return safeFailure("state_conflict", http.StatusConflict).WithHeader("Cache-Control", "no-store")
	}
}

func chunkIntakeFailure(err error) *web.Response {
	code, status := chunkIntakeFailureCode(err)

	return safeFailure(code, status).WithHeader("Cache-Control", "no-store")
}

func chunkIntakeFailureCode(err error) (string, int) {
	switch {
	case errors.Is(err, uploads.ErrChunkManifest):
		return "chunk_manifest_incomplete", http.StatusConflict
	case errors.Is(err, uploads.ErrChunkIntakeExpired), errors.Is(err, uploads.ErrReservationExpired):
		return "expired", http.StatusGone
	case errors.Is(err, uploads.ErrChunkIntakeRevision):
		return "conflict", http.StatusConflict
	case errors.Is(err, uploads.ErrChunkIntakeState):
		return "state_conflict", http.StatusConflict
	case errors.Is(err, uploads.ErrInvalidChunkIntake):
		return "invalid", http.StatusUnprocessableEntity
	case errors.Is(err, uploads.ErrConnectionNotFound), errors.Is(err, uploads.ErrReservationNotFound):
		return "not_found", http.StatusNotFound
	case errors.Is(err, uploads.ErrConnectionInactive):
		return "inactive", http.StatusConflict
	case errors.Is(err, uploads.ErrReservationCompleted):
		return "completed", http.StatusConflict
	case errors.Is(err, uploads.ErrReservationAborted):
		return "aborted", http.StatusConflict
	case errors.Is(err, uploads.ErrUnsupportedTransport):
		return "unsupported_transport", http.StatusUnprocessableEntity
	case errors.Is(err, errChunkStorageUnavailable):
		return "storage_unavailable", http.StatusServiceUnavailable
	default:
		return "chunk_finish_failed", http.StatusInternalServerError
	}
}
