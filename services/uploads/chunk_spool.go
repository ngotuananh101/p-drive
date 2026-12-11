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
	"path"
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
	// ErrChunkStorageFull is reported alongside ErrChunkStorage when the
	// filesystem reports exhaustion, so callers can report temporary storage
	// exhaustion separately from provider limits.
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

type chunkDirSync func(*os.Root, string) error

// ChunkSpool stores exact proxy-upload chunks in a pre-existing private local
// directory. It performs no database, HTTP, or provider work. See
// CHUNK_SPOOL.md for the DB/HTTP integration contract.
//
// The root must be a real, app-owned directory with mode 0700 whose parent
// entries are already durable; the spool never creates the root or its
// ancestors. All operations go through os.Root, and upload, temporary, and
// final directories/files are checked for symlinks instead of being followed.
// A chunk is written to a private temporary file, checked for exact length and
// SHA-256, synced, then published with Root.Link so an existing chunk is never
// replaced. Identical concurrent retries succeed; differing bytes conflict.
type ChunkSpool struct {
	root     *os.Root
	rootPath string
	sync     chunkDirSync
}

// NewChunkSpool opens an already-created private spool root. Deployment must
// create the root, make it durable, and give it to the web and worker processes;
// this function intentionally does not create the root or any ancestors.
func NewChunkSpool(root string) (*ChunkSpool, error) {
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("%w: spool root is required", ErrChunkStorage)
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, chunkStorageFailure(err)
	}
	info, err := os.Lstat(absolute)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: spool root must already exist", ErrChunkStorage)
	}
	if err != nil {
		return nil, chunkStorageFailure(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: spool root must not be a symlink", ErrChunkStorage)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: spool root is not a directory", ErrChunkStorage)
	}
	if info.Mode().Perm() != 0o700 {
		return nil, fmt.Errorf("%w: spool root must have mode 0700", ErrChunkStorage)
	}
	handle, err := os.OpenRoot(absolute)
	if err != nil {
		return nil, chunkStorageFailure(err)
	}
	opened, err := handle.Lstat(".")
	if err != nil {
		handle.Close()

		return nil, chunkStorageFailure(err)
	}
	if !opened.IsDir() || opened.Mode().Perm() != 0o700 || !os.SameFile(info, opened) {
		handle.Close()

		return nil, fmt.Errorf("%w: spool root changed while opening", ErrChunkStorage)
	}

	return &ChunkSpool{root: handle, rootPath: absolute, sync: syncRootedDir}, nil
}

