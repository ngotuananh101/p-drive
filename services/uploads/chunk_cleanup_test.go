package uploads

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// DeleteStagedChunks is the terminal spool release. The chunks must survive
// every status that can still be resumed, reconciled, or re-sent, and deleting
// twice must be a no-op so a retried cleanup is always safe.
func TestChunkCleanupDeletesOnlyTerminalIntakeChunks(t *testing.T) {
	t.Run("verified", func(t *testing.T) {
		assertChunkCleanupDeletes(t, ChunkIntakeVerified)
	})
	t.Run("cancelled", func(t *testing.T) {
		assertChunkCleanupDeletes(t, ChunkIntakeCancelled)
	})
	t.Run("failed", func(t *testing.T) {
		assertChunkCleanupDeletes(t, ChunkIntakeFailed)
	})
}

func assertChunkCleanupDeletes(t *testing.T, status ChunkIntakeStatus) {
	t.Helper()
	spool := newTestChunkSpool(t)
	uploadID := mustUploadID(t)
	stageChunk(t, spool, uploadID, 0, []byte("abc"))
	cleanup := NewChunkCleanup(spool)

	if err := cleanup.DeleteStagedChunks(chunkCleanupRecord(uploadID, status)); err != nil {
		t.Fatalf("DeleteStagedChunks(%q) error = %v", status, err)
	}
	requireUploadDirectoryGone(t, spool, uploadID)
	if _, err := spool.Open(uploadID, 0); !errors.Is(err, ErrChunkNotFound) {
		t.Fatalf("Open() after cleanup error = %v, want chunk not found", err)
	}

	// A retried terminal cleanup must stay a success.
	if err := cleanup.DeleteStagedChunks(chunkCleanupRecord(uploadID, status)); err != nil {
		t.Fatalf("repeated DeleteStagedChunks(%q) error = %v", status, err)
	}
	requireUploadDirectoryGone(t, spool, uploadID)
}

func TestChunkCleanupKeepsResumableIntakeChunks(t *testing.T) {
	for _, status := range []ChunkIntakeStatus{
		ChunkIntakeReceiving,
		ChunkIntakeQueued,
		ChunkIntakeTransferring,
		ChunkIntakeUnconfirmed,
	} {
		t.Run(string(status), func(t *testing.T) {
			spool := newTestChunkSpool(t)
			uploadID := mustUploadID(t)
			stageChunk(t, spool, uploadID, 0, []byte("abc"))
			cleanup := NewChunkCleanup(spool)

			err := cleanup.DeleteStagedChunks(chunkCleanupRecord(uploadID, status))
			if !errors.Is(err, ErrChunkIntakeState) {
				t.Fatalf("DeleteStagedChunks(%q) error = %v, want intake state", status, err)
			}
			requireStagedChunk(t, spool, uploadID, []byte("abc"))
		})
	}
}

func TestChunkCleanupRejectsUnknownStatusWithoutDeleting(t *testing.T) {
	spool := newTestChunkSpool(t)
	uploadID := mustUploadID(t)
	stageChunk(t, spool, uploadID, 0, []byte("abc"))
	cleanup := NewChunkCleanup(spool)

	for _, status := range []ChunkIntakeStatus{"", "corrupt"} {
		if err := cleanup.DeleteStagedChunks(chunkCleanupRecord(uploadID, status)); !errors.Is(err, ErrChunkIntakeState) {
			t.Fatalf("DeleteStagedChunks(%q) error = %v, want intake state", status, err)
		}
	}
	requireStagedChunk(t, spool, uploadID, []byte("abc"))
}

func TestChunkCleanupIsIdempotentForANeverStagedUpload(t *testing.T) {
	spool := newTestChunkSpool(t)
	uploadID := mustUploadID(t)
	cleanup := NewChunkCleanup(spool)

	for range 2 {
		if err := cleanup.DeleteStagedChunks(chunkCleanupRecord(uploadID, ChunkIntakeVerified)); err != nil {
			t.Fatalf("DeleteStagedChunks() for an empty upload error = %v", err)
		}
	}
	requireUploadDirectoryGone(t, spool, uploadID)
}

