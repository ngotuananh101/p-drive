package uploads

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"app/services/cloudstorage"
	"go.laravel.com/date"
)

// S3StreamClient is the provider seam for the proxy streaming transport. Its
// production implementation is cloudstorage.S3Client; tests supply a fake so no
// provider or network call is needed.
type S3StreamClient interface {
	S3MultipartClient
	UploadMultipartPart(ctx context.Context, key, uploadID string, partNumber int, contentLength int64, body io.Reader, now time.Time) (cloudstorage.S3MultipartPart, error)
	PutEmptyUpload(ctx context.Context, key, contentType string, metadata map[string]string) error
}

var _ S3StreamClient = (*cloudstorage.S3Client)(nil)

// S3StreamTransport implements StreamTransport for one S3 connection. It
// streams a proxy upload through pDrive in exact multipart parts and never
// buffers the whole body, retries an ambiguous completion, or removes a
// provider object/session on failure.
type S3StreamTransport struct {
	client S3StreamClient
	now    func(context.Context) time.Time
}

func NewS3StreamTransport(client S3StreamClient) *S3StreamTransport {
	return &S3StreamTransport{client: client, now: date.Now}
}

var _ StreamTransport = (*S3StreamTransport)(nil)

func (t *S3StreamTransport) Kind() TransportKind { return TransportProxy }

