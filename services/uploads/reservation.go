// Package uploads owns the durable reservation and completion state shared by
// proxy (streamed) and multipart (browser-to-provider) uploads. It does not
// perform provider calls: transports implement the interfaces in transport.go
// and call the state methods around their own provider operations.
package uploads

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"app/services/cloudstorage"
)

const (
	// MaxReservationTTL bounds a proxy reservation. Proxy uploads stream through
	// pDrive, so the 600 second part-URL ceiling also bounds the reservation.
	MaxReservationTTL = 10 * time.Minute
	// DefaultReservationTTL applies to a proxy reservation when the caller does
	// not request a shorter one.
	DefaultReservationTTL = MaxReservationTTL
	// MaxMultipartReservationTTL bounds a browser multipart reservation. A
	// browser needs many part URLs and may transfer a large object for hours,
	// but the pending destination still blocks competing mutations, so the
	// window stays finite and is capped at 24 hours.
	MaxMultipartReservationTTL = 24 * time.Hour
	// DefaultMultipartReservationTTL applies to a multipart reservation when the
	// caller does not request a shorter one.
	DefaultMultipartReservationTTL = MaxMultipartReservationTTL
	// MinReservationTTL keeps signed URLs and the database's microsecond
	// timestamps from collapsing a subsecond request onto its creation time.
	MinReservationTTL = 1 * time.Second
	// CompletionGrace lets a completion that started before expiry finish its
	// provider calls and metadata verification. It is deliberately short: after
	// it, an object that did get created is left in place and reported as
	// abandoned rather than deleted.
	CompletionGrace = 1 * time.Minute

	MaxNameBytes          = 1024
	MaxContentTypeBytes   = 255
	MaxIdempotencyKeySize = 128
	MaxProviderUploadID   = 2048
	MaxFailureCodeBytes   = 64
	// MaxParentRefBytes matches the indexed cloud_items.provider_ref width for
	// opaque providers. S3 keeps its 1024 byte object-key limit.
	MaxParentRefBytes = 2048
	MaxDestinationRef = 1024

	// S3 multipart limits. Other multipart providers must reject a plan they
	// cannot honour before signing any part URL.
	MinPartBytes     int64 = 5 << 20
	MaxPartBytes     int64 = 5 << 30
	DefaultPartBytes int64 = 8 << 20
	MaxParts               = 10000
)

// TransportKind distinguishes the two transfer shapes that share one
// reservation table. A proxy upload streams through pDrive; a multipart upload
// sends parts directly to the provider.
type TransportKind string

const (
	TransportProxy     TransportKind = "proxy"
	TransportMultipart TransportKind = "multipart"
)

// Valid reports whether the transport is one the reservation table accepts.
func (t TransportKind) Valid() bool {
	return t == TransportProxy || t == TransportMultipart
}

// Status is the terminal-or-pending state of a reservation.
type Status string

const (
	StatusPending   Status = "pending"
	StatusCompleted Status = "completed"
	StatusAborted   Status = "aborted"
	StatusExpired   Status = "expired"
)

// Connection is the locked connection snapshot a reservation is created
// against. It is read while the cloud_connections row is locked for update.
type Connection struct {
	ID                  int64
	UserID              int64
	Provider            string
	Status              string
	Settings            string
	CredentialExpiresAt *time.Time
}

// Parent is the folder under which the reservation pins a name. The root has a
// zero ID and an empty ProviderRef.
type Parent struct {
	ID          int64
	ProviderRef string
	Name        string
}

