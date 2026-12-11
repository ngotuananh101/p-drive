package uploads

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewChunkReaderPinsTokenAndSize(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name  string
		ctx   context.Context
		spool *ChunkSpool
		id    string
		size  int64
		want  error
	}{
		{name: "negative size", spool: spool, id: id, size: -1, want: ErrInvalidChunk},
		{name: "traversal token", spool: spool, id: "../" + id, size: 1, want: ErrInvalidChunk},
		{name: "uppercase token", spool: spool, id: strings.ToUpper(id), size: 1, want: ErrInvalidChunk},
		{name: "empty token", spool: spool, size: 1, want: ErrInvalidChunk},
		{name: "nil spool", id: id, size: 1, want: ErrChunkStorage},
		{name: "cancelled context", ctx: cancelled, spool: spool, id: id, size: 1, want: context.Canceled},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := test.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			reader, err := NewChunkReader(ctx, test.spool, test.id, test.size)
			if reader != nil {
				reader.Close()
			}
			if !errors.Is(err, test.want) {
				t.Fatalf("NewChunkReader() error = %v, want errors.Is(_, %v)", err, test.want)
			}
		})
	}
}

func TestChunkReaderStreamsChunksInPinnedOrder(t *testing.T) {
	full := fullReaderChunk(t)
	tests := []struct {
		name   string
		size   int64
		chunks []readerChunk
		want   []byte
	}{
		{
			name:   "one short chunk",
			size:   5,
			chunks: []readerChunk{{index: 0, data: []byte("tail!")}},
			want:   []byte("tail!"),
		},
		{
			name:   "exactly one full chunk",
			size:   MaxChunkBytes,
			chunks: []readerChunk{{index: 0, data: full}},
			want:   full,
		},
		{
			name:   "full chunk then short final chunk",
			size:   MaxChunkBytes + 5,
			chunks: []readerChunk{{index: 0, data: full}, {index: 1, data: []byte("tail!")}},
			want:   append(append([]byte{}, full...), []byte("tail!")...),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spool := newTestChunkSpool(t)
			id := mustUploadID(t)
			for _, chunk := range test.chunks {
				stageReaderChunk(t, spool, id, test.size, chunk.index, chunk.data)
			}
			reader := openTestChunkReader(t, spool, id, test.size)
			got := readChunkReaderAll(t, reader, 65537)
			if !bytes.Equal(got, test.want) {
				t.Fatalf("reader content length = %d, want %d; content matches = %v", len(got), len(test.want), bytes.Equal(got, test.want))
			}
			for range 2 {
				n, err := reader.Read(make([]byte, 1))
				if n != 0 || !errors.Is(err, io.EOF) {
					t.Fatalf("Read() after EOF = (%d, %v), want (0, io.EOF)", n, err)
				}
			}
		})
	}
}

func TestChunkReaderOpensCurrentChunkLazilyAndStopsOnMissing(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	size := MaxChunkBytes + 5
	full := fullReaderChunk(t)
	stageReaderChunk(t, spool, id, size, 0, full)
	stageReaderChunk(t, spool, id, size, 1, []byte("tail!"))

	reader := openTestChunkReader(t, spool, id, size)
	// Removing the next chunk before the first read proves NewChunkReader and
	// the read of chunk 0 did not open chunk 1 ahead of time.
	if err := os.Remove(spool.chunkPath(id, 1)); err != nil {
		t.Fatalf("remove chunk 1: %v", err)
	}
	got := make([]byte, MaxChunkBytes)
	if _, err := io.ReadFull(reader, got); err != nil {
		t.Fatalf("read chunk 0: %v", err)
	}
	if !bytes.Equal(got, full) {
		t.Fatal("chunk 0 content did not match")
	}
	for range 2 {
		n, err := reader.Read(make([]byte, 1))
		if n != 0 || !errors.Is(err, ErrChunkNotFound) {
			t.Fatalf("Read() after missing chunk = (%d, %v), want (0, ErrChunkNotFound)", n, err)
		}
	}
}

func TestChunkReaderFailsOnMissingFirstChunk(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	reader := openTestChunkReader(t, spool, id, 4)
	for range 2 {
		n, err := reader.Read(make([]byte, 4))
		if n != 0 || !errors.Is(err, ErrChunkNotFound) {
			t.Fatalf("Read() missing chunk = (%d, %v), want (0, ErrChunkNotFound)", n, err)
		}
	}
}

