package cloudfiles

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.laravel.com/date"
	"go.laravel.com/web"

	"app/models"
	"app/services/uploads"
)

// UploadPolicy is the connection snapshot needed before a new upload or a new
// capability is authorized. It never contains credential material.
type UploadPolicy struct {
	Provider     string
	Status       string
	DirectUpload bool
}

// UploadReader reads the owned connection policy, the pinned parent reference,
// and an indexed item. Production uses the database; orchestration tests use a
// fake and never touch a database.
type UploadReader interface {
	UploadPolicy(context.Context, int64, int64) (UploadPolicy, error)
	ParentRef(context.Context, int64, int64) (string, error)
	UploadedItem(context.Context, int64, int64, int64) (item, error)
}

// UploadService is the durable state API the handlers orchestrate. Provider I/O
// always happens between these calls, never inside a state transaction.
type UploadService interface {
	Reserve(context.Context, uploads.ReserveCommand) (uploads.Reservation, error)
	ReservationState(context.Context, int64, int64, int64) (uploads.Reservation, error)
	BeginMultipartSession(context.Context, uploads.BeginMultipartSessionCommand) (uploads.MultipartSessionClaim, error)
	AttachMultipartSession(context.Context, uploads.AttachSessionCommand) (uploads.Reservation, error)
	BeginCompletion(context.Context, uploads.BeginCompletionCommand) (uploads.Reservation, error)
	Finalize(context.Context, uploads.FinalizeCommand) (uploads.FinalizeResult, error)
	Abort(context.Context, uploads.AbortCommand) error
}

// UploadTransportProvider supplies concrete provider transports for one owned
// connection. Production wiring is an integration step: until a provider is
// registered, the upload routes are not registered at all.
type UploadTransportProvider interface {
	Multipart(context.Context, int64, int64) (uploads.MultipartTransport, error)
	Stream(context.Context, int64, int64) (uploads.StreamTransport, error)
}

// UploadHandlers owns the HTTP orchestration for direct and proxy uploads.
type UploadHandlers struct {
	service    UploadService
	reader     UploadReader
	transports UploadTransportProvider
	now        func(context.Context) time.Time
	index      uploads.IndexFunc
	// intake is the durable chunk intake seam. It is nil on the legacy proxy
	// path, where reserve only returns the reservation.
	intake uploads.ChunkIntakeStore
}

var (
	errDirectUploadDisabled       = errors.New("direct upload is disabled")
	errUploadTransportUnavailable = errors.New("upload transport is unavailable")
	errContentLengthMismatch      = errors.New("declared upload length does not match the reservation")
	errUploadPartInvalid          = errors.New("upload part is invalid")
)

func NewUploadHandlers(service UploadService, reader UploadReader, transports UploadTransportProvider) *UploadHandlers {
	return &UploadHandlers{service: service, reader: reader, transports: transports, now: date.Now, index: indexUploadedItem}
}

// UseChunkIntake enables the durable chunk intake for proxy reservations. It
// must be called before the routes are registered; a nil store leaves reserve
// reservation-only, which is the legacy proxy behavior.
func (h *UploadHandlers) UseChunkIntake(store uploads.ChunkIntakeStore) {
	h.intake = store
}

type uploadReserveInput struct {
	Name           string `json:"name"`
	ParentID       *int64 `json:"parent_id"`
	SizeBytes      *int64 `json:"size_bytes"`
	ContentType    string `json:"content_type"`
	IdempotencyKey string `json:"idempotency_key"`
}

type uploadPartInput struct {
	PartNumber int `json:"part_number"`
}

type uploadFinalizeInput struct {
	Parts []uploadFinalizePartInput `json:"parts"`
}

type uploadFinalizePartInput struct {
	PartNumber int    `json:"part_number"`
	ETag       string `json:"etag"`
}

type uploadReservationView struct {
	ID                 int64  `json:"id"`
	Transport          string `json:"transport"`
	Status             string `json:"status"`
	Name               string `json:"name"`
	ParentID           *int64 `json:"parent_id"`
	SizeBytes          int64  `json:"size_bytes"`
	ContentType        string `json:"content_type"`
	ExpiresAt          string `json:"expires_at"`
	CompletionDeadline string `json:"completion_deadline"`
	PartSize           int64  `json:"part_size,omitempty"`
	PartCount          int    `json:"part_count,omitempty"`
}