// Reservation is the durable record that authorizes exactly one upload to one
// destination. DestinationRef is the exact S3 object key when the provider uses
// keys; it is empty for opaque OAuth references.
type Reservation struct {
	ID                    int64
	UserID                int64
	ConnectionID          int64
	Provider              string
	Transport             TransportKind
	ParentID              *int64
	ParentRef             string
	Name                  string
	DestinationRef        string
	SizeBytes             int64
	ContentType           string
	Nonce                 string
	IdempotencyKey        string
	PartSize              int64
	PartCount             int
	ProviderUploadID      string
	InitiationAttemptedAt *time.Time
	Status                Status
	CompletionAttempted   *time.Time
	ExpiresAt             time.Time
	CompletedAt           *time.Time
	ItemID                *int64
	FailureCode           string
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

// Live reports whether the reservation still authorizes an upload at now.
func (r Reservation) Live(now time.Time) bool {
	return r.Status == StatusPending && r.ExpiresAt.After(now)
}

// Terminal reports whether no further provider write may be authorized.
func (r Reservation) Terminal() bool {
	return r.Status != StatusPending
}

// CompletionDeadline is the last instant at which a completion attempt may
// still create the object. A completion started before expiry gets one bounded
// grace window; at the deadline the row may be swept and the destination
// released, so the transport must not start a provider completion afterwards.
func (r Reservation) CompletionDeadline() time.Time {
	return r.ExpiresAt.Add(CompletionGrace)
}

// Plan returns the multipart plan. A proxy reservation has a zero plan.
func (r Reservation) Plan() PartPlan {
	if r.Transport != TransportMultipart || r.PartCount <= 0 {
		return PartPlan{}
	}
	return PartPlan{SizeBytes: r.SizeBytes, PartSize: r.PartSize, PartCount: r.PartCount}
}

// completionInFlight reports whether an authorized completion can still create
// an object after the reservation expiry. The grace window starts at expiry so
// a completion authorized before the deadline has a bounded finish window.
func completionInFlight(r Reservation, now time.Time) bool {
	return r.Status == StatusPending && r.CompletionAttempted != nil &&
		now.Before(r.CompletionDeadline())
}

// mutationBlocked reports whether a folder mutation or disconnect must wait for
// this reservation: either its URL is still valid or a completion is in flight.
func mutationBlocked(r Reservation, now time.Time) bool {
	return r.Status == StatusPending && (r.ExpiresAt.After(now) || completionInFlight(r, now))
}

// expirable reports whether a pending row may be demoted to expired. A recent
// completion attempt keeps the destination and parent blocked through its grace
// window even though no new URL may be issued.
func expirable(r Reservation, now time.Time) bool {
	return r.Status == StatusPending && !r.ExpiresAt.After(now) && !completionInFlight(r, now)
}

// IndexedRef returns the provider reference to index for a completed object.
// Multipart S3 reservations already know the exact key; proxy providers return
// the reference they created.
func (r Reservation) IndexedRef(object ObjectMetadata) string {
	if object.ProviderRef != "" {
		return object.ProviderRef
	}
	return r.DestinationRef
}

// PartPlan is a deterministic multipart layout derived from the declared size.
type PartPlan struct {
	SizeBytes int64
	PartSize  int64
	PartCount int
}

// Part is one multipart part. Browser-reported parts carry Number and ETag;
// size is taken from the provider listing.
type Part struct {
	Number    int
	SizeBytes int64
	ETag      string
}

// ObjectMetadata is the provider's verified view of the final object. It must
// be read back after completion and before indexing.
type ObjectMetadata struct {
	SizeBytes   int64
	ContentType string
	Nonce       string
	ETag        string
	ProviderRef string
}

// SignedPart is one short-lived part URL. Headers are the exact headers the
// browser must send (Content-Length is generated by the browser from the File).
type SignedPart struct {
	Number    int
	URL       string
	Headers   map[string]string
	ExpiresAt time.Time
}

// MultipartSession identifies one app-owned provider multipart upload.
type MultipartSession struct {
	ID string
}

var (
	ErrInvalidReservation   = errors.New("invalid upload reservation")
	ErrConnectionNotFound   = errors.New("upload connection not found")
	ErrConnectionInactive   = errors.New("upload connection is not active")
	ErrCredentialsExpired   = errors.New("upload credentials have expired")
	ErrUnsupportedTransport = errors.New("upload transport is unsupported for this connection")
	ErrDirectUploadDisabled = errors.New("direct upload is disabled for this connection")
	ErrFolderWorkPending    = errors.New("cloud folder work is pending")
	ErrDestinationPending   = errors.New("upload destination is already reserved")
	ErrIdempotencyConflict  = errors.New("upload idempotency key was used for another request")
	ErrReservationNotFound  = errors.New("upload reservation not found")
	ErrReservationExpired   = errors.New("upload reservation has expired")
	ErrReservationCompleted = errors.New("upload reservation is completed")
	ErrReservationAborted   = errors.New("upload reservation is aborted")
	ErrSessionMissing       = errors.New("multipart upload session is missing")
	ErrSessionConflict      = errors.New("multipart upload session is already attached")
	ErrInitiationRequired   = errors.New("multipart upload initiation was not claimed")
	ErrInitiationAttempted  = errors.New("multipart upload initiation was already attempted")
	ErrCompletionNotAllowed = errors.New("upload completion has not been authorized")
	ErrCompletionAttempted  = errors.New("upload completion was already attempted")
	ErrPartMismatch         = errors.New("multipart upload parts do not match the reservation")
	ErrMetadataMismatch     = errors.New("uploaded object metadata does not match the reservation")
	ErrParentNotFound       = errors.New("upload parent folder not found")
	ErrParentStale          = errors.New("upload parent folder changed after reservation")
	ErrUniqueConflict       = errors.New("upload reservation conflicts with an existing reservation")
	ErrUploadPending        = errors.New("an upload reservation is pending")
)

// ReserveCommand asks for one durable destination reservation.
type ReserveCommand struct {
	UserID         int64
	ConnectionID   int64
	Transport      TransportKind
	ParentID       *int64
	Name           string
	SizeBytes      int64
	ContentType    string
	IdempotencyKey string
	TTL            time.Duration
}

// AttachSessionCommand binds a provider multipart upload ID to a reservation.
type AttachSessionCommand struct {
	UserID        int64
	ConnectionID  int64
	ReservationID int64
	SessionID     string
	// InitiatedAt must equal the marker returned as MultipartSessionClaim.
	InitiatedAt time.Time
}

// BeginMultipartSessionCommand claims the one permitted provider multipart
// initiation for a pending reservation. The provider call happens after this
// returns, outside the state transaction.
type BeginMultipartSessionCommand struct {
	UserID        int64
	ConnectionID  int64
	ReservationID int64
}

// MultipartSessionClaim is the caller's proof of the one permitted provider
// initiation. Present InitiatedAt verbatim to AttachMultipartSession; the
// durable marker, not wall-clock age, authorizes the provider upload ID.
type MultipartSessionClaim struct {
	Reservation Reservation
	InitiatedAt time.Time
}

// BeginCompletionCommand authorizes exactly one provider completion attempt.
type BeginCompletionCommand struct {
	UserID        int64
	ConnectionID  int64
	ReservationID int64
}

// FinalizeCommand records a verified completion and indexes the item.
// ListedParts is the authoritative provider listing when it is available;
// BrowserParts is optional evidence. Both may be empty for a multipart replay
// whose pre-claim listing was already validated. Proxy uploads must leave both
// empty, and browser evidence without an authoritative listing is invalid.
type FinalizeCommand struct {
	UserID        int64
	ConnectionID  int64
	ReservationID int64
	Object        ObjectMetadata
	ListedParts   []Part
	BrowserParts  []Part
	Index         IndexFunc
}

// FinalizeResult is the indexed item and the reservation that authorized it.
type FinalizeResult struct {
	Reservation      Reservation
	ItemID           int64
	AlreadyCompleted bool
}

// AbortCommand abandons a pending reservation before completion is attempted.
type AbortCommand struct {
	UserID        int64
	ConnectionID  int64
	ReservationID int64
	Reason        string
}

// IndexFunc inserts the cloud_items row for a verified object. It runs inside
// the same transaction and connection lock as the completed state transition.
// It may encounter a row browse already indexed for the same provider reference
// and must reconcile it rather than fail.
type IndexFunc func(ctx context.Context, reservation Reservation, object ObjectMetadata) (int64, error)

// validateReserveCommand normalizes input and returns the multipart plan.
func validateReserveCommand(cmd ReserveCommand) (ReserveCommand, PartPlan, error) {
	if cmd.UserID <= 0 || cmd.ConnectionID <= 0 {
		return ReserveCommand{}, PartPlan{}, invalid("owning user and connection are required")
	}
	if !cmd.Transport.Valid() {
		return ReserveCommand{}, PartPlan{}, invalid("unknown upload transport")
	}
	if cmd.ParentID != nil && *cmd.ParentID <= 0 {
		return ReserveCommand{}, PartPlan{}, invalid("parent folder ID is invalid")
	}
	if err := cloudstorage.ValidateUploadName(cmd.Name); err != nil {
		return ReserveCommand{}, PartPlan{}, invalid("file name is invalid")
	}
	if len(cmd.Name) > MaxNameBytes {
		return ReserveCommand{}, PartPlan{}, invalid("file name is too long")
	}
	if cmd.SizeBytes < 0 {
		return ReserveCommand{}, PartPlan{}, invalid("file size cannot be negative")
	}
	contentType, err := normalizeContentType(cmd.ContentType)
	if err != nil {
		return ReserveCommand{}, PartPlan{}, err
	}
	cmd.ContentType = contentType
	if err := validateIdempotencyKey(cmd.IdempotencyKey); err != nil {
		return ReserveCommand{}, PartPlan{}, err
	}
	if cmd.TTL < 0 {
		return ReserveCommand{}, PartPlan{}, invalid("reservation lifetime cannot be negative")
	}
	var plan PartPlan
	if cmd.Transport == TransportMultipart {
		if cmd.SizeBytes == 0 {
			return ReserveCommand{}, PartPlan{}, invalid("multipart uploads require a positive size")
		}
		plan, err = PlanParts(cmd.SizeBytes)
		if err != nil {
			return ReserveCommand{}, PartPlan{}, err
		}
	}
	return cmd, plan, nil
}

// validateProviderSize applies the S3-compatible object ceiling to the provider
// snapshot read under the connection lock. Other providers are bounded by their
// own adapter and transport limits, never by a shared pDrive size cap.
func validateProviderSize(provider string, size int64) error {
	if provider == "s3" && size > cloudstorage.MaxUploadObjectBytes {
		return invalid("file size is outside the S3 object limit")
	}

	return nil
}

func invalid(message string) error {
	return fmt.Errorf("%w: %s", ErrInvalidReservation, message)
}

func normalizeContentType(value string) (string, error) {
	contentType := strings.TrimSpace(value)
	if contentType == "" || len(contentType) > MaxContentTypeBytes || !utf8.ValidString(contentType) ||
		strings.ContainsFunc(contentType, unicode.IsControl) {
		return "", invalid("content type is required and must be a single header value")
	}
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType == "" {
		return "", invalid("content type is not a valid media type")
	}
	canonical := mime.FormatMediaType(mediaType, params)
	if canonical == "" || len(canonical) > MaxContentTypeBytes {
		return "", invalid("content type is not a canonical header value")
	}
	return canonical, nil
}

// sameContentType compares parsed MIME types and parameters. Providers
// commonly normalize case and parameter formatting, so a byte-for-byte header
// comparison would reject a correctly uploaded object.
func sameContentType(expected, actual string) bool {
	expectedType, expectedParams, err := mime.ParseMediaType(strings.TrimSpace(expected))
	if err != nil || expectedType == "" {
		return false
	}
	actualType, actualParams, err := mime.ParseMediaType(strings.TrimSpace(actual))
	if err != nil || actualType == "" || !strings.EqualFold(expectedType, actualType) || len(expectedParams) != len(actualParams) {
		return false
	}
	for key, value := range expectedParams {
		other, ok := actualParams[key]
		if !ok {
			return false
		}
		if strings.EqualFold(key, "charset") {
			if !strings.EqualFold(value, other) {
				return false
			}
		} else if value != other {
			return false
		}
	}
	return true
}

func validateIdempotencyKey(key string) error {
	if key == "" || len(key) > MaxIdempotencyKeySize || !utf8.ValidString(key) || strings.ContainsFunc(key, unicode.IsControl) {
		return invalid("idempotency key is required and must be a valid header value")
	}
	return nil
}

// PlanParts chooses a deterministic S3-compatible multipart layout. Every part
// except the last is at least the provider minimum and no more than the provider
// maximum; the last part carries the remainder and must be positive.
func PlanParts(size int64) (PartPlan, error) {
	if size <= 0 || size > cloudstorage.MaxUploadObjectBytes {
		return PartPlan{}, invalid("multipart size is outside the provider object limit")
	}
	if size <= DefaultPartBytes {
		return PartPlan{SizeBytes: size, PartSize: size, PartCount: 1}, nil
	}
	partSize := DefaultPartBytes
	if ceilDiv(size, partSize) > MaxParts {
		partSize = roundUp(ceilDiv(size, MaxParts), 1<<20)
	}
	if partSize < MinPartBytes {
		partSize = MinPartBytes
	}
	if partSize > MaxPartBytes {
		return PartPlan{}, invalid("multipart part size exceeds the provider limit")
	}
	count := ceilDiv(size, partSize)
	if count < 1 || count > MaxParts {
		return PartPlan{}, invalid("multipart part count exceeds the provider limit")
	}
	if size-partSize*int64(count-1) <= 0 {
		return PartPlan{}, invalid("multipart layout leaves an empty final part")
	}
	return PartPlan{SizeBytes: size, PartSize: partSize, PartCount: int(count)}, nil
}

func ceilDiv(value, divisor int64) int64 {
	return (value + divisor - 1) / divisor
}

func roundUp(value, multiple int64) int64 {
	return ceilDiv(value, multiple) * multiple
}

// ValidateAuthoritativeParts compares the provider's authoritative listing
// with the reserved plan. Extra, missing, reordered, duplicated, or resized
// parts are rejected before any completion claim.
func (r Reservation) ValidateAuthoritativeParts(listed []Part) error {
	plan := r.Plan()
	if r.Transport != TransportMultipart || plan.PartCount <= 0 {
		return fmt.Errorf("%w: reservation has no multipart plan", ErrPartMismatch)
	}
	if len(listed) != plan.PartCount {
		return fmt.Errorf("%w: expected %d parts, provider listed %d", ErrPartMismatch, plan.PartCount, len(listed))
	}
	for index, part := range listed {
		number := index + 1
		expected := expectedPartSize(plan, number)
		if part.Number != number {
			return fmt.Errorf("%w: part number %d is unexpected", ErrPartMismatch, part.Number)
		}
		if part.SizeBytes != expected {
			return fmt.Errorf("%w: part %d has %d bytes, expected %d", ErrPartMismatch, number, part.SizeBytes, expected)
		}
		if part.ETag == "" {
			return fmt.Errorf("%w: part %d has no ETag", ErrPartMismatch, number)
		}
	}
	return nil
}

// ValidateBrowserEvidence compares optional browser-reported parts with the
// authoritative listing. Browser evidence is never required: CORS intentionally
// does not expose ETag, and the provider listing is the authority. If supplied,
// it must be complete and match the listing exactly.
func (r Reservation) ValidateBrowserEvidence(listed, browser []Part) error {
	if len(browser) == 0 {
		return nil
	}
	if len(browser) != len(listed) {
		return fmt.Errorf("%w: browser reported %d parts for %d listed parts", ErrPartMismatch, len(browser), len(listed))
	}
	for index, reported := range browser {
		expected := listed[index]
		if reported.Number != expected.Number || reported.ETag != expected.ETag {
			return fmt.Errorf("%w: browser part %d does not match the provider part", ErrPartMismatch, expected.Number)
		}
		if reported.SizeBytes != 0 && reported.SizeBytes != expected.SizeBytes {
			return fmt.Errorf("%w: browser part %d has an unexpected size", ErrPartMismatch, expected.Number)
		}
	}
	return nil
}

// ValidateParts validates an authoritative listing and, when present, optional
// browser evidence. Transport completion uses this full form.
func (r Reservation) ValidateParts(listed, browser []Part) error {
	if err := r.ValidateAuthoritativeParts(listed); err != nil {
		return err
	}
	return r.ValidateBrowserEvidence(listed, browser)
}

func expectedPartSize(plan PartPlan, number int) int64 {
	if number < plan.PartCount {
		return plan.PartSize
	}
	return plan.SizeBytes - plan.PartSize*int64(plan.PartCount-1)
}

// validateObject verifies the read-back object against the reservation. The
// nonce proves the object came from this reservation; size and content type
// prove the signed request was honoured.
func (r Reservation) validateObject(object ObjectMetadata) error {
	if object.Nonce != r.Nonce {
		return fmt.Errorf("%w: nonce differs", ErrMetadataMismatch)
	}
	if object.SizeBytes != r.SizeBytes {
		return fmt.Errorf("%w: size is %d, expected %d", ErrMetadataMismatch, object.SizeBytes, r.SizeBytes)
	}
	if !sameContentType(r.ContentType, object.ContentType) {
		return fmt.Errorf("%w: content type is %q, expected %q", ErrMetadataMismatch, object.ContentType, r.ContentType)
	}
	if r.DestinationRef != "" && object.ProviderRef != "" && object.ProviderRef != r.DestinationRef {
		return fmt.Errorf("%w: provider reference is not the reserved destination", ErrMetadataMismatch)
	}
	if r.DestinationRef == "" && object.ProviderRef == "" {
		return fmt.Errorf("%w: provider did not return an object reference", ErrMetadataMismatch)
	}
	return nil
}

// reservationTTL returns the default and maximum reservation window for one
// transport. Proxy uploads keep the 600 second part-URL ceiling; multipart
// uploads get a bounded 24 hour browser transfer window.
func reservationTTL(transport TransportKind) (defaultTTL, maxTTL time.Duration) {
	if transport == TransportMultipart {
		return DefaultMultipartReservationTTL, MaxMultipartReservationTTL
	}
	return DefaultReservationTTL, MaxReservationTTL
}

// reservationExpiry caps the requested lifetime by the transport-specific
// maximum and the connection's credential expiry.
func reservationExpiry(now time.Time, requested time.Duration, credentialExpiry *time.Time, transport TransportKind) (time.Time, error) {
	if !transport.Valid() {
		return time.Time{}, invalid("unknown upload transport")
	}
	if requested < 0 {
		return time.Time{}, invalid("reservation lifetime cannot be negative")
	}
	defaultTTL, maxTTL := reservationTTL(transport)
	if requested == 0 {
		requested = defaultTTL
	} else if requested < MinReservationTTL {
		requested = MinReservationTTL
	}
	if requested > maxTTL {
		requested = maxTTL
	}
	expiry := now.Add(requested)
	if credentialExpiry != nil && credentialExpiry.Before(expiry) {
		expiry = *credentialExpiry
	}
	if !expiry.After(now) {
		return time.Time{}, ErrCredentialsExpired
	}
	if expiry.Sub(now) < MinReservationTTL {
		return time.Time{}, fmt.Errorf("%w: credentials expire before the minimum reservation lifetime", ErrCredentialsExpired)
	}
	return expiry.UTC(), nil
}

func newNonce() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func sameReserveRequest(r Reservation, cmd ReserveCommand) bool {
	return r.UserID == cmd.UserID &&
		r.ConnectionID == cmd.ConnectionID &&
		r.Transport == cmd.Transport &&
		sameParent(r.ParentID, cmd.ParentID) &&
		r.Name == cmd.Name &&
		r.SizeBytes == cmd.SizeBytes &&
		r.ContentType == cmd.ContentType &&
		r.IdempotencyKey == cmd.IdempotencyKey
}

func sameParent(left, right *int64) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func optionalParent(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func validateReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "aborted"
	}
	if len(reason) > MaxFailureCodeBytes || !utf8.ValidString(reason) || strings.ContainsFunc(reason, unicode.IsControl) {
		return "", invalid("abort reason is invalid")
	}
	return reason, nil
}

func validateSessionID(sessionID string) error {
	if sessionID == "" || len(sessionID) > MaxProviderUploadID || !utf8.ValidString(sessionID) ||
		strings.ContainsFunc(sessionID, unicode.IsControl) {
		return invalid("multipart upload ID is invalid")
	}
	return nil
}

func copyInt64Pointer(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}
