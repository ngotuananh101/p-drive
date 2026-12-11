package uploads

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// MaxChunkBytes is the largest chunk the proxy intake accepts. Every chunk
// except the last is exactly this long; the last carries the remainder. The
// spool itself has no total file cap.
const MaxChunkBytes int64 = 8 << 20

var (
	// ErrInvalidChunk reports malformed framing, an unknown upload token, an
	// index outside the declared upload size, or a malformed digest.
	ErrInvalidChunk = errors.New("invalid upload chunk")
	// ErrChunkLength reports a body that is shorter or longer than the exact
	// length the declared upload size and zero-based index require.
	ErrChunkLength = errors.New("upload chunk length does not match the declared upload size")
	// ErrChunkDigest reports a body whose SHA-256 does not match the request.
	ErrChunkDigest = errors.New("upload chunk SHA-256 does not match")
	// ErrChunkConflict reports a chunk index already published with different
	// bytes. The existing chunk is never overwritten.
	ErrChunkConflict = errors.New("upload chunk conflicts with the staged chunk")
	// ErrChunkNotFound reports a chunk that has not been published.
	ErrChunkNotFound = errors.New("upload chunk is not staged")
	// ErrChunkBody reports a failure while reading the request body. The partial
	// temporary file is removed before this is returned.
	ErrChunkBody = errors.New("upload chunk body could not be read")
	// ErrChunkStorage reports a local filesystem failure. The partial temporary
	// file is removed before this is returned; a published chunk remains safe to
	// retry.
	ErrChunkStorage = errors.New("upload chunk storage is unavailable")
	// ErrChunkStorageFull is ErrChunkStorage for a filesystem that reports
	// exhaustion, so callers can report temporary storage exhaustion separately
	// from provider limits.
	ErrChunkStorageFull = errors.New("upload chunk storage is exhausted")
)

// StageChunkRequest is one exact chunk received from an authenticated, owned
// upload. SizeBytes is the pinned declared total; Index is zero-based. The
// caller must have validated ownership and the reservation before calling.
type StageChunkRequest struct {
	UploadID  string
	SizeBytes int64
	Index     int64
	SHA256    string
	Body      io.Reader
}

// StagedChunk is the verified local chunk. AlreadyStaged distinguishes an
// idempotent retry from a newly published chunk.
type StagedChunk struct {
	UploadID      string
	Index         int64
	Length        int64
	SHA256        string
	AlreadyStaged bool
}

// ChunkSpool stores exact proxy-upload chunks in a private local directory. It
// performs no database, HTTP, or provider work. See CHUNK_SPOOL.md for the
// DB/HTTP integration contract.
//
// On disk, each upload owns one directory of complete, index-named chunk files.
// A chunk is written to a private temporary file, checked for exact length and
// SHA-256, synced, then published with os.Link so an existing chunk is never
// replaced. Identical concurrent retries therefore succeed and differing bytes
// for the same index conflict.
type ChunkSpool struct {
	root string
}

// NewChunkSpool creates the private spool root if needed. Callers must point it
// at storage that is off the public tree and shared by the web and worker
// processes.
func NewChunkSpool(root string) (*ChunkSpool, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return nil, fmt.Errorf("%w: spool root is required", ErrChunkStorage)
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, chunkStorageFailure(err)
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return nil, chunkStorageFailure(err)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return nil, chunkStorageFailure(err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: spool root is not a directory", ErrChunkStorage)
	}

	return &ChunkSpool{root: absolute}, nil
}

// NewUploadID returns a 128-bit opaque spool token as lowercase hexadecimal.
// A token is a path component, so it must never be derived from a user,
// connection, or file name.
func NewUploadID() (string, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}

	return hex.EncodeToString(value), nil
}

// ValidUploadID reports whether id is a well-formed spool token. The fixed
// lowercase-hex shape is what makes it safe to use as one path component.
func ValidUploadID(id string) bool {
	return isLowerHex(id, 32)
}

// ChunkCount returns how many chunks a declared upload size needs. An empty
// file has no chunks. The calculation avoids addition so the largest int64
// size cannot overflow.
func ChunkCount(sizeBytes int64) (int64, error) {
	if sizeBytes < 0 {
		return 0, fmt.Errorf("%w: upload size cannot be negative", ErrInvalidChunk)
	}
	count := sizeBytes / MaxChunkBytes
	if sizeBytes%MaxChunkBytes != 0 {
		count++
	}

	return count, nil
}