func TestChunkCleanupRequiresAnOpenSpool(t *testing.T) {
	uploadID := mustUploadID(t)
	for name, cleanup := range map[string]*ChunkCleanup{
		"nil cleanup": nil,
		"nil spool":   NewChunkCleanup(nil),
	} {
		t.Run(name, func(t *testing.T) {
			if err := cleanup.DeleteStagedChunks(chunkCleanupRecord(uploadID, ChunkIntakeVerified)); !errors.Is(err, ErrChunkStorage) {
				t.Fatalf("DeleteStagedChunks() error = %v, want storage failure", err)
			}
		})
	}
}

func TestChunkSpoolRemoveUploadIsIdempotentAndRejectsUnsafePaths(t *testing.T) {
	t.Run("missing upload", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		if err := spool.RemoveUpload(mustUploadID(t)); err != nil {
			t.Fatalf("RemoveUpload() for a missing upload error = %v", err)
		}
	})
	t.Run("malformed token", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		if err := spool.RemoveUpload("../outside"); !errors.Is(err, ErrInvalidChunk) {
			t.Fatalf("RemoveUpload() error = %v, want invalid chunk", err)
		}
	})
	t.Run("symlinked upload", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		outside := t.TempDir()
		target := filepath.Join(outside, "keep")
		if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
			t.Fatalf("write outside file: %v", err)
		}
		uploadID := mustUploadID(t)
		if err := os.Symlink(outside, spool.uploadDir(uploadID)); err != nil {
			t.Fatalf("symlink upload: %v", err)
		}
		if err := spool.RemoveUpload(uploadID); !errors.Is(err, ErrChunkStorage) {
			t.Fatalf("RemoveUpload() error = %v, want storage failure", err)
		}
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("RemoveUpload() followed the symlink: %v", err)
		}
	})
	t.Run("regular file at upload path", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		uploadID := mustUploadID(t)
		if err := os.WriteFile(spool.uploadDir(uploadID), []byte("not a directory"), 0o600); err != nil {
			t.Fatalf("write upload path: %v", err)
		}
		if err := spool.RemoveUpload(uploadID); !errors.Is(err, ErrChunkStorage) {
			t.Fatalf("RemoveUpload() error = %v, want storage failure", err)
		}
	})
}

func chunkCleanupRecord(uploadID string, status ChunkIntakeStatus) ChunkIntakeRecord {
	return ChunkIntakeRecord{ChunkIntake: ChunkIntake{
		Snapshot: ChunkIntakeSnapshot{SpoolToken: uploadID},
		Status:   status,
	}}
}

func stageChunk(t *testing.T, spool *ChunkSpool, uploadID string, index int64, body []byte) {
	t.Helper()
	if _, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID:  uploadID,
		SizeBytes: int64(len(body)),
		Index:     index,
		SHA256:    sha256Hex(body),
		Body:      bytes.NewReader(body),
	}); err != nil {
		t.Fatalf("Stage() error = %v", err)
	}
}

func requireStagedChunk(t *testing.T, spool *ChunkSpool, uploadID string, want []byte) {
	t.Helper()
	reader, err := spool.Open(uploadID, 0)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer reader.Close()
	got, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read staged chunk: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("staged chunk = %q, want %q", got, want)
	}
}

func requireUploadDirectoryGone(t *testing.T, spool *ChunkSpool, uploadID string) {
	t.Helper()
	if _, err := os.Stat(spool.uploadDir(uploadID)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("upload directory still exists or stat failed: %v", err)
	}
	entries, err := os.ReadDir(spool.rootPath)
	if err != nil {
		t.Fatalf("read spool root: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("spool root has %d entries after cleanup", len(entries))
	}
}