func TestChunkReaderFailsClosedOnWrongChunkLengths(t *testing.T) {
	t.Run("short chunk before read", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		id := mustUploadID(t)
		stageReaderChunk(t, spool, id, 4, 0, []byte("abcd"))
		if err := os.Truncate(spool.chunkPath(id, 0), 3); err != nil {
			t.Fatalf("truncate chunk: %v", err)
		}
		reader := openTestChunkReader(t, spool, id, 4)
		n, err := reader.Read(make([]byte, 8))
		if n != 0 || !errors.Is(err, ErrChunkLength) {
			t.Fatalf("Read() short chunk = (%d, %v), want (0, ErrChunkLength)", n, err)
		}
	})

	t.Run("long chunk before read", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		id := mustUploadID(t)
		stageReaderChunk(t, spool, id, 4, 0, []byte("abcd"))
		appendToChunk(t, spool.chunkPath(id, 0), []byte("x"))
		reader := openTestChunkReader(t, spool, id, 4)
		n, err := reader.Read(make([]byte, 8))
		if n != 0 || !errors.Is(err, ErrChunkLength) {
			t.Fatalf("Read() long chunk = (%d, %v), want (0, ErrChunkLength)", n, err)
		}
	})

	t.Run("truncated during read", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		id := mustUploadID(t)
		stageReaderChunk(t, spool, id, 10, 0, []byte("0123456789"))
		reader := openTestChunkReader(t, spool, id, 10)
		first := make([]byte, 4)
		if _, err := io.ReadFull(reader, first); err != nil {
			t.Fatalf("read first bytes: %v", err)
		}
		if err := os.Truncate(spool.chunkPath(id, 0), 6); err != nil {
			t.Fatalf("truncate chunk during read: %v", err)
		}
		rest, err := io.ReadAll(reader)
		if !errors.Is(err, ErrChunkLength) {
			t.Fatalf("ReadAll() error = %v, want ErrChunkLength", err)
		}
		if len(rest) != 2 || !bytes.Equal(rest, []byte("45")) {
			t.Fatalf("bytes read before truncation error = %q, want %q", rest, "45")
		}
	})

	t.Run("grown during read", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		id := mustUploadID(t)
		stageReaderChunk(t, spool, id, 4, 0, []byte("abcd"))
		reader := openTestChunkReader(t, spool, id, 4)
		buffer := make([]byte, 4)
		if n, err := reader.Read(buffer); n != 4 || err != nil {
			t.Fatalf("Read() exact chunk = (%d, %v), want (4, nil)", n, err)
		}
		appendToChunk(t, spool.chunkPath(id, 0), []byte("x"))
		n, err := reader.Read(make([]byte, 1))
		if n != 0 || !errors.Is(err, ErrChunkLength) {
			t.Fatalf("Read() grown chunk = (%d, %v), want (0, ErrChunkLength)", n, err)
		}
	})
}

func TestChunkReaderZeroSizeReturnsEOFWithoutSpoolPath(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	reader, err := NewChunkReader(context.Background(), spool, id, 0)
	if err != nil {
		t.Fatalf("NewChunkReader() error = %v", err)
	}
	defer reader.Close()

	if _, err := os.Stat(spool.uploadDir(id)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("zero-byte reader touched the spool path: stat error = %v", err)
	}
	for range 3 {
		n, err := reader.Read(make([]byte, 8))
		if n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("Read() zero-byte reader = (%d, %v), want (0, io.EOF)", n, err)
		}
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

func TestChunkReaderHugeDeclaredSizeIsLazy(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	// 655361 chunks: a reader that allocated or opened every chunk would fail
	// here without any staged file.
	size := int64(5<<40) + 7
	reader := openTestChunkReader(t, spool, id, size)
	if _, err := os.Stat(spool.uploadDir(id)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("huge reader touched the spool path: stat error = %v", err)
	}
	for range 2 {
		n, err := reader.Read(make([]byte, 8))
		if n != 0 || !errors.Is(err, ErrChunkNotFound) {
			t.Fatalf("Read() huge reader = (%d, %v), want (0, ErrChunkNotFound)", n, err)
		}
	}
}

func TestChunkReaderDoesNotReReadAfterEOF(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	stageReaderChunk(t, spool, id, 4, 0, []byte("abcd"))
	reader := openTestChunkReader(t, spool, id, 4)
	got, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if !bytes.Equal(got, []byte("abcd")) {
		t.Fatalf("ReadAll() = %q, want %q", got, "abcd")
	}
	if err := os.Remove(spool.chunkPath(id, 0)); err != nil {
		t.Fatalf("remove chunk after EOF: %v", err)
	}
	for range 3 {
		n, err := reader.Read(make([]byte, 4))
		if n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("Read() after EOF = (%d, %v), want (0, io.EOF)", n, err)
		}
	}
}