// Close releases the root directory handle.
func (s *ChunkSpool) Close() error {
	if s == nil || s.root == nil {
		return nil
	}
	err := s.root.Close()
	s.root = nil

	return err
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
	if s == nil || s.root == nil {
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

	upload := uploadPath(request.UploadID)
	temp := tempPath(request.UploadID)
	final := chunkPath(request.UploadID, request.Index)
	if err := s.rejectSymlinkedFinal(final); err != nil {
		return StagedChunk{}, err
	}
	if _, err := s.ensurePrivateDir(upload); err != nil {
		return StagedChunk{}, err
	}
	// Every Stage that can report success must sync the root itself. The upload
	// directory may have been created by a concurrent Stage, so this cannot be
	// gated on winning mkdir. Leave the shared directory in place on failure so
	// a retry can reuse it.
	if err := s.syncDir("."); err != nil {
		return StagedChunk{}, chunkStorageFailure(err)
	}
	created, err := s.ensurePrivateDir(temp)
	if err != nil {
		return StagedChunk{}, err
	}
	if created {
		// Do not remove the shared .tmp directory; a concurrent Stage may use it.
		// The successful publish or identical-EEXIST sync of the upload directory
		// makes the .tmp entry durable before success is reported.
		if err := s.syncDir(upload); err != nil {
			return StagedChunk{}, chunkStorageFailure(err)
		}
	}
	if err := s.rejectSymlinkedFinal(final); err != nil {
		return StagedChunk{}, err
	}

	tempName, tempFile, err := s.createTemp(temp)
	if err != nil {
		return StagedChunk{}, err
	}
	closed := false
	defer func() {
		if !closed {
			tempFile.Close()
		}
		_ = s.root.Remove(tempName)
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
			if err := writeFull(tempFile, buffer[:n]); err != nil {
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
	if err := tempFile.Sync(); err != nil {
		return StagedChunk{}, chunkStorageFailure(err)
	}
	if err := tempFile.Close(); err != nil {
		closed = true

		return StagedChunk{}, chunkStorageFailure(err)
	}
	closed = true

	result := StagedChunk{UploadID: request.UploadID, Index: request.Index, Length: length, SHA256: request.SHA256}
	if err := s.root.Link(tempName, final); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return StagedChunk{}, chunkStorageFailure(err)
		}
		identical, verifyErr := verifyStagedChunk(s.root, final, length, request.SHA256)
		if verifyErr != nil {
			return StagedChunk{}, verifyErr
		}
		if !identical {
			return StagedChunk{}, fmt.Errorf("%w: chunk %d already has different content", ErrChunkConflict, request.Index)
		}
		// The existing chunk is complete, but the publish directory may only
		// just have become durable on a prior attempt. Sync it again before
		// reporting the retry successful.
		if err := s.syncDir(upload); err != nil {
			return StagedChunk{}, chunkStorageFailure(err)
		}
		result.AlreadyStaged = true

		return result, nil
	}
	if err := s.syncDir(upload); err != nil {
		return StagedChunk{}, chunkStorageFailure(err)
	}

	return result, nil
}

// Open returns a published chunk for the worker. It does not re-hash the chunk:
// Stage verified the digest before publishing, and the worker may stream the
// file directly. The caller must close the returned reader.
func (s *ChunkSpool) Open(uploadID string, index int64) (io.ReadCloser, error) {
	if s == nil || s.root == nil {
		return nil, fmt.Errorf("%w: spool is not initialized", ErrChunkStorage)
	}
	if !ValidUploadID(uploadID) || index < 0 {
		return nil, fmt.Errorf("%w: chunk reference is malformed", ErrInvalidChunk)
	}
	upload := uploadPath(uploadID)
	info, err := s.root.Lstat(upload)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrChunkNotFound
	}
	if err != nil {
		return nil, chunkStorageFailure(err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return nil, fmt.Errorf("%w: upload directory is not private and trusted", ErrChunkStorage)
	}
	name := chunkPath(uploadID, index)
	info, err = s.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrChunkNotFound
	}
	if err != nil {
		return nil, chunkStorageFailure(err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: staged chunk is not a regular file", ErrChunkStorage)
	}
	file, err := s.root.Open(name)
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
// live request may still be writing. It refuses symlinked or non-private upload
// and temporary directories rather than traversing them. Callers should use a
// cutoff longer than the maximum staged request deadline plus clock skew.
func (s *ChunkSpool) CleanupTemps(uploadID string, olderThan time.Time) (int, error) {
	if s == nil || s.root == nil {
		return 0, fmt.Errorf("%w: spool is not initialized", ErrChunkStorage)
	}
	if !ValidUploadID(uploadID) {
		return 0, fmt.Errorf("%w: upload token is malformed", ErrInvalidChunk)
	}
	if olderThan.IsZero() {
		return 0, fmt.Errorf("%w: cleanup cutoff is required", ErrInvalidChunk)
	}
	upload := uploadPath(uploadID)
	info, err := s.root.Lstat(upload)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, chunkStorageFailure(err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return 0, fmt.Errorf("%w: upload directory is not private and trusted", ErrChunkStorage)
	}
	temp := tempPath(uploadID)
	info, err = s.root.Lstat(temp)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, chunkStorageFailure(err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return 0, fmt.Errorf("%w: temporary directory is not private and trusted", ErrChunkStorage)
	}
	dir, err := s.root.Open(temp)
	if err != nil {
		return 0, chunkStorageFailure(err)
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return 0, chunkStorageFailure(err)
	}
	removed := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "chunk-") || !strings.HasSuffix(name, ".part") {
			continue
		}
		relative := path.Join(temp, name)
		info, err := s.root.Lstat(relative)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return removed, chunkStorageFailure(err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		if !info.ModTime().Before(olderThan) {
			continue
		}
		if err := s.root.Remove(relative); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}

			return removed, chunkStorageFailure(err)
		}
		removed++
	}

	return removed, nil
}

