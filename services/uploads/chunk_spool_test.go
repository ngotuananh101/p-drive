package uploads

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestChunkGeometryUsesEightMiBChunksWithoutATotalCap(t *testing.T) {
	for _, test := range []struct {
		name       string
		size       int64
		count      int64
		lastLength int64
	}{
		{name: "empty", size: 0, count: 0},
		{name: "one byte", size: 1, count: 1, lastLength: 1},
		{name: "exactly one chunk", size: MaxChunkBytes, count: 1, lastLength: MaxChunkBytes},
		{name: "one byte past one chunk", size: MaxChunkBytes + 1, count: 2, lastLength: 1},
		{name: "exactly two chunks", size: 2 * MaxChunkBytes, count: 2, lastLength: MaxChunkBytes},
		{name: "five tebibytes plus seven", size: 5<<40 + 7, count: 655361, lastLength: 7},
		{name: "largest signed size", size: math.MaxInt64, count: 1 << 40, lastLength: MaxChunkBytes - 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			count, err := ChunkCount(test.size)
			if err != nil {
				t.Fatalf("ChunkCount(%d) error = %v", test.size, err)
			}
			if count != test.count {
				t.Fatalf("ChunkCount(%d) = %d, want %d", test.size, count, test.count)
			}
			if count == 0 {
				if _, err := ChunkLength(test.size, 0); !errors.Is(err, ErrInvalidChunk) {
					t.Fatalf("ChunkLength(0, 0) error = %v, want invalid chunk", err)
				}

				return
			}
			last, err := ChunkLength(test.size, count-1)
			if err != nil {
				t.Fatalf("ChunkLength(%d, %d) error = %v", test.size, count-1, err)
			}
			if last != test.lastLength {
				t.Fatalf("last chunk length = %d, want %d", last, test.lastLength)
			}
			if count > 1 {
				full, err := ChunkLength(test.size, 0)
				if err != nil {
					t.Fatalf("ChunkLength(%d, 0) error = %v", test.size, err)
				}
				if full != MaxChunkBytes {
					t.Fatalf("first chunk length = %d, want %d", full, MaxChunkBytes)
				}
			}
			if _, err := ChunkLength(test.size, count); !errors.Is(err, ErrInvalidChunk) {
				t.Fatalf("ChunkLength(%d, %d) error = %v, want invalid chunk", test.size, count, err)
			}
			if _, err := ChunkLength(test.size, -1); !errors.Is(err, ErrInvalidChunk) {
				t.Fatalf("ChunkLength(%d, -1) error = %v, want invalid chunk", test.size, err)
			}
		})
	}

	if _, err := ChunkCount(-1); !errors.Is(err, ErrInvalidChunk) {
		t.Fatalf("ChunkCount(-1) error = %v, want invalid chunk", err)
	}
}

func TestUploadIDsAreOpaqueHexAndValidated(t *testing.T) {
	seen := make(map[string]bool)
	for range 32 {
		id, err := NewUploadID()
		if err != nil {
			t.Fatalf("NewUploadID() error = %v", err)
		}
		if len(id) != 32 {
			t.Fatalf("NewUploadID() length = %d, want 32", len(id))
		}
		if id != strings.ToLower(id) {
			t.Fatalf("NewUploadID() = %q, want lowercase", id)
		}
		if _, err := hex.DecodeString(id); err != nil {
			t.Fatalf("NewUploadID() = %q, not hex: %v", id, err)
		}
		if !ValidUploadID(id) {
			t.Fatalf("ValidUploadID(%q) = false", id)
		}
		if seen[id] {
			t.Fatalf("NewUploadID() repeated %q", id)
		}
		seen[id] = true
	}

	for _, id := range []string{
		"",
		"abc",
		strings.Repeat("0", 31),
		strings.Repeat("0", 33),
		strings.Repeat("A", 32),
		strings.Repeat("g", 32),
		"../" + strings.Repeat("0", 29),
		strings.Repeat("0", 16) + "/" + strings.Repeat("0", 15),
		"alice" + strings.Repeat(".", 27),
		"owner@example.com" + strings.Repeat(".", 15),
	} {
		if ValidUploadID(id) {
			t.Fatalf("ValidUploadID(%q) = true", id)
		}
	}
}

func TestStagePublishesVerifiedPrivateChunk(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	data := bytes.Repeat([]byte("pDrive chunk "), 250)
	size := int64(len(data))

	result, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: size, Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	})
	if err != nil {
		t.Fatalf("Stage() error = %v", err)
	}
	if result.Index != 0 || result.Length != size || result.SHA256 != sha256Hex(data) || result.AlreadyStaged {
		t.Fatalf("Stage() = %+v, want a newly published chunk", result)
	}
	requirePrivateMode(t, spool.rootPath, true)
	requirePrivateMode(t, spool.uploadDir(id), true)
	requirePrivateMode(t, spool.tempDir(id), true)
	requirePrivateMode(t, spool.chunkPath(id, 0), false)
	requireNoTemps(t, spool, id)

	file, err := spool.Open(id, 0)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	got, err := io.ReadAll(file)
	file.Close()
	if err != nil {
		t.Fatalf("read staged chunk error = %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("staged chunk content = %q, want %q", got, data)
	}
	if gotPath := spool.chunkPath(id, 0); filepath.Dir(gotPath) != spool.uploadDir(id) || filepath.Base(gotPath) != "0.chunk" {
		t.Fatalf("chunk path = %q, want an index-named file in the upload directory", gotPath)
	}
}

