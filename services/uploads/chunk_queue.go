package uploads

import (
	"context"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"
)

// ChunkClaimRecoveryWindow is how long a claimed provider write may stay in the
// transferring status before its worker is presumed gone. The worker mirrors the
// same window as jobs.chunkUploadClaimRecovery: it first treats such a record as
// unconfirmed, never re-sends it, and NextQueued only surfaces the record after
// this much time has passed.
const ChunkClaimRecoveryWindow = 12 * time.Hour

// ChunkUploadQueue is the durable queue seam the chunk worker consumes. It
// mirrors jobs.ChunkUploadQueue; this package cannot import jobs because jobs
// imports it.
type ChunkUploadQueue interface {
	ChunkIntakeStore
	// NextQueued returns one intake the worker may act on: the oldest queued
	// intake, or a transferring intake whose claim is older than the recovery
	// window. The bool is false when neither exists.
	NextQueued(ctx context.Context) (ChunkIntakeRecord, bool, error)
}

// PostgresChunkUploadQueue is the production chunk queue. It reuses the intake
// store for the claim and terminal compare-and-set writes and adds the single
// recovery scan the worker needs.
type PostgresChunkUploadQueue struct {
	PostgresChunkIntakeStore
}

// NewPostgresChunkUploadQueue returns the production chunk queue.
func NewPostgresChunkUploadQueue() PostgresChunkUploadQueue {
	return PostgresChunkUploadQueue{PostgresChunkIntakeStore: NewPostgresChunkIntakeStore()}
}

var _ ChunkUploadQueue = PostgresChunkUploadQueue{}

// chunkIntakeNextQueuedSQL claims one recoverable intake. Queued intake is
// ordered by its durable handoff (queued_at,id), so the oldest job is attempted
// first; a transferring intake joins only after its claim passed the recovery
// window. FOR UPDATE SKIP LOCKED keeps concurrent workers from scanning the same
// row while one of them holds it. The one placeholder is the recovery cutoff.
const chunkIntakeNextQueuedSQL = `select ` + chunkIntakeColumns + ` from cloud_chunk_intakes
 where status='queued' or (status='transferring' and claimed_at<?)
 order by queued_at,id
 limit 1 for update skip locked`

// NextQueued claims one queued or abandoned intake for this worker. A missing
// row is not an error: the queue is simply empty for this scan.
func (PostgresChunkUploadQueue) NextQueued(ctx context.Context) (ChunkIntakeRecord, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cutoff := date.Now(ctx).UTC().Add(-ChunkClaimRecoveryWindow)
	row, err := db.SelectOne[chunkIntakeRow](ctx, chunkIntakeNextQueuedSQL, cutoff)
	if db.IsNotFound(err) {
		return ChunkIntakeRecord{}, false, nil
	}
	if err != nil {
		return ChunkIntakeRecord{}, false, err
	}
	record, err := row.record()
	if err != nil {
		return ChunkIntakeRecord{}, false, err
	}

	return record, true, nil
}
