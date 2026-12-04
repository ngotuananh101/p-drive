// Package cloudstorage defines pDrive's provider file operations.
package cloudstorage

import (
	"context"
	"errors"
	"io"
)

// Ref is an opaque provider identifier, interpreted only within one connection.
// For a parent argument, the empty reference means the connection root.
type Ref string

var (
	ErrUnsupported = errors.New("cloud storage operation unsupported")
	ErrInvalidRef  = errors.New("invalid cloud storage reference")
	ErrConflict    = errors.New("cloud storage destination conflict")
)

// Driver operates on one authenticated connection. Callers own any returned streams.
// Delete is permanent; only the trash purge may invoke it on user content.
type Driver interface {
	Open(ctx context.Context, ref Ref) (io.ReadCloser, error)
	Upload(ctx context.Context, parent Ref, name string, content io.Reader) (Ref, error)
	CreateFolder(ctx context.Context, parent Ref, name string) (Ref, error)
	Rename(ctx context.Context, ref Ref, name string) (Ref, error)
	Move(ctx context.Context, ref Ref, parent Ref, name string) (Ref, error)
	Delete(ctx context.Context, ref Ref) error
}
