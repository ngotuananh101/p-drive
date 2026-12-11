package cloudfiles

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"go.laravel.com/auth"
	"go.laravel.com/date"
	"go.laravel.com/web"

	"app/services/uploads"
)

const (
	// ChunkReadDeadline bounds one raw chunk read. It is an actual connection
	// read deadline, not a detached handler timeout.
	ChunkReadDeadline = 30 * time.Second
	// ChunkSHA256Header carries the lowercase hex SHA-256 of the exact chunk.
	ChunkSHA256Header = "X-Chunk-SHA256"
	// DefaultChunkIngressConcurrency bounds simultaneous raw chunk reads per
	// process until a configured value exists.
	DefaultChunkIngressConcurrency = 2
)

var (
	errChunkMediaType          = errors.New("chunk request must be application/octet-stream")
	errChunkLengthRequired     = errors.New("chunk request must declare its exact Content-Length")
	errChunkTooLarge           = errors.New("chunk request exceeds the maximum chunk size")
	errChunkLengthMismatch     = errors.New("chunk request length does not match the reservation")
	errChunkDigestInvalid      = errors.New("chunk SHA-256 header is invalid")
	errChunkIndexInvalid       = errors.New("chunk index is invalid")
	errChunkReadDeadline       = errors.New("chunk read deadline could not be set")
	errChunkReadTimeout        = errors.New("chunk body read exceeded the deadline")
	errChunkStorageUnavailable = errors.New("chunk storage is unavailable")
)

// ChunkReservation is the owned proxy reservation and its pinned chunk intake
// that authorize one chunk. The resolver scopes the lookup to the authenticated
// user; the ingress also checks the returned owner, connection, reservation,
// transport, intake status, and pinned intake deadline before reading any body.
// The reservation's own expiry is not consulted: a file may take longer than
// that short window, and the intake deadline is what bounds staging.
type ChunkReservation struct {
	uploads.Reservation
	// Token is the opaque private spool token for this upload.
	Token string
	// IntakeExpiresAt is the pinned chunk intake deadline (reservation start
	// plus ChunkIntakeTTL), not the reservation expiry.
	IntakeExpiresAt time.Time
	// IntakeStatus is the durable chunk intake status. Only receiving intake
	// still accepts chunks.
	IntakeStatus uploads.ChunkIntakeStatus
}

// ChunkReservationResolver resolves one chunk reservation for an authenticated
// user. Production wiring reads the existing reservation table; tests inject a
// fake. It must never read the request body.
type ChunkReservationResolver interface {
	ResolveChunk(context.Context, int64, int64, int64) (ChunkReservation, error)
}

// ChunkIngress receives exact chunks for an owned proxy reservation and stages
// them in the private chunk spool. It is a standard handler because the read
// deadline requires the synchronous response writer; the route still runs the
// application's auth, CSRF, and finite pre-auth parsing middleware. The route
// is not mounted until durable reservation wiring exists.
type ChunkIngress struct {
	spool        *uploads.ChunkSpool
	reservations ChunkReservationResolver
	slots        chan struct{}
	now          func(context.Context) time.Time
	readDeadline time.Duration
	// setReadDeadline bridges to the connection synchronously. It returns an
	// error when the writer cannot carry a deadline, and the ingress then fails
	// closed without reading the body.
	setReadDeadline func(http.ResponseWriter, time.Time) error
}

func NewChunkIngress(spool *uploads.ChunkSpool, reservations ChunkReservationResolver) *ChunkIngress {
	return &ChunkIngress{
		spool:           spool,
		reservations:    reservations,
		slots:           make(chan struct{}, DefaultChunkIngressConcurrency),
		now:             date.Now,
		readDeadline:    ChunkReadDeadline,
		setReadDeadline: defaultChunkReadDeadline,
	}
}

func defaultChunkReadDeadline(w http.ResponseWriter, deadline time.Time) error {
	return http.NewResponseController(w).SetReadDeadline(deadline)
}

// ChunkBodyLimit raises the framework's finite body cap to one maximum chunk
// after auth, CSRF, and the media/length guards have run. The pre-auth parser
// therefore keeps its static JSON/multipart limits; this route only admits an
// authenticated octet-stream chunk whose declared length already fits one
// chunk. It never removes a limit.
type ChunkBodyLimit struct{}

var _ web.Middleware = ChunkBodyLimit{}

func (ChunkBodyLimit) Handle(r *web.Request, next web.Next) *web.Response {
	if auth.ID(r) == "" {
		return next(r)
	}
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/octet-stream" || r.ContentLength < 0 || r.ContentLength > uploads.MaxChunkBytes {
		return next(r)
	}
	limits := r.Limits()
	limits.Body = uploads.MaxChunkBytes
	r.SetLimits(limits)

	return next(r)
}

