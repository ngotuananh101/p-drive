package uploads

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"app/services/cloudstorage"
)

var googleStreamTestNow = time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)

type googleStreamBeginCall struct {
	ParentID    string
	Name        string
	ContentType string
	SizeBytes   int64
	Nonce       string
}

type googleStreamChunkCall struct {
	Start   int64
	Total   int64
	Content []byte
}

type googleStreamClientFake struct {
	t *testing.T

	resolveRootFn func(context.Context) (string, error)
	beginFn       func(context.Context, string, string, string, int64, string) (cloudstorage.GoogleResumableSession, error)
	chunkFn       func(context.Context, cloudstorage.GoogleResumableSession, int64, int64, []byte) (cloudstorage.GoogleChunkResult, error)
	readFn        func(context.Context, string) (cloudstorage.GoogleObject, error)
	findFn        func(context.Context, string) (cloudstorage.GoogleObject, error)

	resolveRootCalls int
	beginCalls       int
	chunkCalls       int
	readCalls        int
	findCalls        int

	events        []string
	beginRequests []googleStreamBeginCall
	chunks        []googleStreamChunkCall
	readIDs       []string
	findNonces    []string
}

func (f *googleStreamClientFake) ResolveRoot(ctx context.Context) (string, error) {
	f.resolveRootCalls++
	f.events = append(f.events, "resolve-root")
	if f.resolveRootFn == nil {
		f.t.Fatalf("unexpected ResolveRoot call")
	}
	return f.resolveRootFn(ctx)
}

func (f *googleStreamClientFake) BeginResumableUpload(ctx context.Context, parentID, name, contentType string, sizeBytes int64, nonce string) (cloudstorage.GoogleResumableSession, error) {
	f.beginCalls++
	f.events = append(f.events, "begin")
	call := googleStreamBeginCall{ParentID: parentID, Name: name, ContentType: contentType, SizeBytes: sizeBytes, Nonce: nonce}
	f.beginRequests = append(f.beginRequests, call)
	if f.beginFn == nil {
		f.t.Fatalf("unexpected BeginResumableUpload call")
	}
	return f.beginFn(ctx, parentID, name, contentType, sizeBytes, nonce)
}

func (f *googleStreamClientFake) UploadResumableChunk(ctx context.Context, session cloudstorage.GoogleResumableSession, start, total int64, chunk []byte) (cloudstorage.GoogleChunkResult, error) {
	f.chunkCalls++
	f.events = append(f.events, "chunk")
	f.chunks = append(f.chunks, googleStreamChunkCall{Start: start, Total: total, Content: bytes.Clone(chunk)})
	if f.chunkFn == nil {
		f.t.Fatalf("unexpected UploadResumableChunk call")
	}
	return f.chunkFn(ctx, session, start, total, chunk)
}

func (f *googleStreamClientFake) ReadGoogleObject(ctx context.Context, id string) (cloudstorage.GoogleObject, error) {
	f.readCalls++
	f.events = append(f.events, "read")
	f.readIDs = append(f.readIDs, id)
	if f.readFn == nil {
		f.t.Fatalf("unexpected ReadGoogleObject call")
	}
	return f.readFn(ctx, id)
}

func (f *googleStreamClientFake) FindGoogleObjectByNonce(ctx context.Context, nonce string) (cloudstorage.GoogleObject, error) {
	f.findCalls++
	f.events = append(f.events, "find")
	f.findNonces = append(f.findNonces, nonce)
	if f.findFn == nil {
		f.t.Fatalf("unexpected FindGoogleObjectByNonce call")
	}
	return f.findFn(ctx, nonce)
}

type googleStreamFixture struct {
	t           *testing.T
	transport   *GoogleStreamTransport
	client      *googleStreamClientFake
	reservation Reservation
	clock       time.Time
	parentID    string

	deadlineChecks bool
}

func newGoogleStreamTestReservation(size int64) Reservation {
	attempted := googleStreamTestNow
	parent := int64(7)
	return Reservation{
		ID:                  42,
		UserID:              1,
		ConnectionID:        2,
		Provider:            "google",
		Transport:           TransportProxy,
		ParentID:            &parent,
		ParentRef:           "parent-1",
		Name:                "file.bin",
		SizeBytes:           size,
		ContentType:         "application/octet-stream",
		Nonce:               strings.Repeat("ab", 32),
		Status:              StatusPending,
		CompletionAttempted: &attempted,
		ExpiresAt:           googleStreamTestNow.Add(4 * time.Minute),
		CreatedAt:           googleStreamTestNow,
		UpdatedAt:           googleStreamTestNow,
	}
}

func googleStreamTestObject(reservation Reservation, parentID, id string) cloudstorage.GoogleObject {
	return cloudstorage.GoogleObject{
		ID:          id,
		Name:        reservation.Name,
		ParentIDs:   []string{parentID},
		SizeBytes:   reservation.SizeBytes,
		HasSize:     true,
		ContentType: reservation.ContentType,
		Nonce:       reservation.Nonce,
	}
}

func newGoogleStreamFixture(t *testing.T, reservation Reservation) *googleStreamFixture {
	t.Helper()
	fixture := &googleStreamFixture{
		t:              t,
		reservation:    reservation,
		clock:          googleStreamTestNow,
		deadlineChecks: true,
	}
	fixture.parentID = reservation.ParentRef
	if fixture.parentID == "" {
		fixture.parentID = "root-id"
	}
	fixture.client = &googleStreamClientFake{t: t}
	fixture.client.resolveRootFn = func(ctx context.Context) (string, error) {
		fixture.assertDeadline(ctx)
		return "root-id", nil
	}
	fixture.client.beginFn = func(ctx context.Context, parentID, name, contentType string, sizeBytes int64, nonce string) (cloudstorage.GoogleResumableSession, error) {
		fixture.assertDeadline(ctx)
		return cloudstorage.GoogleResumableSession{}, nil
	}
	fixture.client.chunkFn = func(ctx context.Context, session cloudstorage.GoogleResumableSession, start, total int64, chunk []byte) (cloudstorage.GoogleChunkResult, error) {
		fixture.assertDeadline(ctx)
		if start+int64(len(chunk)) == total {
			return cloudstorage.GoogleChunkResult{FileID: "file-1"}, nil
		}
		return cloudstorage.GoogleChunkResult{}, nil
	}
	fixture.client.readFn = func(ctx context.Context, id string) (cloudstorage.GoogleObject, error) {
		fixture.assertDeadline(ctx)
		return googleStreamTestObject(reservation, fixture.parentID, id), nil
	}
	fixture.client.findFn = func(ctx context.Context, nonce string) (cloudstorage.GoogleObject, error) {
		return googleStreamTestObject(reservation, fixture.parentID, "file-1"), nil
	}
	fixture.transport = NewGoogleStreamTransport(fixture.client)
	fixture.transport.now = func(context.Context) time.Time { return fixture.clock }
	return fixture
}

