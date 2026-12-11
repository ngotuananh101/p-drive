package bootstrap

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/routing"

	"app/handlers/cloudfiles"
	"app/jobs"
	"app/routes"
	"app/services/uploads"
)

const chunkRouteStore = "clouds.items.uploads.chunks.store"
const chunkRouteFinish = "clouds.items.uploads.chunks.finish"
const chunkRouteStatus = "clouds.items.uploads.chunks.status"
const chunkTestAppKey = "0123456789abcdef0123456789abcdef"

func TestChunkUploadsStayOffByDefault(t *testing.T) {
	resetChunkUploadSeams(t)
	cfg := chunkUploadConfig{
		spoolRoot:    newChunkUploadSpoolRoot(t),
		transports:   fakeChunkUploadTransports{},
		reservations: fakeChunkReservations{},
		appKey:       chunkTestAppKey,
	}
	if err := registerChunkUploads(false, cfg); err != nil {
		t.Fatalf("registerChunkUploads(false) = %v, want nil", err)
	}
	assertChunkUploadSeamsOff(t)
}

func TestChunkUploadWiringFailsClosedWithoutBuildableTransports(t *testing.T) {
	resetChunkUploadSeams(t)
	cfg := chunkUploadConfig{
		spoolRoot:    newChunkUploadSpoolRoot(t),
		reservations: fakeChunkReservations{},
	}
	if err := registerChunkUploads(true, cfg); !errors.Is(err, errChunkUploadCredentialCipher) {
		t.Fatalf("registerChunkUploads(true) = %v, want the credential cipher error", err)
	}
	assertChunkUploadSeamsOff(t)
}

func TestChunkUploadWiringRejectsInvalidAppKey(t *testing.T) {
	resetChunkUploadSeams(t)
	cfg := chunkUploadConfig{
		spoolRoot:    newChunkUploadSpoolRoot(t),
		reservations: fakeChunkReservations{},
		appKey:       "short",
	}
	if err := registerChunkUploads(true, cfg); err == nil {
		t.Fatal("registerChunkUploads(true) = nil, want the app key rejected")
	}
	assertChunkUploadSeamsOff(t)
}

// Flag-on must build the provider transport builder itself and mount every
// chunk route, so a connection with unreadable credentials fails per transfer
// instead of silently accepting uploads no worker can move.
func TestChunkUploadWiringBuildsTransportsWhenEnabled(t *testing.T) {
	resetChunkUploadSeams(t)
	cfg := chunkUploadConfig{
		spoolRoot:    newChunkUploadSpoolRoot(t),
		reservations: fakeChunkReservations{},
		appKey:       chunkTestAppKey,
	}
	if err := registerChunkUploads(true, cfg); err != nil {
		t.Fatalf("registerChunkUploads(true) = %v, want nil", err)
	}
	if _, ok := chunkUploadTransports.(*uploads.ChunkTransportBuilder); !ok {
		t.Fatalf("transport seam = %T, want the provider transport builder", chunkUploadTransports)
	}
	if worker := jobs.DefaultChunkUploadWorker; worker == nil || worker.Factory == nil {
		t.Fatalf("worker = %+v, want the chunk factory wired", worker)
	}
	mounted := chunkRouteNames(t)
	for _, name := range []string{chunkRouteStore, chunkRouteFinish, chunkRouteStatus} {
		if !mounted[name] {
			t.Fatalf("chunk route %q is not mounted after activation: %v", name, mounted)
		}
	}
}

func TestNewChunkUploadTransportsBuildsFromAppKey(t *testing.T) {
	transports, err := newChunkUploadTransports(chunkTestAppKey)
	if err != nil {
		t.Fatalf("newChunkUploadTransports() = %v, want a builder", err)
	}
	if transports == nil {
		t.Fatal("newChunkUploadTransports() = nil, want a builder")
	}
	if _, err := newChunkUploadTransports(""); !errors.Is(err, errChunkUploadCredentialCipher) {
		t.Fatalf("newChunkUploadTransports(\"\") = %v, want the missing key error", err)
	}
	if _, err := newChunkUploadTransports("short"); err == nil {
		t.Fatal("newChunkUploadTransports(\"short\") = nil, want the invalid key rejected")
	}
}

func TestChunkUploadWiringMountsEverySeamWhenEnabled(t *testing.T) {
	resetChunkUploadSeams(t)
	cfg := chunkUploadConfig{
		spoolRoot:    newChunkUploadSpoolRoot(t),
		transports:   fakeChunkUploadTransports{},
		reservations: fakeChunkReservations{},
	}
	if err := registerChunkUploads(true, cfg); err != nil {
		t.Fatalf("registerChunkUploads(true) = %v, want nil", err)
	}
	worker := jobs.DefaultChunkUploadWorker
	if worker == nil || worker.Queue == nil || worker.Factory == nil || worker.Now == nil {
		t.Fatalf("worker = %+v, want queue, factory, and clock wired", worker)
	}
	if _, ok := worker.Queue.(uploads.PostgresChunkUploadQueue); !ok {
		t.Fatalf("worker queue = %T, want the postgres chunk queue", worker.Queue)
	}
	if _, ok := worker.Factory.(chunkUploadFactory); !ok {
		t.Fatalf("worker factory = %T, want the uploads target adapter", worker.Factory)
	}

	mounted := chunkRouteNames(t)
	for _, name := range []string{chunkRouteStore, chunkRouteFinish, chunkRouteStatus} {
		if !mounted[name] {
			t.Fatalf("chunk route %q is not mounted after activation: %v", name, mounted)
		}
	}
}

