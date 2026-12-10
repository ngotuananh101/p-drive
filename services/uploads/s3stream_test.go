package uploads

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"

	"app/services/cloudstorage"
)

// The window must be a real future instant because the transport derives a
// context deadline from it; the values are still relative and deterministic.
var streamTestNow = time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)

// streamTestSize is large enough to require several multipart parts and to
// exceed the 16 MiB single-request assumption of the superseded plan.
const streamTestSize = int64(20 << 20)

type streamClientFake struct {
	fakeS3MultipartClient

	uploadPartCalls int
	putEmptyCalls   int

	uploadPartFn func(context.Context, string, string, int, int64, io.Reader, time.Time) (cloudstorage.S3MultipartPart, error)
	putEmptyFn   func(context.Context, string, string, map[string]string) error
}

func (f *streamClientFake) UploadMultipartPart(ctx context.Context, key, uploadID string, partNumber int, contentLength int64, body io.Reader, now time.Time) (cloudstorage.S3MultipartPart, error) {
	f.uploadPartCalls++
	if f.uploadPartFn == nil {
		panic("unexpected UploadMultipartPart call")
	}
	return f.uploadPartFn(ctx, key, uploadID, partNumber, contentLength, body, now)
}

func (f *streamClientFake) PutEmptyUpload(ctx context.Context, key, contentType string, metadata map[string]string) error {
	f.putEmptyCalls++
	if f.putEmptyFn == nil {
		panic("unexpected PutEmptyUpload call")
	}
	return f.putEmptyFn(ctx, key, contentType, metadata)
}

type streamBody struct {
	remaining int64
	read      int64
	chunk     int
}

func newStreamBody(size int64) *streamBody {
	return &streamBody{remaining: size, chunk: 13 << 10}
}

func (b *streamBody) Read(buffer []byte) (int, error) {
	if b.remaining == 0 {
		return 0, io.EOF
	}
	if len(buffer) > b.chunk {
		buffer = buffer[:b.chunk]
	}
	if int64(len(buffer)) > b.remaining {
		buffer = buffer[:b.remaining]
	}
	for index := range buffer {
		buffer[index] = 0x5a
	}
	b.remaining -= int64(len(buffer))
	b.read += int64(len(buffer))
	return len(buffer), nil
}

type streamFixture struct {
	t         *testing.T
	transport *S3StreamTransport
	client    *streamClientFake

	reservation Reservation
	clock       time.Time

	events        []string
	uploaded      []cloudstorage.S3MultipartPart
	completeParts []cloudstorage.S3MultipartPart
	forwarded     int64
	maxRead       int

	headObject  cloudstorage.S3MultipartObject
	headErr     error
	putEmptyErr error
}

func newStreamTestReservation(size int64) Reservation {
	attempted := streamTestNow
	return Reservation{
		ID:                  42,
		UserID:              1,
		ConnectionID:        2,
		Provider:            "s3",
		Transport:           TransportProxy,
		ParentRef:           "docs/",
		Name:                "file.bin",
		DestinationRef:      "docs/file.bin",
		SizeBytes:           size,
		ContentType:         "application/octet-stream",
		Nonce:               strings.Repeat("ab", 32),
		Status:              StatusPending,
		CompletionAttempted: &attempted,
		ExpiresAt:           streamTestNow.Add(4 * time.Minute),
		CreatedAt:           streamTestNow,
		UpdatedAt:           streamTestNow,
	}
}

func newStreamTestTransport(client S3StreamClient) *S3StreamTransport {
	transport := NewS3StreamTransport(client)
	transport.now = func(context.Context) time.Time { return streamTestNow }
	return transport
}

func newStreamFixture(t *testing.T, size int64) *streamFixture {
	t.Helper()
	reservation := newStreamTestReservation(size)
	fixture := &streamFixture{
		t:           t,
		reservation: reservation,
		clock:       streamTestNow,
		client:      &streamClientFake{},
	}
	fixture.headObject = cloudstorage.S3MultipartObject{
		Key:         reservation.DestinationRef,
		SizeBytes:   size,
		ContentType: reservation.ContentType,
		Nonce:       reservation.Nonce,
		ETag:        `"object-etag"`,
	}
	fixture.transport = NewS3StreamTransport(fixture.client)
	fixture.transport.now = func(context.Context) time.Time { return fixture.clock }

	fixture.client.beginFn = func(ctx context.Context, key, contentType string, metadata map[string]string) (string, error) {
		fixture.events = append(fixture.events, "begin")
		fixture.assertDeadline(ctx)
		if key != reservation.DestinationRef {
			t.Errorf("begin key = %q, want %q", key, reservation.DestinationRef)
		}
		if contentType != reservation.ContentType {
			t.Errorf("begin content type = %q, want %q", contentType, reservation.ContentType)
		}
		if metadata[UploadNonceMetadataKey] != reservation.Nonce {
			t.Errorf("begin nonce metadata = %q", metadata[UploadNonceMetadataKey])
		}
		if metadata[UploadReservationMetadataKey] != "42" {
			t.Errorf("begin reservation metadata = %q", metadata[UploadReservationMetadataKey])
		}
		return "upload-1", nil
	}
	fixture.client.uploadPartFn = func(ctx context.Context, key, uploadID string, number int, contentLength int64, body io.Reader, now time.Time) (cloudstorage.S3MultipartPart, error) {
		fixture.events = append(fixture.events, "part")
		fixture.assertDeadline(ctx)
		if key != reservation.DestinationRef || uploadID != "upload-1" {
			t.Errorf("part key/upload = %q/%q", key, uploadID)
		}
		if !now.Equal(fixture.clock.UTC()) {
			t.Errorf("part clock = %v, want %v", now, fixture.clock.UTC())
		}
		consumed, err := fixture.consumePart(body)
		if err != nil {
			return cloudstorage.S3MultipartPart{}, fmt.Errorf("%w: part upload request failed", cloudstorage.ErrMultipartAmbiguous)
		}
		if consumed != contentLength {
			t.Errorf("part %d consumed %d bytes, want %d", number, consumed, contentLength)
		}
		part := cloudstorage.S3MultipartPart{Number: number, SizeBytes: contentLength, ETag: fmt.Sprintf(`"etag-%d"`, number)}
		fixture.uploaded = append(fixture.uploaded, part)
		return part, nil
	}
	fixture.client.listFn = func(ctx context.Context, key, uploadID string) ([]cloudstorage.S3MultipartPart, error) {
		fixture.events = append(fixture.events, "list")
		fixture.assertDeadline(ctx)
		return append([]cloudstorage.S3MultipartPart(nil), fixture.uploaded...), nil
	}
	fixture.client.completeFn = func(ctx context.Context, key, uploadID string, parts []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
		fixture.events = append(fixture.events, "complete")
		fixture.assertDeadline(ctx)
		fixture.completeParts = append([]cloudstorage.S3MultipartPart(nil), parts...)
		return cloudstorage.S3MultipartResult{ETag: `"complete-etag"`}, nil
	}
	fixture.client.headFn = func(ctx context.Context, key string) (cloudstorage.S3MultipartObject, error) {
		fixture.events = append(fixture.events, "head")
		fixture.assertDeadline(ctx)
		if fixture.headErr != nil {
			return cloudstorage.S3MultipartObject{}, fixture.headErr
		}
		return fixture.headObject, nil
	}
	return fixture
}

