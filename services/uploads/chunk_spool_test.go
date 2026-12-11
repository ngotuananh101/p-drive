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
	requirePrivateMode(t, spool.root, true)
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
	entries, err := os.ReadDir(spool.root)
	if err != nil {
		t.Fatalf("read spool root: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("spool root has %d entries after a rejected token", len(entries))
	}
}

func newTestChunkSpool(t *testing.T) *ChunkSpool {
	t.Helper()
	spool, err := NewChunkSpool(filepath.Join(t.TempDir(), "chunk-spool"))
	if err != nil {
		t.Fatalf("NewChunkSpool() error = %v", err)
	}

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
	oldTemp := filepath.Join(tempDir, "interrupted.part")
	recentTemp := filepath.Join(tempDir, "active.part")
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
