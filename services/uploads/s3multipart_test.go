package uploads

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"app/services/cloudstorage"
)

var multipartTestNow = time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)

type fakeS3MultipartClient struct {
	beginFn    func(context.Context, string, string, map[string]string) (string, error)
	presignFn  func(string, string, int, int64, time.Time, time.Duration) (string, error)
	listFn     func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error)
	completeFn func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error)
	abortFn    func(context.Context, string, string) error
	headFn     func(context.Context, string) (cloudstorage.S3MultipartObject, error)

	beginCalls, presignCalls, listCalls, completeCalls, abortCalls, headCalls int
}

func (f *fakeS3MultipartClient) BeginMultipartUpload(ctx context.Context, key, contentType string, metadata map[string]string) (string, error) {
	f.beginCalls++
	if f.beginFn == nil {
		panic("unexpected BeginMultipartUpload call")
	}
	return f.beginFn(ctx, key, contentType, metadata)
}

func (f *fakeS3MultipartClient) PresignUploadPart(key, uploadID string, partNumber int, contentLength int64, now time.Time, lifetime time.Duration) (string, error) {
	f.presignCalls++
	if f.presignFn == nil {
		panic("unexpected PresignUploadPart call")
	}
	return f.presignFn(key, uploadID, partNumber, contentLength, now, lifetime)
}

func (f *fakeS3MultipartClient) ListMultipartParts(ctx context.Context, key, uploadID string) ([]cloudstorage.S3MultipartPart, error) {
	f.listCalls++
	if f.listFn == nil {
		panic("unexpected ListMultipartParts call")
	}
	return f.listFn(ctx, key, uploadID)
}

func (f *fakeS3MultipartClient) CompleteMultipartUpload(ctx context.Context, key, uploadID string, parts []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
	f.completeCalls++
	if f.completeFn == nil {
		panic("unexpected CompleteMultipartUpload call")
	}
	return f.completeFn(ctx, key, uploadID, parts)
}

func (f *fakeS3MultipartClient) AbortMultipartUpload(ctx context.Context, key, uploadID string) error {
	f.abortCalls++
	if f.abortFn == nil {
		panic("unexpected AbortMultipartUpload call")
	}
	return f.abortFn(ctx, key, uploadID)
}

func (f *fakeS3MultipartClient) HeadMultipartObject(ctx context.Context, key string) (cloudstorage.S3MultipartObject, error) {
	f.headCalls++
	if f.headFn == nil {
		panic("unexpected HeadMultipartObject call")
	}
	return f.headFn(ctx, key)
}

func newMultipartTestTransport(client S3MultipartClient) *S3MultipartTransport {
	transport := NewS3MultipartTransport(client, nil)
	transport.now = func() time.Time { return multipartTestNow }
	return transport
}

func newMultipartTestReservation(t *testing.T, size int64, expiresAt time.Time) Reservation {
	t.Helper()
	plan, err := PlanParts(size)
	if err != nil {
		t.Fatal(err)
	}
	return Reservation{
		ID:             42,
		UserID:         1,
		ConnectionID:   2,
		Provider:       "s3",
		Transport:      TransportMultipart,
		ParentRef:      "docs/",
		Name:           "file.bin",
		DestinationRef: "docs/file.bin",
		SizeBytes:      size,
		ContentType:    "application/octet-stream",
		Nonce:          strings.Repeat("ab", 32),
		Status:         StatusPending,
		PartSize:       plan.PartSize,
		PartCount:      plan.PartCount,
		ExpiresAt:      expiresAt,
		CreatedAt:      multipartTestNow,
		UpdatedAt:      multipartTestNow,
	}
}

func withCompletionAttempt(reservation Reservation) Reservation {
	attempted := multipartTestNow
	reservation.CompletionAttempted = &attempted
	return reservation
}

func multipartTestParts(reservation Reservation) []Part {
	plan := reservation.Plan()
	parts := make([]Part, plan.PartCount)
	for index := range parts {
		number := index + 1
		parts[index] = Part{Number: number, SizeBytes: expectedPartSize(plan, number), ETag: `"etag-` + strings.Repeat("x", number) + `"`}
	}
	return parts
}

func providerParts(parts []Part) []cloudstorage.S3MultipartPart {
	converted := make([]cloudstorage.S3MultipartPart, len(parts))
	for index, part := range parts {
		converted[index] = cloudstorage.S3MultipartPart{Number: part.Number, SizeBytes: part.SizeBytes, ETag: part.ETag}
	}
	return converted
}

func listingProvider(parts []Part) func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
	return func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
		return providerParts(parts), nil
	}
}

func TestS3MultipartTransportKind(t *testing.T) {
	transport := NewS3MultipartTransport(&fakeS3MultipartClient{}, nil)
	if transport.Kind() != TransportMultipart {
		t.Fatalf("Kind() = %q", transport.Kind())
	}
}