// ServeHTTP validates an owned chunk request before reading its body, acquires
// a bounded read slot, enforces the actual read deadline, and stages the exact
// chunk. It never falls back to a provider write or a whole-file cap.
func (h *ChunkIngress) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.spool == nil || h.reservations == nil || h.slots == nil || h.setReadDeadline == nil || h.now == nil {
		writeChunkResponse(w, chunkFailure(errChunkStorageUnavailable))
		return
	}

	userID, ok := chunkUserID(r)
	if !ok {
		writeChunkResponse(w, safeFailure("unauthenticated", http.StatusUnauthorized))
		return
	}
	connectionID, ok := chunkPathID(r, "connection")
	if !ok {
		writeChunkResponse(w, chunkFailure(uploads.ErrConnectionNotFound))
		return
	}
	reservationID, ok := chunkPathID(r, "upload")
	if !ok {
		writeChunkResponse(w, chunkFailure(uploads.ErrReservationNotFound))
		return
	}
	index, err := chunkIndex(r)
	if err != nil {
		writeChunkResponse(w, chunkFailure(err))
		return
	}
	digest := r.Header.Get(ChunkSHA256Header)
	if !validChunkDigest(digest) {
		writeChunkResponse(w, chunkFailure(errChunkDigestInvalid))
		return
	}
	if err := validateChunkFraming(r); err != nil {
		writeChunkResponse(w, chunkFailure(err))
		return
	}

	deadline := time.Now().Add(h.readDeadline)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()

	reservation, err := h.reservations.ResolveChunk(ctx, userID, connectionID, reservationID)
	if err != nil {
		writeChunkResponse(w, chunkFailure(err))
		return
	}
	if err := h.validateReservation(ctx, reservation, userID, connectionID, reservationID); err != nil {
		writeChunkResponse(w, chunkFailure(err))
		return
	}
	length, err := uploads.ChunkLength(reservation.SizeBytes, index)
	if err != nil {
		writeChunkResponse(w, chunkFailure(errChunkIndexInvalid))
		return
	}
	if r.ContentLength != length {
		writeChunkResponse(w, chunkFailure(errChunkLengthMismatch))
		return
	}

	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		writeChunkResponse(w, safeFailure("too_many_chunks", http.StatusTooManyRequests))
		return
	}

	if err := ctx.Err(); err != nil {
		writeChunkResponse(w, chunkFailure(errChunkReadTimeout))
		return
	}
	if err := h.setReadDeadline(w, deadline); err != nil {
		writeChunkResponse(w, chunkFailure(errChunkReadDeadline))
		return
	}
	defer func() { _ = h.setReadDeadline(w, time.Time{}) }()

	timedOut := &atomic.Bool{}
	body := &chunkDeadlineBody{reader: io.LimitReader(r.Body, length+1), timedOut: timedOut}
	staged, err := h.spool.Stage(ctx, uploads.StageChunkRequest{
		UploadID: reservation.Token, SizeBytes: reservation.SizeBytes,
		Index: index, SHA256: digest, Body: body,
	})
	if err != nil {
		if timedOut.Load() || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
			err = errChunkReadTimeout
		}
		writeChunkResponse(w, chunkFailure(err))
		return
	}

	status := http.StatusCreated
	if staged.AlreadyStaged {
		status = http.StatusOK
	}
	writeChunkResponse(w, web.JSON(chunkStagedView{
		Index: staged.Index, Length: staged.Length, SHA256: staged.SHA256, AlreadyStaged: staged.AlreadyStaged,
	}).WithStatus(status).WithHeader("Cache-Control", "no-store"))
}

func (h *ChunkIngress) validateReservation(ctx context.Context, reservation ChunkReservation, userID, connectionID, reservationID int64) error {
	if reservation.UserID != userID || reservation.ConnectionID != connectionID || reservation.ID != reservationID {
		return uploads.ErrReservationNotFound
	}
	if !uploads.ValidUploadID(reservation.Token) {
		return errChunkStorageUnavailable
	}
	if reservation.Transport != uploads.TransportProxy {
		return uploads.ErrUnsupportedTransport
	}
	// The reservation expiry and its time-based demotion are deliberately not
	// consulted here: the expiry sweep demotes a proxy reservation row while
	// its pinned intake is still receiving. Only a non-time terminal action on
	// the reservation stops chunks, and the intake status covers the intake.
	switch reservation.Status {
	case uploads.StatusCompleted:
		return uploads.ErrReservationCompleted
	case uploads.StatusAborted:
		return uploads.ErrReservationAborted
	}
	if reservation.IntakeStatus != uploads.ChunkIntakeReceiving {
		return uploads.ErrChunkIntakeState
	}
	// A zero deadline fails closed: without a pinned intake anchor the ingress
	// cannot bound staging.
	if reservation.IntakeExpiresAt.IsZero() || !reservation.IntakeExpiresAt.After(h.now(ctx)) {
		return uploads.ErrChunkIntakeExpired
	}

	return nil
}

