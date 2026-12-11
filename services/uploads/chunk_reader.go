package uploads

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
)

// ErrChunkReaderClosed reports a read after the reader was closed.
var ErrChunkReaderClosed = errors.New("upload chunk reader is closed")

// NewChunkReader returns an ordered reader over the published chunks of one
// proxy upload. The opaque token and the pinned total size are the only inputs:
// the reader computes every chunk length from them, opens chunks one at a time,
// and never materializes a manifest or a second full copy. Zero-byte uploads
// have no chunks and return io.EOF without touching the spool.
//
// Stage already verified each chunk digest before publication. This reader
// checks the pinned length of every chunk before and during reads; a content
// rehash or manifest comparison belongs to the handoff layer, not here.
func NewChunkReader(ctx context.Context, spool *ChunkSpool, uploadID string, sizeBytes int64) (io.ReadCloser, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if sizeBytes < 0 {
		return nil, fmt.Errorf("%w: upload size cannot be negative", ErrInvalidChunk)
	}
	if !ValidUploadID(uploadID) {
		return nil, fmt.Errorf("%w: upload token is malformed", ErrInvalidChunk)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if spool == nil || spool.root == nil {
		return nil, fmt.Errorf("%w: spool is not initialized", ErrChunkStorage)
	}
	count, err := ChunkCount(sizeBytes)
	if err != nil {
		return nil, err
	}

	return &chunkReader{
		ctx:       ctx,
		spool:     spool,
		uploadID:  uploadID,
		sizeBytes: sizeBytes,
		count:     count,
	}, nil
}

type chunkReader struct {
	ctx       context.Context
	spool     *ChunkSpool
	uploadID  string
	sizeBytes int64
	count     int64
	index     int64
	current   io.ReadCloser
	expected  int64
	remaining int64
	err       error
	closed    bool
	done      bool
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, ErrChunkReaderClosed
	}
	if r.err != nil {
		return 0, r.err
	}
	if r.done {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}

	for {
		if err := r.ctx.Err(); err != nil {
			return 0, r.fail(err)
		}
		if r.current == nil {
			if err := r.openNext(); err != nil {
				return 0, err
			}
			if r.done {
				return 0, io.EOF
			}
		}
		if r.remaining == 0 {
			if err := r.finishChunk(); err != nil {
				return 0, err
			}
			continue
		}

		want := int64(len(p))
		if want > r.remaining {
			want = r.remaining
		}
		n, err := r.current.Read(p[:int(want)])
		if n > 0 {
			r.remaining -= int64(n)
		}
		switch {
		case err == nil:
			if n == 0 {
				return 0, r.fail(io.ErrNoProgress)
			}

			return n, nil
		case errors.Is(err, io.EOF):
			if r.remaining > 0 {
				return n, r.fail(fmt.Errorf("%w: chunk %d ended after %d of %d bytes",
					ErrChunkLength, r.index, r.expected-r.remaining, r.expected))
			}
			if n > 0 {
				return n, nil
			}
			// The exact length was returned; the next loop checks that the
			// chunk ends there before moving to the next index.
		default:
			return n, r.fail(fmt.Errorf("%w: chunk %d read failed: %v", ErrChunkStorage, r.index, err))
		}
	}
}

func (r *chunkReader) openNext() error {
	if r.index >= r.count {
		r.done = true

		return nil
	}
	if err := r.ctx.Err(); err != nil {
		return r.fail(err)
	}
	length, err := ChunkLength(r.sizeBytes, r.index)
	if err != nil {
		return r.fail(err)
	}
	chunk, err := r.spool.Open(r.uploadID, r.index)
	if err != nil {
		return r.fail(err)
	}
	statter, ok := chunk.(interface{ Stat() (fs.FileInfo, error) })
	if !ok {
		chunk.Close()

		return r.fail(fmt.Errorf("%w: chunk %d does not expose its length", ErrChunkStorage, r.index))
	}
	info, err := statter.Stat()
	if err != nil {
		chunk.Close()

		return r.fail(fmt.Errorf("%w: chunk %d length is unavailable: %v", ErrChunkStorage, r.index, err))
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsRegular() {
		chunk.Close()

		return r.fail(fmt.Errorf("%w: chunk %d is not a regular file", ErrChunkStorage, r.index))
	}
	if info.Size() != length {
		chunk.Close()

		return r.fail(fmt.Errorf("%w: chunk %d has %d bytes, expected %d", ErrChunkLength, r.index, info.Size(), length))
	}

	r.current = chunk
	r.expected = length
	r.remaining = length

	return nil
}

func (r *chunkReader) finishChunk() error {
	if err := r.ctx.Err(); err != nil {
		return r.fail(err)
	}
	var extra [1]byte
	n, err := r.current.Read(extra[:])
	if n > 0 {
		return r.fail(fmt.Errorf("%w: chunk %d is longer than %d bytes", ErrChunkLength, r.index, r.expected))
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return r.fail(fmt.Errorf("%w: chunk %d read failed: %v", ErrChunkStorage, r.index, err))
	}
	if n == 0 && err == nil {
		return r.fail(fmt.Errorf("%w: chunk %d did not end at the pinned length", ErrChunkLength, r.index))
	}
	index := r.index
	if err := r.current.Close(); err != nil {
		r.current = nil

		return r.fail(fmt.Errorf("%w: chunk %d close failed: %v", ErrChunkStorage, index, err))
	}
	r.current = nil
	r.remaining = 0
	r.index++

	return nil
}

func (r *chunkReader) fail(err error) error {
	r.err = err
	if r.current != nil {
		_ = r.current.Close()
		r.current = nil
	}

	return err
}

func (r *chunkReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	if r.current == nil {
		return nil
	}
	err := r.current.Close()
	r.current = nil
	if err != nil {
		return fmt.Errorf("%w: chunk %d close failed: %v", ErrChunkStorage, r.index, err)
	}

	return nil
}
