package uploads

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"app/services/cloudstorage"
)

// MaxPartURLLifetime is the provider-independent ceiling for a browser part URL.
// A reservation or credential expiry can shorten it further; nothing can extend
// it.
const MaxPartURLLifetime = cloudstorage.MaxMultipartPartURLLifetime

// Transport outcome classes. A caller must never retry an ambiguous completion
// or fall back to an unconditional write.
var (
	ErrDestinationConflict         = errors.New("upload destination already exists")
	ErrAmbiguousOutcome            = errors.New("upload outcome is ambiguous")
	ErrCompletionRejected          = errors.New("upload completion was rejected")
	ErrConditionalWriteUnsupported = errors.New("provider does not support conditional upload completion")
	ErrProviderObjectNotFound      = errors.New("uploaded provider object was not found")
)

// S3MultipartClient is the provider seam for the S3 multipart transport. Its
// production implementation is cloudstorage.S3Client; tests supply a fake so no
// provider or network call is needed.
type S3MultipartClient interface {
	BeginMultipartUpload(ctx context.Context, key, contentType string, metadata map[string]string) (string, error)
	PresignUploadPart(key, uploadID string, partNumber int, contentLength int64, now time.Time, lifetime time.Duration) (string, error)
	ListMultipartParts(ctx context.Context, key, uploadID string) ([]cloudstorage.S3MultipartPart, error)
	CompleteMultipartUpload(ctx context.Context, key, uploadID string, parts []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error)
	AbortMultipartUpload(ctx context.Context, key, uploadID string) error
	HeadMultipartObject(ctx context.Context, key string) (cloudstorage.S3MultipartObject, error)
}

var _ S3MultipartClient = (*cloudstorage.S3Client)(nil)

// S3MultipartTransport implements MultipartTransport for one S3 connection. The
// client is resolved for that connection by the caller; credentialsExpireAt is
// the connection's current credential expiry, if any, and can only shorten a
// signed URL.
type S3MultipartTransport struct {
	client              S3MultipartClient
	credentialsExpireAt *time.Time
	now                 func() time.Time
}

func NewS3MultipartTransport(client S3MultipartClient, credentialsExpireAt *time.Time) *S3MultipartTransport {
	return &S3MultipartTransport{client: client, credentialsExpireAt: credentialsExpireAt, now: time.Now}
}

var _ MultipartTransport = (*S3MultipartTransport)(nil)

func (t *S3MultipartTransport) Kind() TransportKind { return TransportMultipart }

// Begin creates one app-owned multipart session. The object stays invisible and
// the nonce travels as provider metadata for the final HEAD verification.
func (t *S3MultipartTransport) Begin(ctx context.Context, reservation Reservation) (MultipartSession, error) {
	if err := t.validate(reservation); err != nil {
		return MultipartSession{}, err
	}
	if err := reservationStatusError(reservation); err != nil {
		return MultipartSession{}, err
	}
	if !reservation.Live(t.now().UTC()) {
		return MultipartSession{}, ErrReservationExpired
	}
	if reservation.ProviderUploadID != "" {
		return MultipartSession{}, ErrSessionConflict
	}
	uploadID, err := t.client.BeginMultipartUpload(ctx, reservation.DestinationRef, reservation.ContentType, map[string]string{
		UploadNonceMetadataKey:       reservation.Nonce,
		UploadReservationMetadataKey: strconv.FormatInt(reservation.ID, 10),
	})
	if err != nil {
		return MultipartSession{}, t.translate(err)
	}
	if uploadID == "" {
		return MultipartSession{}, fmt.Errorf("%w: provider returned no upload ID", ErrAmbiguousOutcome)
	}
	return MultipartSession{ID: uploadID}, nil
}