// Write streams one claimed proxy upload. Validation and the completion-deadline
// check run before any byte of the caller's body is read. Every provider call is
// bounded by the reservation's completion deadline, including calls after the
// body has been forwarded.
func (t *S3StreamTransport) Write(ctx context.Context, reservation Reservation, body io.Reader) (ObjectMetadata, error) {
	if err := t.validateWrite(reservation, body); err != nil {
		return ObjectMetadata{}, err
	}
	deadline := reservation.CompletionDeadline()
	if err := t.checkDeadline(ctx, deadline, "before the proxy write"); err != nil {
		return ObjectMetadata{}, err
	}
	if cause := providerContextCause(ctx, nil); cause != nil {
		return ObjectMetadata{}, cause
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if reservation.SizeBytes == 0 {
		return t.writeEmpty(ctx, reservation, deadline, body)
	}
	return t.writeMultipart(ctx, reservation, body, deadline)
}

// Stat reads the provider object for a lost response or a final verification. It
// performs no state transition and authorizes no new write.
func (t *S3StreamTransport) Stat(ctx context.Context, reservation Reservation) (ObjectMetadata, error) {
	if err := t.validateReservation(reservation); err != nil {
		return ObjectMetadata{}, err
	}
	object, err := t.client.HeadMultipartObject(ctx, reservation.DestinationRef)
	if err != nil {
		if errors.Is(err, cloudstorage.ErrMultipartObjectNotFound) {
			return ObjectMetadata{}, errors.Join(ErrProviderObjectNotFound, err)
		}
		return ObjectMetadata{}, t.translate(err)
	}
	return objectMetadata(object), nil
}

// writeEmpty conditionally creates a zero-byte object. The conditional PUT is
// the only visible write and is never retried or replaced by an unconditional
// fallback.
func (t *S3StreamTransport) writeEmpty(ctx context.Context, reservation Reservation, deadline time.Time, body io.Reader) (ObjectMetadata, error) {
	if err := (&s3StreamBody{reader: body}).ensureExhausted(); err != nil {
		return ObjectMetadata{}, err
	}
	if err := t.checkDeadline(ctx, deadline, "before the empty write"); err != nil {
		return ObjectMetadata{}, err
	}
	if err := t.client.PutEmptyUpload(ctx, reservation.DestinationRef, reservation.ContentType, uploadMetadata(reservation)); err != nil {
		return t.resolveWrite(ctx, reservation, err)
	}
	return t.verifyCompleted(ctx, reservation)
}

// writeMultipart forwards the body in the deterministic part plan, verifies the
// provider's authoritative part listing against the uploaded responses, and only
// then sends one conditional completion.
func (t *S3StreamTransport) writeMultipart(ctx context.Context, reservation Reservation, body io.Reader, deadline time.Time) (ObjectMetadata, error) {
	plan, err := PlanParts(reservation.SizeBytes)
	if err != nil {
		return ObjectMetadata{}, err
	}
	stream := &s3StreamBody{reader: body, size: reservation.SizeBytes}
	uploadID, err := t.client.BeginMultipartUpload(ctx, reservation.DestinationRef, reservation.ContentType, uploadMetadata(reservation))
	if err != nil {
		return ObjectMetadata{}, t.translateSideEffect(ctx, err)
	}
	if uploadID == "" {
		return ObjectMetadata{}, fmt.Errorf("%w: provider returned no upload ID", ErrAmbiguousOutcome)
	}
	uploaded := make([]Part, 0, plan.PartCount)
	for number := 1; number <= plan.PartCount; number++ {
		if err := ctx.Err(); err != nil {
			return ObjectMetadata{}, err
		}
		size := expectedPartSize(plan, number)
		part := stream.part(size)
		providerPart, err := t.client.UploadMultipartPart(ctx, reservation.DestinationRef, uploadID, number, size, part, t.now(ctx).UTC())
		// Stop the reader before the transport returns: net/http may answer
		// early and keep consuming the caller body after Do returns.
		part.Stop()
		if err != nil {
			return ObjectMetadata{}, t.translateSideEffect(ctx, err)
		}
		// Never trust a successful response over the actual forwarded count: a
		// transport that stopped reading would otherwise complete a short part.
		if part.consumed != size {
			return ObjectMetadata{}, fmt.Errorf("%w: provider consumed %d of %d bytes for part %d", ErrPartMismatch, part.consumed, size, number)
		}
		if providerPart.Number != number || providerPart.SizeBytes != size || providerPart.ETag == "" {
			return ObjectMetadata{}, fmt.Errorf("%w: provider returned an unexpected part %d", ErrPartMismatch, providerPart.Number)
		}
		uploaded = append(uploaded, Part{Number: number, SizeBytes: size, ETag: providerPart.ETag})
	}
	// A body longer than the declared size must never become a visible object,
	// so the extra byte is checked before any completion call.
	if err := stream.ensureExhausted(); err != nil {
		return ObjectMetadata{}, err
	}
	if err := t.checkDeadline(ctx, deadline, "before listing provider parts"); err != nil {
		return ObjectMetadata{}, err
	}
	providerParts, err := t.client.ListMultipartParts(ctx, reservation.DestinationRef, uploadID)
	if err != nil {
		// Listing provider parts is read-only, so an interrupted listing is a
		// definitive cancellation: no visible completion was attempted.
		if cause := providerContextCause(ctx, err); cause != nil {
			return ObjectMetadata{}, cause
		}
		return ObjectMetadata{}, t.translate(err)
	}
	listed := make([]Part, len(providerParts))
	for index, part := range providerParts {
		listed[index] = Part{Number: part.Number, SizeBytes: part.SizeBytes, ETag: part.ETag}
	}
	if err := verifyMultipartParts(plan, listed); err != nil {
		return ObjectMetadata{}, err
	}
	if err := sameMultipartParts(uploaded, listed); err != nil {
		return ObjectMetadata{}, err
	}
	if err := t.checkDeadline(ctx, deadline, "after listing provider parts"); err != nil {
		return ObjectMetadata{}, err
	}
	completionParts := make([]cloudstorage.S3MultipartPart, len(listed))
	for index, part := range listed {
		completionParts[index] = cloudstorage.S3MultipartPart{Number: part.Number, SizeBytes: part.SizeBytes, ETag: part.ETag}
	}
	// The listing above is a provider call of its own; re-check immediately
	// before the write so it cannot cross the deadline unnoticed.
	if err := t.checkDeadline(ctx, deadline, "before completion"); err != nil {
		return ObjectMetadata{}, err
	}
	if _, err := t.client.CompleteMultipartUpload(ctx, reservation.DestinationRef, uploadID, completionParts); err != nil {
		return t.resolveWrite(ctx, reservation, err)
	}
	return t.verifyCompleted(ctx, reservation)
}

func (t *S3StreamTransport) validateWrite(reservation Reservation, body io.Reader) error {
	if err := t.validateReservation(reservation); err != nil {
		return err
	}
	if body == nil {
		return invalid("proxy upload body is required")
	}
	if reservation.Status != StatusPending {
		if err := reservationStatusError(reservation); err != nil {
			return err
		}
		return invalid("proxy reservation is not pending")
	}
	if reservation.CompletionAttempted == nil {
		return ErrCompletionNotAllowed
	}
	return nil
}

func (t *S3StreamTransport) validateReservation(reservation Reservation) error {
	if reservation.Transport != TransportProxy || reservation.Provider != "s3" {
		return ErrUnsupportedTransport
	}
	if reservation.ID <= 0 {
		return invalid("proxy reservation ID is required")
	}
	if reservation.DestinationRef == "" || reservation.Nonce == "" || len(reservation.Nonce) > 128 {
		return invalid("proxy destination and nonce are required")
	}
	if reservation.SizeBytes < 0 || reservation.SizeBytes > cloudstorage.MaxUploadObjectBytes {
		return invalid("proxy size is outside the provider object limit")
	}
	if contentType, err := normalizeContentType(reservation.ContentType); err != nil || contentType != reservation.ContentType {
		return invalid("proxy content type is not canonical")
	}
	destination, err := cloudstorage.S3DestinationKey(cloudstorage.Ref(reservation.ParentRef), reservation.Name)
	if err != nil || destination != reservation.DestinationRef {
		return invalid("proxy destination is not the reserved parent and name")
	}
	return nil
}

func (t *S3StreamTransport) checkDeadline(ctx context.Context, deadline time.Time, moment string) error {
	if !t.now(ctx).UTC().Before(deadline) {
		return fmt.Errorf("%w: completion deadline elapsed %s", ErrReservationExpired, moment)
	}
	return nil
}

// resolveWrite classifies the visible write outcome. A conditional-write
// conflict or unsupported conditional stays definitive; an ambiguous outcome is
// reconciled with a HEAD and never by re-sending the write.
func (t *S3StreamTransport) resolveWrite(ctx context.Context, reservation Reservation, writeErr error) (ObjectMetadata, error) {
	switch {
	case errors.Is(writeErr, cloudstorage.ErrConditionalUnsupported):
		return ObjectMetadata{}, errors.Join(ErrConditionalWriteUnsupported, writeErr)
	case errors.Is(writeErr, cloudstorage.ErrConflict):
		return ObjectMetadata{}, fmt.Errorf("%w: conditional write lost the no-clobber check", ErrDestinationConflict)
	case errors.Is(writeErr, cloudstorage.ErrMultipartRejected):
		return ObjectMetadata{}, errors.Join(ErrCompletionRejected, writeErr)
	case errors.Is(writeErr, cloudstorage.ErrMultipartAmbiguous) || providerContextCause(ctx, writeErr) != nil:
		// The visible write may already have been applied. Never re-send it;
		// HEAD can reconcile the outcome unless the call context is canceled.
		metadata, err := t.verifyCompleted(ctx, reservation)
		if err == nil {
			return metadata, nil
		}
		if errors.Is(err, ErrMetadataMismatch) || errors.Is(err, ErrAmbiguousOutcome) {
			return ObjectMetadata{}, err
		}
		return ObjectMetadata{}, errors.Join(ErrAmbiguousOutcome, err)
	default:
		return ObjectMetadata{}, errors.Join(ErrCompletionRejected, writeErr)
	}
}

func (t *S3StreamTransport) verifyCompleted(ctx context.Context, reservation Reservation) (ObjectMetadata, error) {
	if cause := providerContextCause(ctx, nil); cause != nil {
		return ObjectMetadata{}, errors.Join(ErrAmbiguousOutcome, cause)
	}
	object, err := t.client.HeadMultipartObject(ctx, reservation.DestinationRef)
	if err != nil {
		if cause := providerContextCause(ctx, err); cause != nil {
			return ObjectMetadata{}, errors.Join(ErrAmbiguousOutcome, cause)
		}
		return ObjectMetadata{}, fmt.Errorf("%w: the written object could not be verified", ErrAmbiguousOutcome)
	}
	metadata := objectMetadata(object)
	if err := reservation.validateObject(metadata); err != nil {
		return ObjectMetadata{}, err
	}
	return metadata, nil
}

// providerContextCause reports a canceled or expired context carried by the
// call or its error. A side-effecting request that fails this way may already
// have reached the provider, so its outcome must stay ambiguous.
func providerContextCause(ctx context.Context, err error) error {
	if cause := ctx.Err(); cause != nil {
		return cause
	}
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	}
	return nil
}

