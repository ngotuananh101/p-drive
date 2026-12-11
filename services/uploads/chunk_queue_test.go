package uploads

import (
	"strings"
	"testing"
	"time"
)

// The worker's jobs.ChunkUploadQueue embeds ChunkIntakeStore and adds the one
// recovery scan. These tests pin the durable statement's shape without a
// database: the columns the record needs, the terminal-free selection, the
// stable oldest-first order, and the skip-locked claim guard.
func TestPostgresChunkUploadQueueSatisfiesTheWorkerQueue(t *testing.T) {
	var _ ChunkUploadQueue = PostgresChunkUploadQueue{}
	var _ ChunkIntakeStore = PostgresChunkUploadQueue{}
}

func TestPostgresChunkUploadQueueSelectsOldestQueuedOrAbandonedClaim(t *testing.T) {
	statement := normalizeChunkQueueSQL(chunkIntakeNextQueuedSQL)
	for _, fragment := range []string{
		"select " + chunkIntakeColumns + " from cloud_chunk_intakes",
		"where status='queued' or (status='transferring' and claimed_at<?)",
		"order by queued_at,id",
		"limit 1",
		"for update skip locked",
	} {
		if !strings.Contains(statement, fragment) {
			t.Errorf("NextQueued SQL does not contain %q:\n%s", fragment, statement)
		}
	}
	if strings.Contains(statement, "status not in") || strings.Contains(statement, "status<>") {
		t.Errorf("NextQueued SQL excludes statuses by a negative list instead of selecting the two recoverable ones:\n%s", statement)
	}
	if strings.Count(statement, "?") != 1 {
		t.Errorf("NextQueued SQL has %d placeholders, want exactly the recovery cutoff:\n%s", strings.Count(statement, "?"), statement)
	}
	if !strings.HasSuffix(statement, "for update skip locked") {
		t.Errorf("NextQueued SQL must end with the skip-locked claim guard:\n%s", statement)
	}
	if strings.Contains(statement, "claimed_at is null") {
		t.Errorf("NextQueued SQL treats a null claim as recoverable:\n%s", statement)
	}
}

func TestChunkClaimRecoveryWindowMatchesTheWorker(t *testing.T) {
	// jobs.chunkUploadClaimRecovery is 12 hours; the queue scan uses the same
	// window. jobs imports uploads, so the constant is mirrored here.
	if ChunkClaimRecoveryWindow != 12*time.Hour {
		t.Fatalf("ChunkClaimRecoveryWindow = %v, want the worker's 12h window", ChunkClaimRecoveryWindow)
	}
}

// normalizeChunkQueueSQL folds line breaks and repeated spaces so the test
// asserts SQL shape rather than a particular Go string literal layout.
func normalizeChunkQueueSQL(statement string) string {
	return strings.Join(strings.Fields(statement), " ")
}