// SignPart signs one PUT URL while the reservation is live. The part number and
// upload ID are signed query parameters and the exact part length is a signed
// content-length header. The URL expires at the earliest of 600 seconds, the
// reservation expiry, and the credential expiry; if that leaves less than one
// second, no URL is issued.
func (t *S3MultipartTransport) SignPart(ctx context.Context, reservation Reservation, session MultipartSession, partNumber int) (SignedPart, error) {
	if err := t.validate(reservation); err != nil {
		return SignedPart{}, err
	}
	if err := reservationStatusError(reservation); err != nil {
		return SignedPart{}, err
	}
	if err := multipartSession(reservation, session); err != nil {
		return SignedPart{}, err
	}
	plan := reservation.Plan()
	if partNumber < 1 || partNumber > plan.PartCount {
		return SignedPart{}, invalid("part number is outside the reserved multipart plan")
	}
	// The presigner stamps X-Amz-Date from whole seconds. Truncate first so the
	// advertised ExpiresAt is exactly the signed URL's expiry, never later.
	now := t.now().UTC().Truncate(time.Second)
	if !reservation.Live(now) {
		return SignedPart{}, ErrReservationExpired
	}
	expiresAt := now.Add(MaxPartURLLifetime)
	if reservation.ExpiresAt.Before(expiresAt) {
		expiresAt = reservation.ExpiresAt
	}
	if t.credentialsExpireAt != nil && t.credentialsExpireAt.Before(expiresAt) {
		expiresAt = *t.credentialsExpireAt
	}
	lifetime := expiresAt.Sub(now).Truncate(time.Second)
	if lifetime < time.Second {
		return SignedPart{}, fmt.Errorf("%w: not enough reservation lifetime remains for a part URL", ErrReservationExpired)
	}
	location, err := t.client.PresignUploadPart(reservation.DestinationRef, session.ID, partNumber, expectedPartSize(plan, partNumber), now, lifetime)
	if err != nil {
		return SignedPart{}, t.translate(err)
	}
	if location == "" {
		return SignedPart{}, fmt.Errorf("%w: provider returned no part URL", ErrAmbiguousOutcome)
	}
	return SignedPart{Number: partNumber, URL: location, ExpiresAt: now.Add(lifetime)}, nil
}

// ListParts reads the authoritative provider listing and verifies it against the
// pinned plan before a completion request can be built from it.
func (t *S3MultipartTransport) ListParts(ctx context.Context, reservation Reservation, session MultipartSession) ([]Part, error) {
	if err := t.validate(reservation); err != nil {
		return nil, err
	}
	if err := reservationStatusError(reservation); err != nil {
		return nil, err
	}
	if err := multipartSession(reservation, session); err != nil {
		return nil, err
	}
	providerParts, err := t.client.ListMultipartParts(ctx, reservation.DestinationRef, session.ID)
	if err != nil {
		return nil, t.translate(err)
	}
	parts := make([]Part, len(providerParts))
	for index, part := range providerParts {
		parts[index] = Part{Number: part.Number, SizeBytes: part.SizeBytes, ETag: part.ETag}
	}
	if err := verifyMultipartParts(reservation.Plan(), parts); err != nil {
		return nil, err
	}
	return parts, nil
}

// Complete sends the exact verified part list with conditional no-clobber and
// verifies the resulting object by HEAD. It never retries and never falls back
// to an unconditional completion.
func (t *S3MultipartTransport) Complete(ctx context.Context, reservation Reservation, session MultipartSession, parts []Part) (ObjectMetadata, error) {
	if err := t.validate(reservation); err != nil {
		return ObjectMetadata{}, err
	}
	if err := reservationStatusError(reservation); err != nil {
		return ObjectMetadata{}, err
	}
	if err := multipartSession(reservation, session); err != nil {
		return ObjectMetadata{}, err
	}
	if reservation.CompletionAttempted == nil {
		return ObjectMetadata{}, ErrCompletionNotAllowed
	}
	// The DB may sweep the reservation and release the destination at
	// ExpiresAt+CompletionGrace. Check the elapsed deadline immediately before
	// the provider write so a completion fetched earlier cannot outlive it.
	if !t.now().UTC().Before(reservation.CompletionDeadline()) {
		return ObjectMetadata{}, fmt.Errorf("%w: completion deadline has elapsed", ErrReservationExpired)
	}
	if err := verifyMultipartParts(reservation.Plan(), parts); err != nil {
		return ObjectMetadata{}, err
	}
	// Provenance: re-list from the provider instead of trusting the caller's
	// slice. Browser-reported or handler-altered ETags cannot authorize a
	// completion, and the completion body is the fresh provider listing.
	listed, err := t.client.ListMultipartParts(ctx, reservation.DestinationRef, session.ID)
	if err != nil {
		if missingMultipartSession(err) {
			// The session can disappear between BeginCompletion and this re-list
			// when a previous completion attempt actually succeeded but its
			// response was lost. Reconcile with HEAD instead of reporting a
			// rejection; never re-send completion.
			return t.resolveCompletion(ctx, reservation, errors.Join(cloudstorage.ErrMultipartAmbiguous, err))
		}
		return ObjectMetadata{}, t.translate(err)
	}
	providerParts := make([]Part, len(listed))
	for index, part := range listed {
		providerParts[index] = Part{Number: part.Number, SizeBytes: part.SizeBytes, ETag: part.ETag}
	}
	if err := verifyMultipartParts(reservation.Plan(), providerParts); err != nil {
		return ObjectMetadata{}, err
	}
	if err := sameMultipartParts(parts, providerParts); err != nil {
		return ObjectMetadata{}, err
	}
	completionParts := make([]cloudstorage.S3MultipartPart, len(providerParts))
	for index, part := range providerParts {
		completionParts[index] = cloudstorage.S3MultipartPart{Number: part.Number, SizeBytes: part.SizeBytes, ETag: part.ETag}
	}
	// Re-check immediately before the write: the provider listing above is a
	// network call and may itself have crossed the deadline.
	if !t.now().UTC().Before(reservation.CompletionDeadline()) {
		return ObjectMetadata{}, fmt.Errorf("%w: completion deadline elapsed while listing provider parts", ErrReservationExpired)
	}
	if _, err := t.client.CompleteMultipartUpload(ctx, reservation.DestinationRef, session.ID, completionParts); err != nil {
		return t.resolveCompletion(ctx, reservation, err)
	}
	return t.verifyCompleted(ctx, reservation)
}

