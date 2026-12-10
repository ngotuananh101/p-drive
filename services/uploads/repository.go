package uploads

import (
	"context"
	"time"
)

// Store runs reservation state changes under the same cloud_connections row
// lock that folder mutations and disconnect use. The callback must not perform
// provider calls: the transaction is short-lived.
type Store interface {
	WithConnectionLock(ctx context.Context, userID, connectionID int64, fn func(context.Context, Locked) error) error
}

// Locked is the transaction-bound view used inside WithConnectionLock. Lookups
// that can change state take row locks; the connection lock already serializes
// reservations for one connection.
type Locked interface {
	Connection() Connection
	HasActiveFolderOperations(ctx context.Context) (bool, error)
	HasLivePending(ctx context.Context, at time.Time) (bool, error)
	ExpirePendingDestination(ctx context.Context, parentID *int64, name string, at time.Time) (int64, error)
	FindByIdempotencyKey(ctx context.Context, key string) (Reservation, bool, error)
	FindPendingDestination(ctx context.Context, parentID *int64, name string, at time.Time) (Reservation, bool, error)
	ParentSnapshot(ctx context.Context, parentID int64) (Parent, error)
	CreateReservation(ctx context.Context, reservation Reservation) (Reservation, error)
	FindReservation(ctx context.Context, id int64) (Reservation, error)
	MarkInitiationAttempted(ctx context.Context, id int64, at time.Time) (bool, error)
	MarkMultipartSession(ctx context.Context, id int64, sessionID string, initiatedAt, at time.Time) (bool, error)
	MarkCompletionAttempted(ctx context.Context, id int64, at time.Time) (bool, error)
	MarkCompleted(ctx context.Context, id int64, itemID int64, at time.Time) (bool, error)
	MarkAborted(ctx context.Context, id int64, reason string, at time.Time) (bool, error)
	MarkExpired(ctx context.Context, id int64, at time.Time) (bool, error)
	ExpireStale(ctx context.Context, at time.Time) (int64, error)
}
