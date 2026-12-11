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
	"app/services/cloudstorage"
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

// errChunkUploadCredentialCipher fails activation instead of accepting chunks
// that no worker could transfer. Stored connection credentials are sealed with a
// key derived from APP_KEY, so without it no provider transport can be built;
// the provider write path remains a separate decision for Dropbox and OneDrive.
var errChunkUploadCredentialCipher = errors.New("chunk upload activation requires APP_KEY to open stored connection credentials")

// chunkUploadTransports is the provider stream transport seam. Production
// builds it from the app key through newChunkUploadTransports, or an integration
// supplies it directly through UseChunkUploadTransports; it stays nil while
// activation is off.
var chunkUploadTransports uploads.ChunkStreamTransportBuilder

// UseChunkUploadTransports enables the chunk transfer worker. It must be called
// before routes are registered.
func UseChunkUploadTransports(transports uploads.ChunkStreamTransportBuilder) {
	chunkUploadTransports = transports
}

// newChunkUploadTransports builds the production provider transport seam from
// the same cloud credential cipher the legacy proxy path uses: the existing S3
// and Google Drive stream adapters, opened with the stored credential payload of
// the owned connection on each transfer. Anything else stays a definitive
// unsupported-provider error, never a silent fallback.
func newChunkUploadTransports(appKey string) (uploads.ChunkStreamTransportBuilder, error) {
	if appKey == "" {
		return nil, errChunkUploadCredentialCipher
	}
	cipher, err := cloudstorage.NewCredentialCipher(appKey)
	if err != nil {
		return nil, fmt.Errorf("chunk upload credential cipher: %w", err)
	}
	builder, err := uploads.NewChunkTransportBuilder(cipher, uploads.NewPostgresChunkConnectionReader())
	if err != nil {
		return nil, fmt.Errorf("build chunk upload transports: %w", err)
	}

	return builder, nil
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
		appKey:       app.Config().App.Key,
	})
}

// chunkUploadConfig is one activation attempt. Tests supply fakes instead of the
// Postgres-backed production dependencies.
type chunkUploadConfig struct {
	spoolRoot    string
	transports   uploads.ChunkStreamTransportBuilder
	reservations cloudfiles.ChunkReservationResolver
	// appKey builds the provider transport seam when no integration supplied
	// transports directly. An empty key fails activation closed.
	appKey string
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
	transports := cfg.transports
	if transports == nil {
		built, err := newChunkUploadTransports(cfg.appKey)
		if err != nil {
			return err
		}
		transports = built
	}
	if cfg.reservations == nil {
		return errors.New("chunk upload activation requires a reservation resolver")
	}
	spool, err := uploads.NewChunkSpool(cfg.spoolRoot)
	if err != nil {
		return fmt.Errorf("open chunk spool: %w", err)
	}
	factory, err := uploads.NewPostgresChunkUploadFactory(uploads.NewPostgresStore(), transports, cfg.spoolRoot)
	if err != nil {
		_ = spool.Close()

		return fmt.Errorf("build chunk upload factory: %w", err)
	}
	jobs.DefaultChunkUploadWorker = &jobs.ChunkUploadWorker{
		Queue:   uploads.NewPostgresChunkUploadQueue(),
		Factory: chunkUploadFactory{target: factory},
		Now:     date.Now,
	}
	ingress := cloudfiles.NewChunkIngress(spool, cfg.reservations)
	ingress.UseChunkIntake(uploads.NewPostgresChunkIntakeStore())
	routes.UseChunkIngress(ingress)
	routes.UseChunkFinish(cloudfiles.NewChunkFinish(uploads.NewPostgresChunkIntakeStore(), cfg.reservations))
	UseChunkUploadTransports(transports)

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

	return cloudfiles.ChunkReservation{
		Reservation:     reservation,
		Token:           record.Snapshot.SpoolToken,
		IntakeExpiresAt: record.Snapshot.ExpiresAt,
		IntakeStatus:    record.Status,
	}, nil
}