func TestStageAcceptsShortFinalChunkAndHugeDeclaredSize(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	data := []byte("tail!")
	size := MaxChunkBytes + int64(len(data))
	result, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: size, Index: 1, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	})
	if err != nil {
		t.Fatalf("Stage() short final chunk error = %v", err)
	}
	if result.Length != int64(len(data)) || result.Index != 1 {
		t.Fatalf("Stage() = %+v, want the short final chunk", result)
	}

	huge := int64(5<<40) + 7
	count, err := ChunkCount(huge)
	if err != nil {
		t.Fatalf("ChunkCount() error = %v", err)
	}
	hugeData := []byte("1234567")
	result, err = spool.Stage(context.Background(), StageChunkRequest{
		UploadID: mustUploadID(t), SizeBytes: huge, Index: count - 1, SHA256: sha256Hex(hugeData), Body: bytes.NewReader(hugeData),
	})
	if err != nil {
		t.Fatalf("Stage() huge declared size error = %v", err)
	}
	if result.Length != int64(len(hugeData)) {
		t.Fatalf("huge final chunk length = %d, want %d", result.Length, len(hugeData))
	}
}

func TestStageRejectsFramingMismatchesWithoutArtifacts(t *testing.T) {
	for _, test := range []struct {
		name   string
		size   int64
		index  int64
		data   []byte
		digest string
		body   io.Reader
		want   error
	}{
		{name: "short chunk", size: 4, index: 0, data: []byte("abc"), want: ErrChunkLength},
		{name: "long chunk", size: 4, index: 0, data: []byte("abcde"), want: ErrChunkLength},
		{name: "wrong digest", size: 4, index: 0, data: []byte("abcd"), digest: sha256Hex([]byte("abce")), want: ErrChunkDigest},
		{name: "malformed digest", size: 4, index: 0, data: []byte("abcd"), digest: "not-a-sha256", want: ErrInvalidChunk},
		{name: "uppercase digest", size: 4, index: 0, data: []byte("abcd"), digest: strings.ToUpper(sha256Hex([]byte("abcd"))), want: ErrInvalidChunk},
		{name: "nil body", size: 4, index: 0, digest: sha256Hex([]byte("abcd")), want: ErrInvalidChunk},
		{name: "index at count", size: 4, index: 1, data: []byte("abcd"), want: ErrInvalidChunk},
		{name: "negative index", size: 4, index: -1, data: []byte("abcd"), want: ErrInvalidChunk},
		{name: "empty file chunk", size: 0, index: 0, data: nil, want: ErrInvalidChunk},
		{name: "negative size", size: -1, index: 0, data: []byte("abcd"), want: ErrInvalidChunk},
	} {
		t.Run(test.name, func(t *testing.T) {
			spool := newTestChunkSpool(t)
			id := mustUploadID(t)
			digest := test.digest
			if digest == "" {
				digest = sha256Hex(test.data)
			}
			body := test.body
			if body == nil && test.data != nil {
				body = bytes.NewReader(test.data)
			}
			_, err := spool.Stage(context.Background(), StageChunkRequest{
				UploadID: id, SizeBytes: test.size, Index: test.index, SHA256: digest, Body: body,
			})
			if !errors.Is(err, test.want) {
				t.Fatalf("Stage() error = %v, want errors.Is(_, %v)", err, test.want)
			}
			requireNoChunk(t, spool, id, test.index)
			requireNoTemps(t, spool, id)
		})
	}
}

func TestStageRejectsCancelledContextWithoutArtifacts(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := spool.Stage(ctx, StageChunkRequest{
		UploadID: id, SizeBytes: 3, Index: 0, SHA256: sha256Hex([]byte("abc")), Body: bytes.NewReader([]byte("abc")),
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Stage() error = %v, want context.Canceled", err)
	}
	requireNoTemps(t, spool, id)
}

func TestOpenRejectsInvalidOrMissingChunks(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	if _, err := spool.Open("../"+id, 0); !errors.Is(err, ErrInvalidChunk) {
		t.Fatalf("Open() traversal error = %v, want invalid chunk", err)
	}
	if _, err := spool.Open(id, -1); !errors.Is(err, ErrInvalidChunk) {
		t.Fatalf("Open() negative index error = %v, want invalid chunk", err)
	}
	if _, err := spool.Open(id, 0); !errors.Is(err, ErrChunkNotFound) {
		t.Fatalf("Open() missing error = %v, want chunk not found", err)
	}
}

func TestStageRejectsPathTraversalUploadID(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	_, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: "../" + id, SizeBytes: 3, Index: 0, SHA256: sha256Hex([]byte("abc")), Body: bytes.NewReader([]byte("abc")),
	})
	if !errors.Is(err, ErrInvalidChunk) {
		t.Fatalf("Stage() error = %v, want invalid chunk", err)
	}
	entries, err := os.ReadDir(spool.rootPath)
	if err != nil {
		t.Fatalf("read spool root: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("spool root has %d entries after a rejected token", len(entries))
	}
}