func (f *streamFixture) assertDeadline(ctx context.Context) {
	f.t.Helper()
	deadline, ok := ctx.Deadline()
	if !ok {
		f.t.Error("provider call ran without a bounded context deadline")
		return
	}
	if want := f.reservation.CompletionDeadline(); !deadline.Equal(want) {
		f.t.Errorf("provider call deadline = %v, want %v", deadline, want)
	}
}

func (f *streamFixture) consumePart(body io.Reader) (int64, error) {
	f.t.Helper()
	buffer := make([]byte, 16<<10)
	var consumed int64
	for {
		n, err := body.Read(buffer)
		if n > 0 {
			consumed += int64(n)
			f.forwarded += int64(n)
			if n > f.maxRead {
				f.maxRead = n
			}
		}
		switch {
		case err == io.EOF:
			return consumed, nil
		case err != nil:
			return consumed, err
		}
	}
}

func (f *streamFixture) forbidMultipartCalls() {
	f.t.Helper()
	f.client.beginFn = func(context.Context, string, string, map[string]string) (string, error) {
		f.t.Fatal("multipart begin must not run for a zero-byte write")
		return "", nil
	}
	f.client.uploadPartFn = func(context.Context, string, string, int, int64, io.Reader, time.Time) (cloudstorage.S3MultipartPart, error) {
		f.t.Fatal("part upload must not run for a zero-byte write")
		return cloudstorage.S3MultipartPart{}, nil
	}
	f.client.listFn = func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
		f.t.Fatal("part listing must not run for a zero-byte write")
		return nil, nil
	}
	f.client.completeFn = func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
		f.t.Fatal("completion must not run for a zero-byte write")
		return cloudstorage.S3MultipartResult{}, nil
	}
	f.client.putEmptyFn = func(ctx context.Context, key, contentType string, metadata map[string]string) error {
		f.events = append(f.events, "empty")
		f.assertDeadline(ctx)
		if key != f.reservation.DestinationRef {
			f.t.Errorf("empty write key = %q", key)
		}
		if contentType != f.reservation.ContentType {
			f.t.Errorf("empty write content type = %q", contentType)
		}
		if metadata[UploadNonceMetadataKey] != f.reservation.Nonce {
			f.t.Errorf("empty write nonce = %q", metadata[UploadNonceMetadataKey])
		}
		if metadata[UploadReservationMetadataKey] != "42" {
			f.t.Errorf("empty write reservation = %q", metadata[UploadReservationMetadataKey])
		}
		return f.putEmptyErr
	}
}

func (f *streamFixture) assertEvents(want ...string) {
	f.t.Helper()
	if got := strings.Join(f.events, ","); got != strings.Join(want, ",") {
		f.t.Fatalf("provider call order = %q, want %q", got, strings.Join(want, ","))
	}
}

func (f *streamFixture) assertNoCleanup() {
	f.t.Helper()
	if f.client.abortCalls != 0 {
		f.t.Fatalf("abort calls = %d, want 0", f.client.abortCalls)
	}
}

func TestS3StreamTransportKind(t *testing.T) {
	transport := NewS3StreamTransport(&streamClientFake{})
	if transport.Kind() != TransportProxy {
		t.Fatalf("Kind() = %q, want %q", transport.Kind(), TransportProxy)
	}
}

func TestS3StreamTransportStreamsBoundedMultipartWrite(t *testing.T) {
	fixture := newStreamFixture(t, streamTestSize)
	body := newStreamBody(streamTestSize)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	metadata, err := fixture.transport.Write(t.Context(), fixture.reservation, body)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	want := ObjectMetadata{
		SizeBytes:   streamTestSize,
		ContentType: fixture.reservation.ContentType,
		Nonce:       fixture.reservation.Nonce,
		ETag:        `"object-etag"`,
		ProviderRef: fixture.reservation.DestinationRef,
	}
	if metadata != want {
		t.Fatalf("metadata = %#v, want %#v", metadata, want)
	}

	plan, err := PlanParts(streamTestSize)
	if err != nil {
		t.Fatal(err)
	}
	if len(fixture.uploaded) != plan.PartCount {
		t.Fatalf("uploaded parts = %d, want %d", len(fixture.uploaded), plan.PartCount)
	}
	for index, part := range fixture.uploaded {
		number := index + 1
		if part.Number != number || part.SizeBytes != expectedPartSize(plan, number) || part.ETag == "" {
			t.Fatalf("uploaded part %d = %#v", number, part)
		}
	}
	if len(fixture.completeParts) != len(fixture.uploaded) {
		t.Fatalf("completion parts = %d, want %d", len(fixture.completeParts), len(fixture.uploaded))
	}
	for index := range fixture.uploaded {
		if fixture.completeParts[index] != fixture.uploaded[index] {
			t.Fatalf("completion part %d = %#v, want %#v", index+1, fixture.completeParts[index], fixture.uploaded[index])
		}
	}
	if fixture.forwarded != streamTestSize || body.read != streamTestSize || body.remaining != 0 {
		t.Fatalf("forwarded/read/remaining = %d/%d/%d, want %d", fixture.forwarded, body.read, body.remaining, streamTestSize)
	}
	if fixture.maxRead > 16<<10 {
		t.Fatalf("largest read chunk = %d bytes, want bounded chunks", fixture.maxRead)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > uint64(streamTestSize/2) {
		t.Fatalf("Write() allocated %d bytes for a %d byte upload; the body must stream", allocated, streamTestSize)
	}
	if fixture.client.beginCalls != 1 || fixture.client.listCalls != 1 || fixture.client.completeCalls != 1 || fixture.client.headCalls != 1 {
		t.Fatalf("provider calls begin/list/complete/head = %d/%d/%d/%d", fixture.client.beginCalls, fixture.client.listCalls, fixture.client.completeCalls, fixture.client.headCalls)
	}
	fixture.assertEvents("begin", "part", "part", "part", "list", "complete", "head")
	fixture.assertNoCleanup()
}

func TestS3StreamTransportRejectsExtraBodyByteBeforeCompletion(t *testing.T) {
	fixture := newStreamFixture(t, 64)
	body := newStreamBody(65)
	_, err := fixture.transport.Write(t.Context(), fixture.reservation, body)
	if !errors.Is(err, ErrPartMismatch) {
		t.Fatalf("Write() error = %v, want ErrPartMismatch", err)
	}
	fixture.assertEvents("begin", "part")
	if fixture.client.listCalls != 0 || fixture.client.completeCalls != 0 || fixture.client.headCalls != 0 {
		t.Fatal("provider completion ran for a body longer than the reserved size")
	}
	fixture.assertNoCleanup()
}

func TestS3StreamTransportTreatsShortBodyAsAmbiguous(t *testing.T) {
	fixture := newStreamFixture(t, 64)
	body := newStreamBody(10)
	_, err := fixture.transport.Write(t.Context(), fixture.reservation, body)
	if !errors.Is(err, ErrAmbiguousOutcome) {
		t.Fatalf("Write() error = %v, want ErrAmbiguousOutcome", err)
	}
	if fixture.client.completeCalls != 0 || fixture.client.headCalls != 0 {
		t.Fatal("a short body must never reach completion or verification")
	}
	fixture.assertNoCleanup()
}

func TestS3StreamTransportDetectsUnconsumedPart(t *testing.T) {
	fixture := newStreamFixture(t, 64)
	fixture.client.uploadPartFn = func(ctx context.Context, key, uploadID string, number int, contentLength int64, body io.Reader, now time.Time) (cloudstorage.S3MultipartPart, error) {
		fixture.events = append(fixture.events, "part")
		if _, err := io.CopyN(io.Discard, body, 5); err != nil {
			return cloudstorage.S3MultipartPart{}, err
		}
		return cloudstorage.S3MultipartPart{Number: number, SizeBytes: contentLength, ETag: `"truncated-etag"`}, nil
	}
	body := newStreamBody(64)
	_, err := fixture.transport.Write(t.Context(), fixture.reservation, body)
	if !errors.Is(err, ErrPartMismatch) {
		t.Fatalf("Write() error = %v, want ErrPartMismatch", err)
	}
	if body.read != 5 {
		t.Fatalf("body read = %d bytes, want the 5 bytes the provider consumed (no read-ahead)", body.read)
	}
	if fixture.client.listCalls != 0 || fixture.client.completeCalls != 0 {
		t.Fatal("an unconsumed part must block completion")
	}
	fixture.assertNoCleanup()
}

func TestS3StreamTransportRejectsUnexpectedProviderPart(t *testing.T) {
	cases := map[string]func(number int, contentLength int64) cloudstorage.S3MultipartPart{
		"wrong number": func(number int, contentLength int64) cloudstorage.S3MultipartPart {
			return cloudstorage.S3MultipartPart{Number: number + 1, SizeBytes: contentLength, ETag: `"etag"`}
		},
		"wrong size": func(number int, contentLength int64) cloudstorage.S3MultipartPart {
			return cloudstorage.S3MultipartPart{Number: number, SizeBytes: contentLength - 1, ETag: `"etag"`}
		},
		"missing etag": func(number int, contentLength int64) cloudstorage.S3MultipartPart {
			return cloudstorage.S3MultipartPart{Number: number, SizeBytes: contentLength}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			fixture := newStreamFixture(t, 64)
			fixture.client.uploadPartFn = func(ctx context.Context, key, uploadID string, number int, contentLength int64, body io.Reader, now time.Time) (cloudstorage.S3MultipartPart, error) {
				if _, err := fixture.consumePart(body); err != nil {
					return cloudstorage.S3MultipartPart{}, err
				}
				return mutate(number, contentLength), nil
			}
			_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(64))
			if !errors.Is(err, ErrPartMismatch) {
				t.Fatalf("Write() error = %v, want ErrPartMismatch", err)
			}
			if fixture.client.listCalls != 0 || fixture.client.completeCalls != 0 {
				t.Fatal("an unexpected provider part must block completion")
			}
			fixture.assertNoCleanup()
		})
	}
}