// ChunkLength returns the exact byte length of one zero-based chunk. The last
// chunk may be shorter than MaxChunkBytes.
func ChunkLength(sizeBytes, index int64) (int64, error) {
	count, err := ChunkCount(sizeBytes)
	if err != nil {
		return 0, err
	}
	if index < 0 || index >= count {
		return 0, fmt.Errorf("%w: chunk index %d is outside the declared upload", ErrInvalidChunk, index)
	}
	if index == count-1 {
		return sizeBytes - index*MaxChunkBytes, nil
	}

	return MaxChunkBytes, nil
}

// Stage writes one exact chunk into private temporary storage, verifies its
// length and SHA-256, and publishes it without replacing an existing chunk.
// Repeating the same index and bytes returns AlreadyStaged; different bytes for
// a published index return ErrChunkConflict.
func (s *ChunkSpool) Stage(ctx context.Context, request StageChunkRequest) (StagedChunk, error) {
	if s == nil || s.root == "" {
		return StagedChunk{}, fmt.Errorf("%w: spool is not initialized", ErrChunkStorage)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !ValidUploadID(request.UploadID) {
		return StagedChunk{}, fmt.Errorf("%w: upload token is malformed", ErrInvalidChunk)
	}
	length, err := ChunkLength(request.SizeBytes, request.Index)
	if err != nil {
		return StagedChunk{}, err
	}
	if request.Body == nil {
		return StagedChunk{}, fmt.Errorf("%w: chunk body is required", ErrInvalidChunk)
	}
	if !isLowerHex(request.SHA256, sha256.Size*2) {
		return StagedChunk{}, fmt.Errorf("%w: chunk SHA-256 must be 64 lowercase hexadecimal characters", ErrInvalidChunk)
	}
	if err := ctx.Err(); err != nil {
		return StagedChunk{}, err
	}

	uploadDir := s.uploadDir(request.UploadID)
	tempDir := s.tempDir(request.UploadID)
	if err := ensurePrivateDir(uploadDir); err != nil {
		return StagedChunk{}, err
	}
	if err := ensurePrivateDir(tempDir); err != nil {
		return StagedChunk{}, err
	}
	temp, err := os.CreateTemp(tempDir, "chunk-*.part")
	if err != nil {
		return StagedChunk{}, chunkStorageFailure(err)
	}
	tempName := temp.Name()
	closed := false
	defer func() {
		if !closed {
			temp.Close()
		}
		os.Remove(tempName)
	}()

	hasher := sha256.New()
	buffer := make([]byte, 32<<10)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return StagedChunk{}, err
		}
		n, readErr := request.Body.Read(buffer)
		if n > 0 {
			if written+int64(n) > length {
				return StagedChunk{}, fmt.Errorf("%w: chunk %d is longer than %d bytes", ErrChunkLength, request.Index, length)
			}
			if err := writeFull(temp, buffer[:n]); err != nil {
				return StagedChunk{}, chunkStorageFailure(err)
			}
			hasher.Write(buffer[:n])
			written += int64(n)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return StagedChunk{}, fmt.Errorf("%w: %v", ErrChunkBody, readErr)
		}
	}
	if written != length {
		return StagedChunk{}, fmt.Errorf("%w: chunk %d has %d bytes, expected %d", ErrChunkLength, request.Index, written, length)
	}
	if err := ctx.Err(); err != nil {
		return StagedChunk{}, err
	}
	digest := hex.EncodeToString(hasher.Sum(nil))
	if digest != request.SHA256 {
		return StagedChunk{}, fmt.Errorf("%w: chunk %d digest is %s", ErrChunkDigest, request.Index, digest)
	}
	if err := temp.Sync(); err != nil {
		return StagedChunk{}, chunkStorageFailure(err)
	}
	if err := temp.Close(); err != nil {
		closed = true
		return StagedChunk{}, chunkStorageFailure(err)
	}
	closed = true

	result := StagedChunk{UploadID: request.UploadID, Index: request.Index, Length: length, SHA256: request.SHA256}
	finalPath := s.chunkPath(request.UploadID, request.Index)
	if err := os.Link(tempName, finalPath); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return StagedChunk{}, chunkStorageFailure(err)
		}
		identical, verifyErr := verifyStagedChunk(finalPath, length, request.SHA256)
		if verifyErr != nil {
			return StagedChunk{}, verifyErr
		}
		if !identical {
			return StagedChunk{}, fmt.Errorf("%w: chunk %d already has different content", ErrChunkConflict, request.Index)
		}
		result.AlreadyStaged = true

		return result, nil
	}
	if err := syncDir(uploadDir); err != nil {
		return StagedChunk{}, chunkStorageFailure(err)
	}

	return result, nil
}