func newTestChunkSpool(t *testing.T) *ChunkSpool {
	t.Helper()
	root := filepath.Join(t.TempDir(), "chunk-spool")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatalf("create spool root: %v", err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatalf("make spool root private: %v", err)
	}
	spool, err := NewChunkSpool(root)
	if err != nil {
		t.Fatalf("NewChunkSpool() error = %v", err)
	}
	t.Cleanup(func() {
		if err := spool.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})

	return spool
}

func mustUploadID(t *testing.T) string {
	t.Helper()
	id, err := NewUploadID()
	if err != nil {
		t.Fatalf("NewUploadID() error = %v", err)
	}

	return id
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:])
}

func requirePrivateMode(t *testing.T, path string, directory bool) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %q: %v", path, err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("%q mode = %v, want no group or other permissions", path, info.Mode().Perm())
	}
	if info.IsDir() != directory {
		t.Fatalf("%q directory = %v, want %v", path, info.IsDir(), directory)
	}
}

func requireNoChunk(t *testing.T, spool *ChunkSpool, uploadID string, index int64) {
	t.Helper()
	if index < 0 {
		return
	}
	if _, err := os.Stat(spool.chunkPath(uploadID, index)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("chunk path %q exists or stat failed: %v", spool.chunkPath(uploadID, index), err)
	}
}

func requireNoTemps(t *testing.T, spool *ChunkSpool, uploadID string) {
	t.Helper()
	entries, err := os.ReadDir(spool.tempDir(uploadID))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return
	}
	if err != nil {
		t.Fatalf("read temp dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp dir has %d entries, want 0", len(entries))
	}
}

func TestStageIsIdempotentForIdenticalContentAndConflictsOtherwise(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	data := bytes.Repeat([]byte("same bytes"), 1024)
	size := int64(len(data))

	first, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: size, Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	})
	if err != nil {
		t.Fatalf("first Stage() error = %v", err)
	}
	if first.AlreadyStaged {
		t.Fatal("first Stage() reported an existing chunk")
	}
	second, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: size, Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	})
	if err != nil {
		t.Fatalf("second Stage() error = %v", err)
	}
	if !second.AlreadyStaged {
		t.Fatal("identical retry did not report an existing chunk")
	}
	if second.Length != first.Length || second.SHA256 != first.SHA256 {
		t.Fatalf("identical retry = %+v, want %+v", second, first)
	}

	other := bytes.Repeat([]byte("diff bytes"), 1024)
	_, err = spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: size, Index: 0, SHA256: sha256Hex(other), Body: bytes.NewReader(other),
	})
	if !errors.Is(err, ErrChunkConflict) {
		t.Fatalf("conflicting Stage() error = %v, want chunk conflict", err)
	}
	shorterSize := size - 1
	shorter := data[:shorterSize]
	_, err = spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: shorterSize, Index: 0, SHA256: sha256Hex(shorter), Body: bytes.NewReader(shorter),
	})
	if !errors.Is(err, ErrChunkConflict) {
		t.Fatalf("different-length Stage() error = %v, want chunk conflict", err)
	}
	file, err := spool.Open(id, 0)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	got, err := io.ReadAll(file)
	file.Close()
	if err != nil {
		t.Fatalf("read chunk error = %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("conflicting retry changed the published chunk")
	}
	requireNoTemps(t, spool, id)
}

