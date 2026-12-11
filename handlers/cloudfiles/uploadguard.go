package cloudfiles

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"slices"
	"strconv"

	"go.laravel.com/auth"
	"go.laravel.com/web"

	"app/services/cloudstorage"
)

// DefaultRawUploadConcurrency bounds simultaneous raw uploads per process until
// a configured value and a transport implementation exist.
const DefaultRawUploadConcurrency = 2

var (
	// ErrRawUploadNotFound reports an unknown or foreign connection.
	ErrRawUploadNotFound = errors.New("raw upload connection not found")
	// ErrRawUploadInactive reports a connection that cannot accept writes.
	ErrRawUploadInactive = errors.New("raw upload connection is not active")
)

// RawUploadDestination is the connection state the guard needs before reading
// a raw upload body. The transport slice will extend this with provider
// credentials without changing the guard.
type RawUploadDestination struct {
	Provider string
	Settings string
}

// RawUploadResolver resolves an owned connection before any raw body is read.
type RawUploadResolver func(context.Context, int64, int64) (RawUploadDestination, error)

// RawUploadGuard validates an authenticated octet-stream request without
// reading its body. It is not registered on a live route in this slice.
type RawUploadGuard struct {
	Resolve RawUploadResolver
	slots   chan struct{}
}

var _ web.Middleware = RawUploadGuard{}

// NewRawUploadGuard returns a guard that admits at most maxConcurrent uploads
// at once. A non-positive value uses DefaultRawUploadConcurrency.
func NewRawUploadGuard(resolve RawUploadResolver, maxConcurrent int) RawUploadGuard {
	if maxConcurrent <= 0 {
		maxConcurrent = DefaultRawUploadConcurrency
	}

	return RawUploadGuard{Resolve: resolve, slots: make(chan struct{}, maxConcurrent)}
}

// Handle enforces the raw-upload request contract after authentication and
// before the handler reads the body.
func (g RawUploadGuard) Handle(r *web.Request, next web.Next) *web.Response {
	userID, ok := rawUploadUserID(r)
	if !ok {
		return web.Abort(http.StatusUnauthorized)
	}
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/octet-stream" {
		return web.Abortf(http.StatusUnsupportedMediaType, "Uploads must be sent as application/octet-stream.")
	}
	if r.ContentLength < 0 || slices.Contains(r.TransferEncoding, "chunked") {
		return web.Abortf(http.StatusLengthRequired, "The upload must declare its exact Content-Length.")
	}
	connectionID, err := r.PathInt("connection")
	if err != nil || connectionID <= 0 {
		return web.Abort(http.StatusNotFound)
	}
	if g.slots == nil {
		return web.Fail(errors.New("raw upload guard: construct with NewRawUploadGuard"))
	}
	select {
	case g.slots <- struct{}{}:
		defer func() { <-g.slots }()
	default:
		return web.Abortf(http.StatusTooManyRequests, "Too many uploads in progress.")
	}
	if g.Resolve == nil {
		return web.Fail(errors.New("raw upload guard: no connection resolver"))
	}
	destination, err := g.Resolve(r, userID, connectionID)
	switch {
	case errors.Is(err, ErrRawUploadNotFound):
		return web.Abort(http.StatusNotFound)
	case errors.Is(err, ErrRawUploadInactive):
		return web.Abort(http.StatusConflict)
	case err != nil:
		return web.Fail(err)
	}
	// Raise only the non-multipart cap, and only after auth and media-type
	// validation, so CSRF's pre-auth parse of JSON/multipart keeps the static
	// 2 MiB/16 MiB limits.
	limits := r.Limits()
	if destination.Provider == "s3" {
		// The S3-compatible transport has a real object ceiling, so reject an
		// oversized declared length before reading the body. A stored legacy
		// max_upload_bytes value is inert data and never caps a request.
		if r.ContentLength > cloudstorage.MaxUploadObjectBytes {
			return web.Abortf(http.StatusRequestEntityTooLarge, "The file is larger than the S3 object limit.")
		}
		limits.Body = cloudstorage.MaxUploadObjectBytes
	} else {
		// Other providers are bounded by their own adapter and transport limits,
		// not by a shared pDrive total-size cap. Admit the declared length and let
		// the transport validate the reserved size as it reads the stream.
		limits.Body = r.ContentLength
	}
	r.SetLimits(limits)

	return next(r)
}

func rawUploadUserID(r *web.Request) (int64, bool) {
	id, err := strconv.ParseInt(auth.ID(r), 10, 64)

	return id, err == nil && id > 0
}
