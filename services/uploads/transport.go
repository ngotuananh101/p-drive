package uploads

import (
	"context"
	"io"
)

// TransportKind identifies a transport implementation. A transport must only
// accept reservations with the matching kind.
type Transport interface {
	Kind() TransportKind
}

// StreamTransport implements a proxy upload where pDrive streams the body to
// the provider. Write must send the exact reservation size, content type,
// nonce metadata, and a conditional no-clobber request; it must not buffer the
// whole body, retry after an ambiguous outcome, or delete an object on failure.
// Stat must return the provider's verified metadata for the final object.
type StreamTransport interface {
	Transport
	Write(ctx context.Context, reservation Reservation, body io.Reader) (ObjectMetadata, error)
	Stat(ctx context.Context, reservation Reservation) (ObjectMetadata, error)
}

// MultipartTransport implements a browser-to-provider multipart upload.
//
// Begin creates one app-owned multipart session and returns its provider upload
// ID; it must not make the object visible. SignPart returns a URL whose expiry
// is at or before the reservation expiry and the credential expiry, never later
// than 600 seconds. ListParts reads the authoritative provider part list.
// Complete must send the exact part list with a conditional no-clobber request
// (If-None-Match: *) and must never fall back to an unconditional completion.
// Abort is only for an app-owned incomplete multipart session and must never
// delete a completed object. Stat reads back the completed object so nonce,
// size, and content type can be verified before indexing.
//
// Late or in-flight parts are expected: a part PUT may land after an expiry or
// after a competing reservation wins. The transport must not delete those parts
// or any object; it must let the conditional completion fail and leave the
// provider state for a separate, explicitly approved reconciliation policy.
type MultipartTransport interface {
	Transport
	Begin(ctx context.Context, reservation Reservation) (MultipartSession, error)
	SignPart(ctx context.Context, reservation Reservation, session MultipartSession, partNumber int) (SignedPart, error)
	ListParts(ctx context.Context, reservation Reservation, session MultipartSession) ([]Part, error)
	Complete(ctx context.Context, reservation Reservation, session MultipartSession, parts []Part) (ObjectMetadata, error)
	Abort(ctx context.Context, reservation Reservation, session MultipartSession) error
	Stat(ctx context.Context, reservation Reservation) (ObjectMetadata, error)
}

// Signed header and metadata names that every transport must use so the
// reservation nonce and no-clobber condition travel with the provider request.
const (
	NoClobberHeader              = "If-None-Match"
	NoClobberValue               = "*"
	UploadNonceMetadataKey       = "pdrive-upload-nonce"
	UploadReservationMetadataKey = "pdrive-upload-reservation"
)