func TestConcurrentIdenticalChunkRetriesAllSucceed(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	data := bytes.Repeat([]byte("concurrent chunk "), 4096)
	size := int64(len(data))
	const attempts = 8

	var gate sync.WaitGroup
	gate.Add(attempts)
	type outcome struct {
		chunk StagedChunk
		err   error
	}
	outcomes := make([]outcome, attempts)
	var workers sync.WaitGroup
	workers.Add(attempts)
	for i := range attempts {
		go func(i int) {
			defer workers.Done()
			outcomes[i].chunk, outcomes[i].err = spool.Stage(context.Background(), StageChunkRequest{
				UploadID: id, SizeBytes: size, Index: 0, SHA256: sha256Hex(data),
				Body: &gatedReader{data: data, gate: &gate},
			})
		}(i)
	}
	workers.Wait()

	published := 0
	for i, outcome := range outcomes {
		if outcome.err != nil {
			t.Fatalf("attempt %d error = %v", i, outcome.err)
		}
		if outcome.chunk.Length != size || outcome.chunk.SHA256 != sha256Hex(data) {
			t.Fatalf("attempt %d chunk = %+v", i, outcome.chunk)
		}
		if !outcome.chunk.AlreadyStaged {
			published++
		}
	}
	if published != 1 {
		t.Fatalf("%d attempts published a chunk, want exactly 1", published)
	}
	file, err := spool.Open(id, 0)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	got, err := io.ReadAll(file)
	file.Close()
	if err != nil {
		t.Fatalf("read chunk error = %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("concurrent retries produced different bytes")
	}
	requireNoTemps(t, spool, id)
}

func TestConcurrentDifferentChunksForOneIndexConflict(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	firstData := bytes.Repeat([]byte("first"), 4096)
	secondData := bytes.Repeat([]byte("other"), 4096)
	size := int64(len(firstData))
	if int64(len(secondData)) != size {
		t.Fatal("test data lengths differ")
	}

	var gate sync.WaitGroup
	gate.Add(2)
	type outcome struct {
		data []byte
		err  error
	}
	outcomes := make([]outcome, 2)
	var workers sync.WaitGroup
	workers.Add(2)
	for i, data := range [][]byte{firstData, secondData} {
		go func(i int, data []byte) {
			defer workers.Done()
			_, outcomes[i].err = spool.Stage(context.Background(), StageChunkRequest{
				UploadID: id, SizeBytes: size, Index: 0, SHA256: sha256Hex(data),
				Body: &gatedReader{data: data, gate: &gate},
			})
			outcomes[i].data = data
		}(i, data)
	}
	workers.Wait()

	winners := 0
	winner := -1
	conflicts := 0
	for i, outcome := range outcomes {
		switch {
		case outcome.err == nil:
			winners++
			winner = i
		case errors.Is(outcome.err, ErrChunkConflict):
			conflicts++
		default:
			t.Fatalf("attempt %d error = %v", i, outcome.err)
		}
	}
	if winners != 1 || conflicts != 1 {
		t.Fatalf("outcomes = %d winners and %d conflicts, want 1 and 1", winners, conflicts)
	}
	file, err := spool.Open(id, 0)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	got, err := io.ReadAll(file)
	file.Close()
	if err != nil {
		t.Fatalf("read chunk error = %v", err)
	}
	if !bytes.Equal(got, outcomes[winner].data) {
		t.Fatal("published chunk does not match the winning attempt")
	}
	requireNoTemps(t, spool, id)
}

func TestStageReportsStorageFailureWithoutArtifacts(t *testing.T) {
	rootAsFile := filepath.Join(t.TempDir(), "spool")
	if err := os.WriteFile(rootAsFile, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write root file: %v", err)
	}
	if _, err := NewChunkSpool(rootAsFile); !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("NewChunkSpool(file) error = %v, want storage unavailable", err)
	}
	if _, err := NewChunkSpool("   "); !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("NewChunkSpool(blank) error = %v, want storage unavailable", err)
	}

	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	blocked := spool.uploadDir(id)
	if err := os.WriteFile(blocked, []byte("blocked"), 0o600); err != nil {
		t.Fatalf("write blocking file: %v", err)
	}
	_, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: 3, Index: 0, SHA256: sha256Hex([]byte("abc")), Body: bytes.NewReader([]byte("abc")),
	})
	if !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("Stage() error = %v, want storage unavailable", err)
	}
	got, err := os.ReadFile(blocked)
	if err != nil {
		t.Fatalf("read blocking file: %v", err)
	}
	if string(got) != "blocked" {
		t.Fatalf("blocking file changed to %q", got)
	}
	requireNoTemps(t, spool, id)
	if !errors.Is(chunkStorageFailure(syscall.ENOSPC), ErrChunkStorageFull) {
		t.Fatal("disk exhaustion was not classified as ErrChunkStorageFull")
	}
	full := chunkStorageFailure(syscall.ENOSPC)
	if !errors.Is(full, ErrChunkStorage) {
		t.Fatalf("disk exhaustion error = %v, want it to also be ErrChunkStorage", full)
	}
}

func TestStageBodyFailureRemovesPartialTempAndAllowsRetry(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	size := int64(64)
	body := &partialThenErrorReader{data: bytes.Repeat([]byte("x"), 32), err: errors.New("connection reset")}
	_, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: size, Index: 0, SHA256: sha256Hex(bytes.Repeat([]byte("x"), 64)), Body: body,
	})
	if !errors.Is(err, ErrChunkBody) {
		t.Fatalf("Stage() error = %v, want body read failure", err)
	}
	requireNoChunk(t, spool, id, 0)
	requireNoTemps(t, spool, id)

	data := bytes.Repeat([]byte("x"), 64)
	if _, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: size, Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	}); err != nil {
		t.Fatalf("retry Stage() error = %v", err)
	}
}

func TestCleanupTempsRemovesOnlyStaleTemporaryFiles(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	data := []byte("published")
	if _, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: int64(len(data)), Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	}); err != nil {
		t.Fatalf("Stage() error = %v", err)
	}
	tempDir := spool.tempDir(id)
	now := time.Now()
	oldTemp := filepath.Join(tempDir, "chunk-interrupted.part")
	recentTemp := filepath.Join(tempDir, "chunk-active.part")
	if err := os.WriteFile(oldTemp, []byte("partial"), 0o600); err != nil {
		t.Fatalf("write old temp: %v", err)
	}
	if err := os.Chtimes(oldTemp, now.Add(-2*time.Hour), now.Add(-2*time.Hour)); err != nil {
		t.Fatalf("age old temp: %v", err)
	}
	if err := os.WriteFile(recentTemp, []byte("partial"), 0o600); err != nil {
		t.Fatalf("write recent temp: %v", err)
	}

	removed, err := spool.CleanupTemps(id, now.Add(-time.Hour))
	if err != nil {
		t.Fatalf("CleanupTemps() error = %v", err)
	}
	if removed != 1 {
		t.Fatalf("CleanupTemps() removed %d files, want 1", removed)
	}
	if _, err := os.Stat(oldTemp); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("old temp still exists: %v", err)
	}
	if _, err := os.Stat(recentTemp); err != nil {
		t.Fatalf("recent temp was removed: %v", err)
	}
	file, err := spool.Open(id, 0)
	if err != nil {
		t.Fatalf("published chunk was affected by cleanup: %v", err)
	}
	file.Close()

	if _, err := spool.CleanupTemps(id, time.Time{}); !errors.Is(err, ErrInvalidChunk) {
		t.Fatalf("CleanupTemps(zero cutoff) error = %v, want invalid chunk", err)
	}
	if _, err := spool.CleanupTemps("../"+id, now); !errors.Is(err, ErrInvalidChunk) {
		t.Fatalf("CleanupTemps(traversal) error = %v, want invalid chunk", err)
	}
	removed, err = spool.CleanupTemps(mustUploadID(t), now)
	if err != nil || removed != 0 {
		t.Fatalf("CleanupTemps(unknown upload) = %d, %v, want 0, nil", removed, err)
	}
}