type uploadPartView struct {
	PartNumber int               `json:"part_number"`
	URL        string            `json:"url"`
	Headers    map[string]string `json:"headers"`
	ExpiresAt  string            `json:"expires_at"`
}

type uploadCompletionView struct {
	Status           string                `json:"status"`
	AlreadyCompleted bool                  `json:"already_completed"`
	Item             item                  `json:"item"`
	Upload           uploadReservationView `json:"upload"`
}

func (h *UploadHandlers) Reserve(r *web.Request) *web.Response {
	connectionID, ok := uploadConnectionID(r)
	if !ok {
		return uploadFailure(errConnectionNotFound)
	}
	if !r.IsJSON() {
		return uploadFailure(uploadUnsupportedMediaError{})
	}
	input, err := r.JSON[uploadReserveInput]()
	if err != nil {
		return safeFailure("invalid_request", http.StatusBadRequest).WithHeader("Cache-Control", "no-store")
	}
	if input.ParentID != nil && *input.ParentID <= 0 {
		return uploadFailure(uploads.ErrInvalidReservation)
	}
	if input.SizeBytes == nil {
		return uploadFailure(uploads.ErrInvalidReservation)
	}
	sizeBytes := *input.SizeBytes
	userID := models.CurrentUser(r).ID
	policy, err := h.activePolicy(r, userID, connectionID)
	if err != nil {
		return uploadFailure(err)
	}
	if sizeBytes < 0 {
		return uploadFailure(uploads.ErrInvalidReservation)
	}
	// Multipart needs at least one positive part. Zero-byte files therefore use
	// the raw proxy reservation even when direct upload is enabled.
	transport := uploads.TransportProxy
	if policy.Provider == "s3" && policy.DirectUpload && sizeBytes > 0 {
		transport = uploads.TransportMultipart
	}
	// Chunk mode registers reserve without provider transports: a proxy
	// reservation never needs one because the worker transfers the staged
	// chunks later, but a direct reservation would have nowhere to go. Refuse it
	// here instead of creating a reservation whose parts route cannot exist.
	if transport == uploads.TransportMultipart && h.transports == nil {
		return uploadFailure(errUploadTransportUnavailable)
	}
	reservation, err := h.service.Reserve(r, uploads.ReserveCommand{
		UserID: userID, ConnectionID: connectionID, Transport: transport,
		ParentID: input.ParentID, Name: input.Name, SizeBytes: sizeBytes,
		ContentType: input.ContentType, IdempotencyKey: input.IdempotencyKey,
	})
	if err != nil {
		return uploadFailure(err)
	}
	// The intake row is what makes the chunk flow startable: without it the
	// ingress and finish routes report the reservation as not found. Start it
	// before answering so a 201 always means every chunk route can find it.
	intake, err := h.startChunkIntake(r, reservation)
	if err != nil {
		return uploadFailure(err)
	}
	view := uploadReservationViewOf(reservation)
	// The browser bounds chunking by the deadline it is given, so a proxy upload
	// must advertise the intake window rather than the reservation's short URL
	// lifetime; otherwise a large file stops at the reservation expiry even
	// though the server would still accept every chunk.
	if !intake.Snapshot.ExpiresAt.IsZero() {
		// Chunk finish grants no grace past the intake deadline, so the view must
		// not advertise one: the browser treats completion_deadline as the last
		// instant a completion may be attempted.
		view.ExpiresAt = uploadTime(intake.Snapshot.ExpiresAt)
		view.CompletionDeadline = uploadTime(intake.Snapshot.ExpiresAt)
	}
	return uploadResponse(map[string]any{"upload": view}).WithStatus(http.StatusCreated)
}