func (s *ChunkSpool) ensurePrivateDir(name string) (bool, error) {
	for range 8 {
		info, err := s.root.Lstat(name)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return false, fmt.Errorf("%w: spool directory is not a real directory", ErrChunkStorage)
			}
			if info.Mode().Perm() != 0o700 {
				if err := s.root.Chmod(name, 0o700); err != nil {
					return false, chunkStorageFailure(err)
				}
			}

			return false, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return false, chunkStorageFailure(err)
		}
		if err := s.root.Mkdir(name, 0o700); err != nil {
			if errors.Is(err, fs.ErrExist) {
				continue
			}

			return false, chunkStorageFailure(err)
		}
		if err := s.root.Chmod(name, 0o700); err != nil {
			return false, chunkStorageFailure(err)
		}

		return true, nil
	}

	return false, fmt.Errorf("%w: could not create a private spool directory", ErrChunkStorage)
}

func (s *ChunkSpool) rejectSymlinkedFinal(name string) error {
	info, err := s.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return chunkStorageFailure(err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("%w: staged chunk path is not a regular file", ErrChunkStorage)
	}

	return nil
}

func (s *ChunkSpool) createTemp(dir string) (string, *os.File, error) {
	for range 16 {
		name, err := chunkTempPath(dir)
		if err != nil {
			return "", nil, chunkStorageFailure(err)
		}
		file, err := s.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", nil, chunkStorageFailure(err)
		}
		if err := file.Chmod(0o600); err != nil {
			file.Close()
			_ = s.root.Remove(name)

			return "", nil, chunkStorageFailure(err)
		}

		return name, file, nil
	}

	return "", nil, fmt.Errorf("%w: could not allocate a temporary chunk file", ErrChunkStorage)
}

func (s *ChunkSpool) syncDir(name string) error {
	if s.sync == nil {
		return syncRootedDir(s.root, name)
	}

	return s.sync(s.root, name)
}

func (s *ChunkSpool) uploadDir(uploadID string) string {
	return filepath.Join(s.rootPath, uploadID)
}

func (s *ChunkSpool) tempDir(uploadID string) string {
	return filepath.Join(s.uploadDir(uploadID), ".tmp")
}

func (s *ChunkSpool) chunkPath(uploadID string, index int64) string {
	return filepath.Join(s.uploadDir(uploadID), strconv.FormatInt(index, 10)+".chunk")
}

func uploadPath(uploadID string) string {
	return uploadID
}

func tempPath(uploadID string) string {
	return path.Join(uploadID, ".tmp")
}

func chunkPath(uploadID string, index int64) string {
	return path.Join(uploadID, strconv.FormatInt(index, 10)+".chunk")
}

func chunkTempPath(dir string) (string, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}

	return path.Join(dir, "chunk-"+hex.EncodeToString(value)+".part"), nil
}

func verifyStagedChunk(root *os.Root, name string, length int64, digest string) (bool, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return false, chunkStorageFailure(err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, fmt.Errorf("%w: staged chunk is not a regular file", ErrChunkStorage)
	}
	if info.Size() != length {
		return false, nil
	}
	file, err := root.Open(name)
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

func syncRootedDir(root *os.Root, name string) error {
	dir, err := root.Open(name)
	if err != nil {
		return err
	}
	defer dir.Close()

	return dir.Sync()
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