func TestS3StreamTransportRejectsInvalidReservationsBeforeWork(t *testing.T) {
	panicIfCalled := &streamClientFake{}
	transport := NewS3StreamTransport(panicIfCalled)
	transport.now = func(context.Context) time.Time { return streamTestNow }
	reservation := newStreamTestReservation(64)
	completed := reservation
	completed.Status = StatusCompleted
	aborted := reservation
	aborted.Status = StatusAborted
	expired := reservation
	expired.Status = StatusExpired
	unclaimed := reservation
	unclaimed.CompletionAttempted = nil
	cases := map[string]struct {
		reservation Reservation
		body        io.Reader
		want        error
	}{
		"multipart transport": {reservation: func() Reservation {
			value := reservation
			value.Transport = TransportMultipart
			return value
		}(), body: newStreamBody(64), want: ErrUnsupportedTransport},
		"other provider": {reservation: func() Reservation {
			value := reservation
			value.Provider = "dropbox"
			return value
		}(), body: newStreamBody(64), want: ErrUnsupportedTransport},
		"missing destination": {reservation: func() Reservation {
			value := reservation
			value.DestinationRef = ""
			return value
		}(), body: newStreamBody(64), want: ErrInvalidReservation},
		"destination is not the reserved name": {reservation: func() Reservation {
			value := reservation
			value.Name = "other.bin"
			return value
		}(), body: newStreamBody(64), want: ErrInvalidReservation},
		"empty nonce": {reservation: func() Reservation {
			value := reservation
			value.Nonce = ""
			return value
		}(), body: newStreamBody(64), want: ErrInvalidReservation},
		"oversized nonce": {reservation: func() Reservation {
			value := reservation
			value.Nonce = strings.Repeat("a", 129)
			return value
		}(), body: newStreamBody(64), want: ErrInvalidReservation},
		"missing reservation ID": {reservation: func() Reservation {
			value := reservation
			value.ID = 0
			return value
		}(), body: newStreamBody(64), want: ErrInvalidReservation},
		"negative size": {reservation: func() Reservation {
			value := reservation
			value.SizeBytes = -1
			return value
		}(), body: newStreamBody(64), want: ErrInvalidReservation},
		"size over the provider ceiling": {reservation: func() Reservation {
			value := reservation
			value.SizeBytes = cloudstorage.MaxUploadObjectBytes + 1
			return value
		}(), body: newStreamBody(64), want: ErrInvalidReservation},
		"non canonical content type": {reservation: func() Reservation {
			value := reservation
			value.ContentType = "Text/Plain; Charset=UTF-8"
			return value
		}(), body: newStreamBody(64), want: ErrInvalidReservation},
		"completed reservation":  {reservation: completed, body: newStreamBody(64), want: ErrReservationCompleted},
		"aborted reservation":    {reservation: aborted, body: newStreamBody(64), want: ErrReservationAborted},
		"expired reservation":    {reservation: expired, body: newStreamBody(64), want: ErrReservationExpired},
		"completion not claimed": {reservation: unclaimed, body: newStreamBody(64), want: ErrCompletionNotAllowed},
		"missing body":           {reservation: reservation, body: nil, want: ErrInvalidReservation},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			body := test.body
			if body == nil {
				_, err := transport.Write(t.Context(), test.reservation, nil)
				if !errors.Is(err, test.want) {
					t.Fatalf("Write() error = %v, want %v", err, test.want)
				}
				return
			}
			stream := newStreamBody(64)
			_, err := transport.Write(t.Context(), test.reservation, stream)
			if !errors.Is(err, test.want) {
				t.Fatalf("Write() error = %v, want %v", err, test.want)
			}
			if stream.read != 0 {
				t.Fatalf("body was read %d bytes before the reservation was accepted", stream.read)
			}
		})
	}
}

func TestS3StreamTransportRejectsElapsedCompletionDeadline(t *testing.T) {
	transport := NewS3StreamTransport(&streamClientFake{})
	transport.now = func(context.Context) time.Time { return newStreamTestReservation(64).CompletionDeadline() }
	body := newStreamBody(64)
	_, err := transport.Write(t.Context(), newStreamTestReservation(64), body)
	if !errors.Is(err, ErrReservationExpired) {
		t.Fatalf("Write() error = %v, want ErrReservationExpired", err)
	}
	if body.read != 0 {
		t.Fatal("body was read after the completion deadline")
	}
}

