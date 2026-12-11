package cloudfiles

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/session"
	"go.laravel.com/web"
	"go.laravel.com/webtest"

	"app/models"
	"app/services/uploads"
)

const chunkTestPath = "/clouds/42/items/uploads/7/chunks/0"

type countingChunkBody struct {
	reader io.Reader
	reads  atomic.Int64
	bytes  atomic.Int64
}

func newCountingChunkBody(text string) *countingChunkBody {
	return &countingChunkBody{reader: strings.NewReader(text)}
}

func (b *countingChunkBody) Read(p []byte) (int, error) {
	b.reads.Add(1)
	n, err := b.reader.Read(p)
	b.bytes.Add(int64(n))

	return n, err
}

func (b *countingChunkBody) Close() error { return nil }

type fakeChunkReservations struct {
	mu            sync.Mutex
	reservation   ChunkReservation
	err           error
	calls         atomic.Int64
	userID        atomic.Int64
	connectionID  atomic.Int64
	reservationID atomic.Int64
}

func (f *fakeChunkReservations) ResolveChunk(_ context.Context, userID, connectionID, reservationID int64) (ChunkReservation, error) {
	f.calls.Add(1)
	f.userID.Store(userID)
	f.connectionID.Store(connectionID)
	f.reservationID.Store(reservationID)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return ChunkReservation{}, f.err
	}

	return f.reservation, nil
}

func (f *fakeChunkReservations) set(reservation ChunkReservation) {
	f.mu.Lock()
	f.reservation = reservation
	f.mu.Unlock()
}

func newTestChunkReservation(t *testing.T, sizeBytes int64) ChunkReservation {
	t.Helper()

	token, err := uploads.NewUploadID()
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()

	return ChunkReservation{
		Reservation: uploads.Reservation{
			ID: 7, UserID: 7, ConnectionID: 42, Provider: "s3", Transport: uploads.TransportProxy,
			Name: "file.bin", DestinationRef: "folder/file.bin",
			Status: uploads.StatusPending, SizeBytes: sizeBytes, ExpiresAt: now.Add(time.Hour),
		},
		Token:           token,
		IntakeStatus:    uploads.ChunkIntakeReceiving,
		IntakeExpiresAt: now.Add(uploads.ChunkIntakeTTL),
	}
}

// newChunkTestIngress builds an ingress over a temporary spool and in-memory
// intake store. No test database: the transaction seam runs the same work
// without a real transaction.
func newChunkTestIngress(t *testing.T, reservation ChunkReservation, resolverErr error) (*ChunkIngress, *fakeChunkReservations, *uploads.ChunkSpool) {
	t.Helper()

	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	spool, err := uploads.NewChunkSpool(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { spool.Close() })

	resolver := &fakeChunkReservations{reservation: reservation, err: resolverErr}
	ingress := NewChunkIngress(spool, resolver)
	// Build the stored intake directly: several tests adjust the reservation
	// into a state the pinning constructor refuses, and those requests are
	// rejected before any manifest write.
	startedAt := time.Now()
	ingress.UseChunkIntake(newFakeChunkFinishStore(uploads.NewChunkIntakeRecord(uploads.ChunkIntakeSnapshot{
		ReservationID:  reservation.ID,
		UserID:         reservation.UserID,
		ConnectionID:   reservation.ConnectionID,
		Provider:       reservation.Provider,
		Name:           reservation.Name,
		ParentID:       reservation.ParentID,
		ParentRef:      reservation.ParentRef,
		DestinationRef: reservation.DestinationRef,
		SizeBytes:      reservation.SizeBytes,
		SpoolToken:     chunkTestSpoolToken(t, reservation.Token),
		StartedAt:      startedAt,
		ExpiresAt:      startedAt.Add(uploads.ChunkIntakeTTL),
	})))
	ingress.transactions = func(ctx context.Context, work func(context.Context) (*web.Response, error)) (*web.Response, error) {
		return work(ctx)
	}
	ingress.now = func(context.Context) time.Time { return time.Now() }

	return ingress, resolver, spool
}

// chunkTestSpoolToken falls back to a fresh token when a test deliberately
// clears the reservation token; the record is never written for those cases.
func chunkTestSpoolToken(t *testing.T, token string) string {
	t.Helper()

	if uploads.ValidUploadID(token) {
		return token
	}
	fresh, err := uploads.NewUploadID()
	if err != nil {
		t.Fatal(err)
	}

	return fresh
}

// chunkTestIntakeStore exposes the in-memory intake store an ingress test wired.
func chunkTestIntakeStore(ingress *ChunkIngress) *fakeChunkFinishStore {
	return ingress.intake.(*fakeChunkFinishStore)
}

func useFakeChunkReadDeadline(ingress *ChunkIngress) {
	ingress.setReadDeadline = func(http.ResponseWriter, time.Time) error { return nil }
}

func newChunkTestHandler(t *testing.T, ingress *ChunkIngress) *web.Kernel {
	t.Helper()

	return newChunkTestHandlerWith(t, ingress)
}