// Open returns a published chunk for the worker. It does not re-hash the chunk:
// Stage verified the digest before publishing, and the worker may stream the
// file directly. The caller must close the returned reader.
func (s *ChunkSpool) Open(uploadID string, index int64) (io.ReadCloser, error) {
	if s == nil || s.root == "" {
		return nil, fmt.Errorf("%w: spool is not initialized", ErrChunkStorage)
	}
	if !ValidUploadID(uploadID) || index < 0 {
		return nil, fmt.Errorf("%w: chunk reference is malformed", ErrInvalidChunk)
	}
	path := s.chunkPath(uploadID, index)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrChunkNotFound
	}
	if err != nil {
		return nil, chunkStorageFailure(err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: staged chunk is not a regular file", ErrChunkStorage)
	}
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrChunkNotFound
	}
	if err != nil {
		return nil, chunkStorageFailure(err)
	}

	return file, nil
}

// CleanupTemps removes interrupted temporary files older than the caller's
// cutoff. It never removes published chunks or recent temporary files that a
// live request may still be writing. Callers should use a grace period longer
// than the maximum staged request deadline.
func (s *ChunkSpool) CleanupTemps(uploadID string, olderThan time.Time) (int, error) {
	if s == nil || s.root == "" {
		return 0, fmt.Errorf("%w: spool is not initialized", ErrChunkStorage)
	}
	if !ValidUploadID(uploadID) {
		return 0, fmt.Errorf("%w: upload token is malformed", ErrInvalidChunk)
	}
	if olderThan.IsZero() {
		return 0, fmt.Errorf("%w: cleanup cutoff is required", ErrInvalidChunk)
	}
	dir := s.tempDir(uploadID)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, chunkStorageFailure(err)
	}
	removed := 0
	for _, entry := range entries {
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return removed, chunkStorageFailure(err)
		}
		if !info.Mode().IsRegular() || !info.ModTime().Before(olderThan) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}

			return removed, chunkStorageFailure(err)
		}
		removed++
	}

	return removed, nil
}

func (s *ChunkSpool) uploadDir(uploadID string) string {
	return filepath.Join(s.root, uploadID)
}

func (s *ChunkSpool) tempDir(uploadID string) string {
	return filepath.Join(s.uploadDir(uploadID), ".tmp")
}

func (s *ChunkSpool) chunkPath(uploadID string, index int64) string {
	return filepath.Join(s.uploadDir(uploadID), strconv.FormatInt(index, 10)+".chunk")
}

func verifyStagedChunk(path string, length int64, digest string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, chunkStorageFailure(err)
	}
	if !info.Mode().IsRegular() || info.Size() != length {
		return false, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return false, chunkStorageFailure(err)
	}
	defer file.Close()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return false, chunkStorageFailure(err)
	}

	return hex.EncodeToString(hasher.Sum(nil)) == digest, nil
}

func writeFull(file *os.File, data []byte) error {
	n, err := file.Write(data)
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}

	return nil
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()

	return dir.Sync()
}

// ensurePrivateDir creates one spool directory and tightens an existing one so
// the web and worker share private staging even if a previous version or umask
// created it with broader permissions.
func ensurePrivateDir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return chunkStorageFailure(err)
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return chunkStorageFailure(err)
	}

	return nil
}

func isLowerHex(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}

func chunkStorageFailure(err error) error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return fmt.Errorf("%w: %w: %v", ErrChunkStorageFull, ErrChunkStorage, err)
	}

	return fmt.Errorf("%w: %v", ErrChunkStorage, err)
}
