package uploads

import (
	"context"
	"errors"
	"time"

	"app/services/cloudstorage"
)

// Service owns reservation state transitions. Provider work happens between its
// calls, never inside the connection lock.
type Service struct {
	store    Store
	now      func() time.Time
	newNonce func() (string, error)
}

// NewService returns a reservation service using the wall clock and a
// cryptographically random nonce source.
func NewService(store Store) *Service {
	return &Service{store: store, now: time.Now, newNonce: newNonce}
}

// Reserve creates or idempotently replays one pending destination reservation.
// The parent folder is snapshotted under the connection lock; active folder
// work blocks a new reservation, and a pending row for the same destination
// blocks a different idempotency key.
func (s *Service) Reserve(ctx context.Context, command ReserveCommand) (Reservation, error) {
	command, plan, err := validateReserveCommand(command)
	if err != nil {
		return Reservation{}, err
	}
	now := s.now().UTC()
	var reservation Reservation
	err = s.store.WithConnectionLock(ctx, command.UserID, command.ConnectionID, func(ctx context.Context, tx Locked) error {
		connection := tx.Connection()
		if connection.Status != "active" {
			return ErrConnectionInactive
		}
		if command.Transport == TransportMultipart && connection.Provider != "s3" {
			return ErrUnsupportedTransport
		}
		existing, found, err := tx.FindByIdempotencyKey(ctx, command.IdempotencyKey)
		if err != nil {
			return err
		}
		if found {
			if !sameReserveRequest(existing, command) {
				return ErrIdempotencyConflict
			}
			if existing.Status == StatusPending && !existing.Live(now) && !completionInFlight(existing, now) {
				_, _ = tx.MarkExpired(ctx, existing.ID, now)
				existing.Status = StatusExpired
				existing.UpdatedAt = now
			}
			// Replays return the original row even when it is terminal; the
			// caller must inspect Live before issuing another URL.
			reservation = existing
			return nil
		}
		expiry, err := reservationExpiry(now, command.TTL, connection.CredentialExpiresAt, command.Transport)
		if err != nil {
			return err
		}
		active, err := tx.HasActiveFolderOperations(ctx)
		if err != nil {
			return err
		}
		if active {
			return ErrFolderWorkPending
		}
		parentID := copyInt64Pointer(command.ParentID)
		parentRef := ""
		if parentID != nil {
			parent, err := tx.ParentSnapshot(ctx, *parentID)
			if err != nil {
				return err
			}
			parentRef = parent.ProviderRef
		}
		if len(parentRef) > MaxParentRefBytes {
			return invalid("parent folder reference is too long")
		}
		destinationRef := ""
		if connection.Provider == "s3" {
			destinationRef, err = cloudstorage.S3DestinationKey(cloudstorage.Ref(parentRef), command.Name)
			if err != nil {
				return invalid("destination key is invalid")
			}
		}
		if len(destinationRef) > MaxDestinationRef {
			return invalid("destination reference is too long")
		}
		if _, err := tx.ExpirePendingDestination(ctx, parentID, command.Name, now); err != nil {
			return err
		}
		_, found, err = tx.FindPendingDestination(ctx, parentID, command.Name, now)
		if err != nil {
			return err
		}
		if found {
			return ErrDestinationPending
		}
		nonce, err := s.newNonce()
		if err != nil {
			return err
		}
		created, err := tx.CreateReservation(ctx, Reservation{
			UserID:         command.UserID,
			ConnectionID:   command.ConnectionID,
			Provider:       connection.Provider,
			Transport:      command.Transport,
			ParentID:       parentID,
			ParentRef:      parentRef,
			Name:           command.Name,
			DestinationRef: destinationRef,
			SizeBytes:      command.SizeBytes,
			ContentType:    command.ContentType,
			Nonce:          nonce,
			IdempotencyKey: command.IdempotencyKey,
			PartSize:       plan.PartSize,
			PartCount:      plan.PartCount,
			Status:         StatusPending,
			ExpiresAt:      expiry,
			CreatedAt:      now,
			UpdatedAt:      now,
		})
		if err != nil {
			return err
		}
		reservation = created

		return nil
	})
	if err != nil {
		return Reservation{}, err
	}

	return reservation, nil
}

