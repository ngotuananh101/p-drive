package uploads

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var (
	chunkFactoryStart = time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	chunkFactoryToken = "0123456789abcdef0123456789abcdef"
	chunkFactoryBody  = []byte("data")
)

// The factory is the worker's only way to turn a claimed record into an owned
// write path. It reloads the reservation under the same connection lock the
// legacy proxy path uses, rejects any redirection from the pinned snapshot, and
// builds the transport through the injected provider seam without ever calling
// the provider itself.
func TestChunkUploadFactoryOpensThePinnedTarget(t *testing.T) {
	store, reservation, record := newChunkUploadFactoryFixture(t)
	transport := &recordingChunkUploadTransport{kind: TransportProxy}
	builder := &fakeChunkUploadTransportBuilder{transport: transport}
	factory := newTestChunkUploadFactory(t, store, builder, newChunkFactorySpoolRoot(t))

	target, err := factory.Open(context.Background(), record)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	if store.lockCalls != 1 {
		t.Fatalf("Open() used %d connection locks, want exactly one transaction", store.lockCalls)
	}
	if builder.calls != 1 {
		t.Fatalf("Open() called the provider seam %d times, want once", builder.calls)
	}
	if builder.userID != reservation.UserID || builder.connectionID != reservation.ConnectionID {
		t.Fatalf("Stream(%d,%d) = (%d,%d), want the intake owner", builder.userID, builder.connectionID, reservation.UserID, reservation.ConnectionID)
	}
	if transport.Kind() != TransportProxy || target.Transport != transport {
		t.Fatalf("target transport = %#v, want the built proxy transport", target.Transport)
	}
	if target.Spool != factory.spool || target.Spool == nil {
		t.Fatalf("target spool = %#v, want the configured private spool", target.Spool)
	}
	if !reflectDeepEqualReservation(target.Reservation, reservation) {
		t.Fatalf("target reservation = %#v, want the reloaded reservation %#v", target.Reservation, reservation)
	}
	if transport.writes != 0 || transport.stats != 0 {
		t.Fatalf("Open() called the provider: writes=%d stats=%d", transport.writes, transport.stats)
	}

	// The returned spool is the configured root: the worker must be able to
	// stream exactly what was staged there.
	if _, err := target.Spool.Stage(context.Background(), StageChunkRequest{
		UploadID: record.Snapshot.SpoolToken, SizeBytes: int64(len(chunkFactoryBody)), Index: 0,
		SHA256: sha256Hex(chunkFactoryBody), Body: bytes.NewReader(chunkFactoryBody),
	}); err != nil {
		t.Fatalf("Stage() through the target spool error = %v", err)
	}
	body, err := NewChunkReader(context.Background(), target.Spool, record.Snapshot.SpoolToken, int64(len(chunkFactoryBody)))
	if err != nil {
		t.Fatalf("NewChunkReader() error = %v", err)
	}
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read staged body: %v", err)
	}
	body.Close()
	if string(got) != string(chunkFactoryBody) {
		t.Fatalf("staged body = %q, want %q", got, chunkFactoryBody)
	}
}

func TestChunkUploadFactoryReloadsUnpinnedMetadata(t *testing.T) {
	store, reservation, record := newChunkUploadFactoryFixture(t)
	reservation.ContentType = "text/plain"
	reservation.Nonce = "reloaded-nonce"
	store.rows[reservation.ID] = reservation
	builder := &fakeChunkUploadTransportBuilder{transport: &recordingChunkUploadTransport{kind: TransportProxy}}
	factory := newTestChunkUploadFactory(t, store, builder, newChunkFactorySpoolRoot(t))

	target, err := factory.Open(context.Background(), record)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	if target.Reservation.ContentType != "text/plain" || target.Reservation.Nonce != "reloaded-nonce" {
		t.Fatalf("target reservation = %#v, want the reloaded metadata the transport needs", target.Reservation)
	}
}