func newChunkTestHandlerWith(t *testing.T, ingress *ChunkIngress, beforeLimit ...web.Middleware) *web.Kernel {
	t.Helper()

	cfg := config.Default()
	cfg.Session.Encrypt = false
	cfg.Session.Cookie = "pdrive_chunk_test_session"
	cfg.Session.Lifetime = time.Hour

	router := routing.New()
	group := router.JSON().Middleware(
		middleware.StartSession{Store: session.NewMemoryStore(time.Hour)},
		middleware.ValidateCSRFToken{},
		auth.Via(func(*web.Request) (*models.User, error) {
			return &models.User{ID: 7}, nil
		}),
	)
	group.Get("/token", func(r *web.Request) *web.Response {
		return web.Text(r.Session().Token())
	})
	route := group.Handle(http.MethodPut+" /clouds/{connection}/items/uploads/{upload}/chunks/{index}", ingress).
		Timeout(0).
		Name("test.chunks.store")
	route.Middleware(append(beforeLimit, ChunkBodyLimit{})...)

	handler, err := router.Handler()
	if err != nil {
		t.Fatal(err)
	}

	return &web.Kernel{Config: cfg, Handler: handler, Logger: slog.New(slog.DiscardHandler)}
}

func newChunkTestClient(t *testing.T, ingress *ChunkIngress) *webtest.Client {
	t.Helper()

	return webtest.New(t, newChunkTestHandler(t, ingress))
}

type chunkLimitProbe struct {
	entering atomic.Int64
	leaving  atomic.Int64
}

func (p *chunkLimitProbe) Handle(r *web.Request, next web.Next) *web.Response {
	p.entering.Store(r.Limits().Body)
	res := next(r)
	p.leaving.Store(r.Limits().Body)

	return res
}

func chunkDigest(data []byte) string {
	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:])
}