// Abort drops an incomplete app-owned session. It never deletes a completed
// object and refuses to race a completion attempt.
func (t *S3MultipartTransport) Abort(ctx context.Context, reservation Reservation, session MultipartSession) error {
	if err := t.validate(reservation); err != nil {
		return err
	}
	switch reservation.Status {
	case StatusAborted:
		return nil
	case StatusCompleted:
		return ErrReservationCompleted
	case StatusExpired:
		return ErrReservationExpired
	}
	if reservation.CompletionAttempted != nil {
		return ErrCompletionAttempted
	}
	if err := multipartSession(reservation, session); err != nil {
		return err
	}
	if err := t.client.AbortMultipartUpload(ctx, reservation.DestinationRef, session.ID); err != nil {
		if errors.Is(err, cloudstorage.ErrMultipartObjectNotFound) {
			return nil
		}
		return t.translate(err)
	}
	return nil
}

// Stat reads the provider object for a response that was lost or for a final
// verification. It performs no state transition.
func (t *S3MultipartTransport) Stat(ctx context.Context, reservation Reservation) (ObjectMetadata, error) {
	if err := t.validate(reservation); err != nil {
		return ObjectMetadata{}, err
	}
	object, err := t.client.HeadMultipartObject(ctx, reservation.DestinationRef)
	if err != nil {
		if errors.Is(err, cloudstorage.ErrMultipartObjectNotFound) {
			return ObjectMetadata{}, errors.Join(ErrProviderObjectNotFound, err)
		}
		return ObjectMetadata{}, t.translate(err)
	}
	return ObjectMetadata{
		SizeBytes:   object.SizeBytes,
		ContentType: object.ContentType,
		Nonce:       object.Nonce,
		ETag:        object.ETag,
		ProviderRef: object.Key,
	}, nil
}

func (t *S3MultipartTransport) validate(reservation Reservation) error {
	if reservation.Transport != TransportMultipart || reservation.Provider != "s3" {
		return ErrUnsupportedTransport
	}
	if reservation.DestinationRef == "" || reservation.Nonce == "" || len(reservation.Nonce) > 128 {
		return invalid("multipart destination and nonce are required")
	}
	plan := reservation.Plan()
	if plan.PartCount <= 0 || plan.PartSize <= 0 {
		return invalid("multipart reservation has no part plan")
	}
	expected, err := PlanParts(reservation.SizeBytes)
	if err != nil {
		return err
	}
	if expected != plan {
		return invalid("multipart plan does not match the reserved size")
	}
	destination, err := cloudstorage.S3DestinationKey(cloudstorage.Ref(reservation.ParentRef), reservation.Name)
	if err != nil || destination != reservation.DestinationRef {
		return invalid("multipart destination is not the reserved parent and name")
	}
	return nil
}