// startChunkIntake creates or replays the durable chunk intake for one proxy
// reservation. A replay returns the existing record, so a repeated reserve never
// creates a second intake. The store's unique reservation key makes a concurrent
// create lose its compare-and-set; that loser reloads the winner's record.
func (h *UploadHandlers) startChunkIntake(ctx context.Context, reservation uploads.Reservation) (uploads.ChunkIntakeRecord, error) {
	if h.intake == nil || reservation.Transport != uploads.TransportProxy {
		return uploads.ChunkIntakeRecord{}, nil
	}
	for range 2 {
		existing, found, err := h.intake.Load(ctx, reservation.UserID, reservation.ConnectionID, reservation.ID)
		if err != nil {
			return uploads.ChunkIntakeRecord{}, err
		}
		if found {
			return existing, nil
		}
		token, err := uploads.NewUploadID()
		if err != nil {
			return uploads.ChunkIntakeRecord{}, err
		}
		snapshot, err := uploads.NewChunkIntakeSnapshot(reservation, token, reservation.CreatedAt)
		if err != nil {
			return uploads.ChunkIntakeRecord{}, err
		}
		stored, err := h.intake.Save(ctx, uploads.NewChunkIntakeRecord(snapshot))
		if errors.Is(err, uploads.ErrChunkIntakeRevision) {
			continue
		}
		if err != nil {
			return uploads.ChunkIntakeRecord{}, err
		}

		return stored, nil
	}

	return uploads.ChunkIntakeRecord{}, uploads.ErrChunkIntakeRevision
}

func (h *UploadHandlers) SignPart(r *web.Request) *web.Response {
	connectionID, ok := uploadConnectionID(r)
	if !ok {
		return uploadFailure(errConnectionNotFound)
	}
	reservationID, ok := uploadReservationID(r)
	if !ok {
		return uploadFailure(uploads.ErrReservationNotFound)
	}
	if !r.IsJSON() {
		return uploadFailure(uploadUnsupportedMediaError{})
	}
	input, err := r.JSON[uploadPartInput]()
	if err != nil || input.PartNumber <= 0 {
		return uploadFailure(errUploadPartInvalid)
	}
	userID := models.CurrentUser(r).ID
	reservation, err := h.service.ReservationState(r, userID, connectionID, reservationID)
	if err != nil {
		return uploadFailure(err)
	}
	if reservation.Transport != uploads.TransportMultipart {
		return uploadFailure(uploads.ErrUnsupportedTransport)
	}
	if input.PartNumber > reservation.Plan().PartCount {
		return uploadFailure(errUploadPartInvalid)
	}
	if err := h.requireMultipartCapability(r, userID, connectionID, reservation); err != nil {
		return uploadFailure(err)
	}
	transport, err := h.transports.Multipart(r, userID, connectionID)
	if err != nil || transport == nil {
		return uploadFailure(errUploadTransportUnavailable)
	}
	if reservation.ProviderUploadID == "" {
		claim, outcome := h.service.BeginMultipartSession(r, uploads.BeginMultipartSessionCommand{
			UserID: userID, ConnectionID: connectionID, ReservationID: reservationID,
		})
		switch {
		case outcome == nil:
			session, beginErr := transport.Begin(r, claim.Reservation)
			if beginErr != nil {
				return uploadFailure(beginErr)
			}
			if session.ID == "" {
				return uploadFailure(uploads.ErrAmbiguousOutcome)
			}
			attached, attachErr := h.service.AttachMultipartSession(r, uploads.AttachSessionCommand{
				UserID: userID, ConnectionID: connectionID, ReservationID: reservationID,
				SessionID: session.ID, InitiatedAt: claim.InitiatedAt,
			})
			if attachErr != nil {
				return uploadFailure(attachErr)
			}
			if attached.ProviderUploadID == "" {
				return uploadFailure(uploads.ErrSessionMissing)
			}
			reservation = attached
		case errors.Is(outcome, uploads.ErrInitiationAttempted), errors.Is(outcome, uploads.ErrSessionConflict):
			reservation = claim.Reservation
			if reservation.ProviderUploadID == "" {
				return uploadFailure(uploads.ErrInitiationAttempted)
			}
		default:
			return uploadFailure(outcome)
		}
	}
	if err := h.requireMultipartCapability(r, userID, connectionID, reservation); err != nil {
		return uploadFailure(err)
	}
	signed, err := transport.SignPart(r, reservation, uploads.MultipartSession{ID: reservation.ProviderUploadID}, input.PartNumber)
	if err != nil {
		return uploadFailure(err)
	}
	if signed.URL == "" || signed.Number != input.PartNumber || signed.ExpiresAt.IsZero() {
		return uploadFailure(uploads.ErrAmbiguousOutcome)
	}
	expiresAt := signed.ExpiresAt
	if expiresAt.After(reservation.ExpiresAt) || expiresAt.After(h.now(r).Add(uploads.MaxPartURLLifetime)) {
		return uploadFailure(uploads.ErrAmbiguousOutcome)
	}
	headers := signed.Headers
	if headers == nil {
		headers = map[string]string{}
	}
	return uploadResponse(map[string]any{"part": uploadPartView{
		PartNumber: signed.Number, URL: signed.URL, Headers: headers, ExpiresAt: uploadTime(expiresAt),
	}})
}