func TestChunkUploadFactoryRejectsSnapshotMismatch(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*fakeStore, *Reservation)
		want   error
	}{
		{
			name: "provider",
			mutate: func(store *fakeStore, reservation *Reservation) {
				store.connection.Provider = "google"
				reservation.Provider = "google"
			},
			want: ErrDestinationConflict,
		},
		{
			name: "reservation provider",
			mutate: func(_ *fakeStore, reservation *Reservation) {
				reservation.Provider = "google"
			},
			want: ErrDestinationConflict,
		},
		{
			name: "user",
			mutate: func(_ *fakeStore, reservation *Reservation) {
				reservation.UserID = 99
			},
			want: ErrDestinationConflict,
		},
		{
			name: "name",
			mutate: func(_ *fakeStore, reservation *Reservation) {
				reservation.Name = "other.bin"
			},
			want: ErrDestinationConflict,
		},
		{
			name: "parent id",
			mutate: func(_ *fakeStore, reservation *Reservation) {
				parentID := int64(6)
				reservation.ParentID = &parentID
			},
			want: ErrDestinationConflict,
		},
		{
			name: "parent removed",
			mutate: func(_ *fakeStore, reservation *Reservation) {
				reservation.ParentID = nil
			},
			want: ErrDestinationConflict,
		},
		{
			name: "parent ref",
			mutate: func(_ *fakeStore, reservation *Reservation) {
				reservation.ParentRef = "other-parent"
			},
			want: ErrDestinationConflict,
		},
		{
			name: "size",
			mutate: func(_ *fakeStore, reservation *Reservation) {
				reservation.SizeBytes++
			},
			want: ErrDestinationConflict,
		},
		{
			name: "destination",
			mutate: func(_ *fakeStore, reservation *Reservation) {
				reservation.DestinationRef = "bucket/other.bin"
			},
			want: ErrDestinationConflict,
		},
		{
			name: "non-proxy reservation",
			mutate: func(_ *fakeStore, reservation *Reservation) {
				reservation.Transport = TransportMultipart
			},
			want: ErrUnsupportedTransport,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, reservation, record := newChunkUploadFactoryFixture(t)
			test.mutate(store, &reservation)
			store.rows[reservation.ID] = reservation
			builder := &fakeChunkUploadTransportBuilder{transport: &recordingChunkUploadTransport{kind: TransportProxy}}
			factory := newTestChunkUploadFactory(t, store, builder, newChunkFactorySpoolRoot(t))

			target, err := factory.Open(context.Background(), record)
			if !errors.Is(err, test.want) {
				t.Fatalf("Open() error = %v, want %v", err, test.want)
			}
			if target != (ChunkUploadTarget{}) {
				t.Fatalf("Open() returned a target after rejection: %#v", target)
			}
			if builder.calls != 0 {
				t.Fatalf("Open() built a transport after rejecting the snapshot")
			}
		})
	}
}

func TestChunkUploadFactoryRejectsMissingReservation(t *testing.T) {
	store, reservation, record := newChunkUploadFactoryFixture(t)
	delete(store.rows, reservation.ID)
	builder := &fakeChunkUploadTransportBuilder{transport: &recordingChunkUploadTransport{kind: TransportProxy}}
	factory := newTestChunkUploadFactory(t, store, builder, newChunkFactorySpoolRoot(t))

	if _, err := factory.Open(context.Background(), record); !errors.Is(err, ErrReservationNotFound) {
		t.Fatalf("Open() error = %v, want reservation not found", err)
	}
	if builder.calls != 0 {
		t.Fatalf("Open() built a transport without a reservation")
	}
}

func TestChunkUploadFactoryRejectsNonProxyTransportBuilder(t *testing.T) {
	store, _, record := newChunkUploadFactoryFixture(t)
	builder := &fakeChunkUploadTransportBuilder{transport: &recordingChunkUploadTransport{kind: TransportMultipart}}
	factory := newTestChunkUploadFactory(t, store, builder, newChunkFactorySpoolRoot(t))

	if _, err := factory.Open(context.Background(), record); !errors.Is(err, ErrUnsupportedTransport) {
		t.Fatalf("Open() error = %v, want unsupported transport", err)
	}
	if builder.calls != 1 {
		t.Fatalf("Open() called the builder %d times, want once", builder.calls)
	}
}

func TestChunkUploadFactoryRejectsNilTransportBuilderResult(t *testing.T) {
	store, _, record := newChunkUploadFactoryFixture(t)
	builder := &fakeChunkUploadTransportBuilder{}
	factory := newTestChunkUploadFactory(t, store, builder, newChunkFactorySpoolRoot(t))

	if _, err := factory.Open(context.Background(), record); !errors.Is(err, ErrUnsupportedTransport) {
		t.Fatalf("Open() error = %v, want unsupported transport", err)
	}
}

func TestChunkUploadFactoryPropagatesDefinitiveBuilderFailure(t *testing.T) {
	store, _, record := newChunkUploadFactoryFixture(t)
	builder := &fakeChunkUploadTransportBuilder{err: fmt.Errorf("%w: credentials are gone", ErrConnectionInactive)}
	factory := newTestChunkUploadFactory(t, store, builder, newChunkFactorySpoolRoot(t))

	if _, err := factory.Open(context.Background(), record); !errors.Is(err, ErrConnectionInactive) {
		t.Fatalf("Open() error = %v, want the builder's definitive sentinel", err)
	}
}

