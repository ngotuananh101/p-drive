package uploads

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"app/services/cloudstorage"
)

const (
	// ChunkIntakeTTL is the maximum lifetime of an unfinished receiving intake.
	// Once the intake is handed off to durable work it no longer expires, even
	// when the job has been queued or transferring for days.
	ChunkIntakeTTL = 24 * time.Hour
)

var (
	// ErrInvalidChunkIntake reports a snapshot or status that cannot describe a
	// proxy chunk intake.
	ErrInvalidChunkIntake = errors.New("invalid chunk intake")
	// ErrChunkManifest reports committed chunks that do not exactly cover the
	// pinned upload size.
	ErrChunkManifest = errors.New("chunk intake manifest does not cover the pinned size")
)

// ChunkIntakeSnapshot is the immutable reservation identity pinned when a
// proxy chunk intake starts. Later reservation or parent changes must not
// redirect the chunks: the destination, name, pinned size, and opaque spool
// token are copied here and reused for every chunk and for the durable handoff.
//
// The snapshot does not carry a status; see ChunkIntake.
type ChunkIntakeSnapshot struct {
	ReservationID  int64
	UserID         int64
	ConnectionID   int64
	Provider       string
	Name           string
	ParentID       *int64
	ParentRef      string
	DestinationRef string
	SizeBytes      int64
	SpoolToken     string
	// StartedAt is the reservation start the 24 hour deadline is anchored to.
	// It is pinned once, so recreating the row never shifts the deadline.
	StartedAt time.Time
	ExpiresAt time.Time
}

// NewChunkIntakeSnapshot pins the identity of one proxy reservation. startedAt
// is the reservation creation time; the intake expires after the 24 hour
// ceiling regardless of the shorter reservation or part-URL window.
func NewChunkIntakeSnapshot(reservation Reservation, spoolToken string, startedAt time.Time) (ChunkIntakeSnapshot, error) {
	if reservation.ID <= 0 || reservation.UserID <= 0 || reservation.ConnectionID <= 0 {
		return ChunkIntakeSnapshot{}, invalidChunkIntake("reservation, user, and connection are required")
	}
	if reservation.Transport != TransportProxy {
		return ChunkIntakeSnapshot{}, invalidChunkIntake("chunk intake requires a proxy reservation")
	}
	provider := strings.TrimSpace(reservation.Provider)
	if provider == "" || strings.ContainsFunc(provider, unicode.IsControl) {
		return ChunkIntakeSnapshot{}, invalidChunkIntake("provider is missing or invalid")
	}
	if err := cloudstorage.ValidateUploadName(reservation.Name); err != nil {
		return ChunkIntakeSnapshot{}, invalidChunkIntake("file name is invalid")
	}
	if len(reservation.Name) > MaxNameBytes {
		return ChunkIntakeSnapshot{}, invalidChunkIntake("file name is too long")
	}
	if reservation.SizeBytes < 0 {
		return ChunkIntakeSnapshot{}, invalidChunkIntake("pinned size cannot be negative")
	}
	if !ValidUploadID(spoolToken) {
		return ChunkIntakeSnapshot{}, invalidChunkIntake("spool token is malformed")
	}
	if startedAt.IsZero() {
		return ChunkIntakeSnapshot{}, invalidChunkIntake("intake start time is required")
	}

	start := startedAt.UTC()

	return ChunkIntakeSnapshot{
		ReservationID:  reservation.ID,
		UserID:         reservation.UserID,
		ConnectionID:   reservation.ConnectionID,
		Provider:       provider,
		Name:           reservation.Name,
		ParentID:       copyInt64Pointer(reservation.ParentID),
		ParentRef:      reservation.ParentRef,
		DestinationRef: reservation.DestinationRef,
		SizeBytes:      reservation.SizeBytes,
		SpoolToken:     spoolToken,
		StartedAt:      start,
		ExpiresAt:      start.Add(ChunkIntakeTTL),
	}, nil
}

// ValidateExpiry reports whether the pinned deadline stays inside the intake
// envelope anchored to the reservation start: later than the start and never
// later than the ChunkIntakeTTL ceiling. The migration permits any earlier
// deadline, so a stored row that drifted earlier is still loadable; only a
// deadline at or before the start or beyond the ceiling fails closed. A
// restored snapshot is checked rather than trusted, because a longer deadline
// would silently extend the window that holds abandoned chunks.
func (s ChunkIntakeSnapshot) ValidateExpiry() error {
	if s.StartedAt.IsZero() {
		return invalidChunkIntake("intake start time is required")
	}
	// The table's check (expires_at > started_at) keeps this branch
	// unreachable for stored rows; it still guards a hand-built snapshot.
	if !s.ExpiresAt.After(s.StartedAt) {
		return invalidChunkIntake("intake deadline is not after the start")
	}
	if s.ExpiresAt.After(s.StartedAt.Add(ChunkIntakeTTL)) {
		return invalidChunkIntake("intake deadline is beyond the 24 hour ceiling from the start")
	}

	return nil
}

// ChunkManifestEntry is one committed chunk: a zero-based index and the exact
// number of bytes published for it.
type ChunkManifestEntry struct {
	Index  int64
	Length int64
}