func (h *UploadHandlers) Finalize(r *web.Request) *web.Response {
	connectionID, ok := uploadConnectionID(r)
	if !ok {
		return uploadFailure(errConnectionNotFound)
	}
	reservationID, ok := uploadReservationID(r)
	if !ok {
		return uploadFailure(uploads.ErrReservationNotFound)
	}
	input := uploadFinalizeInput{}
	if r.ContentLength != 0 {
		if !r.IsJSON() {
			return uploadFailure(uploadUnsupportedMediaError{})
		}
		decoded, err := r.JSON[uploadFinalizeInput]()
		if err != nil {
			return safeFailure("invalid_request", http.StatusBadRequest).WithHeader("Cache-Control", "no-store")
		}
		input = decoded
	}
	browserParts, err := validateBrowserParts(input.Parts)
	if err != nil {
		return uploadFailure(err)
	}
	userID := models.CurrentUser(r).ID
	reservation, err := h.service.ReservationState(r, userID, connectionID, reservationID)
	if err != nil {
		return uploadFailure(err)
	}
	switch reservation.Status {
	case uploads.StatusCompleted:
		return h.completeFinalize(r, reservation, userID, connectionID)
	case uploads.StatusAborted:
		return uploadFailure(uploads.ErrReservationAborted)
	case uploads.StatusExpired:
		return uploadFailure(uploads.ErrReservationExpired)
	}
	if _, err := h.activePolicy(r, userID, connectionID); err != nil {
		return uploadFailure(err)
	}
	if reservation.Transport == uploads.TransportMultipart {
		return h.finalizeMultipart(r, reservation, browserParts, userID, connectionID)
	}
	return h.finalizeProxy(r, reservation, browserParts, userID, connectionID)
}

func (h *UploadHandlers) Body(r *web.Request) *web.Response {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/octet-stream" {
		return uploadFailure(uploadUnsupportedMediaError{})
	}
	if r.ContentLength < 0 || slices.Contains(r.TransferEncoding, "chunked") {
		return uploadFailure(errContentLengthMismatch)
	}
	connectionID, ok := uploadConnectionID(r)
	if !ok {
		return uploadFailure(errConnectionNotFound)
	}
	reservationID, ok := uploadReservationID(r)
	if !ok {
		return uploadFailure(uploads.ErrReservationNotFound)
	}
	userID := models.CurrentUser(r).ID
	reservation, err := h.service.ReservationState(r, userID, connectionID, reservationID)
	if err != nil {
		return uploadFailure(err)
	}
	if reservation.Transport != uploads.TransportProxy {
		return uploadFailure(uploads.ErrUnsupportedTransport)
	}
	if err := uploadReservationStatusError(reservation); err != nil {
		return uploadFailure(err)
	}
	if _, err := h.activePolicy(r, userID, connectionID); err != nil {
		return uploadFailure(err)
	}
	if !reservation.Live(h.now(r)) {
		return uploadFailure(uploads.ErrReservationExpired)
	}
	if r.ContentLength != reservation.SizeBytes {
		return uploadFailure(errContentLengthMismatch)
	}
	transport, err := h.transports.Stream(r, userID, connectionID)
	if err != nil || transport == nil {
		return uploadFailure(errUploadTransportUnavailable)
	}
	claimed, outcome := h.service.BeginCompletion(r, uploads.BeginCompletionCommand{
		UserID: userID, ConnectionID: connectionID, ReservationID: reservationID,
	})
	if outcome != nil {
		return uploadFailure(outcome)
	}
	object, err := transport.Write(r, claimed, io.LimitReader(r.Body, claimed.SizeBytes+1))
	if err != nil {
		return uploadFailure(err)
	}
	return h.recordFinalize(r, claimed, object, nil, nil, userID, connectionID)
}