func TestS3MultipartTransportBeginSendsNonceMetadata(t *testing.T) {
	var key, contentType string
	var metadata map[string]string
	client := &fakeS3MultipartClient{beginFn: func(_ context.Context, gotKey, gotContentType string, gotMetadata map[string]string) (string, error) {
		key, contentType, metadata = gotKey, gotContentType, gotMetadata
		return "upload-1", nil
	}}
	transport := newMultipartTestTransport(client)
	reservation := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(10*time.Minute))

	session, err := transport.Begin(t.Context(), reservation)
	if err != nil || session.ID != "upload-1" {
		t.Fatalf("Begin() = %#v, %v", session, err)
	}
	if key != "docs/file.bin" || contentType != "application/octet-stream" {
		t.Fatalf("Begin() key/content type = %q, %q", key, contentType)
	}
	wantMetadata := map[string]string{
		UploadNonceMetadataKey:       reservation.Nonce,
		UploadReservationMetadataKey: "42",
	}
	if len(metadata) != len(wantMetadata) || metadata[UploadNonceMetadataKey] != wantMetadata[UploadNonceMetadataKey] ||
		metadata[UploadReservationMetadataKey] != wantMetadata[UploadReservationMetadataKey] {
		t.Fatalf("metadata = %#v, want %#v", metadata, wantMetadata)
	}
}

func TestS3MultipartTransportBeginRejectsInvalidReservations(t *testing.T) {
	cases := map[string]struct {
		mutate func(*Reservation)
		want   error
	}{
		"proxy transport":     {mutate: func(r *Reservation) { r.Transport = TransportProxy }, want: ErrUnsupportedTransport},
		"other provider":      {mutate: func(r *Reservation) { r.Provider = "google" }, want: ErrUnsupportedTransport},
		"completed":           {mutate: func(r *Reservation) { r.Status = StatusCompleted }, want: ErrReservationCompleted},
		"aborted":             {mutate: func(r *Reservation) { r.Status = StatusAborted }, want: ErrReservationAborted},
		"expired reservation": {mutate: func(r *Reservation) { r.ExpiresAt = multipartTestNow.Add(-time.Second) }, want: ErrReservationExpired},
		"existing session":    {mutate: func(r *Reservation) { r.ProviderUploadID = "upload-1" }, want: ErrSessionConflict},
		"empty destination":   {mutate: func(r *Reservation) { r.DestinationRef = "" }, want: ErrInvalidReservation},
		"wrong destination":   {mutate: func(r *Reservation) { r.DestinationRef = "docs/other.bin" }, want: ErrInvalidReservation},
		"empty nonce":         {mutate: func(r *Reservation) { r.Nonce = "" }, want: ErrInvalidReservation},
		"invalid plan":        {mutate: func(r *Reservation) { r.PartCount = 0 }, want: ErrInvalidReservation},
		"inconsistent plan":   {mutate: func(r *Reservation) { r.PartSize++ }, want: ErrInvalidReservation},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			client := &fakeS3MultipartClient{}
			transport := newMultipartTestTransport(client)
			reservation := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(10*time.Minute))
			tc.mutate(&reservation)
			if _, err := transport.Begin(t.Context(), reservation); !errors.Is(err, tc.want) {
				t.Fatalf("Begin() error = %v, want %v", err, tc.want)
			}
			if client.beginCalls != 0 {
				t.Fatalf("Begin() made %d provider calls", client.beginCalls)
			}
		})
	}
}

func TestS3MultipartTransportBeginClassifiesProviderErrors(t *testing.T) {
	ambiguous := errors.Join(cloudstorage.ErrMultipartAmbiguous, errors.New("lost response"))
	client := &fakeS3MultipartClient{beginFn: func(context.Context, string, string, map[string]string) (string, error) {
		return "", ambiguous
	}}
	transport := newMultipartTestTransport(client)
	reservation := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(10*time.Minute))
	if _, err := transport.Begin(t.Context(), reservation); !errors.Is(err, ErrAmbiguousOutcome) {
		t.Fatalf("Begin() error = %v, want ErrAmbiguousOutcome", err)
	}

	rejected := &cloudstorage.S3MultipartError{Operation: "initiate", Status: 403, Kind: cloudstorage.ErrMultipartRejected}
	client = &fakeS3MultipartClient{beginFn: func(context.Context, string, string, map[string]string) (string, error) {
		return "", rejected
	}}
	if _, err := newMultipartTestTransport(client).Begin(t.Context(), reservation); !errors.Is(err, cloudstorage.ErrMultipartRejected) {
		t.Fatalf("Begin() error = %v, want provider rejection", err)
	}
}