func TestS3StreamTransportStopsOnInterceptorErrors(t *testing.T) {
	t.Run("begin cancellation", func(t *testing.T) {
		fixture := newStreamFixture(t, streamTestSize)
		fixture.client.beginFn = func(context.Context, string, string, map[string]string) (string, error) {
			return "", context.Canceled
		}
		_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(streamTestSize))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Write() error = %v, want context.Canceled", err)
		}
		fixture.assertNoCleanup()
	})
	t.Run("part deadline", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		fixture.client.uploadPartFn = func(context.Context, string, string, int, int64, io.Reader, time.Time) (cloudstorage.S3MultipartPart, error) {
			return cloudstorage.S3MultipartPart{}, context.DeadlineExceeded
		}
		_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(64))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Write() error = %v, want context.DeadlineExceeded", err)
		}
		if fixture.client.completeCalls != 0 {
			t.Fatal("completion ran after an interrupted part")
		}
		fixture.assertNoCleanup()
	})
	t.Run("list cancellation", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		fixture.client.listFn = func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
			return nil, context.Canceled
		}
		_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(64))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Write() error = %v, want context.Canceled", err)
		}
		if fixture.client.completeCalls != 0 {
			t.Fatal("completion ran after a canceled part listing")
		}
		fixture.assertNoCleanup()
	})
}

func TestS3StreamTransportChecksDeadlineAroundListing(t *testing.T) {
	t.Run("before listing", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		fixture.client.uploadPartFn = func(ctx context.Context, key, uploadID string, number int, contentLength int64, body io.Reader, now time.Time) (cloudstorage.S3MultipartPart, error) {
			fixture.events = append(fixture.events, "part")
			if _, err := fixture.consumePart(body); err != nil {
				return cloudstorage.S3MultipartPart{}, err
			}
			fixture.clock = fixture.reservation.CompletionDeadline()
			return cloudstorage.S3MultipartPart{Number: number, SizeBytes: contentLength, ETag: `"etag"`}, nil
		}
		_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(64))
		if !errors.Is(err, ErrReservationExpired) {
			t.Fatalf("Write() error = %v, want ErrReservationExpired", err)
		}
		if fixture.client.listCalls != 0 || fixture.client.completeCalls != 0 {
			t.Fatal("provider listing or completion ran after the deadline")
		}
	})
	t.Run("after listing", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		fixture.client.listFn = func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
			fixture.events = append(fixture.events, "list")
			fixture.clock = fixture.reservation.CompletionDeadline()
			return append([]cloudstorage.S3MultipartPart(nil), fixture.uploaded...), nil
		}
		_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(64))
		if !errors.Is(err, ErrReservationExpired) {
			t.Fatalf("Write() error = %v, want ErrReservationExpired", err)
		}
		if fixture.client.completeCalls != 0 || fixture.client.headCalls != 0 {
			t.Fatal("completion ran after the listing crossed the deadline")
		}
	})
}

func TestS3StreamTransportVerifiesAuthoritativeListing(t *testing.T) {
	cases := map[string]func(uploaded []cloudstorage.S3MultipartPart) []cloudstorage.S3MultipartPart{
		"missing part": func(uploaded []cloudstorage.S3MultipartPart) []cloudstorage.S3MultipartPart {
			return uploaded[:len(uploaded)-1]
		},
		"extra part": func(uploaded []cloudstorage.S3MultipartPart) []cloudstorage.S3MultipartPart {
			return append(append([]cloudstorage.S3MultipartPart(nil), uploaded...), cloudstorage.S3MultipartPart{Number: len(uploaded) + 1, SizeBytes: 1, ETag: `"extra"`})
		},
		"wrong size": func(uploaded []cloudstorage.S3MultipartPart) []cloudstorage.S3MultipartPart {
			listed := append([]cloudstorage.S3MultipartPart(nil), uploaded...)
			listed[0].SizeBytes++
			return listed
		},
		"wrong etag": func(uploaded []cloudstorage.S3MultipartPart) []cloudstorage.S3MultipartPart {
			listed := append([]cloudstorage.S3MultipartPart(nil), uploaded...)
			listed[0].ETag = `"different"`
			return listed
		},
		"reordered": func(uploaded []cloudstorage.S3MultipartPart) []cloudstorage.S3MultipartPart {
			listed := append([]cloudstorage.S3MultipartPart(nil), uploaded...)
			listed[0], listed[1] = listed[1], listed[0]
			return listed
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			fixture := newStreamFixture(t, streamTestSize)
			uploaded := fixture.client.listFn
			fixture.client.listFn = func(ctx context.Context, key, uploadID string) ([]cloudstorage.S3MultipartPart, error) {
				parts, err := uploaded(ctx, key, uploadID)
				if err != nil {
					return nil, err
				}
				return mutate(parts), nil
			}
			_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(streamTestSize))
			if !errors.Is(err, ErrPartMismatch) {
				t.Fatalf("Write() error = %v, want ErrPartMismatch", err)
			}
			if fixture.client.completeCalls != 0 {
				t.Fatal("completion ran with a mismatched provider listing")
			}
			fixture.assertNoCleanup()
		})
	}
}

func TestS3StreamTransportMapsCompletionFailures(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"conflict", cloudstorage.ErrConflict, ErrDestinationConflict},
		{"conditional unsupported", cloudstorage.ErrConditionalUnsupported, ErrConditionalWriteUnsupported},
		{"rejected", cloudstorage.ErrMultipartRejected, ErrCompletionRejected},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			fixture := newStreamFixture(t, 64)
			fixture.client.completeFn = func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
				fixture.events = append(fixture.events, "complete")
				return cloudstorage.S3MultipartResult{}, test.err
			}
			_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(64))
			if !errors.Is(err, test.want) {
				t.Fatalf("Write() error = %v, want %v", err, test.want)
			}
			if fixture.client.completeCalls != 1 || fixture.client.headCalls != 0 {
				t.Fatalf("complete/head calls = %d/%d, want 1/0", fixture.client.completeCalls, fixture.client.headCalls)
			}
			fixture.assertNoCleanup()
		})
	}
}

func TestS3StreamTransportReconcilesAmbiguousCompletion(t *testing.T) {
	cases := map[string]error{
		"lost response": fmt.Errorf("%w: completion request failed", cloudstorage.ErrMultipartAmbiguous),
		"embedded 200 error": errors.Join(cloudstorage.ErrMultipartAmbiguous, &cloudstorage.S3MultipartError{
			Operation: "complete", Status: 200, Code: "InternalError", Kind: cloudstorage.ErrMultipartAmbiguous,
		}),
		"no such upload": errors.Join(cloudstorage.ErrMultipartAmbiguous, &cloudstorage.S3MultipartError{
			Operation: "complete", Status: 404, Code: "NoSuchUpload", Kind: cloudstorage.ErrMultipartAmbiguous,
		}),
	}
	for name, completionErr := range cases {
		t.Run(name, func(t *testing.T) {
			fixture := newStreamFixture(t, 64)
			fixture.client.completeFn = func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
				fixture.events = append(fixture.events, "complete")
				return cloudstorage.S3MultipartResult{}, completionErr
			}
			metadata, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(64))
			if err != nil {
				t.Fatalf("Write() error = %v, want a verified object", err)
			}
			if metadata.Nonce != fixture.reservation.Nonce || metadata.SizeBytes != 64 || metadata.ProviderRef != fixture.reservation.DestinationRef {
				t.Fatalf("metadata = %#v", metadata)
			}
			if fixture.client.completeCalls != 1 {
				t.Fatalf("completion attempts = %d, want exactly 1", fixture.client.completeCalls)
			}
			fixture.assertEvents("begin", "part", "list", "complete", "head")
			fixture.assertNoCleanup()
		})
	}

	t.Run("ambiguous object is missing", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		fixture.client.completeFn = func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
			fixture.events = append(fixture.events, "complete")
			return cloudstorage.S3MultipartResult{}, cloudstorage.ErrMultipartAmbiguous
		}
		fixture.headErr = &cloudstorage.S3MultipartError{Operation: "HEAD", Status: 404, Kind: cloudstorage.ErrMultipartObjectNotFound}
		_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(64))
		if !errors.Is(err, ErrAmbiguousOutcome) {
			t.Fatalf("Write() error = %v, want ErrAmbiguousOutcome", err)
		}
		if fixture.client.completeCalls != 1 || fixture.client.listCalls != 1 {
			t.Fatalf("complete/list calls = %d/%d, want 1/1", fixture.client.completeCalls, fixture.client.listCalls)
		}
		fixture.assertNoCleanup()
	})

	t.Run("ambiguous object does not match", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		fixture.client.completeFn = func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
			fixture.events = append(fixture.events, "complete")
			return cloudstorage.S3MultipartResult{}, cloudstorage.ErrMultipartAmbiguous
		}
		fixture.headObject.Nonce = "someone-else"
		_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(64))
		if !errors.Is(err, ErrMetadataMismatch) {
			t.Fatalf("Write() error = %v, want ErrMetadataMismatch", err)
		}
		fixture.assertNoCleanup()
	})
}