type gatedReader struct {
	data   []byte
	offset int
	gate   *sync.WaitGroup
	once   sync.Once
}

func (r *gatedReader) Read(p []byte) (int, error) {
	r.once.Do(func() {
		r.gate.Done()
		r.gate.Wait()
	})
	if r.offset >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.offset:])
	r.offset += n

	return n, nil
}

type partialThenErrorReader struct {
	data []byte
	sent bool
	err  error
}

func (r *partialThenErrorReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true

		return copy(p, r.data), nil
	}

	return 0, r.err
}

func TestStageTightensExistingSpoolDirectories(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	if err := os.MkdirAll(spool.uploadDir(id), 0o755); err != nil {
		t.Fatalf("create broad upload dir: %v", err)
	}
	if err := os.Chmod(spool.uploadDir(id), 0o755); err != nil {
		t.Fatalf("broaden upload dir: %v", err)
	}
	if err := os.MkdirAll(spool.tempDir(id), 0o755); err != nil {
		t.Fatalf("create broad temp dir: %v", err)
	}
	if err := os.Chmod(spool.tempDir(id), 0o755); err != nil {
		t.Fatalf("broaden temp dir: %v", err)
	}

	data := []byte("private")
	if _, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: int64(len(data)), Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	}); err != nil {
		t.Fatalf("Stage() error = %v", err)
	}
	requirePrivateMode(t, spool.uploadDir(id), true)
	requirePrivateMode(t, spool.tempDir(id), true)
}

func TestNewChunkSpoolRequiresExistingPrivateRoot(t *testing.T) {
	base := t.TempDir()
	if _, err := NewChunkSpool(filepath.Join(base, "missing")); !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("NewChunkSpool(missing) error = %v, want storage unavailable", err)
	}

	broad := filepath.Join(base, "broad")
	if err := os.Mkdir(broad, 0o700); err != nil {
		t.Fatalf("create broad root: %v", err)
	}
	if err := os.Chmod(broad, 0o755); err != nil {
		t.Fatalf("broaden root: %v", err)
	}
	if _, err := NewChunkSpool(broad); !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("NewChunkSpool(broad) error = %v, want storage unavailable", err)
	}

	private := filepath.Join(base, "private")
	if err := os.Mkdir(private, 0o700); err != nil {
		t.Fatalf("create private root: %v", err)
	}
	if err := os.Chmod(private, 0o700); err != nil {
		t.Fatalf("make root private: %v", err)
	}
	spool, err := NewChunkSpool(private)
	if err != nil {
		t.Fatalf("NewChunkSpool(private) error = %v", err)
	}
	if err := spool.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

func TestNewChunkSpoolRejectsSymlinkedRoot(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatalf("create real root: %v", err)
	}
	if err := os.Chmod(real, 0o700); err != nil {
		t.Fatalf("make real root private: %v", err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("symlink root: %v", err)
	}
	if _, err := NewChunkSpool(link); !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("NewChunkSpool(symlink) error = %v, want storage unavailable", err)
	}
}

func TestStageSyncsParentDirectoryEntriesInOrder(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	recorder := &syncRecorder{}
	spool.sync = recorder.sync
	data := []byte("durable")
	request := StageChunkRequest{
		UploadID: id, SizeBytes: int64(len(data)), Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	}
	if _, err := spool.Stage(context.Background(), request); err != nil {
		t.Fatalf("first Stage() error = %v", err)
	}
	requireSyncCalls(t, recorder.calls, []string{".", id, id})

	request.Body = bytes.NewReader(data)
	if _, err := spool.Stage(context.Background(), request); err != nil {
		t.Fatalf("retry Stage() error = %v", err)
	}
	requireSyncCalls(t, recorder.calls, []string{".", id, id, ".", id})
}