func TestS3MultipartTransportSignPartSignsExactPartAndCapsExpiry(t *testing.T) {
	reservation := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(120*time.Second))
	reservation.ProviderUploadID = "upload-1"
	var key, uploadID string
	var partNumber int
	var contentLength int64
	var lifetime time.Duration
	client := &fakeS3MultipartClient{presignFn: func(gotKey, gotUploadID string, gotPartNumber int, gotContentLength int64, _ time.Time, gotLifetime time.Duration) (string, error) {
		key, uploadID, partNumber, contentLength, lifetime = gotKey, gotUploadID, gotPartNumber, gotContentLength, gotLifetime
		return "https://signed.example/part", nil
	}}
	transport := newMultipartTestTransport(client)
	signed, err := transport.SignPart(t.Context(), reservation, MultipartSession{ID: "upload-1"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if key != "docs/file.bin" || uploadID != "upload-1" || partNumber != 1 || contentLength != 8<<20 {
		t.Fatalf("signed part = %q %q %d %d", key, uploadID, partNumber, contentLength)
	}
	if lifetime != 120*time.Second || !signed.ExpiresAt.Equal(multipartTestNow.Add(120*time.Second)) || signed.URL != "https://signed.example/part" {
		t.Fatalf("signed = %#v, lifetime %s, want 2m", signed, lifetime)
	}

	last := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(10*time.Minute))
	last.ProviderUploadID = "upload-1"
	if _, err := transport.SignPart(t.Context(), last, MultipartSession{ID: "upload-1"}, 2); err != nil {
		t.Fatal(err)
	}
	if contentLength != 1<<20 {
		t.Fatalf("last part length = %d, want 1 MiB", contentLength)
	}
}

func TestS3MultipartTransportSignPartCapsAtCredentialAndRequirementLifetime(t *testing.T) {
	reservation := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(time.Hour))
	reservation.ProviderUploadID = "upload-1"
	var lifetime time.Duration
	client := &fakeS3MultipartClient{presignFn: func(_, _ string, _ int, _ int64, _ time.Time, gotLifetime time.Duration) (string, error) {
		lifetime = gotLifetime
		return "https://signed.example/part", nil
	}}
	transport := newMultipartTestTransport(client)
	if _, err := transport.SignPart(t.Context(), reservation, MultipartSession{ID: "upload-1"}, 1); err != nil {
		t.Fatal(err)
	}
	if lifetime != MaxPartURLLifetime {
		t.Fatalf("lifetime = %s, want 600s", lifetime)
	}

	expiry := multipartTestNow.Add(30 * time.Second)
	transport.credentialsExpireAt = &expiry
	if _, err := transport.SignPart(t.Context(), reservation, MultipartSession{ID: "upload-1"}, 1); err != nil {
		t.Fatal(err)
	}
	if lifetime != 30*time.Second {
		t.Fatalf("credential-capped lifetime = %s, want 30s", lifetime)
	}
}

func TestS3MultipartTransportSignPartRejectsUnusableLifetimes(t *testing.T) {
	client := &fakeS3MultipartClient{}
	transport := newMultipartTestTransport(client)

	reservation := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(500*time.Millisecond))
	reservation.ProviderUploadID = "upload-1"
	if _, err := transport.SignPart(t.Context(), reservation, MultipartSession{ID: "upload-1"}, 1); !errors.Is(err, ErrReservationExpired) {
		t.Fatalf("sub-second remaining lifetime error = %v, want ErrReservationExpired", err)
	}

	near := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(1500*time.Millisecond))
	near.ProviderUploadID = "upload-1"
	var lifetime time.Duration
	client.presignFn = func(_, _ string, _ int, _ int64, _ time.Time, gotLifetime time.Duration) (string, error) {
		lifetime = gotLifetime
		return "https://signed.example/part", nil
	}
	if _, err := transport.SignPart(t.Context(), near, MultipartSession{ID: "upload-1"}, 1); err != nil {
		t.Fatal(err)
	}
	if lifetime != time.Second {
		t.Fatalf("floored lifetime = %s, want 1s", lifetime)
	}
	if client.presignCalls != 1 {
		t.Fatalf("presign calls = %d, want 1", client.presignCalls)
	}

	expired := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(-time.Second))
	expired.ProviderUploadID = "upload-1"
	completed := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(time.Hour))
	completed.ProviderUploadID = "upload-1"
	completed.Status = StatusCompleted
	for name, tc := range map[string]struct {
		reservation Reservation
		session     MultipartSession
		partNumber  int
		want        error
	}{
		"expired":            {reservation: expired, session: MultipartSession{ID: "upload-1"}, partNumber: 1, want: ErrReservationExpired},
		"completed":          {reservation: completed, session: MultipartSession{ID: "upload-1"}, partNumber: 1, want: ErrReservationCompleted},
		"empty session":      {reservation: near, session: MultipartSession{}, partNumber: 1, want: ErrSessionMissing},
		"mismatched session": {reservation: near, session: MultipartSession{ID: "upload-2"}, partNumber: 1, want: ErrSessionConflict},
		"part zero":          {reservation: near, session: MultipartSession{ID: "upload-1"}, partNumber: 0, want: ErrInvalidReservation},
		"part beyond plan":   {reservation: near, session: MultipartSession{ID: "upload-1"}, partNumber: 3, want: ErrInvalidReservation},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := transport.SignPart(t.Context(), tc.reservation, tc.session, tc.partNumber); !errors.Is(err, tc.want) {
				t.Fatalf("SignPart() error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestS3MultipartTransportListPartsVerifiesProviderPlan(t *testing.T) {
	reservation := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(10*time.Minute))
	reservation.ProviderUploadID = "upload-1"
	expected := multipartTestParts(reservation)
	client := &fakeS3MultipartClient{listFn: func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
		return providerParts(expected), nil
	}}
	transport := newMultipartTestTransport(client)
	listed, err := transport.ListParts(t.Context(), reservation, MultipartSession{ID: "upload-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != len(expected) {
		t.Fatalf("parts = %#v", listed)
	}
	for index := range listed {
		if listed[index] != expected[index] {
			t.Fatalf("part %d = %#v, want %#v", index, listed[index], expected[index])
		}
	}

	cases := map[string][]cloudstorage.S3MultipartPart{
		"missing part": providerParts(expected)[:1],
		"extra part":   append(providerParts(expected), cloudstorage.S3MultipartPart{Number: 3, SizeBytes: 1, ETag: `"e"`}),
		"wrong size":   {{Number: 1, SizeBytes: 7 << 20, ETag: `"e1"`}, {Number: 2, SizeBytes: 1 << 20, ETag: `"e2"`}},
		"reordered":    {{Number: 2, SizeBytes: 1 << 20, ETag: `"e2"`}, {Number: 1, SizeBytes: 8 << 20, ETag: `"e1"`}},
		"missing etag": {{Number: 1, SizeBytes: 8 << 20}, {Number: 2, SizeBytes: 1 << 20, ETag: `"e2"`}},
		"wrong sizes":  {{Number: 1, SizeBytes: 8 << 20, ETag: `"e1"`}, {Number: 2, SizeBytes: 2 << 20, ETag: `"e2"`}},
	}
	for name, providerList := range cases {
		t.Run(name, func(t *testing.T) {
			client.listFn = func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
				return providerList, nil
			}
			if _, err := transport.ListParts(t.Context(), reservation, MultipartSession{ID: "upload-1"}); !errors.Is(err, ErrPartMismatch) {
				t.Fatalf("ListParts() error = %v, want ErrPartMismatch", err)
			}
		})
	}

	client.listFn = func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
		return nil, errors.Join(cloudstorage.ErrMultipartAmbiguous, errors.New("lost"))
	}
	if _, err := transport.ListParts(t.Context(), reservation, MultipartSession{ID: "upload-1"}); !errors.Is(err, ErrAmbiguousOutcome) {
		t.Fatalf("ListParts() error = %v, want ErrAmbiguousOutcome", err)
	}
}

