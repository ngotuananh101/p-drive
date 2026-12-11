package uploads

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// ChunkCleanup releases the staged chunks of a terminal intake. It never
// performs provider work: the provider write already happened (verified), was
// cancelled before the claim, or failed definitively.
type ChunkCleanup struct {
	spool *ChunkSpool
}

// NewChunkCleanup returns the cleanup for the open private spool.
func NewChunkCleanup(spool *ChunkSpool) *ChunkCleanup {
	return &ChunkCleanup{spool: spool}
}

// DeleteStagedChunks removes the staged chunk directory for a verified,
// cancelled, or failed intake. Any other status still owns its chunks: receiving
// may resume, queued and transferring must not lose the body, and unconfirmed is
// still awaiting reconciliation. The call is idempotent, so a retried cleanup
// after a crash succeeds.
func (c *ChunkCleanup) DeleteStagedChunks(record ChunkIntakeRecord) error {
	if c == nil || c.spool == nil {
		return fmt.Errorf("%w: spool is not initialized", ErrChunkStorage)
	}
	switch record.Status {
	case ChunkIntakeVerified, ChunkIntakeCancelled, ChunkIntakeFailed:
	default:
		return fmt.Errorf("%w: refusing to delete staged chunks while %q", ErrChunkIntakeState, record.Status)
	}

	return c.spool.RemoveUpload(record.Snapshot.SpoolToken)
}

// RemoveUpload deletes one upload directory and everything staged below it. The
// directory and all of its contents are removed with the Root-scoped RemoveAll,
// which never follows a symlink out of the spool; a missing directory is a
// successful no-op so terminal cleanup is idempotent. The parent directory is
// synced afterwards, so a reported success survives a crash.
//
// Unlike Open and CleanupTemps this does not require the upload directory to
// still be private: a mode drift must not pin staged bytes forever, and deleting
// is safe without trusting the directory mode because nothing is read through it.
func (s *ChunkSpool) RemoveUpload(uploadID string) error {
	if s == nil || s.root == nil {
		return fmt.Errorf("%w: spool is not initialized", ErrChunkStorage)
	}
	if !ValidUploadID(uploadID) {
		return fmt.Errorf("%w: upload token is malformed", ErrInvalidChunk)
	}
	name := uploadPath(uploadID)
	info, err := s.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return chunkStorageFailure(err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%w: upload path is not a real directory", ErrChunkStorage)
	}
	if err := s.root.RemoveAll(name); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}

		return chunkStorageFailure(err)
	}
	if err := s.syncDir("."); err != nil {
		return chunkStorageFailure(err)
	}

	return nil
}