func multipartSession(reservation Reservation, session MultipartSession) error {
	if session.ID == "" || reservation.ProviderUploadID == "" {
		return ErrSessionMissing
	}
	if session.ID != reservation.ProviderUploadID {
		return ErrSessionConflict
	}
	return nil
}

func verifyMultipartParts(plan PartPlan, parts []Part) error {
	if plan.PartCount <= 0 || len(parts) != plan.PartCount {
		return fmt.Errorf("%w: expected %d parts, got %d", ErrPartMismatch, plan.PartCount, len(parts))
	}
	for index, part := range parts {
		number := index + 1
		if part.Number != number {
			return fmt.Errorf("%w: part %d has number %d", ErrPartMismatch, number, part.Number)
		}
		if part.SizeBytes != expectedPartSize(plan, number) {
			return fmt.Errorf("%w: part %d has %d bytes, expected %d", ErrPartMismatch, number, part.SizeBytes, expectedPartSize(plan, number))
		}
		if part.ETag == "" {
			return fmt.Errorf("%w: part %d has no ETag", ErrPartMismatch, number)
		}
	}
	return nil
}

func missingMultipartSession(err error) bool {
	if errors.Is(err, cloudstorage.ErrMultipartObjectNotFound) {
		return true
	}
	var providerErr *cloudstorage.S3MultipartError
	return errors.As(err, &providerErr) && providerErr.Status == 404
}

func sameMultipartParts(caller, provider []Part) error {
	if len(caller) != len(provider) {
		return fmt.Errorf("%w: caller listed %d parts, provider has %d", ErrPartMismatch, len(caller), len(provider))
	}
	for index, part := range provider {
		if caller[index] != part {
			return fmt.Errorf("%w: part %d does not match the provider listing", ErrPartMismatch, index+1)
		}
	}
	return nil
}

func (t *S3MultipartTransport) resolveCompletion(ctx context.Context, reservation Reservation, completionErr error) (ObjectMetadata, error) {
	switch {
	case errors.Is(completionErr, cloudstorage.ErrConditionalUnsupported):
		return ObjectMetadata{}, errors.Join(ErrConditionalWriteUnsupported, completionErr)
	case errors.Is(completionErr, cloudstorage.ErrConflict):
		return ObjectMetadata{}, fmt.Errorf("%w: conditional completion lost the no-clobber check", ErrDestinationConflict)
	case errors.Is(completionErr, cloudstorage.ErrMultipartAmbiguous):
		metadata, err := t.verifyCompleted(ctx, reservation)
		if err == nil {
			return metadata, nil
		}
		if errors.Is(err, ErrMetadataMismatch) || errors.Is(err, ErrAmbiguousOutcome) {
			return ObjectMetadata{}, err
		}
		return ObjectMetadata{}, errors.Join(ErrAmbiguousOutcome, err)
	default:
		return ObjectMetadata{}, errors.Join(ErrCompletionRejected, completionErr)
	}
}

func (t *S3MultipartTransport) verifyCompleted(ctx context.Context, reservation Reservation) (ObjectMetadata, error) {
	object, err := t.client.HeadMultipartObject(ctx, reservation.DestinationRef)
	if err != nil {
		return ObjectMetadata{}, fmt.Errorf("%w: the completed object could not be verified", ErrAmbiguousOutcome)
	}
	metadata := ObjectMetadata{
		SizeBytes:   object.SizeBytes,
		ContentType: object.ContentType,
		Nonce:       object.Nonce,
		ETag:        object.ETag,
		ProviderRef: object.Key,
	}
	if err := reservation.validateObject(metadata); err != nil {
		return ObjectMetadata{}, err
	}
	return metadata, nil
}

func (t *S3MultipartTransport) translate(err error) error {
	switch {
	case errors.Is(err, cloudstorage.ErrConditionalUnsupported):
		return errors.Join(ErrConditionalWriteUnsupported, err)
	case errors.Is(err, cloudstorage.ErrMultipartAmbiguous):
		return errors.Join(ErrAmbiguousOutcome, err)
	case errors.Is(err, cloudstorage.ErrMultipartObjectNotFound):
		return errors.Join(ErrProviderObjectNotFound, err)
	default:
		return err
	}
}