func TestS3MultipartTransportCompleteRequiresAuthorizationAndExactParts(t *testing.T) {
	reservation := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(10*time.Minute))
	reservation.ProviderUploadID = "upload-1"
	parts := multipartTestParts(reservation)
	client := &fakeS3MultipartClient{listFn: listingProvider(parts)}
	transport := newMultipartTestTransport(client)

	if _, err := transport.Complete(t.Context(), reservation, MultipartSession{ID: "upload-1"}, parts); !errors.Is(err, ErrCompletionNotAllowed) {
		t.Fatalf("unauthorized completion error = %v, want ErrCompletionNotAllowed", err)
	}
	authorized := withCompletionAttempt(reservation)
	bad := append([]Part(nil), parts...)
	bad[0].SizeBytes--
	if _, err := transport.Complete(t.Context(), authorized, MultipartSession{ID: "upload-1"}, bad); !errors.Is(err, ErrPartMismatch) {
		t.Fatalf("mismatched parts error = %v, want ErrPartMismatch", err)
	}
	forged := append([]Part(nil), parts...)
	forged[0].ETag = `"forged-browser-etag"`
	if _, err := transport.Complete(t.Context(), authorized, MultipartSession{ID: "upload-1"}, forged); !errors.Is(err, ErrPartMismatch) {
		t.Fatalf("forged provider part error = %v, want ErrPartMismatch", err)
	}
	if client.completeCalls != 0 || client.headCalls != 0 {
		t.Fatalf("provider calls = %d complete, %d head", client.completeCalls, client.headCalls)
	}
	if client.listCalls != 1 {
		t.Fatalf("list calls = %d, want 1 provider re-list for the forged part check", client.listCalls)
	}
}