func TestStageConcurrentRootSyncIsNotGatedByMkdirWinner(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	data := []byte("concurrent")
	var (
		mu        sync.Mutex
		rootSyncs int
		release   = make(chan struct{})
	)
	spool.sync = func(root *os.Root, name string) error {
		if name != "." {
			return syncRootedDir(root, name)
		}
		mu.Lock()
		rootSyncs++
		if rootSyncs == 2 {
			close(release)
		}
		mu.Unlock()
		select {
		case <-release:
			return syncRootedDir(root, name)
		case <-time.After(5 * time.Second):
			return errors.New("root sync was skipped by a concurrent Stage")
		}
	}

	type outcome struct {
		result StagedChunk
		err    error
	}
	outcomes := make(chan outcome, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			result, err := spool.Stage(context.Background(), StageChunkRequest{
				UploadID: id, SizeBytes: int64(len(data)), Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
			})
			outcomes <- outcome{result: result, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(outcomes)

	mu.Lock()
	gotRootSyncs := rootSyncs
	mu.Unlock()
	if gotRootSyncs != 2 {
		t.Fatalf("root sync count = %d, want both concurrent Stages to sync the root", gotRootSyncs)
	}
	successes := 0
	alreadyStaged := 0
	for outcome := range outcomes {
		if outcome.err != nil {
			t.Errorf("concurrent Stage() error = %v", outcome.err)
			continue
		}
		successes++
		if outcome.result.AlreadyStaged {
			alreadyStaged++
		}
	}
	if successes != 2 {
		t.Fatalf("concurrent Stage successes = %d, want 2", successes)
	}
	if alreadyStaged != 1 {
		t.Fatalf("AlreadyStaged results = %d, want 1", alreadyStaged)
	}
}

func TestStageRootSyncFailureLeavesUploadDirectoryForRetry(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	recorder := &syncRecorder{failAt: 1, err: errTestSync}
	spool.sync = recorder.sync
	body := &readCounter{reader: bytes.NewReader([]byte("durable"))}

	_, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: 7, Index: 0, SHA256: sha256Hex([]byte("durable")), Body: body,
	})
	if !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("Stage() error = %v, want storage unavailable", err)
	}
	requireSyncCalls(t, recorder.calls, []string{"."})
	if body.reads != 0 {
		t.Fatalf("body read %d times after root sync failure, want 0", body.reads)
	}
	requireNoChunk(t, spool, id, 0)
	requireNoTemps(t, spool, id)
	if info, err := os.Stat(spool.uploadDir(id)); err != nil || !info.IsDir() {
		t.Fatalf("upload directory was not left for retry after root sync failure: %v", err)
	}

	retryRecorder := &syncRecorder{}
	spool.sync = retryRecorder.sync
	result, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: 7, Index: 0, SHA256: sha256Hex([]byte("durable")), Body: bytes.NewReader([]byte("durable")),
	})
	if err != nil {
		t.Fatalf("retry Stage() error = %v", err)
	}
	if result.AlreadyStaged {
		t.Fatal("retry of an unpublished chunk reported AlreadyStaged")
	}
	requireSyncCalls(t, retryRecorder.calls, []string{".", id, id})
}

func TestStageSyncsRootForAlreadyPresentUploadDirectory(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	if err := os.Mkdir(spool.uploadDir(id), 0o700); err != nil {
		t.Fatalf("create upload dir: %v", err)
	}
	if err := os.Chmod(spool.uploadDir(id), 0o700); err != nil {
		t.Fatalf("make upload dir private: %v", err)
	}
	recorder := &syncRecorder{failAt: 1, err: errTestSync}
	spool.sync = recorder.sync
	body := &readCounter{reader: bytes.NewReader([]byte("durable"))}
	_, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: 7, Index: 0, SHA256: sha256Hex([]byte("durable")), Body: body,
	})
	if !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("Stage() error = %v, want storage unavailable", err)
	}
	requireSyncCalls(t, recorder.calls, []string{"."})
	if body.reads != 0 {
		t.Fatalf("body read %d times after root sync failure, want 0", body.reads)
	}
	requireNoChunk(t, spool, id, 0)
	requireNoTemps(t, spool, id)
	if info, err := os.Stat(spool.uploadDir(id)); err != nil || !info.IsDir() {
		t.Fatalf("already-present upload directory was removed: %v", err)
	}
}

func TestStageStopsOnUploadDirSyncFailureBeforeBody(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	recorder := &syncRecorder{failAt: 2, err: errTestSync}
	spool.sync = recorder.sync
	body := &readCounter{reader: bytes.NewReader([]byte("durable"))}

	_, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: 7, Index: 0, SHA256: sha256Hex([]byte("durable")), Body: body,
	})
	if !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("Stage() error = %v, want storage unavailable", err)
	}
	requireSyncCalls(t, recorder.calls, []string{".", id})
	if body.reads != 0 {
		t.Fatalf("body read %d times after upload dir sync failure, want 0", body.reads)
	}
	requireNoChunk(t, spool, id, 0)
	requireNoTemps(t, spool, id)
	if info, err := os.Stat(spool.tempDir(id)); err != nil || !info.IsDir() {
		t.Fatalf("temp directory was not left for retry after sync failure: %v", err)
	}
}

