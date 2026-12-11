package uploads

import (
	"context"
	"fmt"
)

// ChunkUploadFactory mirrors jobs.ChunkUploadFactory. jobs imports this package,
// so the worker's concrete result type cannot be named from here; production
// wiring adapts the returned ChunkUploadTarget into jobs.ChunkUploadTarget,
// whose fields are identical. The method set is asserted below.
type ChunkUploadFactory interface {
	Open(ctx context.Context, intake ChunkIntakeRecord) (ChunkUploadTarget, error)
}

// ChunkUploadTarget is the owned write path for one claimed intake: the pinned
// reservation that authorizes exactly this write, its provider stream transport,
// and the private spool that holds the staged chunks.
type ChunkUploadTarget struct {
	Reservation Reservation
	Transport   StreamTransport
	Spool       *ChunkSpool
}

// ChunkStreamTransportBuilder supplies the provider stream transport for one
// owned connection. It is the same seam the legacy proxy path uses
// (cloudfiles.UploadTransportProvider.Stream), so production passes the same
// provider and the chunk worker builds S3/Google transports with exactly the
// existing provider logic. The factory never writes or reads through the
// transport; only the worker does.
type ChunkStreamTransportBuilder interface {
	Stream(ctx context.Context, userID, connectionID int64) (StreamTransport, error)
}

// PostgresChunkUploadFactory resolves the write path of a claimed chunk intake
// from the production reservation store. Open runs one short state transaction
// that locks the owning connection and the reservation, so the snapshot it
// verifies cannot change between the check and the returned target.
type PostgresChunkUploadFactory struct {
	store      Store
	transports ChunkStreamTransportBuilder
	spool      *ChunkSpool
}

var _ ChunkUploadFactory = (*PostgresChunkUploadFactory)(nil)

// NewPostgresChunkUploadFactory opens the configured private spool root and
// returns the production factory. Opening the root is the only filesystem work
// at wiring time; the factory then opens no per-intake resources. The caller
// owns Close.
func NewPostgresChunkUploadFactory(store Store, transports ChunkStreamTransportBuilder, spoolRoot string) (*PostgresChunkUploadFactory, error) {
	if store == nil {
		return nil, fmt.Errorf("chunk upload factory requires a reservation store")
	}
	if transports == nil {
		return nil, fmt.Errorf("chunk upload factory requires a stream transport builder")
	}
	spool, err := NewChunkSpool(spoolRoot)
	if err != nil {
		return nil, err
	}

	return &PostgresChunkUploadFactory{store: store, transports: transports, spool: spool}, nil
}

// Close releases the spool root directory handle. It must not run while a
// worker is still reading a chunk from the returned spool.
func (f *PostgresChunkUploadFactory) Close() error {
	if f == nil || f.spool == nil {
		return nil
	}
	err := f.spool.Close()
	f.spool = nil

	return err
}

// Open returns the pinned write path for one claimed intake. It reloads the
// reservation and its connection inside the connection lock, rejects every
// change from the intake snapshot with a definitive error, and builds the
// provider transport through the legacy proxy seam. It performs no provider
// call: the returned transport is written by the worker only after this returns.
func (f *PostgresChunkUploadFactory) Open(ctx context.Context, intake ChunkIntakeRecord) (ChunkUploadTarget, error) {
	if f == nil || f.store == nil || f.transports == nil || f.spool == nil {
		return ChunkUploadTarget{}, fmt.Errorf("chunk upload factory is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	snapshot := intake.Snapshot
	var target ChunkUploadTarget
	err := f.store.WithConnectionLock(ctx, snapshot.UserID, snapshot.ConnectionID, func(ctx context.Context, locked Locked) error {
		reservation, err := locked.FindReservation(ctx, snapshot.ReservationID)
		if err != nil {
			return err
		}
		if err := chunkUploadPinnedTarget(locked.Connection(), reservation, snapshot); err != nil {
			return err
		}
		transport, err := f.transports.Stream(ctx, snapshot.UserID, snapshot.ConnectionID)
		if err != nil {
			return err
		}
		if transport == nil || transport.Kind() != TransportProxy {
			return fmt.Errorf("%w: provider did not build a proxy stream transport", ErrUnsupportedTransport)
		}
		target = ChunkUploadTarget{Reservation: reservation, Transport: transport, Spool: f.spool}

		return nil
	})
	if err != nil {
		return ChunkUploadTarget{}, err
	}

	return target, nil
}

// chunkUploadPinnedTarget reports whether the reloaded reservation is still
// exactly the destination the intake snapshotted. A mismatch is a redirection,
// not a retry: the worker must not write the staged bytes anywhere else. Every
// rejection wraps a sentinel the worker already maps to a durable failure code:
// ErrDestinationConflict ("conflict") for a changed snapshot and
// ErrUnsupportedTransport ("invalid_reservation") for a non-proxy path. A
// missing connection or reservation stays the store's definitive not-found
// sentinel rather than a generic error.
func chunkUploadPinnedTarget(connection Connection, reservation Reservation, snapshot ChunkIntakeSnapshot) error {
	if connection.ID != snapshot.ConnectionID || connection.UserID != snapshot.UserID {
		return fmt.Errorf("%w: connection does not belong to the intake owner", ErrDestinationConflict)
	}
	if reservation.Transport != TransportProxy {
		return fmt.Errorf("%w: reservation transport is %q, not proxy", ErrUnsupportedTransport, reservation.Transport)
	}
	if connection.Provider != snapshot.Provider || reservation.Provider != snapshot.Provider {
		return fmt.Errorf("%w: provider changed from %q", ErrDestinationConflict, snapshot.Provider)
	}
	if reservation.ID != snapshot.ReservationID || reservation.UserID != snapshot.UserID || reservation.ConnectionID != snapshot.ConnectionID {
		return fmt.Errorf("%w: reservation identity changed", ErrDestinationConflict)
	}
	if reservation.Name != snapshot.Name {
		return fmt.Errorf("%w: name changed from %q", ErrDestinationConflict, snapshot.Name)
	}
	if !sameParent(reservation.ParentID, snapshot.ParentID) {
		return fmt.Errorf("%w: parent changed", ErrDestinationConflict)
	}
	if reservation.ParentRef != snapshot.ParentRef {
		return fmt.Errorf("%w: parent reference changed", ErrDestinationConflict)
	}
	if reservation.SizeBytes != snapshot.SizeBytes {
		return fmt.Errorf("%w: size changed from %d", ErrDestinationConflict, snapshot.SizeBytes)
	}
	if reservation.DestinationRef != snapshot.DestinationRef {
		return fmt.Errorf("%w: destination changed from %q", ErrDestinationConflict, snapshot.DestinationRef)
	}

	return nil
}