func TestS3StreamTransportVerifiesCompletedObject(t *testing.T) {
	cases := map[string]func(object *cloudstorage.S3MultipartObject){
		"nonce":        func(object *cloudstorage.S3MultipartObject) { object.Nonce = "other" },
		"size":         func(object *cloudstorage.S3MultipartObject) { object.SizeBytes++ },
		"content type": func(object *cloudstorage.S3MultipartObject) { object.ContentType = "text/plain" },
		"key":          func(object *cloudstorage.S3MultipartObject) { object.Key = "docs/other.bin" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			fixture := newStreamFixture(t, 64)
			mutate(&fixture.headObject)
			_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(64))
			if !errors.Is(err, ErrMetadataMismatch) {
				t.Fatalf("Write() error = %v, want ErrMetadataMismatch", err)
			}
			fixture.assertNoCleanup()
		})
	}

	t.Run("unreadable head keeps the outcome ambiguous", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		fixture.headErr = errors.New("provider unavailable")
		_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(64))
		if !errors.Is(err, ErrAmbiguousOutcome) {
			t.Fatalf("Write() error = %v, want ErrAmbiguousOutcome", err)
		}
		fixture.assertNoCleanup()
	})
}

func TestS3StreamTransportEmptyWrite(t *testing.T) {
	fixture := newStreamFixture(t, 0)
	fixture.forbidMultipartCalls()
	fixture.headObject.SizeBytes = 0
	body := newStreamBody(0)

	metadata, err := fixture.transport.Write(t.Context(), fixture.reservation, body)
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	want := ObjectMetadata{
		SizeBytes:   0,
		ContentType: fixture.reservation.ContentType,
		Nonce:       fixture.reservation.Nonce,
		ETag:        `"object-etag"`,
		ProviderRef: fixture.reservation.DestinationRef,
	}
	if metadata != want {
		t.Fatalf("metadata = %#v, want %#v", metadata, want)
	}
	if fixture.client.putEmptyCalls != 1 || fixture.client.headCalls != 1 {
		t.Fatalf("empty/head calls = %d/%d, want 1/1", fixture.client.putEmptyCalls, fixture.client.headCalls)
	}
	if fixture.client.beginCalls != 0 || fixture.client.listCalls != 0 || fixture.client.completeCalls != 0 {
		t.Fatal("zero-byte write used multipart completion")
	}
	fixture.assertEvents("empty", "head")
	fixture.assertNoCleanup()
}

func TestS3StreamTransportEmptyWriteRejectsUnexpectedBody(t *testing.T) {
	fixture := newStreamFixture(t, 0)
	fixture.forbidMultipartCalls()
	_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(1))
	if !errors.Is(err, ErrPartMismatch) {
		t.Fatalf("Write() error = %v, want ErrPartMismatch", err)
	}
	if fixture.client.putEmptyCalls != 0 || fixture.client.headCalls != 0 {
		t.Fatal("empty write ran for a body longer than the reserved size")
	}
	fixture.assertNoCleanup()
}

func TestS3StreamTransportEmptyWriteFailures(t *testing.T) {
	t.Run("conflict", func(t *testing.T) {
		fixture := newStreamFixture(t, 0)
		fixture.forbidMultipartCalls()
		fixture.putEmptyErr = cloudstorage.ErrConflict
		_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(0))
		if !errors.Is(err, ErrDestinationConflict) {
			t.Fatalf("Write() error = %v, want ErrDestinationConflict", err)
		}
		if fixture.client.putEmptyCalls != 1 || fixture.client.headCalls != 0 {
			t.Fatalf("empty/head calls = %d/%d, want 1/0", fixture.client.putEmptyCalls, fixture.client.headCalls)
		}
		fixture.assertNoCleanup()
	})
	t.Run("unsupported conditional write", func(t *testing.T) {
		fixture := newStreamFixture(t, 0)
		fixture.forbidMultipartCalls()
		fixture.putEmptyErr = cloudstorage.ErrConditionalUnsupported
		_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(0))
		if !errors.Is(err, ErrConditionalWriteUnsupported) {
			t.Fatalf("Write() error = %v, want ErrConditionalWriteUnsupported", err)
		}
		fixture.assertNoCleanup()
	})
	t.Run("ambiguous success", func(t *testing.T) {
		fixture := newStreamFixture(t, 0)
		fixture.forbidMultipartCalls()
		fixture.putEmptyErr = fmt.Errorf("%w: empty upload request failed", cloudstorage.ErrMultipartAmbiguous)
		metadata, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(0))
		if err != nil {
			t.Fatalf("Write() error = %v, want a verified object", err)
		}
		if metadata.SizeBytes != 0 || metadata.Nonce != fixture.reservation.Nonce {
			t.Fatalf("metadata = %#v", metadata)
		}
		if fixture.client.putEmptyCalls != 1 || fixture.client.headCalls != 1 {
			t.Fatalf("empty/head calls = %d/%d, want 1/1", fixture.client.putEmptyCalls, fixture.client.headCalls)
		}
		fixture.assertEvents("empty", "head")
		fixture.assertNoCleanup()
	})
	t.Run("ambiguous missing object", func(t *testing.T) {
		fixture := newStreamFixture(t, 0)
		fixture.forbidMultipartCalls()
		fixture.putEmptyErr = cloudstorage.ErrMultipartAmbiguous
		fixture.headErr = &cloudstorage.S3MultipartError{Operation: "HEAD", Status: 404, Kind: cloudstorage.ErrMultipartObjectNotFound}
		_, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(0))
		if !errors.Is(err, ErrAmbiguousOutcome) {
			t.Fatalf("Write() error = %v, want ErrAmbiguousOutcome", err)
		}
		fixture.assertNoCleanup()
	})
}