func chunkBodyRequest(t *testing.T, path string, data []byte) *http.Request {
	t.Helper()

	request := httptest.NewRequest(http.MethodPut, path, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set(ChunkSHA256Header, chunkDigest(data))

	return request
}

func assertChunkNotStaged(t *testing.T, spool *uploads.ChunkSpool, token string, index int64) {
	t.Helper()

	reader, err := spool.Open(token, index)
	if err == nil {
		reader.Close()
		t.Fatalf("chunk %d was staged after a rejected request", index)
	}
}

func openChunk(t *testing.T, spool *uploads.ChunkSpool, reservation ChunkReservation, index int64) []byte {
	t.Helper()

	reader, err := spool.Open(reservation.Token, index)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func TestChunkIngressStagesAnExactChunkIdempotently(t *testing.T) {
	data := []byte("hello chunk")
	reservation := newTestChunkReservation(t, int64(len(data)))
	ingress, resolver, spool := newChunkTestIngress(t, reservation, nil)
	useFakeChunkReadDeadline(ingress)
	client := newChunkTestClient(t, ingress)

	response := client.Do(chunkBodyRequest(t, chunkTestPath, data))
	if response.Status != http.StatusCreated {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	var staged struct {
		Index         int64  `json:"index"`
		Length        int64  `json:"length"`
		SHA256        string `json:"sha256"`
		AlreadyStaged bool   `json:"already_staged"`
	}
	if err := json.Unmarshal([]byte(response.Body), &staged); err != nil {
		t.Fatal(err)
	}
	if staged.Index != 0 || staged.Length != int64(len(data)) || staged.SHA256 != chunkDigest(data) || staged.AlreadyStaged {
		t.Fatalf("staged view = %+v", staged)
	}
	if got := openChunk(t, spool, reservation, 0); !bytes.Equal(got, data) {
		t.Fatalf("staged chunk = %q", got)
	}
	if resolver.userID.Load() != 7 || resolver.connectionID.Load() != 42 || resolver.reservationID.Load() != 7 {
		t.Fatalf("resolver scope = user %d connection %d reservation %d", resolver.userID.Load(), resolver.connectionID.Load(), resolver.reservationID.Load())
	}

	retry := client.Do(chunkBodyRequest(t, chunkTestPath, data))
	if retry.Status != http.StatusOK {
		t.Fatalf("retry status = %d body = %s", retry.Status, retry.Body)
	}
	if !strings.Contains(retry.Body, `"already_staged":true`) {
		t.Fatalf("retry body = %s", retry.Body)
	}

	conflicting := []byte("HELLO CHUNK")
	response = client.Do(chunkBodyRequest(t, chunkTestPath, conflicting))
	if response.Status != http.StatusConflict {
		t.Fatalf("conflict status = %d body = %s", response.Status, response.Body)
	}
	if got := openChunk(t, spool, reservation, 0); !bytes.Equal(got, data) {
		t.Fatalf("conflict replaced the chunk: %q", got)
	}
}

func TestChunkIngressRejectsUnauthenticatedRequestsBeforeReading(t *testing.T) {
	data := []byte("hello chunk")
	reservation := newTestChunkReservation(t, int64(len(data)))
	ingress, resolver, spool := newChunkTestIngress(t, reservation, nil)
	source := newCountingChunkBody(string(data))
	request := httptest.NewRequest(http.MethodPut, chunkTestPath, source)
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set(ChunkSHA256Header, chunkDigest(data))
	request.ContentLength = int64(len(data))

	recorder := httptest.NewRecorder()
	ingress.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d body = %s, want 401", recorder.Code, recorder.Body)
	}
	if got := source.reads.Load(); got != 0 {
		t.Fatalf("handler read the body %d times for an unauthenticated request", got)
	}
	if got := resolver.calls.Load(); got != 0 {
		t.Fatalf("resolver calls = %d, want 0", got)
	}
	assertChunkNotStaged(t, spool, reservation.Token, 0)
}

func TestChunkIngressRejectsAValidlyFramedWrongDigestAfterReading(t *testing.T) {
	data := []byte("hello chunk")
	reservation := newTestChunkReservation(t, int64(len(data)))
	ingress, _, spool := newChunkTestIngress(t, reservation, nil)
	useFakeChunkReadDeadline(ingress)
	client := newChunkTestClient(t, ingress)

	source := newCountingChunkBody(string(data))
	request := httptest.NewRequest(http.MethodPut, chunkTestPath, source)
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set(ChunkSHA256Header, chunkDigest([]byte("different")))
	request.ContentLength = int64(len(data))

	response := client.Do(request)
	if response.Status != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d body = %s, want 422", response.Status, response.Body)
	}
	assertChunkFailureCode(t, response, "digest_mismatch")
	if got := source.reads.Load(); got == 0 {
		t.Fatal("handler did not read the body before verifying its digest")
	}
	assertChunkNotStaged(t, spool, reservation.Token, 0)
}

func TestChunkIngressRejectsForeignOrInactiveReservationsBeforeReading(t *testing.T) {
	data := []byte("hello chunk")
	for _, tt := range []struct {
		name        string
		adjust      func(*ChunkReservation)
		resolverErr error
		wantStatus  int
		wantCode    string
	}{
		{
			name: "foreign owner", adjust: func(r *ChunkReservation) { r.UserID = 8 },
			wantStatus: http.StatusNotFound, wantCode: "not_found",
		},
		{
			name: "foreign connection", adjust: func(r *ChunkReservation) { r.ConnectionID = 41 },
			wantStatus: http.StatusNotFound, wantCode: "not_found",
		},
		{
			name: "foreign reservation", adjust: func(r *ChunkReservation) { r.ID = 8 },
			wantStatus: http.StatusNotFound, wantCode: "not_found",
		},
		{
			name: "unknown reservation", resolverErr: uploads.ErrReservationNotFound,
			wantStatus: http.StatusNotFound, wantCode: "not_found",
		},
		{
			name: "multipart transport", adjust: func(r *ChunkReservation) { r.Transport = uploads.TransportMultipart },
			wantStatus: http.StatusUnprocessableEntity, wantCode: "unsupported_transport",
		},
		{
			name: "completed", adjust: func(r *ChunkReservation) { r.Status = uploads.StatusCompleted },
			wantStatus: http.StatusConflict, wantCode: "completed",
		},
		{
			name: "aborted", adjust: func(r *ChunkReservation) { r.Status = uploads.StatusAborted },
			wantStatus: http.StatusConflict, wantCode: "aborted",
		},
		{
			name: "expired intake deadline", adjust: func(r *ChunkReservation) { r.IntakeExpiresAt = time.Now().Add(-time.Minute) },
			wantStatus: http.StatusGone, wantCode: "expired",
		},
		{
			name: "queued intake", adjust: func(r *ChunkReservation) { r.IntakeStatus = uploads.ChunkIntakeQueued },
			wantStatus: http.StatusConflict, wantCode: "state_conflict",
		},
		{
			name: "verified intake", adjust: func(r *ChunkReservation) { r.IntakeStatus = uploads.ChunkIntakeVerified },
			wantStatus: http.StatusConflict, wantCode: "state_conflict",
		},
		{
			name: "missing spool token", adjust: func(r *ChunkReservation) { r.Token = "" },
			wantStatus: http.StatusServiceUnavailable, wantCode: "storage_unavailable",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reservation := newTestChunkReservation(t, int64(len(data)))
			if tt.adjust != nil {
				tt.adjust(&reservation)
			}
			ingress, resolver, spool := newChunkTestIngress(t, reservation, tt.resolverErr)
			useFakeChunkReadDeadline(ingress)
			client := newChunkTestClient(t, ingress)

			source := newCountingChunkBody(string(data))
			request := httptest.NewRequest(http.MethodPut, chunkTestPath, source)
			request.Header.Set("Content-Type", "application/octet-stream")
			request.Header.Set(ChunkSHA256Header, chunkDigest(data))
			request.ContentLength = int64(len(data))

			response := client.Do(request)
			if response.Status != tt.wantStatus {
				t.Fatalf("status = %d body = %s, want %d", response.Status, response.Body, tt.wantStatus)
			}
			assertChunkFailureCode(t, response, tt.wantCode)
			if got := source.reads.Load(); got != 0 {
				t.Fatalf("handler read the body %d times before rejecting", got)
			}
			if got := resolver.calls.Load(); got != 1 {
				t.Fatalf("resolver calls = %d, want 1", got)
			}
			assertChunkNotStaged(t, spool, reservation.Token, 0)
		})
	}
}