func TestChunkReservationsResolvePinnedToken(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef"
	deadline := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	reservation := uploads.Reservation{ID: 7, UserID: 42, ConnectionID: 3, Transport: uploads.TransportProxy}
	store := fakeChunkIntakeStore{
		record: uploads.ChunkIntakeRecord{
			ChunkIntake: uploads.ChunkIntake{
				Snapshot: uploads.ChunkIntakeSnapshot{SpoolToken: token, ExpiresAt: deadline},
				Status:   uploads.ChunkIntakeReceiving,
			},
		},
		found: true,
	}
	reader := chunkReservations{reservations: fakeChunkReservationState{reservation: reservation}, store: store}

	got, err := reader.ResolveChunk(context.Background(), 42, 3, 7)
	if err != nil {
		t.Fatalf("ResolveChunk = %v, want nil", err)
	}
	if got.ID != 7 || got.Token != token {
		t.Fatalf("ResolveChunk = %+v, want reservation 7 with the pinned token", got)
	}
	if !got.IntakeExpiresAt.Equal(deadline) {
		t.Fatalf("intake deadline = %v, want the pinned %v", got.IntakeExpiresAt, deadline)
	}
	if got.IntakeStatus != uploads.ChunkIntakeReceiving {
		t.Fatalf("intake status = %q, want receiving", got.IntakeStatus)
	}
}

func TestChunkReservationsReportMissingIntake(t *testing.T) {
	reservation := uploads.Reservation{ID: 7, UserID: 42, ConnectionID: 3}
	reader := chunkReservations{
		reservations: fakeChunkReservationState{reservation: reservation},
		store:        fakeChunkIntakeStore{},
	}
	if _, err := reader.ResolveChunk(context.Background(), 42, 3, 7); !errors.Is(err, uploads.ErrReservationNotFound) {
		t.Fatalf("ResolveChunk = %v, want not found for a reservation without an intake", err)
	}
}

func TestChunkReservationsRefuseUnwiredDependencies(t *testing.T) {
	if _, err := (chunkReservations{}).ResolveChunk(context.Background(), 42, 3, 7); !errors.Is(err, uploads.ErrReservationNotFound) {
		t.Fatalf("ResolveChunk = %v, want not found without dependencies", err)
	}
}

func assertChunkUploadSeamsOff(t *testing.T) {
	t.Helper()

	if jobs.DefaultChunkUploadWorker != nil {
		t.Fatalf("worker = %+v, want nil while activation is off", jobs.DefaultChunkUploadWorker)
	}
	if chunkUploadTransports != nil {
		t.Fatalf("transport seam = %T, want nil while activation is off", chunkUploadTransports)
	}
	if mounted := chunkRouteNames(t); len(mounted) != 0 {
		t.Fatalf("chunk routes mounted while activation is off: %v", mounted)
	}
}

func chunkRouteNames(t *testing.T) map[string]bool {
	t.Helper()

	router := routing.New()
	routes.Web(router, config.Default())
	mounted := map[string]bool{}
	for _, route := range router.Routes() {
		switch route.Name {
		case chunkRouteStore, chunkRouteFinish, chunkRouteStatus:
			mounted[route.Name] = true
		}
	}

	return mounted
}

func resetChunkUploadSeams(t *testing.T) {
	t.Helper()

	routes.UseChunkIngress(nil)
	routes.UseChunkFinish(nil)
	UseChunkUploadTransports(nil)
	jobs.DefaultChunkUploadWorker = nil

	t.Cleanup(func() {
		routes.UseChunkIngress(nil)
		routes.UseChunkFinish(nil)
		UseChunkUploadTransports(nil)
		jobs.DefaultChunkUploadWorker = nil
	})
}

func newChunkUploadSpoolRoot(t *testing.T) string {
	t.Helper()

	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatalf("chmod spool root: %v", err)
	}

	return root
}

type fakeChunkUploadTransports struct{}

func (fakeChunkUploadTransports) Stream(context.Context, int64, int64) (uploads.StreamTransport, error) {
	return nil, errors.New("not used by wiring")
}

type fakeChunkReservations struct{}

func (fakeChunkReservations) ResolveChunk(context.Context, int64, int64, int64) (cloudfiles.ChunkReservation, error) {
	return cloudfiles.ChunkReservation{}, errors.New("not used by wiring")
}

type fakeChunkReservationState struct {
	reservation uploads.Reservation
	err         error
}

func (f fakeChunkReservationState) ReservationState(context.Context, int64, int64, int64) (uploads.Reservation, error) {
	return f.reservation, f.err
}

type fakeChunkIntakeStore struct {
	record uploads.ChunkIntakeRecord
	found  bool
	err    error
}

func (f fakeChunkIntakeStore) Load(context.Context, int64, int64, int64) (uploads.ChunkIntakeRecord, bool, error) {
	return f.record, f.found, f.err
}

func (fakeChunkIntakeStore) Save(_ context.Context, record uploads.ChunkIntakeRecord) (uploads.ChunkIntakeRecord, error) {
	return record, nil
}

var (
	_ cloudfiles.ChunkReservationResolver = fakeChunkReservations{}
	_ uploads.ChunkIntakeStore            = fakeChunkIntakeStore{}
)
