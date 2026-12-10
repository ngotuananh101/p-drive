package uploads

import (
	"context"
	"errors"
	"fmt"
	"time"

	"app/services/cloudstorage"
	"go.laravel.com/date"
)

// Service owns reservation state transitions. Provider work happens between its
// calls, never inside the connection lock.
type Service struct {
	store Store
	// now reads the application clock carried by the request context. Every
	// liveness, grace, TTL, and credential decision reads it inside the
	// connection lock so time spent waiting for the lock cannot extend
	// authority granted by a stale snapshot.
	now      func(context.Context) time.Time
	newNonce func() (string, error)
}

// NewService returns a reservation service using the application clock and a
// cryptographically random nonce source. The clock panics when ctx carries no
// application scope, so every call must pass a request or job context.
func NewService(store Store) *Service {
	return &Service{store: store, now: date.Now, newNonce: newNonce}
}

// Reserve creates or idempotently replays one pending destination reservation.
// The parent folder is snapshotted under the connection lock; active folder
// work blocks a new reservation, and a pending row for the same destination
// blocks a different idempotency key.
//
// A new upload is checked against the locked connection's max_upload_bytes
// setting and fails with ErrUploadTooLarge before a nonce or row is created. A
// replay returns the original row without re-checking the current limit, so it
// never authorizes a new body read or part URL by itself: before signing any
// URL or streaming the body, the handler must compare the current setting
// (cloudstorage.UploadLimit) with the reservation size and refuse a transfer
// whose policy shrank.
func (s *Service) Reserve(ctx context.Context, command ReserveCommand) (Reservation, error) {
	command, plan, err := validateReserveCommand(command)
	if err != nil {
		return Reservation{}, err
	}
	var reservation Reservation
	err = s.store.WithConnectionLock(ctx, command.UserID, command.ConnectionID, func(ctx context.Context, tx Locked) error {
		now := s.clock(ctx)
		connection := tx.Connection()
		if connection.Status != "active" {
			return ErrConnectionInactive
		}
		if command.Transport == TransportMultipart {
			if connection.Provider != "s3" {
				return ErrUnsupportedTransport
			}
			// Enforce direct_upload against the settings read under this same
			// connection lock. A handler snapshot may be stale after a toggle;
			// never create a multipart reservation the capability path will
			// immediately refuse.
			if !cloudstorage.DirectUploadEnabled(connection.Settings) {
				return ErrDirectUploadDisabled
			}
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
				if err := markExpired(ctx, tx, existing.ID, now); err != nil {
					return err
				}
				existing.Status = StatusExpired
				existing.UpdatedAt = now
			}
			// Replays return the original row even when it is terminal; the
			// caller must inspect Live before issuing another URL.
			reservation = existing
			return nil
		}
		// Enforce the connection's current transfer limit for every new upload.
		// Zero (including legacy/malformed settings) means no pDrive ceiling; the
		// provider's object limit still applies. This check runs before a nonce
		// or row exists and under the same connection lock as the settings read.
		if limit := cloudstorage.UploadLimit(connection.Settings); limit > 0 && command.SizeBytes > limit {
			return fmt.Errorf("%w: %d bytes exceeds the connection limit of %d", ErrUploadTooLarge, command.SizeBytes, limit)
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
		maxParentRef := MaxParentRefBytes
		if connection.Provider == "s3" {
			// S3 destination keys are capped at 1024 bytes.
			maxParentRef = MaxDestinationRef
		}
		if len(parentRef) > maxParentRef {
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
	if command.InitiatedAt.IsZero() {
		return Reservation{}, ErrInitiationRequired
	}
	var reservation Reservation
	var outcome error
	err := s.store.WithConnectionLock(ctx, command.UserID, command.ConnectionID, func(ctx context.Context, tx Locked) error {
		now := s.clock(ctx)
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
				if err := markExpired(ctx, tx, current.ID, now); err != nil {
					return err
				}
				current.Status = StatusExpired
				current.UpdatedAt = now
			}
			reservation = current
			outcome = ErrReservationExpired
			return nil
		}
		if current.ProviderUploadID == command.SessionID {
			if current.InitiationAttemptedAt == nil || !current.InitiationAttemptedAt.Equal(command.InitiatedAt) {
				return ErrSessionConflict
			}
			reservation = current
			return nil
		}
		if current.ProviderUploadID != "" {
			return ErrSessionConflict
		}
		if current.InitiationAttemptedAt == nil {
			return ErrInitiationRequired
		}
		if !current.InitiationAttemptedAt.Equal(command.InitiatedAt) {
			return ErrSessionConflict
		}
		updated, err := tx.MarkMultipartSession(ctx, current.ID, command.SessionID, command.InitiatedAt, now)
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

	return reservation, outcome
}

// BeginMultipartSession claims the one permitted provider multipart initiation
// under the connection lock, before any provider call. The first caller wins;
// every later caller receives ErrInitiationAttempted with the original claim so
// an ambiguous or lost initiation stays unknown instead of starting a second
// provider session. If a session ID is already known, ErrSessionConflict
// carries the state to read. Terminal reservations never grant a new claim.
//
// The caller must then call the provider outside the lock and pass the
// returned InitiatedAt verbatim to AttachMultipartSession. A user cancel or
// lazy expiry may release an unattempted initiation; it performs no provider
// object deletion.
func (s *Service) BeginMultipartSession(ctx context.Context, command BeginMultipartSessionCommand) (MultipartSessionClaim, error) {
	if command.UserID <= 0 || command.ConnectionID <= 0 || command.ReservationID <= 0 {
		return MultipartSessionClaim{}, invalid("reservation identifiers are required")
	}
	var claim MultipartSessionClaim
	var outcome error
	err := s.store.WithConnectionLock(ctx, command.UserID, command.ConnectionID, func(ctx context.Context, tx Locked) error {
		now := s.clock(ctx)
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
		if current.ProviderUploadID != "" {
			claim = MultipartSessionClaim{Reservation: current, InitiatedAt: timeOf(current.InitiationAttemptedAt)}
			outcome = ErrSessionConflict
			return nil
		}
		if !current.Live(now) {
			if !completionInFlight(current, now) {
				if err := markExpired(ctx, tx, current.ID, now); err != nil {
					return err
				}
				current.Status = StatusExpired
				current.UpdatedAt = now
			}
			claim = MultipartSessionClaim{Reservation: current}
			outcome = ErrReservationExpired
			return nil
		}
		if current.InitiationAttemptedAt != nil {
			claim = MultipartSessionClaim{Reservation: current, InitiatedAt: *current.InitiationAttemptedAt}
			outcome = ErrInitiationAttempted
			return nil
		}
		updated, err := tx.MarkInitiationAttempted(ctx, current.ID, now)
		if err != nil {
			return err
		}
		if !updated {
			claim = MultipartSessionClaim{Reservation: current, InitiatedAt: timeOf(current.InitiationAttemptedAt)}
			outcome = ErrInitiationAttempted
			return nil
		}
		initiatedAt := now
		current.InitiationAttemptedAt = &initiatedAt
		current.UpdatedAt = now
		claim = MultipartSessionClaim{Reservation: current, InitiatedAt: initiatedAt}
		return nil
	})
	if err != nil {
		return MultipartSessionClaim{}, err
	}

	return claim, outcome
}

// BeginCompletion claims exactly one provider completion attempt while the
// reservation is still live. The claim is a durable compare-and-set on
// completion_attempted_at: the first caller wins and may call the provider
// Complete; every later or concurrent caller receives ErrCompletionAttempted
// with the original claimed snapshot and may only Stat/reconcile, never
// Complete. The provider call happens after this method returns; Finalize
// records its verified result.
func (s *Service) BeginCompletion(ctx context.Context, command BeginCompletionCommand) (Reservation, error) {
	if command.UserID <= 0 || command.ConnectionID <= 0 || command.ReservationID <= 0 {
		return Reservation{}, invalid("reservation identifiers are required")
	}
	var reservation Reservation
	var outcome error
	err := s.store.WithConnectionLock(ctx, command.UserID, command.ConnectionID, func(ctx context.Context, tx Locked) error {
		now := s.clock(ctx)
		current, err := tx.FindReservation(ctx, command.ReservationID)
		if err != nil {
			return err
		}
		if err := reservationStatusError(current); err != nil {
			return err
		}
		if current.Transport == TransportMultipart && current.ProviderUploadID == "" {
			return ErrSessionMissing
		}
		// A claimed completion is a replay for every later caller, even after
		// the reservation's URL expiry: the original claim still owns the one
		// permitted provider completion, and a replay must only Stat/reconcile.
		if current.CompletionAttempted != nil {
			reservation = current
			outcome = ErrCompletionAttempted
			return nil
		}
		if !current.Live(now) {
			if err := markExpired(ctx, tx, current.ID, now); err != nil {
				return err
			}
			current.Status = StatusExpired
			current.UpdatedAt = now
			reservation = current
			outcome = ErrReservationExpired
			return nil
		}
		if err := s.parentMatches(ctx, tx, current); err != nil {
			if !errors.Is(err, ErrParentStale) {
				return err
			}
			if markErr := markAborted(ctx, tx, current.ID, "stale_parent", now); markErr != nil {
				return markErr
			}
			current.Status = StatusAborted
			current.FailureCode = "stale_parent"
			current.UpdatedAt = now
			reservation = current
			outcome = err
			return nil
		}
		updated, err := tx.MarkCompletionAttempted(ctx, current.ID, now)
		if err != nil {
			return err
		}
		if !updated {
			// The durable claim already exists (or the row stopped being
			// completable). Return the original pending snapshot so the caller
			// can reconcile with Stat; it must not call Complete again.
			reservation = current
			if current.CompletionAttempted != nil {
				outcome = ErrCompletionAttempted
				return nil
			}
			return ErrCompletionNotAllowed
		}
		attemptedAt := now
		current.CompletionAttempted = &attemptedAt
		current.UpdatedAt = now
		reservation = current
		return nil
	})
	if err != nil {
		return Reservation{}, err
	}

	return reservation, outcome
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
	var result FinalizeResult
	var outcome error
	err := s.store.WithConnectionLock(ctx, command.UserID, command.ConnectionID, func(ctx context.Context, tx Locked) error {
		now := s.clock(ctx)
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
			if err := markExpired(ctx, tx, current.ID, now); err != nil {
				return err
			}
			outcome = ErrReservationExpired
			return nil
		}
		if current.CompletionAttempted == nil {
			return ErrCompletionNotAllowed
		}
		if err := s.parentMatches(ctx, tx, current); err != nil {
			if !errors.Is(err, ErrParentStale) {
				return err
			}
			if markErr := markAborted(ctx, tx, current.ID, "stale_parent", now); markErr != nil {
				return markErr
			}
			current.Status = StatusAborted
			current.FailureCode = "stale_parent"
			current.UpdatedAt = now
			outcome = err
			return nil
		}
		if err := current.validateObject(command.Object); err != nil {
			if markErr := markAborted(ctx, tx, current.ID, "metadata_mismatch", now); markErr != nil {
				return markErr
			}
			outcome = err
			return nil
		}
		if current.Transport == TransportMultipart {
			// The pre-claim handler validates the authoritative provider listing
			// against the exact reserved plan. Finalize may receive that listing
			// and optional browser evidence, or neither on a claimed replay. It
			// must never require browser-reported ETags.
			var partsErr error
			switch {
			case len(command.ListedParts) > 0:
				partsErr = current.ValidateAuthoritativeParts(command.ListedParts)
				if partsErr == nil {
					partsErr = current.ValidateBrowserEvidence(command.ListedParts, command.BrowserParts)
				}
			case len(command.BrowserParts) > 0:
				return invalid("multipart browser parts require an authoritative listing")
			}
			if partsErr != nil {
				if markErr := markAborted(ctx, tx, current.ID, "part_mismatch", now); markErr != nil {
					return markErr
				}
				outcome = partsErr
				return nil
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
	if outcome != nil {
		return FinalizeResult{}, outcome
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
	var outcome error
	err = s.store.WithConnectionLock(ctx, command.UserID, command.ConnectionID, func(ctx context.Context, tx Locked) error {
		now := s.clock(ctx)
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
			if err := markExpired(ctx, tx, current.ID, now); err != nil {
				return err
			}
			outcome = ErrReservationExpired
			return nil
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
	if err != nil {
		return err
	}

	return outcome
}

// GuardMutation reports whether a live reservation blocks a folder mutation or
// disconnect. It runs under the connection lock as a preflight; a handler that
// already holds that lock must call PendingReservationExists inside its own
// transaction so the check and mutation are atomic.
func (s *Service) GuardMutation(ctx context.Context, userID, connectionID int64) error {
	if userID <= 0 || connectionID <= 0 {
		return invalid("owning user and connection are required")
	}
	blocked := false
	err := s.store.WithConnectionLock(ctx, userID, connectionID, func(ctx context.Context, tx Locked) error {
		var err error
		blocked, err = tx.HasLivePending(ctx, s.clock(ctx))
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
	var expired int64
	err := s.store.WithConnectionLock(ctx, userID, connectionID, func(ctx context.Context, tx Locked) error {
		var err error
		expired, err = tx.ExpireStale(ctx, s.clock(ctx))
		return err
	})

	return expired, err
}

// clock reads the application clock inside the lock, truncated to the
// database's microsecond precision so timestamps round-trip through CAS
// predicates (for example the initiation claim marker).
func (s *Service) clock(ctx context.Context) time.Time {
	return s.now(ctx).UTC().Truncate(time.Microsecond)
}

// markExpired commits an expiry transition. A false result means the row was
// not pending when the CAS ran, which is an invariant failure under the row
// lock; it must roll back rather than silently continue.
func markExpired(ctx context.Context, tx Locked, id int64, at time.Time) error {
	updated, err := tx.MarkExpired(ctx, id, at)
	if err != nil {
		return err
	}
	if !updated {
		return ErrUniqueConflict
	}

	return nil
}

// markAborted commits a terminal abort transition with the same invariant
// handling as markExpired.
func markAborted(ctx context.Context, tx Locked, id int64, reason string, at time.Time) error {
	updated, err := tx.MarkAborted(ctx, id, reason, at)
	if err != nil {
		return err
	}
	if !updated {
		return ErrUniqueConflict
	}

	return nil
}

// timeOf returns the pointed-to time or the zero time.
func timeOf(value *time.Time) time.Time {
	if value == nil {
		return time.Time{}
	}

	return *value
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