func TestChunkIngressAcceptsChunksAfterTheReservationExpiry(t *testing.T) {
	data := []byte("hello chunk")
	for _, tt := range []struct {
		name   string
		adjust func(*ChunkReservation)
	}{
		{
			// A slow file outlives the short reservation window; the pinned
			// intake deadline is what bounds staging.
			name:   "reservation window passed",
			adjust: func(r *ChunkReservation) { r.ExpiresAt = time.Now().Add(-time.Minute) },
		},
		{
			// The expiry sweep demotes the reservation row to expired after the
			// window; that must not cut off a live receiving intake.
			name: "reservation demoted to expired",
			adjust: func(r *ChunkReservation) {
				r.Status = uploads.StatusExpired
				r.ExpiresAt = time.Now().Add(-time.Hour)
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reservation := newTestChunkReservation(t, int64(len(data)))
			tt.adjust(&reservation)
			ingress, _, spool := newChunkTestIngress(t, reservation, nil)
			useFakeChunkReadDeadline(ingress)
			client := newChunkTestClient(t, ingress)

			response := client.Do(chunkBodyRequest(t, chunkTestPath, data))
			if response.Status != http.StatusCreated {
				t.Fatalf("status = %d body = %s, want a live intake to accept the chunk", response.Status, response.Body)
			}
			if got := openChunk(t, spool, reservation, 0); !bytes.Equal(got, data) {
				t.Fatalf("staged chunk = %q, want %q", got, data)
			}
		})
	}
}

func TestChunkIngressRejectsMalformedFramingBeforeReading(t *testing.T) {
	data := []byte("hello chunk")
	digest := chunkDigest(data)
	for _, tt := range []struct {
		name             string
		sizeBytes        int64
		path             string
		contentType      string
		digest           string
		contentLength    int64
		transferEncoding []string
		wantStatus       int
		wantCode         string
	}{
		{name: "json body", sizeBytes: int64(len(data)), path: chunkTestPath, contentType: "application/json", digest: digest, contentLength: int64(len(data)), wantStatus: http.StatusUnsupportedMediaType, wantCode: "unsupported_media_type"},
		{name: "multipart body", sizeBytes: int64(len(data)), path: chunkTestPath, contentType: "multipart/form-data; boundary=x", digest: digest, contentLength: int64(len(data)), wantStatus: http.StatusUnsupportedMediaType, wantCode: "unsupported_media_type"},
		{name: "missing content type", sizeBytes: int64(len(data)), path: chunkTestPath, contentType: "", digest: digest, contentLength: int64(len(data)), wantStatus: http.StatusUnsupportedMediaType, wantCode: "unsupported_media_type"},
		{name: "chunked transfer", sizeBytes: int64(len(data)), path: chunkTestPath, contentType: "application/octet-stream", digest: digest, contentLength: int64(len(data)), transferEncoding: []string{"chunked"}, wantStatus: http.StatusLengthRequired, wantCode: "length_required"},
		{name: "unknown length", sizeBytes: int64(len(data)), path: chunkTestPath, contentType: "application/octet-stream", digest: digest, contentLength: -1, wantStatus: http.StatusLengthRequired, wantCode: "length_required"},
		{name: "uppercase digest", sizeBytes: int64(len(data)), path: chunkTestPath, contentType: "application/octet-stream", digest: strings.ToUpper(digest), contentLength: int64(len(data)), wantStatus: http.StatusBadRequest, wantCode: "digest_invalid"},
		{name: "short digest", sizeBytes: int64(len(data)), path: chunkTestPath, contentType: "application/octet-stream", digest: digest[:32], contentLength: int64(len(data)), wantStatus: http.StatusBadRequest, wantCode: "digest_invalid"},
		{name: "non numeric index", sizeBytes: int64(len(data)), path: "/clouds/42/items/uploads/7/chunks/nope", contentType: "application/octet-stream", digest: digest, contentLength: int64(len(data)), wantStatus: http.StatusBadRequest, wantCode: "invalid"},
		{name: "negative index", sizeBytes: int64(len(data)), path: "/clouds/42/items/uploads/7/chunks/-1", contentType: "application/octet-stream", digest: digest, contentLength: int64(len(data)), wantStatus: http.StatusBadRequest, wantCode: "invalid"},
		{name: "index outside upload", sizeBytes: int64(len(data)), path: "/clouds/42/items/uploads/7/chunks/1", contentType: "application/octet-stream", digest: digest, contentLength: int64(len(data)), wantStatus: http.StatusBadRequest, wantCode: "invalid"},
		{name: "zero byte upload", sizeBytes: 0, path: chunkTestPath, contentType: "application/octet-stream", digest: digest, contentLength: int64(len(data)), wantStatus: http.StatusBadRequest, wantCode: "invalid"},
		{name: "long body", sizeBytes: int64(len(data)), path: chunkTestPath, contentType: "application/octet-stream", digest: digest, contentLength: int64(len(data)) + 1, wantStatus: http.StatusBadRequest, wantCode: "length_mismatch"},
		{name: "short body", sizeBytes: int64(len(data)), path: chunkTestPath, contentType: "application/octet-stream", digest: digest, contentLength: int64(len(data)) - 1, wantStatus: http.StatusBadRequest, wantCode: "length_mismatch"},
		{name: "declared chunk over the maximum", sizeBytes: 2 * uploads.MaxChunkBytes, path: chunkTestPath, contentType: "application/octet-stream", digest: digest, contentLength: uploads.MaxChunkBytes + 1, wantStatus: http.StatusRequestEntityTooLarge, wantCode: "chunk_too_large"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reservation := newTestChunkReservation(t, tt.sizeBytes)
			ingress, resolver, spool := newChunkTestIngress(t, reservation, nil)
			useFakeChunkReadDeadline(ingress)
			client := newChunkTestClient(t, ingress)

			source := newCountingChunkBody(string(data))
			request := httptest.NewRequest(http.MethodPut, tt.path, source)
			if tt.contentType != "" {
				request.Header.Set("Content-Type", tt.contentType)
			}
			request.Header.Set(ChunkSHA256Header, tt.digest)
			request.ContentLength = tt.contentLength
			request.TransferEncoding = tt.transferEncoding

			response := client.Do(request)
			if response.Status != tt.wantStatus {
				t.Fatalf("status = %d body = %s, want %d", response.Status, response.Body, tt.wantStatus)
			}
			assertChunkFailureCode(t, response, tt.wantCode)
			if got := source.reads.Load(); got != 0 {
				t.Fatalf("handler read the body %d times before rejecting", got)
			}
			resolverCalls := resolver.calls.Load()
			if tt.wantCode == "invalid" && (strings.Contains(tt.name, "non numeric index") || strings.Contains(tt.name, "negative index")) {
				if resolverCalls != 0 {
					t.Fatalf("resolver calls = %d, want 0 for an invalid index", resolverCalls)
				}
			}
			assertChunkNotStaged(t, spool, reservation.Token, 0)
		})
	}
}