// VerifyChunkManifest reports whether the committed chunks exactly cover the
// pinned size. An empty upload is complete with no chunks. Otherwise every
// index in 0..ChunkCount(size)-1 must appear exactly once with the exact length
// returned by ChunkLength. The manifest may be in any order. It rejects missing,
// duplicate, out-of-range, and resized chunks.
func VerifyChunkManifest(sizeBytes int64, entries []ChunkManifestEntry) error {
	count, err := ChunkCount(sizeBytes)
	if err != nil {
		return fmt.Errorf("%w: pinned size is invalid: %v", ErrChunkManifest, err)
	}
	if count == 0 {
		if len(entries) != 0 {
			return fmt.Errorf("%w: empty upload has %d chunk entries", ErrChunkManifest, len(entries))
		}

		return nil
	}
	// Check the count before allocating: a huge pinned size must fail on a
	// short manifest rather than allocate an index table for it.
	if int64(len(entries)) != count {
		return fmt.Errorf("%w: expected %d chunks, manifest has %d", ErrChunkManifest, count, len(entries))
	}

	seen := make([]bool, len(entries))
	for _, entry := range entries {
		if entry.Index < 0 || entry.Index >= count {
			return fmt.Errorf("%w: chunk index %d is outside the upload", ErrChunkManifest, entry.Index)
		}
		if seen[entry.Index] {
			return fmt.Errorf("%w: chunk index %d appears twice", ErrChunkManifest, entry.Index)
		}
		seen[entry.Index] = true
		length, err := ChunkLength(sizeBytes, entry.Index)
		if err != nil {
			return fmt.Errorf("%w: chunk %d: %v", ErrChunkManifest, entry.Index, err)
		}
		if entry.Length != length {
			return fmt.Errorf("%w: chunk %d has %d bytes, expected %d", ErrChunkManifest, entry.Index, entry.Length, length)
		}
	}

	return nil
}

// ChunkIntakeStatus is the durable state of one proxy chunk intake.
type ChunkIntakeStatus string

const (
	// ChunkIntakeReceiving accepts chunks. It is the only status that expires.
	ChunkIntakeReceiving ChunkIntakeStatus = "receiving"
	// ChunkIntakeQueued is durably handed off to exactly one logical job. Closing
	// the browser does not cancel it, and its chunks are retained.
	ChunkIntakeQueued ChunkIntakeStatus = "queued"
	// ChunkIntakeTransferring has claimed its one provider write. Chunks must be
	// retained and local cancellation can no longer be promised.
	ChunkIntakeTransferring ChunkIntakeStatus = "transferring"
	// ChunkIntakeVerified has a verified provider object and is terminal.
	ChunkIntakeVerified ChunkIntakeStatus = "verified"
	// ChunkIntakeCancelled was cancelled before a provider write claim and is
	// terminal.
	ChunkIntakeCancelled ChunkIntakeStatus = "cancelled"
	// ChunkIntakeFailed is a terminal failure.
	ChunkIntakeFailed ChunkIntakeStatus = "failed"
	// ChunkIntakeUnconfirmed has an ambiguous provider outcome. It stays visible
	// for reconciliation, is not terminal, and is never automatically re-sent.
	ChunkIntakeUnconfirmed ChunkIntakeStatus = "unconfirmed"
)

// Valid reports whether the status is one the intake state machine understands.
func (s ChunkIntakeStatus) Valid() bool {
	switch s {
	case ChunkIntakeReceiving, ChunkIntakeQueued, ChunkIntakeTransferring,
		ChunkIntakeVerified, ChunkIntakeCancelled, ChunkIntakeFailed, ChunkIntakeUnconfirmed:
		return true
	}

	return false
}

// Terminal reports whether the intake reached a final state. Unconfirmed is
// not terminal: an ambiguous provider outcome still needs reconciliation.
func (s ChunkIntakeStatus) Terminal() bool {
	switch s {
	case ChunkIntakeVerified, ChunkIntakeCancelled, ChunkIntakeFailed:
		return true
	}

	return false
}

// Cancellable reports whether a local cancel may still discard the spool. It is
// limited to intake that has not claimed its one provider write. Transferring,
// unconfirmed, and terminal intake cannot promise cancellation.
func (s ChunkIntakeStatus) Cancellable() bool {
	return s == ChunkIntakeReceiving || s == ChunkIntakeQueued
}

// ChunkIntake combines the pinned snapshot with its current durable status.
type ChunkIntake struct {
	Snapshot ChunkIntakeSnapshot
	Status   ChunkIntakeStatus
}

// Expired reports whether a receiving intake passed its pinned 24 hour deadline.
// Queued, transferring, verified, unconfirmed, and terminal intake never expire
// here; an unreadable status also never expires, so corrupt state cannot lose
// work.
func (i ChunkIntake) Expired(now time.Time) bool {
	if i.Status != ChunkIntakeReceiving || i.Snapshot.ExpiresAt.IsZero() {
		return false
	}

	return !i.Snapshot.ExpiresAt.After(now)
}

// RetainsChunks reports whether the staged chunks must be kept. Receiving intake
// keeps them until expiry; queued, transferring, and unconfirmed intake always
// keeps them, regardless of how old it is. Only terminal intake that has been
// handled may release local chunks. Unknown statuses fail closed and retain.
func (i ChunkIntake) RetainsChunks(now time.Time) bool {
	switch i.Status {
	case ChunkIntakeVerified, ChunkIntakeCancelled, ChunkIntakeFailed:
		return false
	case ChunkIntakeReceiving:
		return !i.Expired(now)
	}

	return true
}

func invalidChunkIntake(message string) error {
	return fmt.Errorf("%w: %s", ErrInvalidChunkIntake, message)
}
