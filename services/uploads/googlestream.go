package uploads

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"app/services/cloudstorage"
	"go.laravel.com/date"
)

// ErrGoogleZeroByteUnsupported is explicit fail-closed behavior for an empty
// proxy upload. Google Drive's resumable completion semantics for a zero-byte
// session could not be established offline, so the adapter refuses before any
// provider request or body read instead of inventing a metadata-only fallback.
var ErrGoogleZeroByteUnsupported = cloudstorage.ErrGoogleZeroByteUnsupported

const googleStreamMaxEmptyReads = 3

// GoogleStreamClient is the provider seam for the Google Drive proxy streaming
// transport. Its production implementation is cloudstorage.GoogleStreamClient;
// tests supply a fake so no provider or network call is needed.
type GoogleStreamClient interface {
	ResolveRoot(ctx context.Context) (string, error)
	BeginResumableUpload(ctx context.Context, parentID, name, contentType string, sizeBytes int64, nonce string) (cloudstorage.GoogleResumableSession, error)
	UploadResumableChunk(ctx context.Context, session cloudstorage.GoogleResumableSession, start, total int64, chunk []byte) (cloudstorage.GoogleChunkResult, error)
	ReadGoogleObject(ctx context.Context, id string) (cloudstorage.GoogleObject, error)
	FindGoogleObjectByNonce(ctx context.Context, nonce string) (cloudstorage.GoogleObject, error)
}

var _ GoogleStreamClient = (*cloudstorage.GoogleStreamClient)(nil)

// GoogleStreamTransport implements StreamTransport for one Google Drive
// connection. It streams a proxy upload through pDrive in bounded 256 KiB
// chunks, creates only a new file, and verifies the read-back object's exact
// parent, name, ID, size, content type, and private nonce before reporting
// success. It never retries an ambiguous write, deletes an object, or opens a
// session/object for overwrite.
type GoogleStreamTransport struct {
	client GoogleStreamClient
	now    func(context.Context) time.Time
}

func NewGoogleStreamTransport(client GoogleStreamClient) *GoogleStreamTransport {
	return &GoogleStreamTransport{client: client, now: date.Now}
}

var _ StreamTransport = (*GoogleStreamTransport)(nil)

func (t *GoogleStreamTransport) Kind() TransportKind { return TransportProxy }