func (h *UploadHandlers) Cancel(r *web.Request) *web.Response {
	connectionID, ok := uploadConnectionID(r)
	if !ok {
		return uploadFailure(errConnectionNotFound)
	}
	reservationID, ok := uploadReservationID(r)
	if !ok {
		return uploadFailure(uploads.ErrReservationNotFound)
	}
	userID := models.CurrentUser(r).ID
	reservation, err := h.service.ReservationState(r, userID, connectionID, reservationID)
	if err != nil {
		return uploadFailure(err)
	}
	if err := h.service.Abort(r, uploads.AbortCommand{
		UserID: userID, ConnectionID: connectionID, ReservationID: reservationID,
	}); err != nil {
		return uploadFailure(err)
	}
	reservation.Status = uploads.StatusAborted
	return uploadResponse(map[string]any{
		"status": "aborted",
		"upload": uploadReservationViewOf(reservation),
	})
}

func (h *UploadHandlers) finalizeMultipart(r *web.Request, reservation uploads.Reservation, browserParts []uploads.Part, userID, connectionID int64) *web.Response {
	if reservation.ProviderUploadID == "" {
		return uploadFailure(uploads.ErrSessionMissing)
	}
	transport, err := h.transports.Multipart(r, userID, connectionID)
	if err != nil || transport == nil {
		return uploadFailure(errUploadTransportUnavailable)
	}
	session := uploads.MultipartSession{ID: reservation.ProviderUploadID}
	// A known completion claim means a provider completion may already have
	// happened. Reconcile read-only; never re-list, re-complete, or claim again.
	if reservation.CompletionAttempted != nil {
		return h.reconcileMultipart(r, reservation, nil, nil, transport, userID, connectionID)
	}
	// List the authoritative provider parts before the durable completion claim.
	// The exact reserved plan is mandatory; browser evidence is optional and is
	// only compared when supplied. A list or plan mismatch leaves the
	// reservation unclaimed so the client can retry after reconciliation.
	listed, err := transport.ListParts(r, reservation, session)
	if err != nil {
		return uploadFailure(err)
	}
	if err := reservation.ValidateAuthoritativeParts(listed); err != nil {
		return uploadFailure(uploads.ErrPartMismatch)
	}
	if err := reservation.ValidateBrowserEvidence(listed, browserParts); err != nil {
		return uploadFailure(uploads.ErrPartMismatch)
	}
	claimed, outcome := h.service.BeginCompletion(r, uploads.BeginCompletionCommand{
		UserID: userID, ConnectionID: connectionID, ReservationID: reservation.ID,
	})
	switch {
	case outcome == nil:
		// Only the durable completion winner may call Complete, using the
		// listing validated before the claim. The transport re-lists internally
		// as provenance defense; the handler never re-lists after claiming.
		object, err := transport.Complete(r, claimed, uploads.MultipartSession{ID: claimed.ProviderUploadID}, listed)
		if err != nil {
			return uploadFailure(err)
		}
		return h.recordFinalize(r, claimed, object, listed, browserParts, userID, connectionID)
	case errors.Is(outcome, uploads.ErrCompletionAttempted):
		// Another caller won the completion claim between our listing and the
		// CAS. We must not complete; reconcile the claimed attempt read-only.
		return h.reconcileMultipart(r, claimed, listed, browserParts, transport, userID, connectionID)
	default:
		return uploadFailure(outcome)
	}
}