func TestChunkIngressFailsClosedWhenReadDeadlineIsUnavailable(t *testing.T) {
	data := []byte("hello chunk")
	reservation := newTestChunkReservation(t, int64(len(data)))
	ingress, resolver, spool := newChunkTestIngress(t, reservation, nil)
	client := newChunkTestClient(t, ingress)

	source := newCountingChunkBody(string(data))
	request := httptest.NewRequest(http.MethodPut, chunkTestPath, source)
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set(ChunkSHA256Header, chunkDigest(data))
	request.ContentLength = int64(len(data))

	response := client.Do(request)
	if response.Status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body = %s, want 503", response.Status, response.Body)
	}
	assertChunkFailureCode(t, response, "read_deadline_unavailable")
	if got := source.reads.Load(); got != 0 {
		t.Fatalf("handler read the body %d times without a read deadline", got)
	}
	if got := resolver.calls.Load(); got != 1 {
		t.Fatalf("resolver calls = %d, want 1", got)
	}
	assertChunkNotStaged(t, spool, reservation.Token, 0)
}

func TestChunkIngressAcceptsAChunkLargerThanThePreAuthParserLimits(t *testing.T) {
	data := bytes.Repeat([]byte("a"), int(uploads.MaxChunkBytes))
	reservation := newTestChunkReservation(t, 2048*uploads.MaxChunkBytes)
	ingress, _, spool := newChunkTestIngress(t, reservation, nil)
	useFakeChunkReadDeadline(ingress)
	client := newChunkTestClient(t, ingress)

	response := client.Do(chunkBodyRequest(t, chunkTestPath, data))
	if response.Status != http.StatusCreated {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if got := openChunk(t, spool, reservation, 0); len(got) != len(data) {
		t.Fatalf("staged chunk length = %d, want %d", len(got), len(data))
	}
}

func TestChunkBodyLimitRaisesTheFinitePreAuthCapAfterAuth(t *testing.T) {
	data := []byte("hello chunk")
	reservation := newTestChunkReservation(t, int64(len(data)))
	ingress, _, _ := newChunkTestIngress(t, reservation, nil)
	useFakeChunkReadDeadline(ingress)
	probe := &chunkLimitProbe{}
	client := webtest.New(t, newChunkTestHandlerWith(t, ingress, probe))

	response := client.Do(chunkBodyRequest(t, chunkTestPath, data))
	if response.Status != http.StatusCreated {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if got := probe.entering.Load(); got != 2<<20 {
		t.Fatalf("pre-auth body limit = %d, want the framework's static 2 MiB", got)
	}
	if got := probe.leaving.Load(); got != uploads.MaxChunkBytes {
		t.Fatalf("authenticated chunk body limit = %d, want one 8 MiB chunk", got)
	}
}

func TestChunkIngressKeepsCSRFAndFinitePreAuthParser(t *testing.T) {
	data := []byte("hello chunk")
	reservation := newTestChunkReservation(t, int64(len(data)))
	ingress, resolver, _ := newChunkTestIngress(t, reservation, nil)
	useFakeChunkReadDeadline(ingress)
	client := newChunkTestClient(t, ingress)
	token := client.Get("/token").AssertOK().Body

	bad := client.WithHeader("Sec-Fetch-Site", "").WithHeader("X-CSRF-TOKEN", "wrong")
	source := newCountingChunkBody(string(data))
	request := httptest.NewRequest(http.MethodPut, chunkTestPath, source)
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set(ChunkSHA256Header, chunkDigest(data))
	request.ContentLength = int64(len(data))
	response := bad.Do(request)
	if response.Status != 419 {
		t.Fatalf("bad token status = %d body = %s, want 419", response.Status, response.Body)
	}
	if got := source.reads.Load(); got != 0 {
		t.Fatalf("CSRF read the octet-stream body %d times", got)
	}
	if got := resolver.calls.Load(); got != 0 {
		t.Fatalf("bad token resolver calls = %d, want 0", got)
	}

	// A standard route skips framework body parsing, so CSRF rejects a
	// token-less JSON request from its header check without reading the body.
	// The static parser limits are still what the route carries before the
	// authenticated octet-stream bridge raises them.
	response = bad.PutBody(chunkTestPath, "application/json", []byte(`{"note":"x"}`))
	if response.Status != 419 {
		t.Fatalf("JSON status = %d body = %s, want the inherited CSRF check's 419", response.Status, response.Body)
	}
	if got := resolver.calls.Load(); got != 0 {
		t.Fatalf("JSON resolver calls = %d, want 0", got)
	}

	good := client.WithHeader("Sec-Fetch-Site", "").WithHeader("X-CSRF-TOKEN", token)
	response = good.Do(chunkBodyRequest(t, chunkTestPath, data))
	if response.Status != http.StatusCreated {
		t.Fatalf("good token status = %d body = %s", response.Status, response.Body)
	}
}

func TestChunkIngressStalledReadTimesOutAndReleasesTheSlot(t *testing.T) {
	const size int64 = 1024
	reservation := newTestChunkReservation(t, size)
	ingress, resolver, spool := newChunkTestIngress(t, reservation, nil)
	ingress.readDeadline = 500 * time.Millisecond
	ingress.slots = make(chan struct{}, 1)
	server := httptest.NewServer(newChunkTestHandler(t, ingress))
	t.Cleanup(server.Close)

	addr := strings.TrimPrefix(server.URL, "http://")
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })

	head := fmt.Sprintf(
		"PUT /clouds/42/items/uploads/7/chunks/0 HTTP/1.1\r\nHost: %s\r\nSec-Fetch-Site: same-origin\r\nContent-Type: application/octet-stream\r\n%s: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n",
		addr, ChunkSHA256Header, chunkDigest(make([]byte, size)), size)
	if _, err := io.WriteString(conn, head); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "partial body"); err != nil {
		t.Fatal(err)
	}
	waitForChunkResolver(t, resolver, 1)
	time.Sleep(50 * time.Millisecond)

	stalledSecond := completeChunkRequest(t, server.URL, make([]byte, size))
	second, err := server.Client().Do(stalledSecond)
	if err != nil {
		t.Fatal(err)
	}
	second.Body.Close()
	if second.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("second request status = %d, want 429 while the stalled read holds the slot", second.StatusCode)
	}

	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	first, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPut})
	if err != nil {
		t.Fatal(err)
	}
	first.Body.Close()
	if first.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("stalled request status = %d, want 408 from the read deadline", first.StatusCode)
	}
	conn.Close()
	assertChunkNotStaged(t, spool, reservation.Token, 0)

	third, err := server.Client().Do(completeChunkRequest(t, server.URL, make([]byte, size)))
	if err != nil {
		t.Fatal(err)
	}
	defer third.Body.Close()
	if third.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(third.Body)
		t.Fatalf("third request status = %d body = %s, want the released slot", third.StatusCode, body)
	}
	if got := openChunk(t, spool, reservation, 0); len(got) != int(size) {
		t.Fatalf("staged chunk length = %d, want %d", len(got), size)
	}
}