func TestStageReportsPublishSyncFailureAndRetriesDurably(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	recorder := &syncRecorder{failAt: 3, err: errTestSync}
	spool.sync = recorder.sync
	data := []byte("durable")
	request := StageChunkRequest{
		UploadID: id, SizeBytes: int64(len(data)), Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	}
	if _, err := spool.Stage(context.Background(), request); !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("Stage() error = %v, want storage unavailable", err)
	}
	requireSyncCalls(t, recorder.calls, []string{".", id, id})
	if _, err := spool.Open(id, 0); err != nil {
		t.Fatalf("published chunk missing after publish sync failure: %v", err)
	}

	spool.sync = nil
	request.Body = bytes.NewReader(data)
	result, err := spool.Stage(context.Background(), request)
	if err != nil {
		t.Fatalf("retry Stage() error = %v", err)
	}
	if !result.AlreadyStaged {
		t.Fatal("retry did not report the already published chunk")
	}
}

func TestStageIdenticalRetrySyncFailureReturnsStorageError(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	data := []byte("durable")
	request := StageChunkRequest{
		UploadID: id, SizeBytes: int64(len(data)), Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	}
	if _, err := spool.Stage(context.Background(), request); err != nil {
		t.Fatalf("first Stage() error = %v", err)
	}

	recorder := &syncRecorder{failAt: 2, err: errTestSync}
	spool.sync = recorder.sync
	request.Body = bytes.NewReader(data)
	if _, err := spool.Stage(context.Background(), request); !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("identical retry error = %v, want storage unavailable", err)
	}
	requireSyncCalls(t, recorder.calls, []string{".", id})

	spool.sync = nil
	request.Body = bytes.NewReader(data)
	result, err := spool.Stage(context.Background(), request)
	if err != nil {
		t.Fatalf("durable retry error = %v", err)
	}
	if !result.AlreadyStaged {
		t.Fatal("durable retry did not report the already published chunk")
	}
}

func TestStageRejectsSymlinkedUploadDir(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, spool.uploadDir(id)); err != nil {
		t.Fatalf("symlink upload dir: %v", err)
	}
	body := &readCounter{reader: bytes.NewReader([]byte("abc"))}
	_, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: 3, Index: 0, SHA256: sha256Hex([]byte("abc")), Body: body,
	})
	if !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("Stage() error = %v, want storage unavailable", err)
	}
	if body.reads != 0 {
		t.Fatalf("body read %d times through a symlinked upload dir, want 0", body.reads)
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatalf("read outside dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("outside dir has %d entries after symlinked upload dir rejection", len(entries))
	}
}

func TestStageRejectsSymlinkedTempDir(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	if err := os.Mkdir(spool.uploadDir(id), 0o700); err != nil {
		t.Fatalf("create upload dir: %v", err)
	}
	if err := os.Chmod(spool.uploadDir(id), 0o700); err != nil {
		t.Fatalf("make upload dir private: %v", err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, spool.tempDir(id)); err != nil {
		t.Fatalf("symlink temp dir: %v", err)
	}
	body := &readCounter{reader: bytes.NewReader([]byte("abc"))}
	_, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: 3, Index: 0, SHA256: sha256Hex([]byte("abc")), Body: body,
	})
	if !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("Stage() error = %v, want storage unavailable", err)
	}
	if body.reads != 0 {
		t.Fatalf("body read %d times through a symlinked temp dir, want 0", body.reads)
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatalf("read outside dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("outside dir has %d entries after symlinked temp dir rejection", len(entries))
	}
}

func TestStageAndOpenRejectSymlinkedFinalPath(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	if err := os.Mkdir(spool.uploadDir(id), 0o700); err != nil {
		t.Fatalf("create upload dir: %v", err)
	}
	if err := os.Chmod(spool.uploadDir(id), 0o700); err != nil {
		t.Fatalf("make upload dir private: %v", err)
	}
	if err := os.Mkdir(spool.tempDir(id), 0o700); err != nil {
		t.Fatalf("create temp dir: %v", err)
	}
	if err := os.Chmod(spool.tempDir(id), 0o700); err != nil {
		t.Fatalf("make temp dir private: %v", err)
	}
	data := []byte("target")
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, data, 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.Symlink(target, spool.chunkPath(id, 0)); err != nil {
		t.Fatalf("symlink final path: %v", err)
	}
	body := &readCounter{reader: bytes.NewReader(data)}
	_, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: int64(len(data)), Index: 0, SHA256: sha256Hex(data), Body: body,
	})
	if !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("Stage() error = %v, want storage unavailable", err)
	}
	if body.reads != 0 {
		t.Fatalf("body read %d times for a symlinked final path, want 0", body.reads)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("symlinked final target was modified")
	}
	if _, err := spool.Open(id, 0); !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("Open() error = %v, want storage unavailable", err)
	}
	requireNoTemps(t, spool, id)
}

func TestOpenRejectsNonPrivateUploadDirectory(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	data := []byte("private")
	if _, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: int64(len(data)), Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	}); err != nil {
		t.Fatalf("Stage() error = %v", err)
	}
	if err := os.Chmod(spool.uploadDir(id), 0o755); err != nil {
		t.Fatalf("broaden upload dir: %v", err)
	}
	if _, err := spool.Open(id, 0); !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("Open() error = %v, want storage unavailable", err)
	}
}