func TestChunkUploadFactoryRequiresAPrivateSpoolRoot(t *testing.T) {
	builder := &fakeChunkUploadTransportBuilder{transport: &recordingChunkUploadTransport{kind: TransportProxy}}
	t.Run("missing root", func(t *testing.T) {
		store, _, _ := newChunkUploadFactoryFixture(t)
		root := filepath.Join(t.TempDir(), "missing")
		if _, err := NewPostgresChunkUploadFactory(store, builder, root); !errors.Is(err, ErrChunkStorage) {
			t.Fatalf("NewPostgresChunkUploadFactory() error = %v, want storage failure", err)
		}
	})
	t.Run("root is a file", func(t *testing.T) {
		store, _, _ := newChunkUploadFactoryFixture(t)
		root := filepath.Join(t.TempDir(), "spool-file")
		if err := os.WriteFile(root, []byte("not a directory"), 0o600); err != nil {
			t.Fatalf("write spool root file: %v", err)
		}
		if _, err := NewPostgresChunkUploadFactory(store, builder, root); !errors.Is(err, ErrChunkStorage) {
			t.Fatalf("NewPostgresChunkUploadFactory() error = %v, want storage failure", err)
		}
	})
	t.Run("root is too open", func(t *testing.T) {
		store, _, _ := newChunkUploadFactoryFixture(t)
		root := newChunkFactorySpoolRoot(t)
		if err := os.Chmod(root, 0o755); err != nil {
			t.Fatalf("chmod spool root: %v", err)
		}
		if _, err := NewPostgresChunkUploadFactory(store, builder, root); !errors.Is(err, ErrChunkStorage) {
			t.Fatalf("NewPostgresChunkUploadFactory() error = %v, want storage failure", err)
		}
	})
}

// newChunkUploadFactoryFixture builds a stored pending proxy reservation and the
// queued intake that pinned exactly that reservation.
func newChunkUploadFactoryFixture(t *testing.T) (*fakeStore, Reservation, ChunkIntakeRecord) {
	t.Helper()
	store := newFakeStore()
	store.connection = Connection{ID: 12, UserID: 7, Provider: "s3", Status: "active", Settings: `{"direct_upload":true}`}
	parentID := int64(5)
	reservation := Reservation{
		ID:             41,
		UserID:         7,
		ConnectionID:   12,
		Provider:       "s3",
		Transport:      TransportProxy,
		ParentID:       &parentID,
		ParentRef:      "provider-parent",
		Name:           "clip.bin",
		DestinationRef: "bucket/clip.bin",
		SizeBytes:      int64(len(chunkFactoryBody)),
		ContentType:    "application/octet-stream",
		Nonce:          "nonce-41",
		Status:         StatusPending,
		ExpiresAt:      chunkFactoryStart.Add(10 * time.Minute),
		CreatedAt:      chunkFactoryStart,
		UpdatedAt:      chunkFactoryStart,
	}
	store.rows[reservation.ID] = reservation
	snapshot, err := NewChunkIntakeSnapshot(reservation, chunkFactoryToken, chunkFactoryStart)
	if err != nil {
		t.Fatalf("NewChunkIntakeSnapshot() error = %v", err)
	}

	return store, reservation, NewChunkIntakeRecord(snapshot)
}

func newTestChunkUploadFactory(t *testing.T, store Store, builder ChunkStreamTransportBuilder, root string) *PostgresChunkUploadFactory {
	t.Helper()
	factory, err := NewPostgresChunkUploadFactory(store, builder, root)
	if err != nil {
		t.Fatalf("NewPostgresChunkUploadFactory() error = %v", err)
	}
	t.Cleanup(func() {
		if err := factory.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})

	return factory
}

func newChunkFactorySpoolRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "chunk-spool")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatalf("create spool root: %v", err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatalf("make spool root private: %v", err)
	}

	return root
}

type fakeChunkUploadTransportBuilder struct {
	transport StreamTransport
	err       error

	calls        int
	userID       int64
	connectionID int64
}

func (b *fakeChunkUploadTransportBuilder) Stream(_ context.Context, userID, connectionID int64) (StreamTransport, error) {
	b.calls++
	b.userID = userID
	b.connectionID = connectionID
	if b.err != nil {
		return nil, b.err
	}

	return b.transport, nil
}

type recordingChunkUploadTransport struct {
	kind   TransportKind
	writes int
	stats  int
}

func (t *recordingChunkUploadTransport) Kind() TransportKind { return t.kind }

func (t *recordingChunkUploadTransport) Write(context.Context, Reservation, io.Reader) (ObjectMetadata, error) {
	t.writes++

	return ObjectMetadata{}, errors.New("the factory must not call the provider")
}

func (t *recordingChunkUploadTransport) Stat(context.Context, Reservation) (ObjectMetadata, error) {
	t.stats++

	return ObjectMetadata{}, errors.New("the factory must not call the provider")
}

// reflectDeepEqualReservation compares every field the target must preserve. The
// fake store clones pointer fields, so plain == is not appropriate.
func reflectDeepEqualReservation(left, right Reservation) bool {
	return left.ID == right.ID && left.UserID == right.UserID && left.ConnectionID == right.ConnectionID &&
		left.Provider == right.Provider && left.Transport == right.Transport &&
		sameParent(left.ParentID, right.ParentID) && left.ParentRef == right.ParentRef &&
		left.Name == right.Name && left.DestinationRef == right.DestinationRef &&
		left.SizeBytes == right.SizeBytes && left.ContentType == right.ContentType &&
		left.Nonce == right.Nonce && left.Status == right.Status
}