func (f *googleStreamFixture) assertDeadline(ctx context.Context) {
	if !f.deadlineChecks {
		return
	}
	deadline, ok := ctx.Deadline()
	if !ok || !deadline.Equal(f.reservation.CompletionDeadline()) {
		f.t.Errorf("context deadline = %v, %v; want %v", deadline, ok, f.reservation.CompletionDeadline())
	}
}

func (f *googleStreamFixture) assertNoCalls() {
	f.t.Helper()
	if len(f.client.events) != 0 {
		f.t.Fatalf("unexpected provider calls: %v", f.client.events)
	}
}

type googleStreamBody struct {
	remaining int64
	read      int64
	requested int
	onRead    func()
}

func newGoogleStreamBody(size int64) *googleStreamBody {
	return &googleStreamBody{remaining: size}
}

func (b *googleStreamBody) Read(buffer []byte) (int, error) {
	if len(buffer) > b.requested {
		b.requested = len(buffer)
	}
	if b.remaining == 0 {
		return 0, io.EOF
	}
	if int64(len(buffer)) > b.remaining {
		buffer = buffer[:b.remaining]
	}
	for index := range buffer {
		buffer[index] = byte('a' + (b.read+int64(index))%26)
	}
	b.remaining -= int64(len(buffer))
	b.read += int64(len(buffer))
	if b.onRead != nil {
		b.onRead()
	}
	return len(buffer), nil
}

type googleStreamPanicBody struct{ t *testing.T }

func (b googleStreamPanicBody) Read([]byte) (int, error) {
	b.t.Error("body was read before validation")
	return 0, io.EOF
}

type googleStreamErrorBody struct{ err error }

func (b googleStreamErrorBody) Read([]byte) (int, error) { return 0, b.err }

type googleStreamZeroReadBody struct{ reads int }

func (b *googleStreamZeroReadBody) Read([]byte) (int, error) {
	b.reads++
	return 0, nil
}

type googleStreamZeroThenEOFBody struct{ zeroReads int }

func (b *googleStreamZeroThenEOFBody) Read([]byte) (int, error) {
	if b.zeroReads > 0 {
		b.zeroReads--
		return 0, nil
	}
	return 0, io.EOF
}

type googleStreamHTTPTestTransport struct {
	t     *testing.T
	steps []func(*http.Request) (*http.Response, error)
	calls []string
}

func (s *googleStreamHTTPTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	s.calls = append(s.calls, request.Method+" "+request.URL.Path)
	if len(s.calls) > len(s.steps) {
		s.t.Fatalf("unexpected production request: %s %s", request.Method, request.URL)
	}
	return s.steps[len(s.calls)-1](request)
}

func googleStreamHTTPTestResponse(status int, body string, headers map[string]string) *http.Response {
	header := make(http.Header)
	for name, value := range headers {
		header.Set(name, value)
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}
}