type chunkStagedView struct {
	Index         int64  `json:"index"`
	Length        int64  `json:"length"`
	SHA256        string `json:"sha256"`
	AlreadyStaged bool   `json:"already_staged"`
}

// chunkDeadlineBody records the net read deadline error, because the spool
// deliberately does not expose the underlying read error.
type chunkDeadlineBody struct {
	reader   io.Reader
	timedOut *atomic.Bool
}

func (b *chunkDeadlineBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	if err == nil {
		return n, nil
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		b.timedOut.Store(true)
	}
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		b.timedOut.Store(true)
	}

	return n, err
}

func validateChunkFraming(r *http.Request) error {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/octet-stream" {
		return errChunkMediaType
	}
	if r.ContentLength < 0 || slices.Contains(r.TransferEncoding, "chunked") {
		return errChunkLengthRequired
	}
	if r.ContentLength > uploads.MaxChunkBytes {
		return errChunkTooLarge
	}

	return nil
}

func chunkUserID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(auth.ID(r.Context()), 10, 64)

	return id, err == nil && id > 0
}

func chunkPathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)

	return id, err == nil && id > 0
}

func chunkIndex(r *http.Request) (int64, error) {
	index, err := strconv.ParseInt(r.PathValue("index"), 10, 64)
	if err != nil || index < 0 {
		return 0, errChunkIndexInvalid
	}

	return index, nil
}

func validChunkDigest(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}

	return true
}

func chunkFailure(err error) *web.Response {
	code, status := chunkFailureCode(err)

	return safeFailure(code, status).WithHeader("Cache-Control", "no-store")
}

func chunkFailureCode(err error) (string, int) {
	var timeout net.Error
	switch {
	case errors.Is(err, errChunkMediaType):
		return "unsupported_media_type", http.StatusUnsupportedMediaType
	case errors.Is(err, errChunkLengthRequired):
		return "length_required", http.StatusLengthRequired
	case errors.Is(err, errChunkTooLarge):
		return "chunk_too_large", http.StatusRequestEntityTooLarge
	case errors.Is(err, errChunkLengthMismatch), errors.Is(err, uploads.ErrChunkLength):
		return "length_mismatch", http.StatusBadRequest
	case errors.Is(err, errChunkDigestInvalid):
		return "digest_invalid", http.StatusBadRequest
	case errors.Is(err, errChunkIndexInvalid), errors.Is(err, uploads.ErrInvalidChunk):
		return "invalid", http.StatusBadRequest
	case errors.Is(err, errChunkReadDeadline):
		return "read_deadline_unavailable", http.StatusServiceUnavailable
	case errors.Is(err, errChunkReadTimeout), errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "read_timeout", http.StatusRequestTimeout
	case errors.Is(err, uploads.ErrChunkConflict):
		return "conflict", http.StatusConflict
	case errors.Is(err, uploads.ErrChunkStorageFull):
		return "storage_exhausted", http.StatusInsufficientStorage
	case errors.Is(err, uploads.ErrChunkStorage), errors.Is(err, errChunkStorageUnavailable):
		return "storage_unavailable", http.StatusServiceUnavailable
	case errors.Is(err, uploads.ErrChunkDigest):
		return "digest_mismatch", http.StatusUnprocessableEntity
	case errors.Is(err, uploads.ErrChunkBody):
		return "body_read_failed", http.StatusBadRequest
	case errors.Is(err, uploads.ErrConnectionNotFound), errors.Is(err, uploads.ErrReservationNotFound):
		return "not_found", http.StatusNotFound
	case errors.Is(err, uploads.ErrConnectionInactive):
		return "inactive", http.StatusConflict
	case errors.Is(err, uploads.ErrUnsupportedTransport):
		return "unsupported_transport", http.StatusUnprocessableEntity
	case errors.Is(err, uploads.ErrReservationExpired), errors.Is(err, uploads.ErrChunkIntakeExpired):
		return "expired", http.StatusGone
	case errors.Is(err, uploads.ErrChunkIntakeState):
		return "state_conflict", http.StatusConflict
	case errors.Is(err, uploads.ErrReservationCompleted):
		return "completed", http.StatusConflict
	case errors.Is(err, uploads.ErrReservationAborted):
		return "aborted", http.StatusConflict
	case errors.Is(err, uploads.ErrInvalidReservation):
		return "invalid", http.StatusUnprocessableEntity
	case errors.Is(err, context.Canceled):
		return "cancelled", http.StatusBadRequest
	default:
		return "chunk_ingest_failed", http.StatusInternalServerError
	}
}

func writeChunkResponse(w http.ResponseWriter, response *web.Response) {
	if response == nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	for key, values := range response.Header {
		w.Header()[key] = values
	}
	status := response.Status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(response.Body)
}