func waitForChunkResolver(t *testing.T, resolver *fakeChunkReservations, calls int64) {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)
	for resolver.calls.Load() < calls {
		if time.Now().After(deadline) {
			t.Fatalf("resolver calls = %d, want at least %d", resolver.calls.Load(), calls)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func completeChunkRequest(t *testing.T, baseURL string, data []byte) *http.Request {
	t.Helper()

	request, err := http.NewRequest(http.MethodPut, baseURL+chunkTestPath, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set(ChunkSHA256Header, chunkDigest(data))

	return request
}

func assertChunkFailureCode(t *testing.T, response *webtest.Response, wantCode string) {
	t.Helper()

	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal([]byte(response.Body), &body); err != nil {
		t.Fatalf("decode failure body %q: %v", response.Body, err)
	}
	if body.Code != wantCode {
		t.Fatalf("failure code = %q body = %s, want %q", body.Code, response.Body, wantCode)
	}
}

// TestChunkIngressCommitsTheManifestAndFinishCompletesTheFile covers the whole
// proxy path without a provider or a database: the chunk request records the
// staged chunk in the intake manifest, and finishing the now-complete file
// hands it off instead of rejecting it as incomplete.
func TestChunkIngressCommitsTheManifestAndFinishCompletesTheFile(t *testing.T) {
	data := []byte("hello chunk")
	reservation := newTestChunkReservation(t, int64(len(data)))
	ingress, resolver, _ := newChunkTestIngress(t, reservation, nil)
	useFakeChunkReadDeadline(ingress)
	client := newChunkTestClient(t, ingress)

	response := client.Do(chunkBodyRequest(t, chunkTestPath, data))
	if response.Status != http.StatusCreated {
		t.Fatalf("chunk status = %d body = %s", response.Status, response.Body)
	}

	store := chunkTestIntakeStore(ingress)
	record := store.record(reservation.ID)
	if record.Status != uploads.ChunkIntakeReceiving || len(record.Manifest) != 1 {
		t.Fatalf("intake record after the chunk = %+v, want one committed chunk", record)
	}
	if record.Manifest[0] != (uploads.ChunkManifestEntry{Index: 0, Length: int64(len(data))}) {
		t.Fatalf("manifest = %+v, want chunk 0 with %d bytes", record.Manifest, len(data))
	}
	if record.StagingLease == nil || record.StagingLease.OwnerToken != reservation.Token {
		t.Fatalf("staging lease = %+v, want the intake's own spool token", record.StagingLease)
	}

	// Finish reads the same store, so the committed manifest is what hands off.
	finishClient := newChunkFinishTestClient(t, store, resolver)
	finished := finishClient.PostJSON(chunkFinishPath, map[string]any{})
	if finished.Status != http.StatusOK {
		t.Fatalf("finish status = %d body = %s, want the complete file handed off", finished.Status, finished.Body)
	}
	if body := decodeUploadBody(t, finished); body["status"] != "queued" {
		t.Fatalf("finish body = %s", finished.Body)
	}
	if stored := store.record(reservation.ID); stored.Status != uploads.ChunkIntakeQueued || stored.StagingLease != nil {
		t.Fatalf("stored record after finish = %+v", stored)
	}
}

// TestChunkIngressRetriesCommitIdempotently checks that a retried chunk is a
// success that does not duplicate its manifest entry.
func TestChunkIngressRetriesCommitIdempotently(t *testing.T) {
	data := []byte("hello chunk")
	reservation := newTestChunkReservation(t, int64(len(data)))
	ingress, _, _ := newChunkTestIngress(t, reservation, nil)
	useFakeChunkReadDeadline(ingress)
	client := newChunkTestClient(t, ingress)

	if response := client.Do(chunkBodyRequest(t, chunkTestPath, data)); response.Status != http.StatusCreated {
		t.Fatalf("first chunk status = %d body = %s", response.Status, response.Body)
	}
	retry := client.Do(chunkBodyRequest(t, chunkTestPath, data))
	if retry.Status != http.StatusOK {
		t.Fatalf("retry status = %d body = %s", retry.Status, retry.Body)
	}
	if !strings.Contains(retry.Body, `"already_staged":true`) {
		t.Fatalf("retry body = %s", retry.Body)
	}

	record := chunkTestIntakeStore(ingress).record(reservation.ID)
	if record.Status != uploads.ChunkIntakeReceiving || len(record.Manifest) != 1 {
		t.Fatalf("record after the retry = %+v, want one committed chunk", record)
	}
	if record.Manifest[0] != (uploads.ChunkManifestEntry{Index: 0, Length: int64(len(data))}) {
		t.Fatalf("manifest = %+v", record.Manifest)
	}
}

// TestChunkIngressPastTheIntakeDeadlineCommitsNothing pins that a request after
// the pinned deadline neither stages nor records a chunk.
func TestChunkIngressPastTheIntakeDeadlineCommitsNothing(t *testing.T) {
	data := []byte("hello chunk")
	reservation := newTestChunkReservation(t, int64(len(data)))
	reservation.IntakeExpiresAt = time.Now().Add(-time.Minute)
	ingress, _, spool := newChunkTestIngress(t, reservation, nil)
	useFakeChunkReadDeadline(ingress)
	client := newChunkTestClient(t, ingress)

	response := client.Do(chunkBodyRequest(t, chunkTestPath, data))
	if response.Status != http.StatusGone {
		t.Fatalf("status = %d body = %s, want 410 past the intake deadline", response.Status, response.Body)
	}
	assertChunkFailureCode(t, response, "expired")
	assertChunkNotStaged(t, spool, reservation.Token, 0)
	record := chunkTestIntakeStore(ingress).record(reservation.ID)
	if len(record.Manifest) != 0 || record.StagingLease != nil {
		t.Fatalf("expired chunk was recorded: %+v", record)
	}
}

// TestChunkIngressFailsWhenTheManifestCommitFails pins that a staged chunk we
// could not record fails the request: an unrecorded chunk could never complete
// the intake.
func TestChunkIngressFailsWhenTheManifestCommitFails(t *testing.T) {
	data := []byte("hello chunk")
	reservation := newTestChunkReservation(t, int64(len(data)))
	ingress, _, _ := newChunkTestIngress(t, reservation, nil)
	useFakeChunkReadDeadline(ingress)
	store := chunkTestIntakeStore(ingress)
	store.saveErr = errors.New("database unavailable")
	client := newChunkTestClient(t, ingress)

	response := client.Do(chunkBodyRequest(t, chunkTestPath, data))
	if response.Status != http.StatusInternalServerError {
		t.Fatalf("status = %d body = %s, want 500 when the record commit fails", response.Status, response.Body)
	}
	assertChunkFailureCode(t, response, "chunk_ingest_failed")
	if record := store.record(reservation.ID); len(record.Manifest) != 0 || record.StagingLease != nil {
		t.Fatalf("failed commit changed the record: %+v", record)
	}
}

// TestChunkIngressFailsClosedWithoutAnIntakeStore pins that an unwired ingress
// never stages bytes it cannot record.
func TestChunkIngressFailsClosedWithoutAnIntakeStore(t *testing.T) {
	data := []byte("hello chunk")
	reservation := newTestChunkReservation(t, int64(len(data)))
	ingress, resolver, spool := newChunkTestIngress(t, reservation, nil)
	useFakeChunkReadDeadline(ingress)
	ingress.UseChunkIntake(nil)
	client := newChunkTestClient(t, ingress)

	source := newCountingChunkBody(string(data))
	request := httptest.NewRequest(http.MethodPut, chunkTestPath, source)
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set(ChunkSHA256Header, chunkDigest(data))
	request.ContentLength = int64(len(data))

	response := client.Do(request)
	if response.Status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body = %s, want 503", response.Status, response.Body)
	}
	assertChunkFailureCode(t, response, "storage_unavailable")
	if got := source.reads.Load(); got != 0 {
		t.Fatalf("handler read the body %d times without an intake store", got)
	}
	if got := resolver.calls.Load(); got != 0 {
		t.Fatalf("resolver calls = %d, want 0", got)
	}
	assertChunkNotStaged(t, spool, reservation.Token, 0)
}

// TestChunkIngressCompletesAMultiChunkFile stages every chunk of a real
// multi-chunk file and finishes it: the manifest accumulates the exact entries
// and covers the pinned size, so the upload is no longer rejected as incomplete.
func TestChunkIngressCompletesAMultiChunkFile(t *testing.T) {
	const size = uploads.MaxChunkBytes + 5
	reservation := newTestChunkReservation(t, size)
	ingress, resolver, _ := newChunkTestIngress(t, reservation, nil)
	useFakeChunkReadDeadline(ingress)
	client := newChunkTestClient(t, ingress)

	first := bytes.Repeat([]byte("a"), int(uploads.MaxChunkBytes))
	second := []byte("tail!")
	secondPath := "/clouds/42/items/uploads/7/chunks/1"

	for _, chunk := range []struct {
		path string
		data []byte
	}{
		{path: chunkTestPath, data: first},
		{path: secondPath, data: second},
	} {
		if response := client.Do(chunkBodyRequest(t, chunk.path, chunk.data)); response.Status != http.StatusCreated {
			t.Fatalf("chunk %s status = %d body = %s", chunk.path, response.Status, response.Body)
		}
	}

	store := chunkTestIntakeStore(ingress)
	record := store.record(reservation.ID)
	if len(record.Manifest) != 2 {
		t.Fatalf("manifest = %+v, want both chunks committed", record.Manifest)
	}
	if err := uploads.VerifyChunkManifest(size, record.Manifest); err != nil {
		t.Fatalf("committed manifest does not cover the pinned size: %v", err)
	}

	finished := newChunkFinishTestClient(t, store, resolver).PostJSON(chunkFinishPath, map[string]any{})
	if finished.Status != http.StatusOK {
		t.Fatalf("finish status = %d body = %s, want the multi-chunk file handed off", finished.Status, finished.Body)
	}
	if body := decodeUploadBody(t, finished); body["status"] != "queued" {
		t.Fatalf("finish body = %s", finished.Body)
	}
}

// TestChunkIngressFailsClosedOnAMismatchedIntakeSpoolToken pins the ruling that
// the staging token is the intake's own spool token: if the record names a
// different spool directory than the staged bytes, the manifest write fails
// instead of handing the worker the wrong chunks.
func TestChunkIngressFailsClosedOnAMismatchedIntakeSpoolToken(t *testing.T) {
	data := []byte("hello chunk")
	reservation := newTestChunkReservation(t, int64(len(data)))
	ingress, _, _ := newChunkTestIngress(t, reservation, nil)
	useFakeChunkReadDeadline(ingress)
	store := chunkTestIntakeStore(ingress)
	mismatched := store.record(reservation.ID)
	mismatched.Snapshot.SpoolToken = strings.Repeat("f", 32)
	store.replace(mismatched)
	client := newChunkTestClient(t, ingress)

	response := client.Do(chunkBodyRequest(t, chunkTestPath, data))
	if response.Status != http.StatusConflict {
		t.Fatalf("status = %d body = %s, want 409 for a mismatched intake token", response.Status, response.Body)
	}
	assertChunkFailureCode(t, response, "conflict")
	if record := store.record(reservation.ID); len(record.Manifest) != 0 || record.StagingLease != nil {
		t.Fatalf("mismatched token recorded a chunk: %+v", record)
	}
}