func (h *UploadHandlers) reconcileMultipart(r *web.Request, reservation uploads.Reservation, listed, browserParts []uploads.Part, transport uploads.MultipartTransport, userID, connectionID int64) *web.Response {
	object, err := transport.Stat(r, reservation)
	if err != nil {
		if errors.Is(err, uploads.ErrProviderObjectNotFound) {
			return uploadFailure(errCompletionPending{})
		}
		return uploadFailure(err)
	}
	if !uploadObjectMatches(reservation, object) {
		return uploadFailure(errCompletionPending{})
	}
	return h.recordFinalize(r, reservation, object, listed, browserParts, userID, connectionID)
}

func (h *UploadHandlers) finalizeProxy(r *web.Request, reservation uploads.Reservation, browserParts []uploads.Part, userID, connectionID int64) *web.Response {
	if len(browserParts) != 0 {
		return uploadFailure(errUploadPartInvalid)
	}
	// Finalize is read-only reconciliation. It must not create a completion
	// claim: the raw body route owns the one claim that authorizes one Write.
	if reservation.CompletionAttempted == nil {
		return uploadFailure(uploads.ErrCompletionNotAllowed)
	}
	transport, err := h.transports.Stream(r, userID, connectionID)
	if err != nil || transport == nil {
		return uploadFailure(errUploadTransportUnavailable)
	}
	object, err := transport.Stat(r, reservation)
	if err != nil {
		if errors.Is(err, uploads.ErrProviderObjectNotFound) {
			return uploadFailure(errCompletionPending{})
		}
		return uploadFailure(err)
	}
	if !uploadObjectMatches(reservation, object) {
		return uploadFailure(errCompletionPending{})
	}
	return h.recordFinalize(r, reservation, object, nil, nil, userID, connectionID)
}

func (h *UploadHandlers) completeFinalize(r *web.Request, reservation uploads.Reservation, userID, connectionID int64) *web.Response {
	result, err := h.service.Finalize(r, uploads.FinalizeCommand{
		UserID: userID, ConnectionID: connectionID, ReservationID: reservation.ID, Index: h.index,
	})
	if err != nil {
		return uploadFailure(err)
	}
	return h.completionResponse(r, result, reservation, userID, connectionID)
}

func (h *UploadHandlers) recordFinalize(r *web.Request, reservation uploads.Reservation, object uploads.ObjectMetadata, listed, browser []uploads.Part, userID, connectionID int64) *web.Response {
	result, err := h.service.Finalize(r, uploads.FinalizeCommand{
		UserID: userID, ConnectionID: connectionID, ReservationID: reservation.ID,
		Object: object, ListedParts: listed, BrowserParts: browser, Index: h.index,
	})
	if err != nil {
		return uploadFailure(err)
	}
	return h.completionResponse(r, result, reservation, userID, connectionID)
}

func (h *UploadHandlers) completionResponse(r *web.Request, result uploads.FinalizeResult, fallback uploads.Reservation, userID, connectionID int64) *web.Response {
	indexed, err := h.reader.UploadedItem(r, userID, connectionID, result.ItemID)
	if err != nil {
		return uploadFailure(err)
	}
	completed := result.Reservation
	if completed.Status == "" {
		completed = fallback
	}
	completed.Status = uploads.StatusCompleted
	return uploadResponse(uploadCompletionView{
		Status: "completed", AlreadyCompleted: result.AlreadyCompleted,
		Item: indexed, Upload: uploadReservationViewOf(completed),
	})
}

func (h *UploadHandlers) activePolicy(ctx context.Context, userID, connectionID int64) (UploadPolicy, error) {
	policy, err := h.reader.UploadPolicy(ctx, userID, connectionID)
	if err != nil {
		return UploadPolicy{}, err
	}
	if policy.Status != "active" {
		return UploadPolicy{}, errConnectionInactive
	}
	return policy, nil
}

func (h *UploadHandlers) requireMultipartCapability(ctx context.Context, userID, connectionID int64, reservation uploads.Reservation) error {
	policy, err := h.activePolicy(ctx, userID, connectionID)
	if err != nil {
		return err
	}
	if policy.Provider != "s3" || !policy.DirectUpload {
		return errDirectUploadDisabled
	}
	if err := uploadReservationStatusError(reservation); err != nil {
		return err
	}
	if !reservation.Live(h.now(ctx)) {
		return uploads.ErrReservationExpired
	}
	if reservation.ParentID != nil {
		parentRef, err := h.reader.ParentRef(ctx, connectionID, *reservation.ParentID)
		if err != nil || parentRef != reservation.ParentRef {
			return uploads.ErrParentStale
		}
	}
	return nil
}