// AttachMultipartSession binds one app-owned provider upload ID to a pending
// multipart reservation. Repeating the same ID is idempotent; a different ID is
// rejected so two browser sessions cannot share a reservation.
func (s *Service) AttachMultipartSession(ctx context.Context, command AttachSessionCommand) (Reservation, error) {
	if command.UserID <= 0 || command.ConnectionID <= 0 || command.ReservationID <= 0 {
		return Reservation{}, invalid("reservation identifiers are required")
	}
	if err := validateSessionID(command.SessionID); err != nil {
		return Reservation{}, err
	}
	now := s.now().UTC()
	var reservation Reservation
	err := s.store.WithConnectionLock(ctx, command.UserID, command.ConnectionID, func(ctx context.Context, tx Locked) error {
		current, err := tx.FindReservation(ctx, command.ReservationID)
		if err != nil {
			return err
		}
		if current.Transport != TransportMultipart {
			return ErrUnsupportedTransport
		}
		if err := reservationStatusError(current); err != nil {
			return err
		}
		if !current.Live(now) {
			if !completionInFlight(current, now) {
				_, _ = tx.MarkExpired(ctx, current.ID, now)
			}
			return ErrReservationExpired
		}
		if current.ProviderUploadID == command.SessionID {
			reservation = current
			return nil
		}
		if current.ProviderUploadID != "" {
			return ErrSessionConflict
		}
		updated, err := tx.MarkMultipartSession(ctx, current.ID, command.SessionID, now)
		if err != nil {
			return err
		}
		if !updated {
			return ErrSessionConflict
		}
		current.ProviderUploadID = command.SessionID
		current.UpdatedAt = now
		reservation = current

		return nil
	})
	if err != nil {
		return Reservation{}, err
	}

	return reservation, nil
}

// BeginCompletion authorizes exactly one provider completion attempt while the
// reservation is still live. The completion call happens after this method
// returns; Finalize records its verified result.
func (s *Service) BeginCompletion(ctx context.Context, command BeginCompletionCommand) (Reservation, error) {
	if command.UserID <= 0 || command.ConnectionID <= 0 || command.ReservationID <= 0 {
		return Reservation{}, invalid("reservation identifiers are required")
	}
	now := s.now().UTC()
	var reservation Reservation
	err := s.store.WithConnectionLock(ctx, command.UserID, command.ConnectionID, func(ctx context.Context, tx Locked) error {
		current, err := tx.FindReservation(ctx, command.ReservationID)
		if err != nil {
			return err
		}
		if err := reservationStatusError(current); err != nil {
			return err
		}
		if !current.Live(now) {
			if current.CompletionAttempted == nil {
				_, _ = tx.MarkExpired(ctx, current.ID, now)
			}
			return ErrReservationExpired
		}
		if current.Transport == TransportMultipart && current.ProviderUploadID == "" {
			return ErrSessionMissing
		}
		if err := s.parentMatches(ctx, tx, current); err != nil {
			_, _ = tx.MarkAborted(ctx, current.ID, "stale_parent", now)
			return err
		}
		if current.CompletionAttempted == nil {
			updated, err := tx.MarkCompletionAttempted(ctx, current.ID, now)
			if err != nil {
				return err
			}
			if !updated {
				return ErrCompletionNotAllowed
			}
			attemptedAt := now
			current.CompletionAttempted = &attemptedAt
			current.UpdatedAt = now
		}
		reservation = current
		return nil
	})
	if err != nil {
		return Reservation{}, err
	}

	return reservation, nil
}

// Finalize records a verified object completion and indexes it atomically with
// the completed state. A replay for an already completed reservation returns
// the original item without calling Index again. A late completion is accepted
// only within CompletionGrace of expiry; after that the reservation is expired
// and any remote object is left untouched.
func (s *Service) Finalize(ctx context.Context, command FinalizeCommand) (FinalizeResult, error) {
	if command.UserID <= 0 || command.ConnectionID <= 0 || command.ReservationID <= 0 {
		return FinalizeResult{}, invalid("reservation identifiers are required")
	}
	now := s.now().UTC()
	var result FinalizeResult
	err := s.store.WithConnectionLock(ctx, command.UserID, command.ConnectionID, func(ctx context.Context, tx Locked) error {
		current, err := tx.FindReservation(ctx, command.ReservationID)
		if err != nil {
			return err
		}
		switch current.Status {
		case StatusCompleted:
			if current.ItemID == nil {
				return errors.New("uploads: completed reservation has no indexed item")
			}
			result = FinalizeResult{Reservation: current, ItemID: *current.ItemID, AlreadyCompleted: true}
			return nil
		case StatusAborted:
			return ErrReservationAborted
		case StatusExpired:
			return ErrReservationExpired
		}
		if !now.Before(current.CompletionDeadline()) {
			_, _ = tx.MarkExpired(ctx, current.ID, now)
			return ErrReservationExpired
		}
		if current.CompletionAttempted == nil {
			return ErrCompletionNotAllowed
		}
		if err := s.parentMatches(ctx, tx, current); err != nil {
			_, _ = tx.MarkAborted(ctx, current.ID, "stale_parent", now)
			return err
		}
		if err := current.validateObject(command.Object); err != nil {
			_, _ = tx.MarkAborted(ctx, current.ID, "metadata_mismatch", now)
			return err
		}
		if current.Transport == TransportMultipart {
			if err := current.ValidateParts(command.ListedParts, command.BrowserParts); err != nil {
				_, _ = tx.MarkAborted(ctx, current.ID, "part_mismatch", now)
				return err
			}
		} else if len(command.ListedParts) > 0 || len(command.BrowserParts) > 0 {
			return invalid("proxy uploads do not carry multipart parts")
		}
		if command.Index == nil {
			return invalid("an index callback is required")
		}
		itemID, err := command.Index(ctx, current, command.Object)
		if err != nil {
			return err
		}
		if itemID <= 0 {
			return invalid("index callback returned an invalid item")
		}
		updated, err := tx.MarkCompleted(ctx, current.ID, itemID, now)
		if err != nil {
			return err
		}
		if !updated {
			return ErrUniqueConflict
		}
		completedAt := now
		current.Status = StatusCompleted
		current.CompletedAt = &completedAt
		current.ItemID = &itemID
		current.UpdatedAt = now
		result = FinalizeResult{Reservation: current, ItemID: itemID}

		return nil
	})
	if err != nil {
		return FinalizeResult{}, err
	}

	return result, nil
}