func TestChunkReaderHonorsContextAndClose(t *testing.T) {
	t.Run("cancelled before first read", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		id := mustUploadID(t)
		stageReaderChunk(t, spool, id, 4, 0, []byte("abcd"))
		ctx, cancel := context.WithCancel(context.Background())
		reader, err := NewChunkReader(ctx, spool, id, 4)
		if err != nil {
			t.Fatalf("NewChunkReader() error = %v", err)
		}
		defer reader.Close()
		cancel()
		n, err := reader.Read(make([]byte, 4))
		if n != 0 || !errors.Is(err, context.Canceled) {
			t.Fatalf("Read() cancelled = (%d, %v), want (0, context.Canceled)", n, err)
		}
	})

	t.Run("cancelled between chunks", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		id := mustUploadID(t)
		size := MaxChunkBytes + 5
		stageReaderChunk(t, spool, id, size, 0, fullReaderChunk(t))
		stageReaderChunk(t, spool, id, size, 1, []byte("tail!"))
		ctx, cancel := context.WithCancel(context.Background())
		reader, err := NewChunkReader(ctx, spool, id, size)
		if err != nil {
			t.Fatalf("NewChunkReader() error = %v", err)
		}
		defer reader.Close()
		copied, err := io.CopyN(io.Discard, reader, MaxChunkBytes)
		if err != nil || copied != MaxChunkBytes {
			t.Fatalf("copy first chunk = (%d, %v), want (%d, nil)", copied, err, MaxChunkBytes)
		}
		cancel()
		n, err := reader.Read(make([]byte, 1))
		if n != 0 || !errors.Is(err, context.Canceled) {
			t.Fatalf("Read() between chunks = (%d, %v), want (0, context.Canceled)", n, err)
		}
	})

	t.Run("close before read", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		id := mustUploadID(t)
		stageReaderChunk(t, spool, id, 4, 0, []byte("abcd"))
		reader := openTestChunkReader(t, spool, id, 4)
		if err := reader.Close(); err != nil {
			t.Fatalf("first Close() error = %v", err)
		}
		n, err := reader.Read(make([]byte, 4))
		if n != 0 || !errors.Is(err, ErrChunkReaderClosed) {
			t.Fatalf("Read() after Close = (%d, %v), want (0, ErrChunkReaderClosed)", n, err)
		}
		if err := reader.Close(); err != nil {
			t.Fatalf("second Close() error = %v", err)
		}
	})

	t.Run("close during read", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		id := mustUploadID(t)
		size := MaxChunkBytes + 5
		stageReaderChunk(t, spool, id, size, 0, fullReaderChunk(t))
		stageReaderChunk(t, spool, id, size, 1, []byte("tail!"))
		reader := openTestChunkReader(t, spool, id, size)
		if _, err := reader.Read(make([]byte, 4)); err != nil {
			t.Fatalf("Read() before Close error = %v", err)
		}
		if err := reader.Close(); err != nil {
			t.Fatalf("Close() during read error = %v", err)
		}
		n, err := reader.Read(make([]byte, 4))
		if n != 0 || !errors.Is(err, ErrChunkReaderClosed) {
			t.Fatalf("Read() after Close = (%d, %v), want (0, ErrChunkReaderClosed)", n, err)
		}
	})

	t.Run("close after error", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		id := mustUploadID(t)
		reader := openTestChunkReader(t, spool, id, 4)
		if _, err := reader.Read(make([]byte, 4)); !errors.Is(err, ErrChunkNotFound) {
			t.Fatalf("Read() missing chunk error = %v, want ErrChunkNotFound", err)
		}
		if err := reader.Close(); err != nil {
			t.Fatalf("Close() after error = %v", err)
		}
		if _, err := reader.Read(make([]byte, 4)); !errors.Is(err, ErrChunkReaderClosed) {
			t.Fatalf("Read() after Close = %v, want ErrChunkReaderClosed", err)
		}
	})
}