func uploadReservationStatusError(reservation uploads.Reservation) error {
	switch reservation.Status {
	case uploads.StatusCompleted:
		return uploads.ErrReservationCompleted
	case uploads.StatusAborted:
		return uploads.ErrReservationAborted
	case uploads.StatusExpired:
		return uploads.ErrReservationExpired
	default:
		return nil
	}
}

func validateBrowserParts(input []uploadFinalizePartInput) ([]uploads.Part, error) {
	if len(input) > uploads.MaxParts {
		return nil, errUploadPartInvalid
	}
	seen := make(map[int]bool, len(input))
	parts := make([]uploads.Part, 0, len(input))
	for _, part := range input {
		if part.PartNumber <= 0 || part.PartNumber > uploads.MaxParts || seen[part.PartNumber] {
			return nil, errUploadPartInvalid
		}
		if part.ETag == "" || len(part.ETag) > 1024 || !utf8.ValidString(part.ETag) || strings.ContainsFunc(part.ETag, unicode.IsControl) {
			return nil, errUploadPartInvalid
		}
		seen[part.PartNumber] = true
		parts = append(parts, uploads.Part{Number: part.PartNumber, ETag: part.ETag})
	}
	slices.SortFunc(parts, func(a, b uploads.Part) int { return a.Number - b.Number })
	return parts, nil
}

func uploadObjectMatches(reservation uploads.Reservation, object uploads.ObjectMetadata) bool {
	if object.Nonce != reservation.Nonce || object.SizeBytes != reservation.SizeBytes {
		return false
	}
	reservedType, _, reservedErr := mime.ParseMediaType(reservation.ContentType)
	objectType, _, objectErr := mime.ParseMediaType(object.ContentType)
	if reservedErr != nil || objectErr != nil || reservedType != objectType {
		return false
	}
	if reservation.DestinationRef != "" && object.ProviderRef != "" && object.ProviderRef != reservation.DestinationRef {
		return false
	}
	return reservation.DestinationRef != "" || object.ProviderRef != ""
}

func uploadReservationViewOf(reservation uploads.Reservation) uploadReservationView {
	view := uploadReservationView{
		ID: reservation.ID, Transport: string(reservation.Transport), Status: string(reservation.Status),
		Name: reservation.Name, ParentID: reservation.ParentID, SizeBytes: reservation.SizeBytes,
		ContentType: reservation.ContentType, ExpiresAt: uploadTime(reservation.ExpiresAt),
		CompletionDeadline: uploadTime(reservation.CompletionDeadline()),
	}
	if reservation.Transport == uploads.TransportMultipart {
		plan := reservation.Plan()
		view.PartSize, view.PartCount = plan.PartSize, plan.PartCount
	}
	return view
}

func uploadTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

func uploadConnectionID(r *web.Request) (int64, bool) {
	id, err := r.PathInt("connection")
	return id, err == nil && id > 0
}

func uploadReservationID(r *web.Request) (int64, bool) {
	id, err := r.PathInt("upload")
	return id, err == nil && id > 0
}

func uploadResponse(value any) *web.Response {
	return web.JSON(value).WithHeader("Cache-Control", "no-store")
}

type uploadUnsupportedMediaError struct{}

func (uploadUnsupportedMediaError) Error() string { return "unsupported upload media type" }

type errCompletionPending struct{}

func (errCompletionPending) Error() string { return "upload completion is still pending" }

func uploadFailure(err error) *web.Response {
	code, status := uploadFailureCode(err)
	return safeFailure(code, status).WithHeader("Cache-Control", "no-store")
}