func googleStreamTestJSONObject(reservation Reservation, id string) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"parents":[%q],"size":%q,"mimeType":%q,"appProperties":{%q:%q}}`,
		id, reservation.Name, reservation.ParentRef, fmt.Sprintf("%d", reservation.SizeBytes),
		reservation.ContentType, cloudstorage.GoogleUploadNonceProperty, reservation.Nonce)
}

func TestGoogleStreamTransportKind(t *testing.T) {
	var transport StreamTransport = NewGoogleStreamTransport(&googleStreamClientFake{t: t})
	if transport.Kind() != TransportProxy {
		t.Fatalf("Kind() = %q, want proxy", transport.Kind())
	}
}

// A Google proxy reservation is bounded by the adapter's own resumable-request
// limits, not by the S3-compatible shared object ceiling applied to S3 uploads.
func TestGoogleStreamTransportAcceptsSizesAboveTheSharedObjectCeiling(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1)
	reservation.SizeBytes = cloudstorage.MaxUploadObjectBytes + 1
	fixture := newGoogleStreamFixture(t, reservation)

	if err := fixture.transport.validateReservation(reservation); err != nil {
		t.Fatalf("validateReservation() error = %v, want the shared object ceiling ignored", err)
	}
	fixture.assertNoCalls()
}

func TestGoogleStreamTransportWriteValidation(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*Reservation)
		body   io.Reader
		want   error
	}{
		{"wrong provider", func(r *Reservation) { r.Provider = "s3" }, googleStreamPanicBody{t}, ErrUnsupportedTransport},
		{"wrong transport", func(r *Reservation) { r.Transport = TransportMultipart }, googleStreamPanicBody{t}, ErrUnsupportedTransport},
		{"missing body", func(*Reservation) {}, nil, ErrInvalidReservation},
		{"missing claim", func(r *Reservation) { r.CompletionAttempted = nil }, googleStreamPanicBody{t}, ErrCompletionNotAllowed},
		{"completed", func(r *Reservation) { r.Status = StatusCompleted }, googleStreamPanicBody{t}, ErrReservationCompleted},
		{"aborted", func(r *Reservation) { r.Status = StatusAborted }, googleStreamPanicBody{t}, ErrReservationAborted},
		{"expired status", func(r *Reservation) { r.Status = StatusExpired }, googleStreamPanicBody{t}, ErrReservationExpired},
		{"missing id", func(r *Reservation) { r.ID = 0 }, googleStreamPanicBody{t}, ErrInvalidReservation},
		{"empty nonce", func(r *Reservation) { r.Nonce = "" }, googleStreamPanicBody{t}, ErrInvalidReservation},
		{"invalid nonce", func(r *Reservation) { r.Nonce = "bad'nonce" }, googleStreamPanicBody{t}, ErrInvalidReservation},
		{"negative size", func(r *Reservation) { r.SizeBytes = -1 }, googleStreamPanicBody{t}, ErrInvalidReservation},
		{"empty content type", func(r *Reservation) { r.ContentType = "" }, googleStreamPanicBody{t}, ErrInvalidReservation},
		{"non-canonical content type", func(r *Reservation) { r.ContentType = "text/plain;charset=utf-8" }, googleStreamPanicBody{t}, ErrInvalidReservation},
		{"invalid name", func(r *Reservation) { r.Name = "a/b" }, googleStreamPanicBody{t}, ErrInvalidReservation},
		{"dot name", func(r *Reservation) { r.Name = "." }, googleStreamPanicBody{t}, ErrInvalidReservation},
		{"destination ref", func(r *Reservation) { r.DestinationRef = "file-1" }, googleStreamPanicBody{t}, ErrInvalidReservation},
		{"root alias parent", func(r *Reservation) { r.ParentRef = "root" }, googleStreamPanicBody{t}, ErrInvalidReservation},
		{"invalid parent", func(r *Reservation) { r.ParentRef = "a/b" }, googleStreamPanicBody{t}, ErrInvalidReservation},
	} {
		t.Run(test.name, func(t *testing.T) {
			reservation := newGoogleStreamTestReservation(1)
			test.mutate(&reservation)
			fixture := newGoogleStreamFixture(t, reservation)
			_, err := fixture.transport.Write(t.Context(), reservation, test.body)
			if test.want == nil {
				if err != nil {
					t.Fatalf("Write() error = %v", err)
				}
				return
			}
			if !errors.Is(err, test.want) {
				t.Fatalf("Write() error = %v, want %v", err, test.want)
			}
			fixture.assertNoCalls()
		})
	}
}

func TestGoogleStreamTransportWriteDeadlineBeforeBody(t *testing.T) {
	for _, clock := range []time.Time{
		newGoogleStreamTestReservation(1).CompletionDeadline(),
		newGoogleStreamTestReservation(1).CompletionDeadline().Add(time.Second),
	} {
		reservation := newGoogleStreamTestReservation(1)
		fixture := newGoogleStreamFixture(t, reservation)
		fixture.clock = clock
		_, err := fixture.transport.Write(t.Context(), reservation, googleStreamPanicBody{t})
		if !errors.Is(err, ErrReservationExpired) {
			t.Fatalf("Write() error = %v, want ErrReservationExpired", err)
		}
		fixture.assertNoCalls()
	}
}

func TestGoogleStreamTransportWriteZeroByteFailsClosed(t *testing.T) {
	reservation := newGoogleStreamTestReservation(0)
	fixture := newGoogleStreamFixture(t, reservation)
	_, err := fixture.transport.Write(t.Context(), reservation, googleStreamPanicBody{t})
	if !errors.Is(err, ErrGoogleZeroByteUnsupported) {
		t.Fatalf("Write() error = %v, want ErrGoogleZeroByteUnsupported", err)
	}
	fixture.assertNoCalls()
}

func TestGoogleStreamTransportWriteStreamsBoundedChunks(t *testing.T) {
	const size = 2*cloudstorage.GoogleStreamChunkBytes + 86016
	reservation := newGoogleStreamTestReservation(size)
	reservation.ParentID = nil
	reservation.ParentRef = ""
	fixture := newGoogleStreamFixture(t, reservation)
	body := newGoogleStreamBody(size)

	metadata, err := fixture.transport.Write(t.Context(), reservation, body)
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if metadata.SizeBytes != size || metadata.ContentType != reservation.ContentType ||
		metadata.Nonce != reservation.Nonce || metadata.ProviderRef != "file-1" {
		t.Fatalf("metadata = %+v", metadata)
	}
	if want := []string{"resolve-root", "begin", "chunk", "chunk", "chunk", "read"}; !googleStreamEqualStrings(fixture.client.events, want) {
		t.Fatalf("events = %v, want %v", fixture.client.events, want)
	}
	if len(fixture.client.beginRequests) != 1 {
		t.Fatalf("begin calls = %d", len(fixture.client.beginRequests))
	}
	begin := fixture.client.beginRequests[0]
	if begin.ParentID != "root-id" || begin.Name != reservation.Name || begin.ContentType != reservation.ContentType ||
		begin.SizeBytes != size || begin.Nonce != reservation.Nonce {
		t.Fatalf("begin = %+v", begin)
	}
	wantSizes := []int64{cloudstorage.GoogleStreamChunkBytes, cloudstorage.GoogleStreamChunkBytes, 86016}
	wantStarts := []int64{0, cloudstorage.GoogleStreamChunkBytes, 2 * cloudstorage.GoogleStreamChunkBytes}
	if len(fixture.client.chunks) != len(wantSizes) {
		t.Fatalf("chunks = %d, want %d", len(fixture.client.chunks), len(wantSizes))
	}
	for index, call := range fixture.client.chunks {
		if call.Start != wantStarts[index] || call.Total != size || int64(len(call.Content)) != wantSizes[index] {
			t.Fatalf("chunk %d = start %d total %d len %d", index, call.Start, call.Total, len(call.Content))
		}
	}
	if body.requested > int(cloudstorage.GoogleStreamChunkBytes) {
		t.Fatalf("body was read in %d byte requests; want at most %d", body.requested, cloudstorage.GoogleStreamChunkBytes)
	}
	if len(fixture.client.readIDs) != 1 || fixture.client.readIDs[0] != "file-1" {
		t.Fatalf("read IDs = %v", fixture.client.readIDs)
	}
	if fixture.client.findCalls != 0 {
		t.Fatal("successful write must not reconcile by nonce")
	}
}

func TestGoogleStreamTransportWriteUsesFolderParent(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1)
	fixture := newGoogleStreamFixture(t, reservation)
	_, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(1))
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if fixture.client.resolveRootCalls != 0 {
		t.Fatal("folder parent must not resolve the root")
	}
	if len(fixture.client.beginRequests) != 1 || fixture.client.beginRequests[0].ParentID != "parent-1" {
		t.Fatalf("begin = %+v", fixture.client.beginRequests)
	}
}

func TestGoogleStreamTransportWriteSingleChunkBoundaries(t *testing.T) {
	for _, size := range []int64{1, cloudstorage.GoogleStreamChunkBytes, cloudstorage.GoogleStreamChunkBytes + 1} {
		t.Run(fmt.Sprintf("size-%d", size), func(t *testing.T) {
			reservation := newGoogleStreamTestReservation(size)
			fixture := newGoogleStreamFixture(t, reservation)
			if _, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(size)); err != nil {
				t.Fatalf("Write(%d) error = %v", size, err)
			}
			wantChunks := 1
			if size > cloudstorage.GoogleStreamChunkBytes {
				wantChunks = 2
			}
			if len(fixture.client.chunks) != wantChunks {
				t.Fatalf("chunks = %d, want %d", len(fixture.client.chunks), wantChunks)
			}
			last := fixture.client.chunks[len(fixture.client.chunks)-1]
			if last.Start+int64(len(last.Content)) != size || last.Total != size {
				t.Fatalf("last chunk = start %d len %d total %d, want total %d", last.Start, len(last.Content), last.Total, size)
			}
		})
	}
}

func TestGoogleStreamTransportWriteShortBodyNeverCompletes(t *testing.T) {
	for _, test := range []struct {
		name     string
		declared int64
		actual   int64
		chunks   int
	}{
		{"short first chunk", 300 << 10, 200 << 10, 0},
		{"short final chunk", 300 << 10, 270 << 10, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			reservation := newGoogleStreamTestReservation(test.declared)
			fixture := newGoogleStreamFixture(t, reservation)
			_, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(test.actual))
			if !errors.Is(err, ErrPartMismatch) {
				t.Fatalf("Write() error = %v, want ErrPartMismatch", err)
			}
			if len(fixture.client.chunks) != test.chunks {
				t.Fatalf("chunks = %d, want %d", len(fixture.client.chunks), test.chunks)
			}
			if fixture.client.readCalls != 0 || fixture.client.findCalls != 0 {
				t.Fatal("short body must not read back or reconcile")
			}
		})
	}
}

func TestGoogleStreamTransportWriteBodyReadErrorNeverCompletes(t *testing.T) {
	reservation := newGoogleStreamTestReservation(300 << 10)
	fixture := newGoogleStreamFixture(t, reservation)
	body := io.MultiReader(bytes.NewReader(make([]byte, 100<<10)), googleStreamErrorBody{err: errors.New("read failed")})
	_, err := fixture.transport.Write(t.Context(), reservation, body)
	if !errors.Is(err, ErrPartMismatch) {
		t.Fatalf("Write() error = %v, want ErrPartMismatch", err)
	}
	if fixture.client.chunkCalls != 0 || fixture.client.readCalls != 0 {
		t.Fatal("a body read error must not complete the upload")
	}
}

func TestGoogleStreamTransportWriteExtraBodyNeverCompletes(t *testing.T) {
	for _, test := range []struct {
		name     string
		declared int64
		actual   int64
		chunks   int
	}{
		{"extra after final", 1, 2, 0},
		{"extra after first chunk", 300 << 10, (300 << 10) + 1, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			reservation := newGoogleStreamTestReservation(test.declared)
			fixture := newGoogleStreamFixture(t, reservation)
			_, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(test.actual))
			if !errors.Is(err, ErrPartMismatch) {
				t.Fatalf("Write() error = %v, want ErrPartMismatch", err)
			}
			if len(fixture.client.chunks) != test.chunks {
				t.Fatalf("chunks = %d, want %d", len(fixture.client.chunks), test.chunks)
			}
			if fixture.client.readCalls != 0 || fixture.client.findCalls != 0 {
				t.Fatal("an oversized body must not be completed")
			}
		})
	}
}

func TestGoogleStreamTransportWriteNonFinalAmbiguityDoesNotRetry(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
	}{
		{"ambiguous", cloudstorage.ErrGoogleStreamAmbiguous},
		{"redirect", cloudstorage.ErrGoogleStreamRedirect},
	} {
		t.Run(test.name, func(t *testing.T) {
			reservation := newGoogleStreamTestReservation(2 * cloudstorage.GoogleStreamChunkBytes)
			fixture := newGoogleStreamFixture(t, reservation)
			fixture.client.chunkFn = func(context.Context, cloudstorage.GoogleResumableSession, int64, int64, []byte) (cloudstorage.GoogleChunkResult, error) {
				return cloudstorage.GoogleChunkResult{}, test.err
			}
			_, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(reservation.SizeBytes))
			if !errors.Is(err, ErrAmbiguousOutcome) {
				t.Fatalf("Write() error = %v, want ErrAmbiguousOutcome", err)
			}
			if fixture.client.chunkCalls != 1 {
				t.Fatalf("chunk calls = %d, want 1 (no retry)", fixture.client.chunkCalls)
			}
			if fixture.client.findCalls != 0 || fixture.client.readCalls != 0 {
				t.Fatal("non-final ambiguity must not be treated as a completed object")
			}
		})
	}
}

func TestGoogleStreamTransportWriteEarlyCompletionFailsClosed(t *testing.T) {
	reservation := newGoogleStreamTestReservation(2 * cloudstorage.GoogleStreamChunkBytes)
	fixture := newGoogleStreamFixture(t, reservation)
	fixture.client.chunkFn = func(context.Context, cloudstorage.GoogleResumableSession, int64, int64, []byte) (cloudstorage.GoogleChunkResult, error) {
		return cloudstorage.GoogleChunkResult{FileID: "file-1"}, nil
	}
	_, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(reservation.SizeBytes))
	if !errors.Is(err, ErrAmbiguousOutcome) {
		t.Fatalf("Write() error = %v, want ErrAmbiguousOutcome", err)
	}
	if fixture.client.chunkCalls != 1 {
		t.Fatalf("chunk calls = %d, want 1", fixture.client.chunkCalls)
	}
}

func TestGoogleStreamTransportWriteFinalContextCancellationPreservesAmbiguity(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			reservation := newGoogleStreamTestReservation(1)
			fixture := newGoogleStreamFixture(t, reservation)
			fixture.client.chunkFn = func(context.Context, cloudstorage.GoogleResumableSession, int64, int64, []byte) (cloudstorage.GoogleChunkResult, error) {
				return cloudstorage.GoogleChunkResult{}, cause
			}
			_, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(1))
			if !errors.Is(err, ErrAmbiguousOutcome) {
				t.Fatalf("Write() error = %v, want ErrAmbiguousOutcome", err)
			}
			if !errors.Is(err, cause) {
				t.Fatalf("Write() error = %v, want cause %v", err, cause)
			}
			if fixture.client.chunkCalls != 1 || fixture.client.findCalls != 0 || fixture.client.readCalls != 0 {
				t.Fatalf("calls = chunk %d, find %d, read %d; want 1, 0, 0", fixture.client.chunkCalls, fixture.client.findCalls, fixture.client.readCalls)
			}

			// A later fresh-context Stat is the only reconciliation path.
			metadata, err := fixture.transport.Stat(t.Context(), reservation)
			if err != nil {
				t.Fatalf("Stat() error = %v", err)
			}
			if metadata.ProviderRef != "file-1" {
				t.Fatalf("Stat() provider ref = %q", metadata.ProviderRef)
			}
			if fixture.client.findCalls != 1 || fixture.client.chunkCalls != 1 {
				t.Fatalf("calls after Stat = chunk %d, find %d; want 1, 1", fixture.client.chunkCalls, fixture.client.findCalls)
			}
		})
	}
}

func TestGoogleStreamTransportWriteAllowsBoundedZeroByteEOFPolls(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1)
	fixture := newGoogleStreamFixture(t, reservation)
	body := io.MultiReader(bytes.NewReader([]byte{'x'}), &googleStreamZeroThenEOFBody{zeroReads: 2})
	if _, err := fixture.transport.Write(t.Context(), reservation, body); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if fixture.client.chunkCalls != 1 || fixture.client.readCalls != 1 {
		t.Fatalf("calls = chunk %d, read %d; want 1, 1", fixture.client.chunkCalls, fixture.client.readCalls)
	}
}

func TestGoogleStreamTransportWriteBoundsZeroByteEOFPolls(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1)
	fixture := newGoogleStreamFixture(t, reservation)
	zero := &googleStreamZeroReadBody{}
	body := io.MultiReader(bytes.NewReader([]byte{'x'}), zero)
	_, err := fixture.transport.Write(t.Context(), reservation, body)
	if !errors.Is(err, ErrPartMismatch) {
		t.Fatalf("Write() error = %v, want ErrPartMismatch", err)
	}
	if zero.reads != googleStreamMaxEmptyReads {
		t.Fatalf("zero-byte reads = %d, want %d", zero.reads, googleStreamMaxEmptyReads)
	}
	if fixture.client.chunkCalls != 0 {
		t.Fatalf("chunk calls = %d, want 0", fixture.client.chunkCalls)
	}
}

func TestGoogleStreamProductionWrapperFinalContextCancellationAndLaterStat(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1)
	objectJSON := googleStreamTestJSONObject(reservation, "file-1")
	transport := &googleStreamHTTPTestTransport{t: t}
	transport.steps = []func(*http.Request) (*http.Response, error){
		func(request *http.Request) (*http.Response, error) {
			if request.Method != http.MethodPost || request.URL.Path != "/upload/drive/v3/files" {
				t.Fatalf("unexpected initiation: %s %s", request.Method, request.URL)
			}
			return googleStreamHTTPTestResponse(http.StatusOK, "", map[string]string{
				"Location": "https://www.googleapis.com/upload/drive/v3/files?uploadType=resumable&upload_id=production-token",
			}), nil
		},
		func(request *http.Request) (*http.Response, error) {
			if request.Method != http.MethodPut || request.URL.Path != "/upload/drive/v3/files" {
				t.Fatalf("unexpected final chunk: %s %s", request.Method, request.URL)
			}
			return nil, context.Canceled
		},
		func(request *http.Request) (*http.Response, error) {
			if request.Method != http.MethodGet || request.URL.Path != "/drive/v3/files" {
				t.Fatalf("unexpected nonce query: %s %s", request.Method, request.URL)
			}
			return googleStreamHTTPTestResponse(http.StatusOK, `{"files":[`+objectJSON+`],"incompleteSearch":false}`, nil), nil
		},
		func(request *http.Request) (*http.Response, error) {
			if request.Method != http.MethodGet || request.URL.Path != "/drive/v3/files/file-1" {
				t.Fatalf("unexpected readback: %s %s", request.Method, request.URL)
			}
			return googleStreamHTTPTestResponse(http.StatusOK, objectJSON, nil), nil
		},
	}
	client, err := cloudstorage.NewGoogleStreamClient(&http.Client{Transport: transport}, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	proxy := NewGoogleStreamTransport(client)
	proxy.now = func(context.Context) time.Time { return googleStreamTestNow }
	_, err = proxy.Write(t.Context(), reservation, strings.NewReader("x"))
	if !errors.Is(err, ErrAmbiguousOutcome) {
		t.Fatalf("Write() error = %v, want ErrAmbiguousOutcome", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Write() error = %v, want context.Canceled", err)
	}
	if len(transport.calls) != 2 {
		t.Fatalf("production requests after failed final PUT = %v, want 2 (no lookup/retry)", transport.calls)
	}
	metadata, err := proxy.Stat(t.Context(), reservation)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if metadata.ProviderRef != "file-1" || metadata.Nonce != reservation.Nonce {
		t.Fatalf("Stat() metadata = %+v", metadata)
	}
	if len(transport.calls) != 4 {
		t.Fatalf("production requests after Stat = %v, want 4", transport.calls)
	}
}

func TestGoogleStreamTransportWriteFinalAmbiguityReconcilesUniqueNonce(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1)
	fixture := newGoogleStreamFixture(t, reservation)
	fixture.client.chunkFn = func(context.Context, cloudstorage.GoogleResumableSession, int64, int64, []byte) (cloudstorage.GoogleChunkResult, error) {
		return cloudstorage.GoogleChunkResult{}, cloudstorage.ErrGoogleStreamAmbiguous
	}
	metadata, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(1))
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if metadata.ProviderRef != "file-1" || metadata.Nonce != reservation.Nonce || metadata.SizeBytes != 1 {
		t.Fatalf("metadata = %+v", metadata)
	}
	if fixture.client.chunkCalls != 1 || fixture.client.findCalls != 1 {
		t.Fatalf("chunk/find calls = %d/%d, want 1/1", fixture.client.chunkCalls, fixture.client.findCalls)
	}
	if len(fixture.client.findNonces) != 1 || fixture.client.findNonces[0] != reservation.Nonce {
		t.Fatalf("find nonces = %v", fixture.client.findNonces)
	}
	if fixture.client.readCalls != 0 {
		t.Fatal("reconciliation through the nonce query must not retry the completion")
	}
}

func TestGoogleStreamTransportWriteFinalAmbiguityFailures(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want error
	}{
		{"not found", cloudstorage.ErrGoogleNonceNotFound, ErrAmbiguousOutcome},
		{"ambiguous", cloudstorage.ErrGoogleNonceAmbiguous, ErrAmbiguousOutcome},
		{"incomplete search", cloudstorage.ErrGoogleSearchIncomplete, ErrAmbiguousOutcome},
		{"search failed", cloudstorage.ErrGoogleStreamAmbiguous, ErrAmbiguousOutcome},
	} {
		t.Run(test.name, func(t *testing.T) {
			reservation := newGoogleStreamTestReservation(1)
			fixture := newGoogleStreamFixture(t, reservation)
			fixture.client.chunkFn = func(context.Context, cloudstorage.GoogleResumableSession, int64, int64, []byte) (cloudstorage.GoogleChunkResult, error) {
				return cloudstorage.GoogleChunkResult{}, cloudstorage.ErrGoogleStreamAmbiguous
			}
			fixture.client.findFn = func(context.Context, string) (cloudstorage.GoogleObject, error) {
				return cloudstorage.GoogleObject{}, test.err
			}
			_, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(1))
			if !errors.Is(err, test.want) {
				t.Fatalf("Write() error = %v, want %v", err, test.want)
			}
			if fixture.client.chunkCalls != 1 || fixture.client.findCalls != 1 {
				t.Fatalf("chunk/find calls = %d/%d", fixture.client.chunkCalls, fixture.client.findCalls)
			}
		})
	}
}

func TestGoogleStreamTransportWriteFinalAmbiguityMetadataMismatch(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*cloudstorage.GoogleObject)
	}{
		{"id", func(o *cloudstorage.GoogleObject) { o.ID = "" }},
		{"name", func(o *cloudstorage.GoogleObject) { o.Name = "other.bin" }},
		{"parent", func(o *cloudstorage.GoogleObject) { o.ParentIDs = []string{"other-parent"} }},
		{"missing parent", func(o *cloudstorage.GoogleObject) { o.ParentIDs = nil }},
		{"multiple parents", func(o *cloudstorage.GoogleObject) { o.ParentIDs = []string{"parent-1", "parent-2"} }},
		{"size", func(o *cloudstorage.GoogleObject) { o.SizeBytes++ }},
		{"missing size", func(o *cloudstorage.GoogleObject) { o.HasSize = false }},
		{"content type", func(o *cloudstorage.GoogleObject) { o.ContentType = "text/plain" }},
		{"nonce", func(o *cloudstorage.GoogleObject) { o.Nonce = "" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			reservation := newGoogleStreamTestReservation(1)
			fixture := newGoogleStreamFixture(t, reservation)
			fixture.client.chunkFn = func(context.Context, cloudstorage.GoogleResumableSession, int64, int64, []byte) (cloudstorage.GoogleChunkResult, error) {
				return cloudstorage.GoogleChunkResult{}, cloudstorage.ErrGoogleStreamAmbiguous
			}
			fixture.client.findFn = func(context.Context, string) (cloudstorage.GoogleObject, error) {
				object := googleStreamTestObject(reservation, fixture.parentID, "file-1")
				test.mutate(&object)
				return object, nil
			}
			_, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(1))
			if !errors.Is(err, ErrMetadataMismatch) {
				t.Fatalf("Write() error = %v, want ErrMetadataMismatch", err)
			}
		})
	}
}

func TestGoogleStreamTransportWriteFinalSuccessReadback(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1)
	fixture := newGoogleStreamFixture(t, reservation)
	metadata, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(1))
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if metadata.ProviderRef != "file-1" || fixture.client.readCalls != 1 || fixture.client.readIDs[0] != "file-1" {
		t.Fatalf("metadata = %+v, reads = %d/%v", metadata, fixture.client.readCalls, fixture.client.readIDs)
	}
	if fixture.client.findCalls != 0 {
		t.Fatal("successful final chunk must not reconcile")
	}
}

func TestGoogleStreamTransportWriteFinalSuccessReadbackFailures(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want error
	}{
		{"missing object", cloudstorage.ErrGoogleObjectNotFound, ErrAmbiguousOutcome},
		{"ambiguous", cloudstorage.ErrGoogleStreamAmbiguous, ErrAmbiguousOutcome},
		{"rejected", cloudstorage.ErrGoogleStreamRejected, ErrAmbiguousOutcome},
	} {
		t.Run(test.name, func(t *testing.T) {
			reservation := newGoogleStreamTestReservation(1)
			fixture := newGoogleStreamFixture(t, reservation)
			fixture.client.readFn = func(context.Context, string) (cloudstorage.GoogleObject, error) {
				return cloudstorage.GoogleObject{}, test.err
			}
			_, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(1))
			if !errors.Is(err, test.want) {
				t.Fatalf("Write() error = %v, want %v", err, test.want)
			}
			if fixture.client.chunkCalls != 1 {
				t.Fatalf("chunk calls = %d, want 1", fixture.client.chunkCalls)
			}
		})
	}
}

func TestGoogleStreamTransportWriteFinalSuccessReadbackMismatches(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*cloudstorage.GoogleObject)
	}{
		{"id", func(o *cloudstorage.GoogleObject) { o.ID = "other-file" }},
		{"name", func(o *cloudstorage.GoogleObject) { o.Name = "other.bin" }},
		{"parent", func(o *cloudstorage.GoogleObject) { o.ParentIDs = []string{"other-parent"} }},
		{"size", func(o *cloudstorage.GoogleObject) { o.SizeBytes = 2 }},
		{"missing size", func(o *cloudstorage.GoogleObject) { o.HasSize = false }},
		{"content type", func(o *cloudstorage.GoogleObject) { o.ContentType = "text/plain" }},
		{"nonce", func(o *cloudstorage.GoogleObject) { o.Nonce = "other" }},
		{"empty nonce", func(o *cloudstorage.GoogleObject) { o.Nonce = "" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			reservation := newGoogleStreamTestReservation(1)
			fixture := newGoogleStreamFixture(t, reservation)
			fixture.client.readFn = func(context.Context, string) (cloudstorage.GoogleObject, error) {
				object := googleStreamTestObject(reservation, fixture.parentID, "file-1")
				test.mutate(&object)
				return object, nil
			}
			_, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(1))
			if !errors.Is(err, ErrMetadataMismatch) {
				t.Fatalf("Write() error = %v, want ErrMetadataMismatch", err)
			}
		})
	}
}

func TestGoogleStreamTransportWriteFinalRejectionDoesNotReconcile(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1)
	fixture := newGoogleStreamFixture(t, reservation)
	fixture.client.chunkFn = func(context.Context, cloudstorage.GoogleResumableSession, int64, int64, []byte) (cloudstorage.GoogleChunkResult, error) {
		return cloudstorage.GoogleChunkResult{}, cloudstorage.ErrGoogleStreamRejected
	}
	_, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(1))
	if !errors.Is(err, ErrCompletionRejected) {
		t.Fatalf("Write() error = %v, want ErrCompletionRejected", err)
	}
	if fixture.client.findCalls != 0 {
		t.Fatal("a definitive rejection must not be reconciled as success")
	}
}

func TestGoogleStreamTransportWriteMissingFileIDReconciles(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1)
	fixture := newGoogleStreamFixture(t, reservation)
	fixture.client.chunkFn = func(context.Context, cloudstorage.GoogleResumableSession, int64, int64, []byte) (cloudstorage.GoogleChunkResult, error) {
		return cloudstorage.GoogleChunkResult{}, nil
	}
	metadata, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(1))
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if metadata.ProviderRef != "file-1" || fixture.client.findCalls != 1 || fixture.client.readCalls != 0 {
		t.Fatalf("metadata = %+v, find/read = %d/%d", metadata, fixture.client.findCalls, fixture.client.readCalls)
	}
}

func TestGoogleStreamTransportWriteDeadlineDuringBodyBlocksFinalChunk(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1)
	fixture := newGoogleStreamFixture(t, reservation)
	body := &googleStreamBody{remaining: 1}
	body.onRead = func() {
		fixture.clock = reservation.CompletionDeadline()
	}
	_, err := fixture.transport.Write(t.Context(), reservation, body)
	if !errors.Is(err, ErrReservationExpired) {
		t.Fatalf("Write() error = %v, want ErrReservationExpired", err)
	}
	if fixture.client.chunkCalls != 0 {
		t.Fatalf("chunk calls = %d, want 0", fixture.client.chunkCalls)
	}
}

func TestGoogleStreamTransportWriteDeadlineDuringNonFinalBodyBlocksChunk(t *testing.T) {
	reservation := newGoogleStreamTestReservation(2 * cloudstorage.GoogleStreamChunkBytes)
	fixture := newGoogleStreamFixture(t, reservation)
	body := &googleStreamBody{remaining: reservation.SizeBytes}
	body.onRead = func() {
		fixture.clock = reservation.CompletionDeadline()
	}
	_, err := fixture.transport.Write(t.Context(), reservation, body)
	if !errors.Is(err, ErrReservationExpired) {
		t.Fatalf("Write() error = %v, want ErrReservationExpired", err)
	}
	if fixture.client.chunkCalls != 0 {
		t.Fatalf("chunk calls = %d, want 0", fixture.client.chunkCalls)
	}
}

func TestGoogleStreamTransportWriteDeadlineBetweenChunks(t *testing.T) {
	reservation := newGoogleStreamTestReservation(2 * cloudstorage.GoogleStreamChunkBytes)
	fixture := newGoogleStreamFixture(t, reservation)
	fixture.client.chunkFn = func(context.Context, cloudstorage.GoogleResumableSession, int64, int64, []byte) (cloudstorage.GoogleChunkResult, error) {
		fixture.clock = reservation.CompletionDeadline()
		return cloudstorage.GoogleChunkResult{}, nil
	}
	_, err := fixture.transport.Write(t.Context(), reservation, newGoogleStreamBody(reservation.SizeBytes))
	if !errors.Is(err, ErrReservationExpired) {
		t.Fatalf("Write() error = %v, want ErrReservationExpired", err)
	}
	if fixture.client.chunkCalls != 1 {
		t.Fatalf("chunk calls = %d, want 1", fixture.client.chunkCalls)
	}
}

func TestGoogleStreamTransportWriteInitiationAmbiguityDoesNotRetry(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want error
	}{
		{"ambiguous", cloudstorage.ErrGoogleStreamAmbiguous, ErrAmbiguousOutcome},
		{"redirect", cloudstorage.ErrGoogleStreamRedirect, ErrAmbiguousOutcome},
		{"rejected", cloudstorage.ErrGoogleStreamRejected, ErrCompletionRejected},
	} {
		t.Run(test.name, func(t *testing.T) {
			reservation := newGoogleStreamTestReservation(1)
			fixture := newGoogleStreamFixture(t, reservation)
			fixture.client.beginFn = func(context.Context, string, string, string, int64, string) (cloudstorage.GoogleResumableSession, error) {
				return cloudstorage.GoogleResumableSession{}, test.err
			}
			_, err := fixture.transport.Write(t.Context(), reservation, googleStreamPanicBody{t})
			if !errors.Is(err, test.want) {
				t.Fatalf("Write() error = %v, want %v", err, test.want)
			}
			if fixture.client.beginCalls != 1 || fixture.client.chunkCalls != 0 || fixture.client.findCalls != 0 {
				t.Fatalf("calls = begin %d, chunk %d, find %d", fixture.client.beginCalls, fixture.client.chunkCalls, fixture.client.findCalls)
			}
		})
	}
}

func TestGoogleStreamTransportWriteRootResolutionFailures(t *testing.T) {
	for _, test := range []struct {
		name string
		root string
		err  error
		want error
	}{
		{"ambiguous", "", cloudstorage.ErrGoogleStreamAmbiguous, ErrAmbiguousOutcome},
		{"invalid root", "root", nil, ErrAmbiguousOutcome},
		{"invalid root slash", "a/b", nil, ErrAmbiguousOutcome},
	} {
		t.Run(test.name, func(t *testing.T) {
			reservation := newGoogleStreamTestReservation(1)
			reservation.ParentID = nil
			reservation.ParentRef = ""
			fixture := newGoogleStreamFixture(t, reservation)
			fixture.client.resolveRootFn = func(context.Context) (string, error) {
				return test.root, test.err
			}
			_, err := fixture.transport.Write(t.Context(), reservation, googleStreamPanicBody{t})
			if !errors.Is(err, test.want) {
				t.Fatalf("Write() error = %v, want %v", err, test.want)
			}
			if fixture.client.beginCalls != 0 {
				t.Fatal("root failure must not initiate an upload")
			}
		})
	}
}

func TestGoogleStreamTransportStatCanceledContextDoesNotQuery(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1)
	fixture := newGoogleStreamFixture(t, reservation)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := fixture.transport.Stat(ctx, reservation)
	if !errors.Is(err, ErrAmbiguousOutcome) {
		t.Fatalf("Stat() error = %v, want ErrAmbiguousOutcome", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Stat() error = %v, want context.Canceled", err)
	}
	if fixture.client.findCalls != 0 || fixture.client.resolveRootCalls != 0 {
		t.Fatalf("calls = find %d, root %d; want 0, 0", fixture.client.findCalls, fixture.client.resolveRootCalls)
	}
}

func TestGoogleStreamTransportStat(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1024)
	fixture := newGoogleStreamFixture(t, reservation)
	fixture.deadlineChecks = false
	fixture.client.findFn = func(context.Context, string) (cloudstorage.GoogleObject, error) {
		return googleStreamTestObject(reservation, fixture.parentID, "file-1"), nil
	}
	metadata, err := fixture.transport.Stat(t.Context(), reservation)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if metadata.ProviderRef != "file-1" || metadata.SizeBytes != 1024 || metadata.Nonce != reservation.Nonce {
		t.Fatalf("metadata = %+v", metadata)
	}
	if fixture.client.findCalls != 1 || fixture.client.findNonces[0] != reservation.Nonce {
		t.Fatalf("find calls = %d, nonces = %v", fixture.client.findCalls, fixture.client.findNonces)
	}
	if fixture.client.resolveRootCalls != 0 {
		t.Fatal("folder parent must not resolve the root")
	}
}

func TestGoogleStreamTransportStatRootParent(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1024)
	reservation.ParentID = nil
	reservation.ParentRef = ""
	fixture := newGoogleStreamFixture(t, reservation)
	fixture.deadlineChecks = false
	fixture.client.findFn = func(context.Context, string) (cloudstorage.GoogleObject, error) {
		return googleStreamTestObject(reservation, "root-id", "file-1"), nil
	}
	if _, err := fixture.transport.Stat(t.Context(), reservation); err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if fixture.client.resolveRootCalls != 1 {
		t.Fatalf("resolve root calls = %d, want 1", fixture.client.resolveRootCalls)
	}
}

func TestGoogleStreamTransportStatFailures(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want error
	}{
		{"not found", cloudstorage.ErrGoogleNonceNotFound, ErrProviderObjectNotFound},
		{"ambiguous", cloudstorage.ErrGoogleNonceAmbiguous, ErrAmbiguousOutcome},
		{"incomplete", cloudstorage.ErrGoogleSearchIncomplete, ErrAmbiguousOutcome},
		{"provider ambiguous", cloudstorage.ErrGoogleStreamAmbiguous, ErrAmbiguousOutcome},
		{"rejected", cloudstorage.ErrGoogleStreamRejected, ErrAmbiguousOutcome},
	} {
		t.Run(test.name, func(t *testing.T) {
			reservation := newGoogleStreamTestReservation(1024)
			fixture := newGoogleStreamFixture(t, reservation)
			fixture.deadlineChecks = false
			fixture.client.findFn = func(context.Context, string) (cloudstorage.GoogleObject, error) {
				return cloudstorage.GoogleObject{}, test.err
			}
			_, err := fixture.transport.Stat(t.Context(), reservation)
			if !errors.Is(err, test.want) {
				t.Fatalf("Stat() error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestGoogleStreamTransportStatMetadataMismatch(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1024)
	fixture := newGoogleStreamFixture(t, reservation)
	fixture.deadlineChecks = false
	fixture.client.findFn = func(context.Context, string) (cloudstorage.GoogleObject, error) {
		object := googleStreamTestObject(reservation, fixture.parentID, "file-1")
		object.Nonce = ""
		return object, nil
	}
	_, err := fixture.transport.Stat(t.Context(), reservation)
	if !errors.Is(err, ErrMetadataMismatch) {
		t.Fatalf("Stat() error = %v, want ErrMetadataMismatch", err)
	}
}

func TestGoogleStreamTransportStatDoesNotRequireCompletionClaim(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1024)
	reservation.CompletionAttempted = nil
	fixture := newGoogleStreamFixture(t, reservation)
	fixture.deadlineChecks = false
	fixture.client.findFn = func(context.Context, string) (cloudstorage.GoogleObject, error) {
		return googleStreamTestObject(reservation, fixture.parentID, "file-1"), nil
	}
	if _, err := fixture.transport.Stat(t.Context(), reservation); err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
}

func TestGoogleStreamTransportStatValidation(t *testing.T) {
	reservation := newGoogleStreamTestReservation(1024)
	reservation.Provider = "s3"
	fixture := newGoogleStreamFixture(t, reservation)
	if _, err := fixture.transport.Stat(t.Context(), reservation); !errors.Is(err, ErrUnsupportedTransport) {
		t.Fatalf("Stat() error = %v, want ErrUnsupportedTransport", err)
	}
	fixture.assertNoCalls()
}

func googleStreamEqualStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
