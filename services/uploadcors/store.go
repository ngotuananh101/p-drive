package uploadcors

import (
	"context"
	"errors"

	"app/services/cloudstorage"
)

// Bucket is the provider seam: only bucket CORS reads, writes, and identity are
// available, so this slice cannot change an ACL, policy, or object.
type Bucket interface {
	Identity() string
	GetBucketCORS(context.Context) (cloudstorage.BucketCORS, error)
	PutBucketCORS(context.Context, cloudstorage.BucketCORS) error
}

// Connection is the owned S3 destination resolved for one request.
type Connection struct {
	Provider string
	Status   string
	Client   Bucket
}

// Store resolves owned connections. WithConnectionLock mirrors the existing
// cloud_connections row lock used by every other connection mutation.
type Store interface {
	ResolveOwned(ctx context.Context, userID, connectionID int64) (Connection, error)
	WithConnectionLock(ctx context.Context, userID, connectionID int64, fn func(context.Context, Connection) error) error
}

var (
	ErrConnectionNotFound      = errors.New("cloud connection not found")
	ErrConnectionInactive      = errors.New("cloud connection is not active")
	ErrConnectionUnavailable   = errors.New("cloud credentials are unavailable")
	ErrUnsupportedProvider     = errors.New("cloud provider does not support bucket CORS")
	ErrOriginUntrusted         = errors.New("configured app origin is not a trusted HTTPS origin")
	ErrConfirmationUnavailable = errors.New("CORS confirmation is unavailable")
	ErrConfirmationInvalid     = errors.New("CORS confirmation is invalid")
	ErrConfirmationExpired     = errors.New("CORS confirmation has expired")
	ErrStale                   = errors.New("bucket CORS configuration has changed")
	ErrWildcardOrigin          = errors.New("bucket CORS configuration allows a wildcard origin")
	ErrRuleLimit               = errors.New("bucket CORS configuration is at the maximum rule count")
	ErrReadbackMismatch        = errors.New("bucket CORS readback does not match the applied configuration")
	ErrReadbackFailed          = errors.New("bucket CORS readback failed after the configuration was applied")
)