func uploadFailureCode(err error) (string, int) {
	switch {
	case errors.Is(err, errConnectionNotFound), errors.Is(err, uploads.ErrConnectionNotFound),
		errors.Is(err, uploads.ErrReservationNotFound), errors.Is(err, uploads.ErrParentNotFound),
		errors.Is(err, fs.ErrNotExist):
		return "not_found", http.StatusNotFound
	case errors.Is(err, errConnectionInactive), errors.Is(err, uploads.ErrConnectionInactive):
		return "inactive", http.StatusConflict
	case errors.Is(err, uploads.ErrDirectUploadDisabled):
		return "direct_upload_disabled", http.StatusConflict
	case errors.Is(err, uploads.ErrCredentialsExpired):
		return "reconnect", http.StatusConflict
	case errors.Is(err, uploads.ErrUploadPending):
		return "uploads_pending", http.StatusConflict
	case errors.Is(err, uploads.ErrFolderWorkPending):
		return "folder_work_pending", http.StatusConflict
	case errors.Is(err, uploads.ErrDestinationPending):
		return "destination_pending", http.StatusConflict
	case errors.Is(err, uploads.ErrIdempotencyConflict):
		return "idempotency_conflict", http.StatusConflict
	case errors.Is(err, uploads.ErrReservationExpired):
		return "expired", http.StatusGone
	case errors.Is(err, uploads.ErrReservationCompleted):
		return "completed", http.StatusConflict
	case errors.Is(err, uploads.ErrReservationAborted):
		return "aborted", http.StatusConflict
	case errors.Is(err, uploads.ErrSessionMissing):
		return "session_missing", http.StatusConflict
	case errors.Is(err, uploads.ErrInitiationRequired):
		return "initiation_required", http.StatusConflict
	case errors.Is(err, uploads.ErrInitiationAttempted):
		return "initiation_pending", http.StatusConflict
	case errors.Is(err, uploads.ErrSessionConflict):
		return "session_conflict", http.StatusConflict
	case errors.Is(err, uploads.ErrCompletionAttempted):
		return "completion_pending", http.StatusConflict
	case errors.Is(err, uploads.ErrCompletionNotAllowed):
		return "completion_not_allowed", http.StatusConflict
	case errors.Is(err, uploads.ErrPartMismatch):
		return "part_mismatch", http.StatusConflict
	case errors.Is(err, uploads.ErrMetadataMismatch):
		return "metadata_mismatch", http.StatusConflict
	case errors.Is(err, uploads.ErrParentStale):
		return "parent_stale", http.StatusConflict
	case errors.Is(err, uploads.ErrUniqueConflict), errors.Is(err, uploads.ErrChunkIntakeRevision):
		return "conflict", http.StatusConflict
	case errors.Is(err, uploads.ErrDestinationConflict):
		return "destination_exists", http.StatusConflict
	case errors.Is(err, uploads.ErrUnsupportedTransport):
		return "unsupported_transport", http.StatusUnprocessableEntity
	case errors.Is(err, uploads.ErrInvalidReservation):
		return "invalid", http.StatusUnprocessableEntity
	case errors.Is(err, uploads.ErrInvalidChunkIntake):
		return "invalid", http.StatusUnprocessableEntity
	case errors.Is(err, uploads.ErrAmbiguousOutcome):
		return "ambiguous", http.StatusBadGateway
	case errors.Is(err, uploads.ErrConditionalWriteUnsupported):
		return "conditional_unsupported", http.StatusBadGateway
	case errors.Is(err, uploads.ErrCompletionRejected):
		return "completion_rejected", http.StatusBadGateway
	case errors.Is(err, uploads.ErrProviderObjectNotFound):
		return "object_not_found", http.StatusConflict
	case errors.Is(err, errDirectUploadDisabled):
		return "direct_upload_disabled", http.StatusConflict
	case errors.Is(err, errUploadTransportUnavailable):
		return "unavailable", http.StatusServiceUnavailable
	case errors.Is(err, errContentLengthMismatch):
		return "content_length_mismatch", http.StatusUnprocessableEntity
	case errors.Is(err, errUploadPartInvalid):
		return "invalid_part", http.StatusUnprocessableEntity
	case errors.Is(err, errCompletionPending{}):
		return "completion_pending", http.StatusConflict
	case errors.As(err, new(uploadUnsupportedMediaError)):
		return "unsupported_media_type", http.StatusUnsupportedMediaType
	default:
		return "upload_failed", http.StatusInternalServerError
	}
}