func TestCleanupTempsRejectsSymlinkedUploadDirectory(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	outside := t.TempDir()
	stale := filepath.Join(outside, "chunk-stale.part")
	if err := os.WriteFile(stale, []byte("partial"), 0o600); err != nil {
		t.Fatalf("write outside temp: %v", err)
	}
	if err := os.Symlink(outside, spool.uploadDir(id)); err != nil {
		t.Fatalf("symlink upload dir: %v", err)
	}
	if _, err := spool.CleanupTemps(id, time.Now()); !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("CleanupTemps() error = %v, want storage unavailable", err)
	}
	if _, err := os.Stat(stale); err != nil {
		t.Fatalf("cleanup traversed a symlinked upload dir: %v", err)
	}
}

func TestCleanupTempsRejectsSymlinkedTempDirectory(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	data := []byte("published")
	if _, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: int64(len(data)), Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	}); err != nil {
		t.Fatalf("Stage() error = %v", err)
	}
	if err := os.Remove(spool.tempDir(id)); err != nil {
		t.Fatalf("remove temp dir: %v", err)
	}
	outside := t.TempDir()
	stale := filepath.Join(outside, "chunk-stale.part")
	if err := os.WriteFile(stale, []byte("partial"), 0o600); err != nil {
		t.Fatalf("write outside temp: %v", err)
	}
	if err := os.Symlink(outside, spool.tempDir(id)); err != nil {
		t.Fatalf("symlink temp dir: %v", err)
	}
	if _, err := spool.CleanupTemps(id, time.Now()); !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("CleanupTemps() error = %v, want storage unavailable", err)
	}
	if _, err := os.Stat(stale); err != nil {
		t.Fatalf("cleanup traversed a symlinked temp dir: %v", err)
	}
	if _, err := spool.Open(id, 0); err != nil {
		t.Fatalf("published chunk affected by cleanup rejection: %v", err)
	}
}

func TestCleanupTempsOnlyRemovesChunkTemporaryFiles(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	data := []byte("published")
	if _, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: int64(len(data)), Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	}); err != nil {
		t.Fatalf("Stage() error = %v", err)
	}
	tempDir := spool.tempDir(id)
	old := time.Now().Add(-2 * time.Hour)
	for _, name := range []string{"0.chunk", "chunk-stale.part"} {
		path := filepath.Join(tempDir, name)
		if err := os.WriteFile(path, []byte("partial"), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatalf("age %s: %v", name, err)
		}
	}
	removed, err := spool.CleanupTemps(id, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("CleanupTemps() error = %v", err)
	}
	if removed != 1 {
		t.Fatalf("CleanupTemps() removed %d files, want only the chunk temp file", removed)
	}
	if _, err := os.Stat(filepath.Join(tempDir, "0.chunk")); err != nil {
		t.Fatalf("cleanup removed a non-temporary file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tempDir, "chunk-stale.part")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stale chunk temp still exists: %v", err)
	}
	if _, err := spool.Open(id, 0); err != nil {
		t.Fatalf("published chunk affected by cleanup: %v", err)
	}
}

func TestCleanupTempsRejectsBroadTempDirectory(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	data := []byte("published")
	if _, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: int64(len(data)), Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	}); err != nil {
		t.Fatalf("Stage() error = %v", err)
	}
	if err := os.Chmod(spool.tempDir(id), 0o755); err != nil {
		t.Fatalf("broaden temp dir: %v", err)
	}
	if _, err := spool.CleanupTemps(id, time.Now()); !errors.Is(err, ErrChunkStorage) {
		t.Fatalf("CleanupTemps() error = %v, want storage unavailable", err)
	}
	if _, err := spool.Open(id, 0); err != nil {
		t.Fatalf("published chunk affected by cleanup rejection: %v", err)
	}
}

func TestCleanupTempsIgnoresSymlinkEntries(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	data := []byte("published")
	if _, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID: id, SizeBytes: int64(len(data)), Index: 0, SHA256: sha256Hex(data), Body: bytes.NewReader(data),
	}); err != nil {
		t.Fatalf("Stage() error = %v", err)
	}
	link := filepath.Join(spool.tempDir(id), "chunk-link.part")
	if err := os.Symlink(filepath.Join("..", "0.chunk"), link); err != nil {
		t.Fatalf("symlink temp entry: %v", err)
	}
	removed, err := spool.CleanupTemps(id, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("CleanupTemps() error = %v", err)
	}
	if removed != 0 {
		t.Fatalf("CleanupTemps() removed %d symlink entries, want 0", removed)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("cleanup removed a symlink entry: %v", err)
	}
	if _, err := spool.Open(id, 0); err != nil {
		t.Fatalf("published chunk affected by symlink cleanup: %v", err)
	}
}

type syncRecorder struct {
	calls  []string
	failAt int
	err    error
}

func (r *syncRecorder) sync(root *os.Root, name string) error {
	r.calls = append(r.calls, name)
	if r.failAt > 0 && len(r.calls) == r.failAt {
		return r.err
	}

	return syncRootedDir(root, name)
}

var errTestSync = errors.New("test directory sync failure")

type readCounter struct {
	reader io.Reader
	reads  int
}

func (r *readCounter) Read(p []byte) (int, error) {
	r.reads++

	return r.reader.Read(p)
}

func requireSyncCalls(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("directory sync calls = %v, want %v", got, want)
	}
}
