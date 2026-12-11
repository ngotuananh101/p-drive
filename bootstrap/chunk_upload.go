package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	laravel "go.laravel.com"
	"go.laravel.com/date"

	"app/handlers/cloudfiles"
	"app/jobs"
	"app/routes"
	"app/services/uploads"
)

const (
	// ChunkUploadEnabledEnv activates the proxy chunk intake, finish routes, and
	// the chunk transfer worker. It is off by default; an unset, empty, false,
	// or invalid value leaves every seam untouched.
	ChunkUploadEnabledEnv = "PDRIVE_CHUNK_UPLOAD_ENABLED"
	// ChunkSpoolRootEnv overrides the private spool root. The default is
	// storage/framework/chunk-spool under the application base path. Deployment
	// creates the root as an app-owned real directory with mode 0700, off the
	// public tree, shared by the web and worker processes; the spool never
	// creates it or its ancestors.
	ChunkSpoolRootEnv = "PDRIVE_CHUNK_SPOOL_ROOT"
	// defaultChunkSpoolRoot is relative to the application base path.
	defaultChunkSpoolRoot = "storage/framework/chunk-spool"
)

// errChunkUploadTransportsUnwired fails activation instead of accepting chunks
// that no worker could transfer. Provider stream transports are wired by the
// same integration that enables the legacy proxy upload routes; Dropbox and
// OneDrive remain a separate decision.
var errChunkUploadTransportsUnwired = errors.New("chunk upload activation requires stream transport wiring")

// chunkUploadTransports is the provider stream transport seam. Production
// supplies it through UseChunkUploadTransports; it mirrors
// routes.UseUploadTransports and stays nil until those adapters are wired.
var chunkUploadTransports uploads.ChunkStreamTransportBuilder

// UseChunkUploadTransports enables the chunk transfer worker. It must be called
// before routes are registered.
func UseChunkUploadTransports(transports uploads.ChunkStreamTransportBuilder) {
	chunkUploadTransports = transports
}

// RegisterChunkUploads wires the default-off proxy chunk activation. It runs
// before routes are registered, so the ingress and finish routes mount only
// when the flag is on. A disabled flag wires nothing at all.
func RegisterChunkUploads(app *laravel.Registrar) error {
	enabled := app.Env().Bool(ChunkUploadEnabledEnv, false)
	if !enabled {
		return nil
	}
	spoolRoot := app.Env().String(ChunkSpoolRootEnv, "")
	if spoolRoot == "" {
		spoolRoot = filepath.Join(app.Config().App.BasePath, defaultChunkSpoolRoot)
	}
	reservations := chunkReservations{
		reservations: uploads.NewService(uploads.NewPostgresStore()),
		store:        uploads.NewPostgresChunkIntakeStore(),
	}

	return registerChunkUploads(enabled, chunkUploadConfig{
		spoolRoot:    spoolRoot,
		transports:   chunkUploadTransports,
		reservations: reservations,
	})
}

// chunkUploadConfig is one activation attempt. Tests supply fakes instead of the
// Postgres-backed production dependencies.
type chunkUploadConfig struct {
	spoolRoot    string
	transports   uploads.ChunkStreamTransportBuilder
	reservations cloudfiles.ChunkReservationResolver
}

// registerChunkUploads wires every seam or none of them. A partial activation
// would mount an ingress whose chunks no worker can transfer.
func registerChunkUploads(enabled bool, cfg chunkUploadConfig) error {
	if !enabled {
		return nil
	}

	return wireChunkUploads(cfg)
}

func wireChunkUploads(cfg chunkUploadConfig) error {
	if cfg.transports == nil {
		return errChunkUploadTransportsUnwired
	}
	if cfg.reservations == nil {
		return errors.New("chunk upload activation requires a reservation resolver")
	}
	spool, err := uploads.NewChunkSpool(cfg.spoolRoot)
	if err != nil {
		return fmt.Errorf("open chunk spool: %w", err)
	}
	factory, err := uploads.NewPostgresChunkUploadFactory(uploads.NewPostgresStore(), cfg.transports, cfg.spoolRoot)
	if err != nil {
		_ = spool.Close()

		return fmt.Errorf("build chunk upload factory: %w", err)
	}
	jobs.DefaultChunkUploadWorker = &jobs.ChunkUploadWorker{
		Queue:   uploads.NewPostgresChunkUploadQueue(),
		Factory: chunkUploadFactory{target: factory},
		Now:     date.Now,
	}
	routes.UseChunkIngress(cloudfiles.NewChunkIngress(spool, cfg.reservations))
	routes.UseChunkFinish(cloudfiles.NewChunkFinish(uploads.NewPostgresChunkIntakeStore(), cfg.reservations))

	return nil
}

// chunkUploadFactory adapts the uploads target to the worker's target. The
// fields are identical; only the package that owns the type differs.
type chunkUploadFactory struct{ target uploads.ChunkUploadFactory }

func (f chunkUploadFactory) Open(ctx context.Context, intake uploads.ChunkIntakeRecord) (jobs.ChunkUploadTarget, error) {
	target, err := f.target.Open(ctx, intake)
	if err != nil {
		return jobs.ChunkUploadTarget{}, err
	}

	return jobs.ChunkUploadTarget{
		Reservation: target.Reservation,
		Transport:   target.Transport,
		Spool:       target.Spool,
	}, nil
}

// chunkReservationState reloads one owned reservation with the connection lock.
type chunkReservationState interface {
	ReservationState(context.Context, int64, int64, int64) (uploads.Reservation, error)
}

// chunkReservations resolves the reservation and its opaque spool token for the
// chunk ingress and finish handler. Production reads the reservation table and
// the pinned intake row; tests inject fakes and never touch a database.
type chunkReservations struct {
	reservations chunkReservationState
	store        uploads.ChunkIntakeStore
}

var _ cloudfiles.ChunkReservationResolver = chunkReservations{}

func (r chunkReservations) ResolveChunk(ctx context.Context, userID, connectionID, reservationID int64) (cloudfiles.ChunkReservation, error) {
	if r.reservations == nil || r.store == nil {
		return cloudfiles.ChunkReservation{}, uploads.ErrReservationNotFound
	}
	reservation, err := r.reservations.ReservationState(ctx, userID, connectionID, reservationID)
	if err != nil {
		return cloudfiles.ChunkReservation{}, err
	}
	record, ok, err := r.store.Load(ctx, userID, connectionID, reservationID)
	if err != nil {
		return cloudfiles.ChunkReservation{}, err
	}
	if !ok {
		return cloudfiles.ChunkReservation{}, uploads.ErrReservationNotFound
	}

	return cloudfiles.ChunkReservation{Reservation: reservation, Token: record.Snapshot.SpoolToken}, nil
}