func TestS3StreamTransportStatReadsActualObject(t *testing.T) {
	reservation := newStreamTestReservation(64)
	client := &streamClientFake{}
	client.headFn = func(_ context.Context, key string) (cloudstorage.S3MultipartObject, error) {
		return cloudstorage.S3MultipartObject{Key: key, SizeBytes: 64, ContentType: "application/octet-stream", Nonce: "someone-else", ETag: `"etag"`}, nil
	}
	transport := newStreamTestTransport(client)
	metadata, err := transport.Stat(t.Context(), reservation)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	want := ObjectMetadata{SizeBytes: 64, ContentType: "application/octet-stream", Nonce: "someone-else", ETag: `"etag"`, ProviderRef: reservation.DestinationRef}
	if metadata != want {
		t.Fatalf("Stat() = %#v, want %#v", metadata, want)
	}
	if client.headCalls != 1 || client.beginCalls != 0 {
		t.Fatalf("head/begin calls = %d/%d", client.headCalls, client.beginCalls)
	}
	emptyClient := &streamClientFake{}
	emptyClient.headFn = func(_ context.Context, key string) (cloudstorage.S3MultipartObject, error) {
		return cloudstorage.S3MultipartObject{Key: key, ContentType: "application/octet-stream", Nonce: reservation.Nonce}, nil
	}
	empty, err := newStreamTestTransport(emptyClient).Stat(t.Context(), newStreamTestReservation(0))
	if err != nil || empty.SizeBytes != 0 {
		t.Fatalf("zero-size Stat() = %#v, %v", empty, err)
	}
}

func TestS3StreamTransportStatErrors(t *testing.T) {
	reservation := newStreamTestReservation(64)
	cases := map[string]struct {
		headErr error
		want    error
	}{
		"missing object": {headErr: &cloudstorage.S3MultipartError{Operation: "HEAD", Status: 404, Kind: cloudstorage.ErrMultipartObjectNotFound}, want: ErrProviderObjectNotFound},
		"ambiguous read": {headErr: cloudstorage.ErrMultipartAmbiguous, want: ErrAmbiguousOutcome},
		"rejected read":  {headErr: cloudstorage.ErrMultipartRejected, want: cloudstorage.ErrMultipartRejected},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			client := &streamClientFake{}
			client.headFn = func(context.Context, string) (cloudstorage.S3MultipartObject, error) {
				return cloudstorage.S3MultipartObject{}, test.headErr
			}
			transport := newStreamTestTransport(client)
			_, err := transport.Stat(t.Context(), reservation)
			if !errors.Is(err, test.want) {
				t.Fatalf("Stat() error = %v, want %v", err, test.want)
			}
		})
	}

	t.Run("invalid reservation", func(t *testing.T) {
		client := &streamClientFake{}
		transport := newStreamTestTransport(client)
		invalidReservation := reservation
		invalidReservation.DestinationRef = "docs/other.bin"
		_, err := transport.Stat(t.Context(), invalidReservation)
		if !errors.Is(err, ErrInvalidReservation) {
			t.Fatalf("Stat() error = %v, want ErrInvalidReservation", err)
		}
		if client.headCalls != 0 {
			t.Fatal("Stat() called the provider for an invalid reservation")
		}
	})
}

// streamSignalingBody reports the first read so a fake provider can answer
// before the transport has finished consuming the part, like an early HTTP
// response.
type streamSignalingBody struct {
	inner    io.Reader
	started  chan struct{}
	signaled bool
}

func (b *streamSignalingBody) Read(buffer []byte) (int, error) {
	if !b.signaled {
		b.signaled = true
		close(b.started)
	}
	return b.inner.Read(buffer)
}

// streamSpuriousZeroBody occasionally returns (0, nil), which the io.Reader
// contract allows but does not mean EOF.
type streamSpuriousZeroBody struct {
	inner *streamBody
	zero  bool
}

func (b *streamSpuriousZeroBody) Read(buffer []byte) (int, error) {
	if !b.zero {
		b.zero = true
		return 0, nil
	}
	b.zero = false
	return b.inner.Read(buffer)
}

func TestS3StreamTransportKeepsInterruptedSideEffectsAmbiguous(t *testing.T) {
	t.Run("begin", func(t *testing.T) {
		fixture := newStreamFixture(t, streamTestSize)
		ctx, cancel := context.WithCancel(t.Context())
		fixture.client.beginFn = func(context.Context, string, string, map[string]string) (string, error) {
			fixture.events = append(fixture.events, "begin")
			cancel()
			return "", context.Canceled
		}

		_, err := fixture.transport.Write(ctx, fixture.reservation, newStreamBody(streamTestSize))
		if !errors.Is(err, ErrAmbiguousOutcome) || !errors.Is(err, context.Canceled) {
			t.Fatalf("Write() error = %v, want ambiguous and context.Canceled", err)
		}
		if fixture.client.uploadPartCalls != 0 || fixture.client.listCalls != 0 || fixture.client.completeCalls != 0 || fixture.client.headCalls != 0 {
			t.Fatal("provider work continued after an interrupted initiation")
		}
		fixture.assertNoCleanup()
	})

	t.Run("part", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		ctx, cancel := context.WithCancel(t.Context())
		fixture.client.uploadPartFn = func(ctx context.Context, key, uploadID string, number int, contentLength int64, body io.Reader, now time.Time) (cloudstorage.S3MultipartPart, error) {
			fixture.events = append(fixture.events, "part")
			if _, err := fixture.consumePart(body); err != nil {
				return cloudstorage.S3MultipartPart{}, err
			}
			cancel()
			return cloudstorage.S3MultipartPart{}, context.Canceled
		}

		_, err := fixture.transport.Write(ctx, fixture.reservation, newStreamBody(64))
		if !errors.Is(err, ErrAmbiguousOutcome) || !errors.Is(err, context.Canceled) {
			t.Fatalf("Write() error = %v, want ambiguous and context.Canceled", err)
		}
		if fixture.client.listCalls != 0 || fixture.client.completeCalls != 0 || fixture.client.headCalls != 0 {
			t.Fatal("completion ran after an interrupted part")
		}
		fixture.assertNoCleanup()
	})

	t.Run("completion", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		ctx, cancel := context.WithCancel(t.Context())
		fixture.client.completeFn = func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
			fixture.events = append(fixture.events, "complete")
			cancel()
			return cloudstorage.S3MultipartResult{}, fmt.Errorf("%w: completion request failed", cloudstorage.ErrMultipartAmbiguous)
		}

		_, err := fixture.transport.Write(ctx, fixture.reservation, newStreamBody(64))
		if !errors.Is(err, ErrAmbiguousOutcome) || !errors.Is(err, context.Canceled) {
			t.Fatalf("Write() error = %v, want ambiguous and context.Canceled", err)
		}
		if fixture.client.headCalls != 0 {
			t.Fatal("HEAD ran on a canceled context")
		}
		fixture.assertNoCleanup()
	})

	t.Run("completion transport canceled while the context is usable", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		fixture.client.completeFn = func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
			fixture.events = append(fixture.events, "complete")
			return cloudstorage.S3MultipartResult{}, context.Canceled
		}

		metadata, err := fixture.transport.Write(t.Context(), fixture.reservation, newStreamBody(64))
		if err != nil {
			t.Fatalf("Write() error = %v, want a verified object", err)
		}
		if metadata.Nonce != fixture.reservation.Nonce || metadata.SizeBytes != 64 {
			t.Fatalf("metadata = %#v", metadata)
		}
		if fixture.client.headCalls != 1 {
			t.Fatalf("HEAD calls = %d, want 1", fixture.client.headCalls)
		}
		fixture.assertEvents("begin", "part", "list", "complete", "head")
		fixture.assertNoCleanup()
	})

	t.Run("completion succeeded before cancellation", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		ctx, cancel := context.WithCancel(t.Context())
		fixture.client.completeFn = func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
			fixture.events = append(fixture.events, "complete")
			cancel()
			return cloudstorage.S3MultipartResult{ETag: `"complete-etag"`}, nil
		}

		_, err := fixture.transport.Write(ctx, fixture.reservation, newStreamBody(64))
		if !errors.Is(err, ErrAmbiguousOutcome) || !errors.Is(err, context.Canceled) {
			t.Fatalf("Write() error = %v, want ambiguous and context.Canceled", err)
		}
		if fixture.client.headCalls != 0 {
			t.Fatal("HEAD ran on a canceled context")
		}
		fixture.assertNoCleanup()
	})

	t.Run("empty write", func(t *testing.T) {
		fixture := newStreamFixture(t, 0)
		fixture.forbidMultipartCalls()
		ctx, cancel := context.WithCancel(t.Context())
		fixture.client.putEmptyFn = func(context.Context, string, string, map[string]string) error {
			fixture.events = append(fixture.events, "empty")
			cancel()
			return fmt.Errorf("%w: empty upload request failed", cloudstorage.ErrMultipartAmbiguous)
		}

		_, err := fixture.transport.Write(ctx, fixture.reservation, newStreamBody(0))
		if !errors.Is(err, ErrAmbiguousOutcome) || !errors.Is(err, context.Canceled) {
			t.Fatalf("Write() error = %v, want ambiguous and context.Canceled", err)
		}
		if fixture.client.headCalls != 0 {
			t.Fatal("HEAD ran on a canceled context")
		}
		fixture.assertNoCleanup()
	})
}