// definitiveWriteOutcome reports provider answers that settle the write even
// when the call context was canceled afterwards. Ambiguity must not mask them.
func definitiveWriteOutcome(err error) bool {
	return errors.Is(err, cloudstorage.ErrConditionalUnsupported) ||
		errors.Is(err, cloudstorage.ErrConflict) ||
		errors.Is(err, cloudstorage.ErrMultipartRejected)
}

// translateSideEffect keeps an interrupted side-effecting provider call
// ambiguous, but a definitive provider answer takes precedence over the context
// state: the provider's response settles the outcome.
func (t *S3StreamTransport) translateSideEffect(ctx context.Context, err error) error {
	if definitiveWriteOutcome(err) {
		return t.translate(err)
	}
	if cause := providerContextCause(ctx, err); cause != nil {
		return errors.Join(ErrAmbiguousOutcome, cause)
	}
	return t.translate(err)
}

func (t *S3StreamTransport) translate(err error) error {
	switch {
	case errors.Is(err, cloudstorage.ErrConditionalUnsupported):
		return errors.Join(ErrConditionalWriteUnsupported, err)
	case errors.Is(err, cloudstorage.ErrConflict):
		return fmt.Errorf("%w: provider reported a destination conflict", ErrDestinationConflict)
	case errors.Is(err, cloudstorage.ErrMultipartAmbiguous):
		return errors.Join(ErrAmbiguousOutcome, err)
	case errors.Is(err, cloudstorage.ErrMultipartObjectNotFound):
		return errors.Join(ErrProviderObjectNotFound, err)
	default:
		return err
	}
}