func TestS3MultipartTransportCompleteRequiresProviderListedParts(t *testing.T) {
	reservation := withCompletionAttempt(newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(10*time.Minute)))
	reservation.ProviderUploadID = "upload-1"
	parts := multipartTestParts(reservation)

	// The caller's list matches the plan but not the provider's authoritative
	// listing: completion must not be attempted from caller-supplied ETags.
	changed := providerParts(parts)
	changed[0].ETag = `"provider-etag"`
	client := &fakeS3MultipartClient{listFn: func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
		return changed, nil
	}}
	if _, err := newMultipartTestTransport(client).Complete(t.Context(), reservation, MultipartSession{ID: "upload-1"}, parts); !errors.Is(err, ErrPartMismatch) {
		t.Fatalf("provider listing mismatch error = %v, want ErrPartMismatch", err)
	}
	if client.completeCalls != 0 || client.headCalls != 0 {
		t.Fatalf("provider calls = %d complete, %d head", client.completeCalls, client.headCalls)
	}

	// A failed provider listing is ambiguous and also prevents a write.
	failing := &fakeS3MultipartClient{listFn: func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
		return nil, errors.Join(cloudstorage.ErrMultipartAmbiguous, errors.New("lost"))
	}}
	if _, err := newMultipartTestTransport(failing).Complete(t.Context(), reservation, MultipartSession{ID: "upload-1"}, parts); !errors.Is(err, ErrAmbiguousOutcome) {
		t.Fatalf("listing failure error = %v, want ErrAmbiguousOutcome", err)
	}
	if failing.completeCalls != 0 {
		t.Fatalf("completion calls = %d, want 0", failing.completeCalls)
	}

	// A session that vanished after an earlier lost completion is reconciled by
	// HEAD; completion is never re-sent.
	missing := &fakeS3MultipartClient{
		listFn: func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
			return nil, &cloudstorage.S3MultipartError{Operation: "list parts", Status: 404, Code: "NoSuchUpload", Kind: cloudstorage.ErrMultipartRejected}
		},
		headFn: func(_ context.Context, key string) (cloudstorage.S3MultipartObject, error) {
			return cloudstorage.S3MultipartObject{Key: key, SizeBytes: reservation.SizeBytes, ContentType: reservation.ContentType, Nonce: reservation.Nonce}, nil
		},
	}
	if _, err := newMultipartTestTransport(missing).Complete(t.Context(), reservation, MultipartSession{ID: "upload-1"}, parts); err != nil {
		t.Fatalf("missing session with matching HEAD error = %v", err)
	}
	if missing.completeCalls != 0 || missing.headCalls != 1 {
		t.Fatalf("missing session calls = %d complete, %d head", missing.completeCalls, missing.headCalls)
	}

	gone := &fakeS3MultipartClient{
		listFn: func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
			return nil, &cloudstorage.S3MultipartError{Operation: "list parts", Status: 404, Code: "NoSuchUpload", Kind: cloudstorage.ErrMultipartRejected}
		},
		headFn: func(context.Context, string) (cloudstorage.S3MultipartObject, error) {
			return cloudstorage.S3MultipartObject{}, &cloudstorage.S3MultipartError{Operation: "HEAD", Status: 404, Kind: cloudstorage.ErrMultipartObjectNotFound}
		},
	}
	if _, err := newMultipartTestTransport(gone).Complete(t.Context(), reservation, MultipartSession{ID: "upload-1"}, parts); !errors.Is(err, ErrAmbiguousOutcome) {
		t.Fatalf("missing session and missing HEAD error = %v, want ErrAmbiguousOutcome", err)
	}
	if gone.completeCalls != 0 {
		t.Fatalf("completion calls = %d, want 0", gone.completeCalls)
	}
}

func TestS3MultipartTransportCompleteChecksDeadlineBeforeProviderWrite(t *testing.T) {
	reservation := withCompletionAttempt(newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(-time.Minute)))
	reservation.ProviderUploadID = "upload-1"
	parts := multipartTestParts(reservation)
	deadline := reservation.CompletionDeadline()
	cases := map[string]time.Time{
		"before deadline": deadline.Add(-time.Second),
		"at deadline":     deadline,
		"after deadline":  deadline.Add(time.Second),
	}
	for name, now := range cases {
		t.Run(name, func(t *testing.T) {
			client := &fakeS3MultipartClient{
				listFn: listingProvider(parts),
				completeFn: func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
					return cloudstorage.S3MultipartResult{ETag: `"final"`}, nil
				},
				headFn: func(_ context.Context, key string) (cloudstorage.S3MultipartObject, error) {
					return cloudstorage.S3MultipartObject{Key: key, SizeBytes: reservation.SizeBytes, ContentType: reservation.ContentType, Nonce: reservation.Nonce}, nil
				},
			}
			transport := newMultipartTestTransport(client)
			transport.now = func() time.Time { return now }
			_, err := transport.Complete(t.Context(), reservation, MultipartSession{ID: "upload-1"}, parts)
			if !now.Before(deadline) {
				if !errors.Is(err, ErrReservationExpired) {
					t.Fatalf("Complete() error = %v, want ErrReservationExpired", err)
				}
				if client.listCalls != 0 || client.completeCalls != 0 || client.headCalls != 0 {
					t.Fatalf("provider calls after deadline = %d list, %d complete, %d head", client.listCalls, client.completeCalls, client.headCalls)
				}
				return
			}
			if err != nil {
				t.Fatalf("Complete() error = %v", err)
			}
			if client.completeCalls != 1 {
				t.Fatalf("completion calls = %d, want 1", client.completeCalls)
			}
		})
	}
}