func TestS3StreamTransportKeepsReadOnlyListCancellationDefinitive(t *testing.T) {
	t.Run("list reports cancellation", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		ctx, cancel := context.WithCancel(t.Context())
		fixture.client.listFn = func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
			fixture.events = append(fixture.events, "list")
			cancel()
			return nil, context.Canceled
		}

		_, err := fixture.transport.Write(ctx, fixture.reservation, newStreamBody(64))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Write() error = %v, want context.Canceled", err)
		}
		if errors.Is(err, ErrAmbiguousOutcome) {
			t.Fatalf("read-only listing reported ambiguity instead of cancellation: %v", err)
		}
		if fixture.client.completeCalls != 0 || fixture.client.headCalls != 0 {
			t.Fatal("provider completion continued after a canceled listing")
		}
		fixture.assertNoCleanup()
	})

	t.Run("ambiguous list error loses to cancellation", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		ctx, cancel := context.WithCancel(t.Context())
		fixture.client.listFn = func(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
			fixture.events = append(fixture.events, "list")
			cancel()
			return nil, fmt.Errorf("%w: list request failed", cloudstorage.ErrMultipartAmbiguous)
		}

		_, err := fixture.transport.Write(ctx, fixture.reservation, newStreamBody(64))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Write() error = %v, want context.Canceled", err)
		}
		if fixture.client.completeCalls != 0 || fixture.client.headCalls != 0 {
			t.Fatal("provider completion continued after a canceled listing")
		}
		fixture.assertNoCleanup()
	})
}

func TestS3StreamTransportDoesNotTreatNoProgressReadAsEOF(t *testing.T) {
	t.Run("exact body completes", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		body := &streamSpuriousZeroBody{inner: newStreamBody(64)}

		metadata, err := fixture.transport.Write(t.Context(), fixture.reservation, body)
		if err != nil {
			t.Fatalf("Write() error = %v", err)
		}
		if metadata.SizeBytes != 64 || body.inner.remaining != 0 || body.inner.read != 64 {
			t.Fatalf("metadata/remaining/read = %#v/%d/%d", metadata, body.inner.remaining, body.inner.read)
		}
	})

	t.Run("extra byte is rejected", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		body := &streamSpuriousZeroBody{inner: newStreamBody(65)}

		_, err := fixture.transport.Write(t.Context(), fixture.reservation, body)
		if !errors.Is(err, ErrPartMismatch) {
			t.Fatalf("Write() error = %v, want ErrPartMismatch", err)
		}
		if fixture.client.listCalls != 0 || fixture.client.completeCalls != 0 || fixture.client.headCalls != 0 {
			t.Fatal("completion ran for a body longer than the reserved size")
		}
	})

	t.Run("empty write rejects hidden byte", func(t *testing.T) {
		fixture := newStreamFixture(t, 0)
		fixture.forbidMultipartCalls()
		body := &streamSpuriousZeroBody{inner: newStreamBody(1)}

		_, err := fixture.transport.Write(t.Context(), fixture.reservation, body)
		if !errors.Is(err, ErrPartMismatch) {
			t.Fatalf("Write() error = %v, want ErrPartMismatch", err)
		}
		if fixture.client.putEmptyCalls != 0 || fixture.client.headCalls != 0 {
			t.Fatal("empty write ran for a body longer than the reserved size")
		}
		fixture.assertNoCleanup()
	})
}

func TestS3StreamTransportStopsPartReaderAfterEarlyResponse(t *testing.T) {
	fixture := newStreamFixture(t, 1<<20)
	started := make(chan struct{})
	readerDone := make(chan struct{})
	var partReader io.Reader
	body := &streamSignalingBody{inner: newStreamBody(1 << 20), started: started}
	fixture.client.uploadPartFn = func(ctx context.Context, key, uploadID string, number int, contentLength int64, reader io.Reader, now time.Time) (cloudstorage.S3MultipartPart, error) {
		fixture.events = append(fixture.events, "part")
		partReader = reader
		// Like the HTTP transport, keep consuming the request body after the
		// provider answered. The implementation must stop the reader before it
		// returns.
		go func() {
			defer close(readerDone)
			buffer := make([]byte, 1)
			for {
				if _, err := partReader.Read(buffer); err != nil {
					return
				}
			}
		}()
		<-started
		return cloudstorage.S3MultipartPart{Number: number, SizeBytes: contentLength, ETag: fmt.Sprintf(`"etag-%d"`, number)}, nil
	}

	_, err := fixture.transport.Write(t.Context(), fixture.reservation, body)
	if !errors.Is(err, ErrPartMismatch) {
		t.Fatalf("Write() error = %v, want ErrPartMismatch", err)
	}
	<-readerDone
	if n, readErr := partReader.Read(make([]byte, 8)); n != 0 || readErr == nil || errors.Is(readErr, io.EOF) {
		t.Fatalf("read after Write returned = %d, %v; want the stopped-reader error", n, readErr)
	}
	if fixture.client.listCalls != 0 || fixture.client.completeCalls != 0 || fixture.client.headCalls != 0 {
		t.Fatal("an early provider response completed the object")
	}
	fixture.assertNoCleanup()
}