func TestChunkReaderRejectsTraversalAndSymlinkedSpoolPaths(t *testing.T) {
	spool := newTestChunkSpool(t)
	id := mustUploadID(t)
	for _, token := range []string{"../" + id, id + "/0", strings.ToUpper(id)} {
		reader, err := NewChunkReader(context.Background(), spool, token, 4)
		if reader != nil {
			reader.Close()
		}
		if !errors.Is(err, ErrInvalidChunk) {
			t.Fatalf("NewChunkReader(%q) error = %v, want ErrInvalidChunk", token, err)
		}
	}

	t.Run("symlinked chunk path", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		id := mustUploadID(t)
		stageReaderChunk(t, spool, id, 4, 0, []byte("abcd"))
		outside := filepath.Join(t.TempDir(), "outside.chunk")
		if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
			t.Fatalf("write outside file: %v", err)
		}
		if err := os.Remove(spool.chunkPath(id, 0)); err != nil {
			t.Fatalf("remove staged chunk: %v", err)
		}
		if err := os.Symlink(outside, spool.chunkPath(id, 0)); err != nil {
			t.Fatalf("symlink chunk path: %v", err)
		}
		reader := openTestChunkReader(t, spool, id, 4)
		n, err := reader.Read(make([]byte, 8))
		if n != 0 || !errors.Is(err, ErrChunkStorage) {
			t.Fatalf("Read() symlinked chunk = (%d, %v), want (0, ErrChunkStorage)", n, err)
		}
	})

	t.Run("symlinked upload directory", func(t *testing.T) {
		spool := newTestChunkSpool(t)
		id := mustUploadID(t)
		stageReaderChunk(t, spool, id, 4, 0, []byte("abcd"))
		if err := os.RemoveAll(spool.uploadDir(id)); err != nil {
			t.Fatalf("remove upload directory: %v", err)
		}
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "0.chunk"), []byte("abcd"), 0o600); err != nil {
			t.Fatalf("write outside chunk: %v", err)
		}
		if err := os.Symlink(outside, spool.uploadDir(id)); err != nil {
			t.Fatalf("symlink upload directory: %v", err)
		}
		reader := openTestChunkReader(t, spool, id, 4)
		n, err := reader.Read(make([]byte, 4))
		if n != 0 || !errors.Is(err, ErrChunkStorage) {
			t.Fatalf("Read() symlinked upload directory = (%d, %v), want (0, ErrChunkStorage)", n, err)
		}
	})
}

type readerChunk struct {
	index int64
	data  []byte
}

func stageReaderChunk(t *testing.T, spool *ChunkSpool, uploadID string, sizeBytes, index int64, data []byte) {
	t.Helper()
	_, err := spool.Stage(context.Background(), StageChunkRequest{
		UploadID:  uploadID,
		SizeBytes: sizeBytes,
		Index:     index,
		SHA256:    sha256Hex(data),
		Body:      bytes.NewReader(data),
	})
	if err != nil {
		t.Fatalf("Stage(chunk %d) error = %v", index, err)
	}
}

func fullReaderChunk(t *testing.T) []byte {
	t.Helper()
	data := bytes.Repeat([]byte("0123456789abcdef"), int(MaxChunkBytes/16))
	if int64(len(data)) != MaxChunkBytes {
		t.Fatalf("full chunk data length = %d, want %d", len(data), MaxChunkBytes)
	}

	return data
}

func openTestChunkReader(t *testing.T, spool *ChunkSpool, uploadID string, sizeBytes int64) io.ReadCloser {
	t.Helper()
	reader, err := NewChunkReader(context.Background(), spool, uploadID, sizeBytes)
	if err != nil {
		t.Fatalf("NewChunkReader() error = %v", err)
	}
	t.Cleanup(func() {
		if err := reader.Close(); err != nil {
			t.Errorf("reader Close() error = %v", err)
		}
	})

	return reader
}

func readChunkReaderAll(t *testing.T, reader io.Reader, bufferSize int) []byte {
	t.Helper()
	buffer := make([]byte, bufferSize)
	var out []byte
	for {
		n, err := reader.Read(buffer)
		out = append(out, buffer[:n]...)
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("Read() error = %v after %d bytes", err, len(out))
		}
	}
}

func appendToChunk(t *testing.T, path string, data []byte) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatalf("open chunk for append: %v", err)
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		t.Fatalf("append to chunk: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close appended chunk: %v", err)
	}
}