func TestS3MultipartTransportCompleteRechecksDeadlineAfterProviderListing(t *testing.T) {
	reservation := withCompletionAttempt(newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(-time.Minute)))
	reservation.ProviderUploadID = "upload-1"
	parts := multipartTestParts(reservation)
	current := multipartTestNow.Add(-time.Second)
	client := &fakeS3MultipartClient{
		listFn: func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
			current = multipartTestNow // the listing call crosses the deadline
			return providerParts(parts), nil
		},
		completeFn: func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
			return cloudstorage.S3MultipartResult{ETag: `"final"`}, nil
		},
	}
	transport := newMultipartTestTransport(client)
	transport.now = func() time.Time { return current }
	if _, err := transport.Complete(t.Context(), reservation, MultipartSession{ID: "upload-1"}, parts); !errors.Is(err, ErrReservationExpired) {
		t.Fatalf("Complete() error = %v, want ErrReservationExpired after a slow listing", err)
	}
	if client.listCalls != 1 || client.completeCalls != 0 || client.headCalls != 0 {
		t.Fatalf("provider calls = %d list, %d complete, %d head", client.listCalls, client.completeCalls, client.headCalls)
	}
}

func TestS3MultipartTransportSignPartAdvertisesExactSignedLifetime(t *testing.T) {
	base := multipartTestNow.Add(750 * time.Millisecond)
	reservation := newMultipartTestReservation(t, 9<<20, base.Add(2*time.Hour))
	reservation.ProviderUploadID = "upload-1"
	var signedNow time.Time
	var lifetime time.Duration
	client := &fakeS3MultipartClient{presignFn: func(_ string, _ string, _ int, _ int64, now time.Time, gotLifetime time.Duration) (string, error) {
		signedNow, lifetime = now, gotLifetime
		return "https://signed.example/part", nil
	}}
	transport := newMultipartTestTransport(client)
	transport.now = func() time.Time { return base }
	signed, err := transport.SignPart(t.Context(), reservation, MultipartSession{ID: "upload-1"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	// The presigner stamps X-Amz-Date at whole-second precision, so the
	// advertised expiry must be the exact second the signature starts from.
	if !signedNow.Equal(multipartTestNow) {
		t.Fatalf("presign now = %v, want whole-second %v", signedNow, multipartTestNow)
	}
	if lifetime != MaxPartURLLifetime {
		t.Fatalf("lifetime = %s, want %s", lifetime, MaxPartURLLifetime)
	}
	if !signed.ExpiresAt.Equal(signedNow.Add(lifetime)) {
		t.Fatalf("advertised expiry = %v, want exact %v", signed.ExpiresAt, signedNow.Add(lifetime))
	}
}

func TestS3MultipartTransportCompleteVerifiesHead(t *testing.T) {
	reservation := withCompletionAttempt(newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(10*time.Minute)))
	reservation.ProviderUploadID = "upload-1"
	parts := multipartTestParts(reservation)
	var completedParts []cloudstorage.S3MultipartPart
	client := &fakeS3MultipartClient{
		listFn: listingProvider(parts),
		completeFn: func(_ context.Context, key, uploadID string, gotParts []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
			if key != "docs/file.bin" || uploadID != "upload-1" {
				t.Fatalf("complete destination = %q, %q", key, uploadID)
			}
			completedParts = gotParts
			return cloudstorage.S3MultipartResult{ETag: `"final"`}, nil
		},
		headFn: func(_ context.Context, key string) (cloudstorage.S3MultipartObject, error) {
			if key != "docs/file.bin" {
				t.Fatalf("head key = %q", key)
			}
			return cloudstorage.S3MultipartObject{
				Key: key, SizeBytes: reservation.SizeBytes, ContentType: reservation.ContentType,
				Nonce: reservation.Nonce, ETag: `"final"`,
			}, nil
		},
	}
	transport := newMultipartTestTransport(client)
	metadata, err := transport.Complete(t.Context(), reservation, MultipartSession{ID: "upload-1"}, parts)
	if err != nil {
		t.Fatal(err)
	}
	want := ObjectMetadata{SizeBytes: reservation.SizeBytes, ContentType: reservation.ContentType, Nonce: reservation.Nonce, ETag: `"final"`, ProviderRef: "docs/file.bin"}
	if metadata != want {
		t.Fatalf("metadata = %#v, want %#v", metadata, want)
	}
	if len(completedParts) != len(parts) || completedParts[1].Number != 2 || completedParts[1].SizeBytes != 1<<20 || completedParts[1].ETag != parts[1].ETag {
		t.Fatalf("completed parts = %#v", completedParts)
	}
	if client.listCalls != 1 || client.completeCalls != 1 || client.headCalls != 1 {
		t.Fatalf("provider calls = %d list, %d complete, %d head", client.listCalls, client.completeCalls, client.headCalls)
	}
}

func TestS3MultipartTransportCompleteClassifiesOutcomes(t *testing.T) {
	parts := func(reservation Reservation) []Part { return multipartTestParts(reservation) }
	cases := map[string]struct {
		completeErr error
		head        func(context.Context, string) (cloudstorage.S3MultipartObject, error)
		want        error
		resolved    bool
	}{
		"conflict": {
			completeErr: &cloudstorage.S3MultipartError{Operation: "complete", Status: 412, Kind: cloudstorage.ErrConflict},
			want:        ErrDestinationConflict,
		},
		"conditional unsupported": {
			completeErr: &cloudstorage.S3MultipartError{Operation: "complete", Status: 501, Kind: cloudstorage.ErrConditionalUnsupported},
			want:        ErrConditionalWriteUnsupported,
		},
		"rejected": {
			completeErr: &cloudstorage.S3MultipartError{Operation: "complete", Status: 400, Code: "InvalidPart", Kind: cloudstorage.ErrMultipartRejected},
			want:        ErrCompletionRejected,
		},
		"ambiguous but head verifies": {
			completeErr: errors.Join(cloudstorage.ErrMultipartAmbiguous, errors.New("connection reset")),
			head: func(_ context.Context, key string) (cloudstorage.S3MultipartObject, error) {
				return cloudstorage.S3MultipartObject{Key: key, SizeBytes: 9 << 20, ContentType: "application/octet-stream", Nonce: strings.Repeat("ab", 32)}, nil
			},
			resolved: true,
		},
		"ambiguous and head missing": {
			completeErr: errors.Join(cloudstorage.ErrMultipartAmbiguous, errors.New("connection reset")),
			head: func(context.Context, string) (cloudstorage.S3MultipartObject, error) {
				return cloudstorage.S3MultipartObject{}, &cloudstorage.S3MultipartError{Operation: "HEAD", Status: 404, Kind: cloudstorage.ErrMultipartObjectNotFound}
			},
			want: ErrAmbiguousOutcome,
		},
		"ambiguous and head failed": {
			completeErr: errors.Join(cloudstorage.ErrMultipartAmbiguous, errors.New("connection reset")),
			head: func(context.Context, string) (cloudstorage.S3MultipartObject, error) {
				return cloudstorage.S3MultipartObject{}, errors.New("head failed")
			},
			want: ErrAmbiguousOutcome,
		},
		"ambiguous and metadata mismatch": {
			completeErr: errors.Join(cloudstorage.ErrMultipartAmbiguous, errors.New("connection reset")),
			head: func(_ context.Context, key string) (cloudstorage.S3MultipartObject, error) {
				return cloudstorage.S3MultipartObject{Key: key, SizeBytes: 9 << 20, ContentType: "text/plain", Nonce: strings.Repeat("ab", 32)}, nil
			},
			want: ErrMetadataMismatch,
		},
		"embedded error and head verifies": {
			completeErr: &cloudstorage.S3MultipartError{Operation: "complete", Status: 200, Code: "InternalError", Kind: cloudstorage.ErrMultipartAmbiguous},
			head: func(_ context.Context, key string) (cloudstorage.S3MultipartObject, error) {
				return cloudstorage.S3MultipartObject{Key: key, SizeBytes: 9 << 20, ContentType: "application/octet-stream", Nonce: strings.Repeat("ab", 32)}, nil
			},
			resolved: true,
		},
		"no such upload and head verifies": {
			completeErr: &cloudstorage.S3MultipartError{Operation: "complete", Status: 404, Code: "NoSuchUpload", Kind: cloudstorage.ErrMultipartAmbiguous},
			head: func(_ context.Context, key string) (cloudstorage.S3MultipartObject, error) {
				return cloudstorage.S3MultipartObject{Key: key, SizeBytes: 9 << 20, ContentType: "application/octet-stream", Nonce: strings.Repeat("ab", 32)}, nil
			},
			resolved: true,
		},
		"success but head missing": {
			head: func(context.Context, string) (cloudstorage.S3MultipartObject, error) {
				return cloudstorage.S3MultipartObject{}, &cloudstorage.S3MultipartError{Operation: "HEAD", Status: 404, Kind: cloudstorage.ErrMultipartObjectNotFound}
			},
			want: ErrAmbiguousOutcome,
		},
		"success but metadata mismatch": {
			head: func(_ context.Context, key string) (cloudstorage.S3MultipartObject, error) {
				return cloudstorage.S3MultipartObject{Key: key, SizeBytes: 9 << 20, ContentType: "application/octet-stream", Nonce: "other"}, nil
			},
			want: ErrMetadataMismatch,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			reservation := withCompletionAttempt(newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(10*time.Minute)))
			reservation.ProviderUploadID = "upload-1"
			completeErr := tc.completeErr
			retries := 0
			client := &fakeS3MultipartClient{
				listFn: listingProvider(parts(reservation)),
				completeFn: func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
					retries++
					if completeErr != nil {
						return cloudstorage.S3MultipartResult{}, completeErr
					}
					return cloudstorage.S3MultipartResult{ETag: `"final"`}, nil
				},
				headFn: tc.head,
			}
			metadata, err := newMultipartTestTransport(client).Complete(t.Context(), reservation, MultipartSession{ID: "upload-1"}, parts(reservation))
			if tc.resolved {
				if err != nil || metadata.ProviderRef != "docs/file.bin" {
					t.Fatalf("Complete() = %#v, %v, want resolved metadata", metadata, err)
				}
			} else if !errors.Is(err, tc.want) {
				t.Fatalf("Complete() error = %v, want %v", err, tc.want)
			}
			if retries != 1 {
				t.Fatalf("completion attempts = %d, want exactly 1", retries)
			}
		})
	}
}

