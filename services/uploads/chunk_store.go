package uploads

import (
	"context"
	"errors"
)

// ErrChunkIntakeRevision reports a Save whose optimistic revision no longer
// matches the stored record. The caller must reload the record and retry its
// transition; a newer handoff or provider claim is never overwritten.
var ErrChunkIntakeRevision = errors.New("chunk intake record revision conflict")

// ChunkIntakeStore persists the durable state of one proxy chunk intake. Both
// calls run inside the caller's transaction that already holds the owning
// cloud_connections row lock, so the record read, transitioned, and saved there
// is serialized with reservation changes; the store opens no transaction and
// takes no lock of its own.
//
// Save is a compare-and-set on ChunkIntakeRecord.Version. A stale revision fails
// with ErrChunkIntakeRevision instead of replacing a newer record, and a
// successful save increments the stored revision. The in-memory fake in the
// tests models that transaction.
type ChunkIntakeStore interface {
	// Load returns the record for one owned reservation. The bool is false when
	// no intake was ever started for it.
	Load(ctx context.Context, userID, connectionID, reservationID int64) (ChunkIntakeRecord, bool, error)
	// Save persists record at its current revision and increments the stored
	// revision.
	Save(ctx context.Context, record ChunkIntakeRecord) error
}