func TestS3StreamTransportKeepsDefinitiveProviderResultsOverCancellation(t *testing.T) {
	t.Run("begin rejection", func(t *testing.T) {
		fixture := newStreamFixture(t, streamTestSize)
		ctx, cancel := context.WithCancel(t.Context())
		fixture.client.beginFn = func(context.Context, string, string, map[string]string) (string, error) {
			fixture.events = append(fixture.events, "begin")
			cancel()
			return "", cloudstorage.ErrMultipartRejected
		}

		_, err := fixture.transport.Write(ctx, fixture.reservation, newStreamBody(streamTestSize))
		if !errors.Is(err, cloudstorage.ErrMultipartRejected) {
			t.Fatalf("Write() error = %v, want the definitive provider rejection", err)
		}
		if errors.Is(err, ErrAmbiguousOutcome) {
			t.Fatalf("definitive begin rejection was reported as ambiguous: %v", err)
		}
		if fixture.client.uploadPartCalls != 0 || fixture.client.listCalls != 0 || fixture.client.completeCalls != 0 || fixture.client.headCalls != 0 {
			t.Fatal("provider work continued after a definitive begin rejection")
		}
		fixture.assertNoCleanup()
	})

	t.Run("begin unsupported conditional", func(t *testing.T) {
		fixture := newStreamFixture(t, streamTestSize)
		ctx, cancel := context.WithCancel(t.Context())
		fixture.client.beginFn = func(context.Context, string, string, map[string]string) (string, error) {
			fixture.events = append(fixture.events, "begin")
			cancel()
			return "", cloudstorage.ErrConditionalUnsupported
		}

		_, err := fixture.transport.Write(ctx, fixture.reservation, newStreamBody(streamTestSize))
		if !errors.Is(err, ErrConditionalWriteUnsupported) {
			t.Fatalf("Write() error = %v, want the definitive unsupported-conditional error", err)
		}
		if errors.Is(err, ErrAmbiguousOutcome) {
			t.Fatalf("definitive unsupported-conditional result was reported as ambiguous: %v", err)
		}
		if fixture.client.uploadPartCalls != 0 || fixture.client.listCalls != 0 || fixture.client.completeCalls != 0 || fixture.client.headCalls != 0 {
			t.Fatal("provider work continued after a definitive begin result")
		}
		fixture.assertNoCleanup()
	})

	t.Run("part conflict with context cause", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		ctx, cancel := context.WithCancel(t.Context())
		fixture.client.uploadPartFn = func(ctx context.Context, key, uploadID string, number int, contentLength int64, body io.Reader, now time.Time) (cloudstorage.S3MultipartPart, error) {
			fixture.events = append(fixture.events, "part")
			if _, err := fixture.consumePart(body); err != nil {
				return cloudstorage.S3MultipartPart{}, err
			}
			cancel()
			return cloudstorage.S3MultipartPart{}, errors.Join(cloudstorage.ErrConflict, context.Canceled)
		}

		_, err := fixture.transport.Write(ctx, fixture.reservation, newStreamBody(64))
		if !errors.Is(err, ErrDestinationConflict) {
			t.Fatalf("Write() error = %v, want the definitive conflict", err)
		}
		if errors.Is(err, ErrAmbiguousOutcome) {
			t.Fatalf("definitive part conflict was reported as ambiguous: %v", err)
		}
		if fixture.client.listCalls != 0 || fixture.client.completeCalls != 0 || fixture.client.headCalls != 0 {
			t.Fatal("provider completion continued after a definitive part conflict")
		}
		fixture.assertNoCleanup()
	})

	t.Run("empty write unsupported conditional", func(t *testing.T) {
		fixture := newStreamFixture(t, 0)
		fixture.forbidMultipartCalls()
		ctx, cancel := context.WithCancel(t.Context())
		fixture.client.putEmptyFn = func(context.Context, string, string, map[string]string) error {
			fixture.events = append(fixture.events, "empty")
			cancel()
			return errors.Join(cloudstorage.ErrConditionalUnsupported, context.Canceled)
		}

		_, err := fixture.transport.Write(ctx, fixture.reservation, newStreamBody(0))
		if !errors.Is(err, ErrConditionalWriteUnsupported) {
			t.Fatalf("Write() error = %v, want the definitive unsupported-conditional error", err)
		}
		if errors.Is(err, ErrAmbiguousOutcome) {
			t.Fatalf("definitive empty-write result was reported as ambiguous: %v", err)
		}
		if fixture.client.headCalls != 0 || fixture.client.putEmptyCalls != 1 {
			t.Fatalf("head/empty calls = %d/%d, want 0/1 (no readback and no retry)", fixture.client.headCalls, fixture.client.putEmptyCalls)
		}
		fixture.assertNoCleanup()
	})

	t.Run("completion rejection with context cause", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		ctx, cancel := context.WithCancel(t.Context())
		fixture.client.completeFn = func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
			fixture.events = append(fixture.events, "complete")
			cancel()
			return cloudstorage.S3MultipartResult{}, errors.Join(cloudstorage.ErrMultipartRejected, context.Canceled)
		}

		_, err := fixture.transport.Write(ctx, fixture.reservation, newStreamBody(64))
		if !errors.Is(err, ErrCompletionRejected) {
			t.Fatalf("Write() error = %v, want the definitive completion rejection", err)
		}
		if errors.Is(err, ErrAmbiguousOutcome) {
			t.Fatalf("definitive completion rejection was reported as ambiguous: %v", err)
		}
		if fixture.client.completeCalls != 1 || fixture.client.headCalls != 0 {
			t.Fatalf("complete/head calls = %d/%d, want 1/0 (no readback and no retry)", fixture.client.completeCalls, fixture.client.headCalls)
		}
		fixture.assertNoCleanup()
	})

	t.Run("completion conflict", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		ctx, cancel := context.WithCancel(t.Context())
		fixture.client.completeFn = func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
			fixture.events = append(fixture.events, "complete")
			cancel()
			return cloudstorage.S3MultipartResult{}, cloudstorage.ErrConflict
		}

		_, err := fixture.transport.Write(ctx, fixture.reservation, newStreamBody(64))
		if !errors.Is(err, ErrDestinationConflict) {
			t.Fatalf("Write() error = %v, want the definitive conflict", err)
		}
		if errors.Is(err, ErrAmbiguousOutcome) {
			t.Fatalf("definitive completion conflict was reported as ambiguous: %v", err)
		}
		if fixture.client.completeCalls != 1 || fixture.client.headCalls != 0 {
			t.Fatalf("complete/head calls = %d/%d, want 1/0", fixture.client.completeCalls, fixture.client.headCalls)
		}
		fixture.assertNoCleanup()
	})

	t.Run("completion unsupported conditional", func(t *testing.T) {
		fixture := newStreamFixture(t, 64)
		ctx, cancel := context.WithCancel(t.Context())
		fixture.client.completeFn = func(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
			fixture.events = append(fixture.events, "complete")
			cancel()
			return cloudstorage.S3MultipartResult{}, cloudstorage.ErrConditionalUnsupported
		}

		_, err := fixture.transport.Write(ctx, fixture.reservation, newStreamBody(64))
		if !errors.Is(err, ErrConditionalWriteUnsupported) {
			t.Fatalf("Write() error = %v, want the definitive unsupported-conditional error", err)
		}
		if errors.Is(err, ErrAmbiguousOutcome) {
			t.Fatalf("definitive completion result was reported as ambiguous: %v", err)
		}
		if fixture.client.completeCalls != 1 || fixture.client.headCalls != 0 {
			t.Fatalf("complete/head calls = %d/%d, want 1/0", fixture.client.completeCalls, fixture.client.headCalls)
		}
		fixture.assertNoCleanup()
	})
}