func TestS3MultipartTransportAbortOnlyBeforeCompletion(t *testing.T) {
	reservation := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(10*time.Minute))
	reservation.ProviderUploadID = "upload-1"
	client := &fakeS3MultipartClient{abortFn: func(context.Context, string, string) error {
		return nil
	}}
	transport := newMultipartTestTransport(client)
	if err := transport.Abort(t.Context(), reservation, MultipartSession{ID: "upload-1"}); err != nil {
		t.Fatal(err)
	}
	if client.abortCalls != 1 {
		t.Fatalf("abort calls = %d", client.abortCalls)
	}

	attempted := withCompletionAttempt(reservation)
	if err := transport.Abort(t.Context(), attempted, MultipartSession{ID: "upload-1"}); !errors.Is(err, ErrCompletionAttempted) {
		t.Fatalf("abort after attempt error = %v, want ErrCompletionAttempted", err)
	}
	completed := reservation
	completed.Status = StatusCompleted
	if err := transport.Abort(t.Context(), completed, MultipartSession{ID: "upload-1"}); !errors.Is(err, ErrReservationCompleted) {
		t.Fatalf("abort completed error = %v, want ErrReservationCompleted", err)
	}
	if client.abortCalls != 1 {
		t.Fatalf("abort calls after rejected abort = %d", client.abortCalls)
	}

	client.abortFn = func(context.Context, string, string) error {
		return &cloudstorage.S3MultipartError{Operation: "abort", Status: 404, Kind: cloudstorage.ErrMultipartObjectNotFound}
	}
	if err := transport.Abort(t.Context(), reservation, MultipartSession{ID: "upload-1"}); err != nil {
		t.Fatalf("abort missing session error = %v", err)
	}

	client.abortFn = func(context.Context, string, string) error {
		return errors.Join(cloudstorage.ErrMultipartAmbiguous, errors.New("lost"))
	}
	if err := transport.Abort(t.Context(), reservation, MultipartSession{ID: "upload-1"}); !errors.Is(err, ErrAmbiguousOutcome) {
		t.Fatalf("ambiguous abort error = %v, want ErrAmbiguousOutcome", err)
	}
}