// Write streams one claimed proxy upload. Validation and the completion-deadline
// check run before any byte of the caller's body is read. Every provider call is
// bounded by the reservation's completion deadline, including calls after the
// body has been forwarded.
func (t *GoogleStreamTransport) Write(ctx context.Context, reservation Reservation, body io.Reader) (ObjectMetadata, error) {
	if err := t.validateWrite(reservation, body); err != nil {
		return ObjectMetadata{}, err
	}
	deadline := reservation.CompletionDeadline()
	if err := t.checkDeadline(ctx, deadline, "before the proxy write"); err != nil {
		return ObjectMetadata{}, err
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if reservation.SizeBytes == 0 {
		// Proxy reservations may legally carry size 0. Reject here, before any
		// provider write; a pre-reservation gate belongs to the service/handler
		// and is not part of this adapter slice.
		return ObjectMetadata{}, fmt.Errorf("%w: refusing an unverified zero-byte resumable completion", ErrGoogleZeroByteUnsupported)
	}
	parentID, err := t.parentID(ctx, reservation)
	if err != nil {
		return ObjectMetadata{}, err
	}
	session, err := t.client.BeginResumableUpload(ctx, parentID, reservation.Name, reservation.ContentType, reservation.SizeBytes, reservation.Nonce)
	if err != nil {
		return ObjectMetadata{}, t.translate(err)
	}
	return t.stream(ctx, reservation, parentID, session, body, deadline)
}

// Stat reads the provider object for a lost response or a final verification. It
// performs no state transition and authorizes no new write. Because a Google
// reservation has no destination ID until creation, the object is reconciled by
// its unique private nonce.
func (t *GoogleStreamTransport) Stat(ctx context.Context, reservation Reservation) (ObjectMetadata, error) {
	if err := t.validateReservation(reservation); err != nil {
		return ObjectMetadata{}, err
	}
	if err := ctx.Err(); err != nil {
		return ObjectMetadata{}, errors.Join(ErrAmbiguousOutcome, err)
	}
	parentID, err := t.parentID(ctx, reservation)
	if err != nil {
		return ObjectMetadata{}, err
	}
	object, err := t.client.FindGoogleObjectByNonce(ctx, reservation.Nonce)
	if err != nil {
		if errors.Is(err, cloudstorage.ErrGoogleNonceNotFound) {
			return ObjectMetadata{}, errors.Join(ErrProviderObjectNotFound, err)
		}
		return ObjectMetadata{}, errors.Join(ErrAmbiguousOutcome, err)
	}
	if err := validateGoogleObject(reservation, parentID, object, object.ID); err != nil {
		return ObjectMetadata{}, err
	}
	return googleObjectMetadata(object), nil
}

func (t *GoogleStreamTransport) stream(ctx context.Context, reservation Reservation, parentID string, session cloudstorage.GoogleResumableSession, body io.Reader, deadline time.Time) (ObjectMetadata, error) {
	buffer := make([]byte, cloudstorage.GoogleStreamChunkBytes)
	var offset int64
	for offset < reservation.SizeBytes {
		if err := t.checkDeadline(ctx, deadline, "before a chunk"); err != nil {
			return ObjectMetadata{}, err
		}
		if err := ctx.Err(); err != nil {
			return ObjectMetadata{}, err
		}
		size := int64(len(buffer))
		if remaining := reservation.SizeBytes - offset; remaining < size {
			size = remaining
		}
		n, err := io.ReadFull(body, buffer[:size])
		if err != nil || int64(n) != size {
			return ObjectMetadata{}, fmt.Errorf("%w: proxy upload body ended before the reserved size", ErrPartMismatch)
		}
		final := offset+size == reservation.SizeBytes
		if final {
			// The last chunk is staged in the bounded buffer and its length is
			// checked before the final PUT. A body with any extra byte is rejected
			// before it can become a visible object.
			if int64(n) != reservation.SizeBytes-offset {
				return ObjectMetadata{}, fmt.Errorf("%w: the final chunk length is unexpected", ErrPartMismatch)
			}
			if err := ensureGoogleStreamEOF(body); err != nil {
				return ObjectMetadata{}, err
			}
		}
		// The body read above can itself cross the deadline. Check again before
		// every chunk PUT so no provider write starts after the deadline.
		if err := t.checkDeadline(ctx, deadline, "before a chunk write"); err != nil {
			return ObjectMetadata{}, err
		}
		result, err := t.client.UploadResumableChunk(ctx, session, offset, reservation.SizeBytes, buffer[:size])
		if err != nil {
			if final {
				return t.resolveFinal(ctx, reservation, parentID, err)
			}
			return ObjectMetadata{}, t.translate(err)
		}
		if final {
			if result.FileID == "" {
				return t.reconcileNonce(ctx, reservation, parentID)
			}
			return t.verifyCompleted(ctx, reservation, parentID, result.FileID)
		}
		if result.FileID != "" {
			return ObjectMetadata{}, fmt.Errorf("%w: the provider completed the session before the final chunk", ErrAmbiguousOutcome)
		}
		offset += size
	}
	return ObjectMetadata{}, fmt.Errorf("%w: the upload body did not match the reserved size", ErrPartMismatch)
}

func (t *GoogleStreamTransport) validateWrite(reservation Reservation, body io.Reader) error {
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

func (t *GoogleStreamTransport) validateReservation(reservation Reservation) error {
	if reservation.Transport != TransportProxy || reservation.Provider != "google" {
		return ErrUnsupportedTransport
	}
	if reservation.ID <= 0 {
		return invalid("proxy reservation ID is required")
	}
	if !cloudstorage.ValidGoogleNonce(reservation.Nonce) {
		return invalid("proxy reservation nonce is invalid")
	}
	if reservation.SizeBytes < 0 || reservation.SizeBytes > cloudstorage.MaxUploadObjectBytes {
		return invalid("proxy size is outside the provider object limit")
	}
	if reservation.DestinationRef != "" {
		return invalid("proxy destination must be empty for an opaque provider reference")
	}
	if contentType, err := normalizeContentType(reservation.ContentType); err != nil || contentType != reservation.ContentType {
		return invalid("proxy content type is not canonical")
	}
	if err := cloudstorage.ValidateUploadName(reservation.Name); err != nil {
		return invalid("proxy name is invalid")
	}
	if len(reservation.Name) > MaxNameBytes {
		return invalid("proxy name is too long")
	}
	if !cloudstorage.ValidGoogleParentRef(reservation.ParentRef) {
		return invalid("proxy parent reference is invalid")
	}
	return nil
}

func (t *GoogleStreamTransport) parentID(ctx context.Context, reservation Reservation) (string, error) {
	if reservation.ParentRef != "" {
		return reservation.ParentRef, nil
	}
	rootID, err := t.client.ResolveRoot(ctx)
	if err != nil {
		return "", t.translate(err)
	}
	if !cloudstorage.ValidGoogleFileID(rootID) {
		return "", fmt.Errorf("%w: the provider returned an invalid root folder ID", ErrAmbiguousOutcome)
	}
	return rootID, nil
}

func (t *GoogleStreamTransport) resolveFinal(ctx context.Context, reservation Reservation, parentID string, writeErr error) (ObjectMetadata, error) {
	// A definitive rejection is not made ambiguous by an unrelated context
	// cancellation that arrived after the response.
	if errors.Is(writeErr, cloudstorage.ErrGoogleStreamRejected) {
		return ObjectMetadata{}, t.translate(writeErr)
	}
	// A final PUT that was canceled or timed out may already have reached the
	// provider. Preserve both signals and do not query on the canceled context;
	// a later Stat with a fresh context is the only reconciliation path.
	if errors.Is(writeErr, context.Canceled) || errors.Is(writeErr, context.DeadlineExceeded) {
		return ObjectMetadata{}, errors.Join(ErrAmbiguousOutcome, writeErr)
	}
	if ctx.Err() != nil {
		return ObjectMetadata{}, errors.Join(ErrAmbiguousOutcome, writeErr, ctx.Err())
	}
	switch {
	case errors.Is(writeErr, cloudstorage.ErrGoogleStreamAmbiguous),
		errors.Is(writeErr, cloudstorage.ErrGoogleStreamRedirect),
		errors.Is(writeErr, cloudstorage.ErrGoogleStreamSessionInvalid):
		return t.reconcileNonce(ctx, reservation, parentID)
	default:
		return ObjectMetadata{}, t.translate(writeErr)
	}
}

func (t *GoogleStreamTransport) reconcileNonce(ctx context.Context, reservation Reservation, parentID string) (ObjectMetadata, error) {
	object, err := t.client.FindGoogleObjectByNonce(ctx, reservation.Nonce)
	if err != nil {
		return ObjectMetadata{}, errors.Join(ErrAmbiguousOutcome, t.translate(err))
	}
	if err := validateGoogleObject(reservation, parentID, object, object.ID); err != nil {
		return ObjectMetadata{}, err
	}
	return googleObjectMetadata(object), nil
}

func (t *GoogleStreamTransport) verifyCompleted(ctx context.Context, reservation Reservation, parentID, fileID string) (ObjectMetadata, error) {
	object, err := t.client.ReadGoogleObject(ctx, fileID)
	if err != nil {
		return ObjectMetadata{}, errors.Join(ErrAmbiguousOutcome, t.translate(err))
	}
	if err := validateGoogleObject(reservation, parentID, object, fileID); err != nil {
		return ObjectMetadata{}, err
	}
	return googleObjectMetadata(object), nil
}

func (t *GoogleStreamTransport) translate(err error) error {
	switch {
	case errors.Is(err, cloudstorage.ErrGoogleStreamRejected):
		return errors.Join(ErrCompletionRejected, err)
	case errors.Is(err, cloudstorage.ErrGoogleNonceNotFound):
		return errors.Join(ErrProviderObjectNotFound, err)
	case errors.Is(err, cloudstorage.ErrGoogleStreamAmbiguous),
		errors.Is(err, cloudstorage.ErrGoogleStreamRedirect),
		errors.Is(err, cloudstorage.ErrGoogleStreamSessionInvalid),
		errors.Is(err, cloudstorage.ErrGoogleSearchIncomplete),
		errors.Is(err, cloudstorage.ErrGoogleNonceAmbiguous),
		errors.Is(err, cloudstorage.ErrGoogleObjectNotFound):
		return errors.Join(ErrAmbiguousOutcome, err)
	default:
		return err
	}
}

func (t *GoogleStreamTransport) checkDeadline(ctx context.Context, deadline time.Time, moment string) error {
	if !t.now(ctx).UTC().Before(deadline) {
		return fmt.Errorf("%w: completion deadline elapsed %s", ErrReservationExpired, moment)
	}
	return nil
}

func validateGoogleObject(reservation Reservation, parentID string, object cloudstorage.GoogleObject, expectedID string) error {
	if !cloudstorage.ValidGoogleFileID(object.ID) || (expectedID != "" && object.ID != expectedID) {
		return fmt.Errorf("%w: the provider object ID does not match", ErrMetadataMismatch)
	}
	if object.Name != reservation.Name {
		return fmt.Errorf("%w: the provider object name does not match", ErrMetadataMismatch)
	}
	if len(object.ParentIDs) != 1 || object.ParentIDs[0] != parentID {
		return fmt.Errorf("%w: the provider object parent does not match", ErrMetadataMismatch)
	}
	if !object.HasSize || object.SizeBytes != reservation.SizeBytes {
		return fmt.Errorf("%w: the provider object size does not match", ErrMetadataMismatch)
	}
	if !sameContentType(reservation.ContentType, object.ContentType) {
		return fmt.Errorf("%w: the provider object content type does not match", ErrMetadataMismatch)
	}
	if object.Nonce == "" || object.Nonce != reservation.Nonce {
		return fmt.Errorf("%w: the provider object nonce does not match", ErrMetadataMismatch)
	}
	return nil
}

func googleObjectMetadata(object cloudstorage.GoogleObject) ObjectMetadata {
	return ObjectMetadata{
		SizeBytes:   object.SizeBytes,
		ContentType: object.ContentType,
		Nonce:       object.Nonce,
		ProviderRef: object.ID,
	}
}

func ensureGoogleStreamEOF(body io.Reader) error {
	var extra [1]byte
	emptyReads := 0
	for {
		n, err := body.Read(extra[:])
		if n > 0 {
			return fmt.Errorf("%w: proxy upload body is longer than the reserved size", ErrPartMismatch)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("%w: proxy upload body could not be verified", ErrPartMismatch)
		}
		emptyReads++
		if emptyReads >= googleStreamMaxEmptyReads {
			return fmt.Errorf("%w: proxy upload body did not report EOF after %d empty reads", ErrPartMismatch, emptyReads)
		}
	}
}