func objectMetadata(object cloudstorage.S3MultipartObject) ObjectMetadata {
	return ObjectMetadata{
		SizeBytes:   object.SizeBytes,
		ContentType: object.ContentType,
		Nonce:       object.Nonce,
		ETag:        object.ETag,
		ProviderRef: object.Key,
	}
}

func uploadMetadata(reservation Reservation) map[string]string {
	return map[string]string{
		UploadNonceMetadataKey:       reservation.Nonce,
		UploadReservationMetadataKey: strconv.FormatInt(reservation.ID, 10),
	}
}

// s3StreamBody forwards a caller body in exact part slices. Every slice is
// capped by the bytes still declared for the reservation, so the transport can
// never read or forward past the declared size.
type s3StreamBody struct {
	reader    io.Reader
	size      int64
	forwarded int64
}

func (b *s3StreamBody) part(length int64) *s3StreamPart {
	return &s3StreamPart{body: b, remaining: length}
}

func (b *s3StreamBody) read(buffer []byte) (int, error) {
	if b.forwarded >= b.size {
		return 0, io.EOF
	}
	if remaining := b.size - b.forwarded; int64(len(buffer)) > remaining {
		buffer = buffer[:remaining]
	}
	n, err := b.reader.Read(buffer)
	b.forwarded += int64(n)
	if b.forwarded > b.size {
		return n, fmt.Errorf("%w: proxy upload body is longer than the reserved size", ErrPartMismatch)
	}
	return n, err
}

// s3StreamNoProgressLimit bounds no-progress reads. The io.Reader contract
// permits (0, nil), which means "nothing happened", not EOF; a reader that
// never progresses must fail instead of accepting an unverified body length.
const s3StreamNoProgressLimit = 100

// ensureExhausted checks the caller body directly for a byte beyond the declared
// size. It reads at most one byte and never forwards it.
func (b *s3StreamBody) ensureExhausted() error {
	var extra [1]byte
	for attempt := 0; attempt < s3StreamNoProgressLimit; attempt++ {
		n, err := b.reader.Read(extra[:])
		if n > 0 {
			return fmt.Errorf("%w: proxy upload body is longer than the reserved size", ErrPartMismatch)
		}
		if err == nil {
			continue
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		return fmt.Errorf("%w: proxy upload body could not be verified", ErrPartMismatch)
	}
	return fmt.Errorf("%w: proxy upload body made no progress", ErrPartMismatch)
}

// errStreamPartStopped is returned to a transport that reads a part after the
// proxy write has returned.
var errStreamPartStopped = errors.New("proxy upload part reader was stopped")

// s3StreamPart exposes exactly one part's bytes to the provider client and
// counts what was actually consumed. The mutex makes Stop wait for an in-flight
// read, so the caller body is never read after Write returns and the consumed
// count is stable when it is checked.
type s3StreamPart struct {
	body      *s3StreamBody
	remaining int64
	mu        sync.Mutex
	consumed  int64
	stopped   bool
}

func (p *s3StreamPart) Read(buffer []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return 0, errStreamPartStopped
	}
	if p.remaining == 0 {
		return 0, io.EOF
	}
	if int64(len(buffer)) > p.remaining {
		buffer = buffer[:p.remaining]
	}
	n, err := p.body.read(buffer)
	p.remaining -= int64(n)
	p.consumed += int64(n)
	if errors.Is(err, io.EOF) && p.remaining > 0 {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

// Stop freezes the reader after the provider call returns. net/http may still
// hold the request body and keep reading it after Do returns; refusing further
// reads keeps the caller's reader untouched once Write returns.
func (p *s3StreamPart) Stop() {
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
}