func TestS3MultipartTransportStat(t *testing.T) {
	reservation := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(10*time.Minute))
	client := &fakeS3MultipartClient{headFn: func(_ context.Context, key string) (cloudstorage.S3MultipartObject, error) {
		return cloudstorage.S3MultipartObject{Key: key, SizeBytes: 9 << 20, ContentType: "application/octet-stream", Nonce: strings.Repeat("ab", 32), ETag: `"final"`}, nil
	}}
	transport := newMultipartTestTransport(client)
	metadata, err := transport.Stat(t.Context(), reservation)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.SizeBytes != 9<<20 || metadata.ProviderRef != "docs/file.bin" || metadata.Nonce != reservation.Nonce {
		t.Fatalf("metadata = %#v", metadata)
	}

	client.headFn = func(context.Context, string) (cloudstorage.S3MultipartObject, error) {
		return cloudstorage.S3MultipartObject{}, &cloudstorage.S3MultipartError{Operation: "HEAD", Status: 404, Kind: cloudstorage.ErrMultipartObjectNotFound}
	}
	if _, err := transport.Stat(t.Context(), reservation); !errors.Is(err, ErrProviderObjectNotFound) {
		t.Fatalf("missing stat error = %v, want ErrProviderObjectNotFound", err)
	}

	client.headFn = func(context.Context, string) (cloudstorage.S3MultipartObject, error) {
		return cloudstorage.S3MultipartObject{}, errors.Join(cloudstorage.ErrMultipartAmbiguous, errors.New("lost"))
	}
	if _, err := transport.Stat(t.Context(), reservation); !errors.Is(err, ErrAmbiguousOutcome) {
		t.Fatalf("ambiguous stat error = %v, want ErrAmbiguousOutcome", err)
	}
}

func TestS3MultipartTransportRejectsWrongProviderAndPlan(t *testing.T) {
	client := &fakeS3MultipartClient{}
	transport := newMultipartTestTransport(client)
	for name, mutate := range map[string]func(*Reservation){
		"proxy":             func(r *Reservation) { r.Transport = TransportProxy },
		"other provider":    func(r *Reservation) { r.Provider = "dropbox" },
		"empty nonce":       func(r *Reservation) { r.Nonce = "" },
		"wrong key":         func(r *Reservation) { r.DestinationRef = "docs/other.bin" },
		"inconsistent plan": func(r *Reservation) { r.PartSize = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			reservation := newMultipartTestReservation(t, 9<<20, multipartTestNow.Add(time.Hour))
			reservation.ProviderUploadID = "upload-1"
			mutate(&reservation)
			if _, err := transport.SignPart(t.Context(), reservation, MultipartSession{ID: "upload-1"}, 1); err == nil {
				t.Fatal("SignPart() accepted an invalid reservation")
			}
			if _, err := transport.Stat(t.Context(), reservation); err == nil {
				t.Fatal("Stat() accepted an invalid reservation")
			}
			if client.presignCalls+client.headCalls != 0 {
				t.Fatalf("provider calls = %d presign, %d head", client.presignCalls, client.headCalls)
			}
		})
	}
}