// Abort abandons a reservation before any completion attempt. A provider
// multipart session may be aborted by the transport after this returns; no
// remote object is ever deleted.
func (s *Service) Abort(ctx context.Context, command AbortCommand) error {
	if command.UserID <= 0 || command.ConnectionID <= 0 || command.ReservationID <= 0 {
		return invalid("reservation identifiers are required")
	}
	reason, err := validateReason(command.Reason)
	if err != nil {
		return err
	}
	now := s.now().UTC()

	return s.store.WithConnectionLock(ctx, command.UserID, command.ConnectionID, func(ctx context.Context, tx Locked) error {
		current, err := tx.FindReservation(ctx, command.ReservationID)
		if err != nil {
			return err
		}
		switch current.Status {
		case StatusCompleted:
			return ErrReservationCompleted
		case StatusAborted:
			return nil
		case StatusExpired:
			return ErrReservationExpired
		}
		if current.CompletionAttempted != nil {
			return ErrCompletionAttempted
		}
		if !current.Live(now) {
			_, _ = tx.MarkExpired(ctx, current.ID, now)
			return ErrReservationExpired
		}
		updated, err := tx.MarkAborted(ctx, current.ID, reason, now)
		if err != nil {
			return err
		}
		if !updated {
			return ErrUniqueConflict
		}

		return nil
	})
}

// GuardMutation reports whether a live reservation blocks a folder mutation or
// disconnect. It runs under the connection lock as a preflight; a handler that
// already holds that lock must call PendingReservationExists inside its own
// transaction so the check and mutation are atomic.
func (s *Service) GuardMutation(ctx context.Context, userID, connectionID int64) error {
	if userID <= 0 || connectionID <= 0 {
		return invalid("owning user and connection are required")
	}
	now := s.now().UTC()
	blocked := false
	err := s.store.WithConnectionLock(ctx, userID, connectionID, func(ctx context.Context, tx Locked) error {
		var err error
		blocked, err = tx.HasLivePending(ctx, now)
		return err
	})
	if err != nil {
		return err
	}
	if blocked {
		return ErrUploadPending
	}

	return nil
}

// ExpireStale demotes expired pending reservations for one owned connection.
// It is safe to run repeatedly and performs no provider or cleanup call.
func (s *Service) ExpireStale(ctx context.Context, userID, connectionID int64) (int64, error) {
	if userID <= 0 || connectionID <= 0 {
		return 0, invalid("owning user and connection are required")
	}
	now := s.now().UTC()
	var expired int64
	err := s.store.WithConnectionLock(ctx, userID, connectionID, func(ctx context.Context, tx Locked) error {
		var err error
		expired, err = tx.ExpireStale(ctx, now)
		return err
	})

	return expired, err
}

func (s *Service) parentMatches(ctx context.Context, tx Locked, reservation Reservation) error {
	if reservation.ParentID == nil {
		return nil
	}
	parent, err := tx.ParentSnapshot(ctx, *reservation.ParentID)
	if errors.Is(err, ErrParentNotFound) {
		return ErrParentStale
	}
	if err != nil {
		return err
	}
	if parent.ProviderRef != reservation.ParentRef {
		return ErrParentStale
	}

	return nil
}

func reservationStatusError(reservation Reservation) error {
	switch reservation.Status {
	case StatusCompleted:
		return ErrReservationCompleted
	case StatusAborted:
		return ErrReservationAborted
	case StatusExpired:
		return ErrReservationExpired
	default:
		return nil
	}
}

// ReservationState returns one reservation snapshot for a transport that lost
// its response. It takes the connection lock so the state cannot change while
// the caller decides between Stat, Complete, and Finalize.
func (s *Service) ReservationState(ctx context.Context, userID, connectionID, reservationID int64) (Reservation, error) {
	if userID <= 0 || connectionID <= 0 || reservationID <= 0 {
		return Reservation{}, invalid("reservation identifiers are required")
	}
	var reservation Reservation
	err := s.store.WithConnectionLock(ctx, userID, connectionID, func(ctx context.Context, tx Locked) error {
		current, err := tx.FindReservation(ctx, reservationID)
		if err != nil {
			return err
		}
		reservation = current
		return nil
	})

	return reservation, err
}
