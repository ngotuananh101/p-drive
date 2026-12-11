package cloudfiles

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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

var uploadTestNow = time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

const (
	uploadReservePath  = "/clouds/42/items/uploads"
	uploadPartsPath    = "/clouds/42/items/uploads/7/parts"
	uploadFinalizePath = "/clouds/42/items/uploads/7/finalize"
	uploadBodyPath     = "/clouds/42/items/uploads/7/content"
	uploadCancelPath   = "/clouds/42/items/uploads/7"
)

type uploadTestPolicy struct {
	Provider     string
	Status       string
	DirectUpload bool
}

type fakeUploadReader struct {
	policy    uploadTestPolicy
	policyErr error
	parentRef string
	parentErr error
	item      item
	itemErr   error

	policyCalls int
	parentCalls int
	itemCalls   int
}

func (r *fakeUploadReader) UploadPolicy(context.Context, int64, int64) (UploadPolicy, error) {
	r.policyCalls++
	if r.policyErr != nil {
		return UploadPolicy{}, r.policyErr
	}
	return UploadPolicy{
		Provider: r.policy.Provider, Status: r.policy.Status,
		DirectUpload: r.policy.DirectUpload,
	}, nil
}

func (r *fakeUploadReader) ParentRef(context.Context, int64, int64) (string, error) {
	r.parentCalls++
	return r.parentRef, r.parentErr
}

func (r *fakeUploadReader) UploadedItem(context.Context, int64, int64, int64) (item, error) {
	r.itemCalls++
	return r.item, r.itemErr
}

type fakeUploadService struct {
	reserveFn         func(context.Context, uploads.ReserveCommand) (uploads.Reservation, error)
	stateFn           func(context.Context, int64, int64, int64) (uploads.Reservation, error)
	beginSessionFn    func(context.Context, uploads.BeginMultipartSessionCommand) (uploads.MultipartSessionClaim, error)
	attachFn          func(context.Context, uploads.AttachSessionCommand) (uploads.Reservation, error)
	beginCompletionFn func(context.Context, uploads.BeginCompletionCommand) (uploads.Reservation, error)
	finalizeFn        func(context.Context, uploads.FinalizeCommand) (uploads.FinalizeResult, error)
	abortFn           func(context.Context, uploads.AbortCommand) error

	reserveCalls         int32
	stateCalls           int32
	beginSessionCalls    int32
	attachCalls          int32
	beginCompletionCalls int32
	finalizeCalls        int32
	abortCalls           int32

	reserveCommand         uploads.ReserveCommand
	attachCommand          uploads.AttachSessionCommand
	beginCompletionCommand uploads.BeginCompletionCommand
	finalizeCommand        uploads.FinalizeCommand
	abortCommand           uploads.AbortCommand
}

func (s *fakeUploadService) Reserve(ctx context.Context, command uploads.ReserveCommand) (uploads.Reservation, error) {
	atomic.AddInt32(&s.reserveCalls, 1)
	s.reserveCommand = command
	if s.reserveFn != nil {
		return s.reserveFn(ctx, command)
	}
	return uploads.Reservation{}, errors.New("unexpected reserve")
}

func (s *fakeUploadService) ReservationState(ctx context.Context, userID, connectionID, reservationID int64) (uploads.Reservation, error) {
	atomic.AddInt32(&s.stateCalls, 1)
	if s.stateFn != nil {
		return s.stateFn(ctx, userID, connectionID, reservationID)
	}
	return uploads.Reservation{}, errors.New("unexpected reservation state")
}

func (s *fakeUploadService) BeginMultipartSession(ctx context.Context, command uploads.BeginMultipartSessionCommand) (uploads.MultipartSessionClaim, error) {
	atomic.AddInt32(&s.beginSessionCalls, 1)
	if s.beginSessionFn != nil {
		return s.beginSessionFn(ctx, command)
	}
	return uploads.MultipartSessionClaim{}, errors.New("unexpected begin session")
}

func (s *fakeUploadService) AttachMultipartSession(ctx context.Context, command uploads.AttachSessionCommand) (uploads.Reservation, error) {
	atomic.AddInt32(&s.attachCalls, 1)
	s.attachCommand = command
	if s.attachFn != nil {
		return s.attachFn(ctx, command)
	}
	return uploads.Reservation{}, errors.New("unexpected attach")
}

func (s *fakeUploadService) BeginCompletion(ctx context.Context, command uploads.BeginCompletionCommand) (uploads.Reservation, error) {
	atomic.AddInt32(&s.beginCompletionCalls, 1)
	s.beginCompletionCommand = command
	if s.beginCompletionFn != nil {
		return s.beginCompletionFn(ctx, command)
	}
	return uploads.Reservation{}, errors.New("unexpected begin completion")
}

func (s *fakeUploadService) Finalize(ctx context.Context, command uploads.FinalizeCommand) (uploads.FinalizeResult, error) {
	atomic.AddInt32(&s.finalizeCalls, 1)
	s.finalizeCommand = command
	if s.finalizeFn != nil {
		return s.finalizeFn(ctx, command)
	}
	return uploads.FinalizeResult{}, errors.New("unexpected finalize")
}

func (s *fakeUploadService) Abort(ctx context.Context, command uploads.AbortCommand) error {
	atomic.AddInt32(&s.abortCalls, 1)
	s.abortCommand = command
	if s.abortFn != nil {
		return s.abortFn(ctx, command)
	}
	return errors.New("unexpected abort")
}

type uploadTransportRecorder struct {
	multipart uploads.MultipartTransport
	stream    uploads.StreamTransport
	err       error
	calls     int
}

func (r *uploadTransportRecorder) Multipart(context.Context, int64, int64) (uploads.MultipartTransport, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	if r.multipart == nil {
		return nil, errUploadTransportUnavailable
	}
	return r.multipart, nil
}

func (r *uploadTransportRecorder) Stream(context.Context, int64, int64) (uploads.StreamTransport, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	if r.stream == nil {
		return nil, errUploadTransportUnavailable
	}
	return r.stream, nil
}

type fakeMultipartTransport struct {
	kind uploads.TransportKind

	beginFn    func(context.Context, uploads.Reservation) (uploads.MultipartSession, error)
	signFn     func(context.Context, uploads.Reservation, uploads.MultipartSession, int) (uploads.SignedPart, error)
	listFn     func(context.Context, uploads.Reservation, uploads.MultipartSession) ([]uploads.Part, error)
	completeFn func(context.Context, uploads.Reservation, uploads.MultipartSession, []uploads.Part) (uploads.ObjectMetadata, error)
	statFn     func(context.Context, uploads.Reservation) (uploads.ObjectMetadata, error)
	abortFn    func(context.Context, uploads.Reservation, uploads.MultipartSession) error

	mu         sync.Mutex
	order      []string
	beginCalls int
	signCalls  int
	listCalls  int
	compCalls  int
	statCalls  int

	signPart int
	signRes  uploads.Reservation
	signSes  uploads.MultipartSession
}

func (t *fakeMultipartTransport) Kind() uploads.TransportKind {
	if t.kind == "" {
		return uploads.TransportMultipart
	}
	return t.kind
}

func (t *fakeMultipartTransport) record(name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.order = append(t.order, name)
}

func (t *fakeMultipartTransport) Begin(ctx context.Context, reservation uploads.Reservation) (uploads.MultipartSession, error) {
	t.record("begin")
	t.beginCalls++
	if t.beginFn != nil {
		return t.beginFn(ctx, reservation)
	}
	return uploads.MultipartSession{ID: "provider-upload-1"}, nil
}

func (t *fakeMultipartTransport) SignPart(ctx context.Context, reservation uploads.Reservation, session uploads.MultipartSession, partNumber int) (uploads.SignedPart, error) {
	t.record("sign")
	t.signCalls++
	t.signPart = partNumber
	t.signRes = reservation
	t.signSes = session
	if t.signFn != nil {
		return t.signFn(ctx, reservation, session, partNumber)
	}
	return uploads.SignedPart{Number: partNumber, URL: "https://provider.example/part", Headers: map[string]string{"Content-Type": "application/octet-stream"}, ExpiresAt: uploadTestNow.Add(5 * time.Minute)}, nil
}

func (t *fakeMultipartTransport) ListParts(ctx context.Context, reservation uploads.Reservation, session uploads.MultipartSession) ([]uploads.Part, error) {
	t.record("list")
	t.listCalls++
	if t.listFn != nil {
		return t.listFn(ctx, reservation, session)
	}
	return nil, errors.New("unexpected list")
}

func (t *fakeMultipartTransport) Complete(ctx context.Context, reservation uploads.Reservation, session uploads.MultipartSession, parts []uploads.Part) (uploads.ObjectMetadata, error) {
	t.record("complete")
	t.compCalls++
	if t.completeFn != nil {
		return t.completeFn(ctx, reservation, session, parts)
	}
	return uploads.ObjectMetadata{}, errors.New("unexpected complete")
}

func (t *fakeMultipartTransport) Stat(ctx context.Context, reservation uploads.Reservation) (uploads.ObjectMetadata, error) {
	t.record("stat")
	t.statCalls++
	if t.statFn != nil {
		return t.statFn(ctx, reservation)
	}
	return uploads.ObjectMetadata{}, errors.New("unexpected stat")
}

func (t *fakeMultipartTransport) Abort(context.Context, uploads.Reservation, uploads.MultipartSession) error {
	t.record("abort")
	return errors.New("unexpected abort")
}

func (t *fakeMultipartTransport) events() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.order...)
}

type fakeStreamTransport struct {
	writeFn func(context.Context, uploads.Reservation, io.Reader) (uploads.ObjectMetadata, error)
	statFn  func(context.Context, uploads.Reservation) (uploads.ObjectMetadata, error)

	writeCalls int32
	statCalls  int32
	bytesRead  atomic.Int64
}

func (t *fakeStreamTransport) Kind() uploads.TransportKind { return uploads.TransportProxy }

func (t *fakeStreamTransport) Write(ctx context.Context, reservation uploads.Reservation, body io.Reader) (uploads.ObjectMetadata, error) {
	atomic.AddInt32(&t.writeCalls, 1)
	if t.writeFn != nil {
		return t.writeFn(ctx, reservation, body)
	}
	data, err := io.ReadAll(body)
	t.bytesRead.Add(int64(len(data)))
	if err != nil {
		return uploads.ObjectMetadata{}, err
	}
	return uploads.ObjectMetadata{SizeBytes: int64(len(data)), ContentType: reservation.ContentType, Nonce: reservation.Nonce, ProviderRef: reservation.DestinationRef}, nil
}

func (t *fakeStreamTransport) Stat(ctx context.Context, reservation uploads.Reservation) (uploads.ObjectMetadata, error) {
	atomic.AddInt32(&t.statCalls, 1)
	if t.statFn != nil {
		return t.statFn(ctx, reservation)
	}
	return uploads.ObjectMetadata{}, errors.New("unexpected stat")
}

func newUploadTestHandlers(service UploadService, reader UploadReader, transports UploadTransportProvider) *UploadHandlers {
	handlers := NewUploadHandlers(service, reader, transports)
	handlers.now = func(context.Context) time.Time { return uploadTestNow }
	handlers.index = func(context.Context, uploads.Reservation, uploads.ObjectMetadata) (int64, error) { return 77, nil }
	return handlers
}

func newUploadTestClient(t *testing.T, handlers *UploadHandlers) *webtest.Client {
	t.Helper()
	cfg := config.Default()
	cfg.Session.Encrypt = false
	cfg.Session.Cookie = "pdrive_upload_test_session"
	cfg.Session.Lifetime = time.Hour

	router := routing.New()
	group := router.JSON().Middleware(
		middleware.StartSession{Store: session.NewMemoryStore(time.Hour)},
		middleware.ValidateCSRFToken{},
		auth.Via(func(*web.Request) (*models.User, error) { return &models.User{ID: 5}, nil }),
	)
	group.Get("/token", func(r *web.Request) *web.Response { return web.Text(r.Session().Token()) })
	group.Post("/clouds/{connection}/items/uploads", handlers.Reserve)
	group.Post("/clouds/{connection}/items/uploads/{upload}/parts", handlers.SignPart)
	group.Post("/clouds/{connection}/items/uploads/{upload}/finalize", handlers.Finalize)
	group.Post("/clouds/{connection}/items/uploads/{upload}/content", handlers.Body)
	group.Delete("/clouds/{connection}/items/uploads/{upload}", handlers.Cancel)

	handler, err := router.Handler()
	if err != nil {
		t.Fatal(err)
	}
	return webtest.New(t, &web.Kernel{Config: cfg, Handler: handler, Logger: slog.New(slog.DiscardHandler)})
}

func multipartReservation() uploads.Reservation {
	return uploads.Reservation{
		ID: 7, UserID: 5, ConnectionID: 42, Provider: "s3", Transport: uploads.TransportMultipart,
		ParentID: int64Pointer(9), ParentRef: "docs/", Name: "report.pdf",
		DestinationRef: "docs/report.pdf", SizeBytes: 12 << 20, ContentType: "application/pdf",
		Nonce: "nonce-secret", IdempotencyKey: "idem-1",
		PartSize: 8 << 20, PartCount: 2, Status: uploads.StatusPending,
		ExpiresAt: uploadTestNow.Add(23 * time.Hour),
	}
}

func proxyReservation() uploads.Reservation {
	return uploads.Reservation{
		ID: 7, UserID: 5, ConnectionID: 42, Provider: "s3", Transport: uploads.TransportProxy,
		ParentID: int64Pointer(9), ParentRef: "docs/", Name: "zero.txt",
		DestinationRef: "docs/zero.txt", SizeBytes: 10, ContentType: "text/plain",
		Nonce: "nonce-proxy", IdempotencyKey: "idem-proxy", Status: uploads.StatusPending,
		ExpiresAt: uploadTestNow.Add(5 * time.Minute),
	}
}

func int64Pointer(value int64) *int64 { return &value }

func decodeUploadBody(t *testing.T, response *webtest.Response) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(response.Body), &decoded); err != nil {
		t.Fatalf("body is not JSON: %v: %s", err, response.Body)
	}
	return decoded
}

func uploadViewBody(t *testing.T, response *webtest.Response) map[string]any {
	t.Helper()
	body := decodeUploadBody(t, response)
	view, ok := body["upload"].(map[string]any)
	if !ok {
		t.Fatalf("body has no upload view: %s", response.Body)
	}
	return view
}

func activeUploadReader(provider string, direct bool) *fakeUploadReader {
	return &fakeUploadReader{
		policy:    uploadTestPolicy{Provider: provider, Status: "active", DirectUpload: direct},
		parentRef: "docs/",
	}
}

func TestReserveChoosesMultipartOnlyForEnabledS3(t *testing.T) {
	for _, tt := range []struct {
		name       string
		provider   string
		direct     bool
		size       int64
		wantStatus int
		wantCode   string
		wantKind   uploads.TransportKind
		calls      bool
	}{
		{name: "s3 direct positive", provider: "s3", direct: true, size: 12 << 20, wantStatus: http.StatusCreated, wantKind: uploads.TransportMultipart, calls: true},
		{name: "s3 direct zero uses proxy", provider: "s3", direct: true, size: 0, wantStatus: http.StatusCreated, wantKind: uploads.TransportProxy, calls: true},
		{name: "s3 direct negative stays invalid", provider: "s3", direct: true, size: -1, wantStatus: http.StatusUnprocessableEntity, wantCode: "invalid"},
		{name: "s3 proxy zero", provider: "s3", direct: false, size: 0, wantStatus: http.StatusCreated, wantKind: uploads.TransportProxy, calls: true},
		{name: "non-s3 proxy", provider: "google", direct: false, size: 4, wantStatus: http.StatusCreated, wantKind: uploads.TransportProxy, calls: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reader := activeUploadReader(tt.provider, tt.direct)
			reservation := multipartReservation()
			if tt.wantKind == uploads.TransportProxy {
				reservation = proxyReservation()
				reservation.SizeBytes = tt.size
			}
			service := &fakeUploadService{reserveFn: func(context.Context, uploads.ReserveCommand) (uploads.Reservation, error) {
				return reservation, nil
			}}
			transports := &uploadTransportRecorder{}
			handlers := newUploadTestHandlers(service, reader, transports)
			client := newUploadTestClient(t, handlers)

			response := client.PostJSON(uploadReservePath, map[string]any{
				"name": "report.pdf", "parent_id": 9, "size_bytes": tt.size,
				"content_type": "application/pdf", "idempotency_key": "idem-1",
			})

			if response.Status != tt.wantStatus {
				t.Fatalf("status = %d body = %s, want %d", response.Status, response.Body, tt.wantStatus)
			}
			if !tt.calls {
				if atomic.LoadInt32(&service.reserveCalls) != 0 {
					t.Fatal("invalid reservation reached the state service")
				}
				if !strings.Contains(response.Body, `"code":"`+tt.wantCode+`"`) {
					t.Fatalf("body = %s, want code %q", response.Body, tt.wantCode)
				}
				return
			}
			if tt.wantKind != "" && service.reserveCommand.Transport != tt.wantKind {
				t.Fatalf("transport = %q, want %q", service.reserveCommand.Transport, tt.wantKind)
			}
			if service.reserveCommand.UserID != 5 || service.reserveCommand.ConnectionID != 42 {
				t.Fatalf("reservation ownership = %#v", service.reserveCommand)
			}
			view := uploadViewBody(t, response)
			if view["transport"] != string(tt.wantKind) {
				t.Fatalf("view transport = %v", view["transport"])
			}
			for _, forbidden := range []string{"url", "nonce", "provider_upload_id", "idempotency_key", "secret", "X-Amz"} {
				if strings.Contains(response.Body, `"`+forbidden+`"`) || strings.Contains(response.Body, forbidden) && forbidden == "X-Amz" {
					t.Fatalf("reservation response exposed %q: %s", forbidden, response.Body)
				}
			}
			if response.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", response.Header.Get("Cache-Control"))
			}
		})
	}
}

func TestReserveRejectsInactiveOrForeignConnectionsBeforeState(t *testing.T) {
	for _, tt := range []struct {
		name   string
		policy uploadTestPolicy
		err    error
		status int
		code   string
	}{
		{name: "inactive", policy: uploadTestPolicy{Provider: "s3", Status: "disconnected", DirectUpload: true}, status: http.StatusConflict, code: "inactive"},
		{name: "foreign or missing", err: errConnectionNotFound, status: http.StatusNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reader := &fakeUploadReader{policy: tt.policy, policyErr: tt.err, parentRef: "docs/"}
			service := &fakeUploadService{}
			handlers := newUploadTestHandlers(service, reader, &uploadTransportRecorder{})
			client := newUploadTestClient(t, handlers)

			response := client.PostJSON(uploadReservePath, map[string]any{
				"name": "report.pdf", "size_bytes": 4, "content_type": "text/plain", "idempotency_key": "idem-1",
			})

			if response.Status != tt.status {
				t.Fatalf("status = %d body = %s", response.Status, response.Body)
			}
			if tt.code != "" && !strings.Contains(response.Body, `"code":"`+tt.code+`"`) {
				t.Fatalf("body = %s, want code %q", response.Body, tt.code)
			}
			if atomic.LoadInt32(&service.reserveCalls) != 0 {
				t.Fatal("unowned or inactive connection reached state")
			}
		})
	}
}

func TestReserveMapsMalformedInput(t *testing.T) {
	reader := activeUploadReader("s3", true)
	service := &fakeUploadService{reserveFn: func(context.Context, uploads.ReserveCommand) (uploads.Reservation, error) {
		return uploads.Reservation{}, uploads.ErrReservationNotFound
	}}
	handlers := newUploadTestHandlers(service, reader, &uploadTransportRecorder{})
	client := newUploadTestClient(t, handlers)

	request := httptest.NewRequest(http.MethodPost, uploadReservePath, strings.NewReader("{"))
	request.Header.Set("Content-Type", "application/json")
	request.ContentLength = 1
	malformed := client.Do(request)
	if malformed.Status != http.StatusBadRequest {
		t.Fatalf("malformed status = %d body = %s", malformed.Status, malformed.Body)
	}

	for _, tt := range []struct {
		name    string
		payload map[string]any
	}{
		{name: "missing size", payload: map[string]any{"name": "report.pdf", "content_type": "application/pdf", "idempotency_key": "idem-1"}},
		{name: "null size", payload: map[string]any{"name": "report.pdf", "size_bytes": nil, "content_type": "application/pdf", "idempotency_key": "idem-1"}},
		{name: "negative size", payload: map[string]any{"name": "report.pdf", "size_bytes": -1, "content_type": "application/pdf", "idempotency_key": "idem-1"}},
		{name: "zero parent", payload: map[string]any{"name": "report.pdf", "parent_id": 0, "size_bytes": 1, "content_type": "application/pdf", "idempotency_key": "idem-1"}},
		{name: "negative parent", payload: map[string]any{"name": "report.pdf", "parent_id": -2, "size_bytes": 1, "content_type": "application/pdf", "idempotency_key": "idem-1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before := atomic.LoadInt32(&service.reserveCalls)
			response := client.PostJSON(uploadReservePath, tt.payload)
			if response.Status != http.StatusUnprocessableEntity || !strings.Contains(response.Body, `"code":"invalid"`) {
				t.Fatalf("response = %d %s", response.Status, response.Body)
			}
			if atomic.LoadInt32(&service.reserveCalls) != before {
				t.Fatal("invalid reservation input reached the state service")
			}
		})
	}
}

func TestReserveStartsOneChunkIntakeForProxyReservation(t *testing.T) {
	reservation := proxyReservation()
	reservation.CreatedAt = uploadTestNow
	service := &fakeUploadService{reserveFn: func(context.Context, uploads.ReserveCommand) (uploads.Reservation, error) {
		return reservation, nil
	}}
	store := newFakeChunkFinishStore()
	handlers := newUploadTestHandlers(service, activeUploadReader("google", false), nil)
	handlers.UseChunkIntake(store)
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadReservePath, map[string]any{
		"name": "zero.txt", "parent_id": 9, "size_bytes": 10,
		"content_type": "text/plain", "idempotency_key": "idem-proxy",
	})
	if response.Status != http.StatusCreated {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if view := uploadViewBody(t, response); view["id"] != float64(7) {
		t.Fatalf("reservation id = %v, want 7", view["id"])
	}
	record := store.record(7)
	if record.Version != 1 {
		t.Fatalf("stored revision = %d, want 1", record.Version)
	}
	if record.Status != uploads.ChunkIntakeReceiving {
		t.Fatalf("intake status = %q, want receiving", record.Status)
	}
	if store.saves != 1 {
		t.Fatalf("save calls = %d, want exactly one insert", store.saves)
	}
	if !uploads.ValidUploadID(record.Snapshot.SpoolToken) {
		t.Fatalf("spool token = %q, want a valid upload id", record.Snapshot.SpoolToken)
	}
	if record.Snapshot.ReservationID != 7 || record.Snapshot.UserID != 5 || record.Snapshot.ConnectionID != 42 {
		t.Fatalf("snapshot identity = %#v", record.Snapshot)
	}
	if record.Snapshot.Provider != "s3" || record.Snapshot.Name != "zero.txt" {
		t.Fatalf("snapshot provider/name = %q/%q", record.Snapshot.Provider, record.Snapshot.Name)
	}
	if record.Snapshot.ParentID == nil || *record.Snapshot.ParentID != 9 {
		t.Fatalf("snapshot parent = %v, want 9", record.Snapshot.ParentID)
	}
	if record.Snapshot.DestinationRef != "docs/zero.txt" || record.Snapshot.SizeBytes != 10 {
		t.Fatalf("snapshot destination/size = %q/%d", record.Snapshot.DestinationRef, record.Snapshot.SizeBytes)
	}
	if !record.Snapshot.StartedAt.Equal(uploadTestNow) {
		t.Fatalf("snapshot start = %v, want the reservation start %v", record.Snapshot.StartedAt, uploadTestNow)
	}
	if want := uploadTestNow.Add(uploads.ChunkIntakeTTL); !record.Snapshot.ExpiresAt.Equal(want) {
		t.Fatalf("snapshot expiry = %v, want %v", record.Snapshot.ExpiresAt, want)
	}
	if strings.Contains(response.Body, record.Snapshot.SpoolToken) {
		t.Fatalf("reservation response exposed the spool token: %s", response.Body)
	}
	// The browser stops chunking at the deadline it is given, so the proxy
	// reservation must advertise the intake window instead of the reservation's
	// short URL lifetime.
	advertised := uploadViewBody(t, response)["expires_at"]
	want := record.Snapshot.ExpiresAt.UTC().Format(time.RFC3339)
	if advertised != want {
		t.Fatalf("advertised expiry = %v, want the intake deadline %s", advertised, want)
	}
	if !record.Snapshot.ExpiresAt.After(reservation.ExpiresAt) {
		t.Fatalf("intake deadline %v does not outlive the reservation expiry %v", record.Snapshot.ExpiresAt, reservation.ExpiresAt)
	}
}

func TestRepeatedReserveDoesNotCreateSecondChunkIntake(t *testing.T) {
	reservation := proxyReservation()
	reservation.CreatedAt = uploadTestNow
	service := &fakeUploadService{reserveFn: func(context.Context, uploads.ReserveCommand) (uploads.Reservation, error) {
		return reservation, nil
	}}
	store := newFakeChunkFinishStore()
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", false), nil)
	handlers.UseChunkIntake(store)
	client := newUploadTestClient(t, handlers)
	payload := map[string]any{
		"name": "zero.txt", "parent_id": 9, "size_bytes": 10,
		"content_type": "text/plain", "idempotency_key": "idem-proxy",
	}

	first := client.PostJSON(uploadReservePath, payload)
	if first.Status != http.StatusCreated {
		t.Fatalf("first status = %d body = %s", first.Status, first.Body)
	}
	created := store.record(7)
	second := client.PostJSON(uploadReservePath, payload)
	if second.Status != http.StatusCreated {
		t.Fatalf("second status = %d body = %s", second.Status, second.Body)
	}
	if got := uploadViewBody(t, second); got["id"] != float64(7) {
		t.Fatalf("second reservation id = %v, want 7", got["id"])
	}
	if store.saves != 1 {
		t.Fatalf("save calls = %d, want the replay to reuse the stored intake", store.saves)
	}
	if replay := store.record(7); replay.Snapshot.SpoolToken != created.Snapshot.SpoolToken ||
		!replay.Snapshot.ExpiresAt.Equal(created.Snapshot.ExpiresAt) {
		t.Fatalf("a repeated reserve rewrote the intake: %#v", replay.Snapshot)
	}
}

func TestReserveWithoutTransportStartsProxyIntake(t *testing.T) {
	for _, tt := range []struct {
		name   string
		direct bool
		size   int64
	}{
		{name: "proxy connection", direct: false, size: 10},
		{name: "zero byte direct connection stays proxy", direct: true, size: 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reservation := proxyReservation()
			reservation.CreatedAt = uploadTestNow
			reservation.SizeBytes = tt.size
			service := &fakeUploadService{reserveFn: func(context.Context, uploads.ReserveCommand) (uploads.Reservation, error) {
				return reservation, nil
			}}
			store := newFakeChunkFinishStore()
			handlers := newUploadTestHandlers(service, activeUploadReader("s3", tt.direct), nil)
			handlers.UseChunkIntake(store)
			client := newUploadTestClient(t, handlers)

			response := client.PostJSON(uploadReservePath, map[string]any{
				"name": "zero.txt", "parent_id": 9, "size_bytes": tt.size,
				"content_type": "text/plain", "idempotency_key": "idem-proxy",
			})
			if response.Status != http.StatusCreated {
				t.Fatalf("status = %d body = %s", response.Status, response.Body)
			}
			if view := uploadViewBody(t, response); view["transport"] != string(uploads.TransportProxy) {
				t.Fatalf("transport = %v, want proxy", view["transport"])
			}
			if record := store.record(7); record.Version != 1 || !uploads.ValidUploadID(record.Snapshot.SpoolToken) {
				t.Fatalf("intake was not started without a transport: %#v", record)
			}
		})
	}
}

func TestReserveRefusesDirectWithoutTransport(t *testing.T) {
	service := &fakeUploadService{}
	store := newFakeChunkFinishStore()
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), nil)
	handlers.UseChunkIntake(store)
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadReservePath, map[string]any{
		"name": "report.pdf", "size_bytes": 12 << 20,
		"content_type": "application/pdf", "idempotency_key": "idem-1",
	})

	if response.Status != http.StatusServiceUnavailable || !strings.Contains(response.Body, `"code":"unavailable"`) {
		t.Fatalf("status = %d body = %s, want a definitive 503 unavailable", response.Status, response.Body)
	}
	if atomic.LoadInt32(&service.reserveCalls) != 0 {
		t.Fatal("a direct reservation with no transport reached the state service")
	}
	if store.saves != 0 {
		t.Fatal("a refused direct reservation started a chunk intake")
	}
}

func TestReserveDirectWithTransportStartsNoChunkIntake(t *testing.T) {
	service := &fakeUploadService{reserveFn: func(context.Context, uploads.ReserveCommand) (uploads.Reservation, error) {
		return multipartReservation(), nil
	}}
	store := newFakeChunkFinishStore()
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), &uploadTransportRecorder{})
	handlers.UseChunkIntake(store)
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadReservePath, map[string]any{
		"name": "report.pdf", "parent_id": 9, "size_bytes": 12 << 20,
		"content_type": "application/pdf", "idempotency_key": "idem-1",
	})
	if response.Status != http.StatusCreated {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if view := uploadViewBody(t, response); view["transport"] != string(uploads.TransportMultipart) {
		t.Fatalf("transport = %v, want multipart", view["transport"])
	}
	if store.saves != 0 {
		t.Fatal("a multipart reservation started a chunk intake")
	}
}

func TestSignPartClaimsOneSessionAttachesThenSigns(t *testing.T) {
	reservation := multipartReservation()
	attached := reservation
	attached.ProviderUploadID = "provider-upload-1"
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		beginSessionFn: func(context.Context, uploads.BeginMultipartSessionCommand) (uploads.MultipartSessionClaim, error) {
			return uploads.MultipartSessionClaim{Reservation: reservation, InitiatedAt: uploadTestNow}, nil
		},
		attachFn: func(_ context.Context, command uploads.AttachSessionCommand) (uploads.Reservation, error) {
			if command.SessionID != "provider-upload-1" || !command.InitiatedAt.Equal(uploadTestNow) {
				t.Fatalf("attach command = %#v", command)
			}
			return attached, nil
		},
	}
	transport := &fakeMultipartTransport{}
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), &uploadTransportRecorder{multipart: transport})
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadPartsPath, map[string]any{"part_number": 2})
	if response.Status != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if atomic.LoadInt32(&service.beginSessionCalls) != 1 || atomic.LoadInt32(&service.attachCalls) != 1 {
		t.Fatalf("session calls begin=%d attach=%d", service.beginSessionCalls, service.attachCalls)
	}
	if transport.beginCalls != 1 || transport.signCalls != 1 || transport.signPart != 2 {
		t.Fatalf("transport begin=%d sign=%d part=%d", transport.beginCalls, transport.signCalls, transport.signPart)
	}
	if transport.signSes.ID != "provider-upload-1" || transport.signRes.ProviderUploadID != "provider-upload-1" {
		t.Fatalf("signature used reservation %#v session %#v", transport.signRes, transport.signSes)
	}
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", response.Header.Get("Cache-Control"))
	}
	body := decodeUploadBody(t, response)
	part, ok := body["part"].(map[string]any)
	if !ok {
		t.Fatalf("body = %s", response.Body)
	}
	if part["url"] != "https://provider.example/part" || part["part_number"] != float64(2) || part["expires_at"] == "" {
		t.Fatalf("part view = %#v", part)
	}
	for _, forbidden := range []string{"provider-upload-1", "nonce-secret", "idempotency_key", "secret_key"} {
		if strings.Contains(response.Body, forbidden) {
			t.Fatalf("part response exposed %q: %s", forbidden, response.Body)
		}
	}
}

func TestSignPartReusesAnAttachedSessionWithoutInitiatingAgain(t *testing.T) {
	reservation := multipartReservation()
	reservation.ProviderUploadID = "existing-session"
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
	}
	transport := &fakeMultipartTransport{}
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), &uploadTransportRecorder{multipart: transport})
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadPartsPath, map[string]any{"part_number": 1})
	if response.Status != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if atomic.LoadInt32(&service.beginSessionCalls) != 0 || transport.beginCalls != 0 {
		t.Fatal("an attached session was initiated again")
	}
	if transport.signSes.ID != "existing-session" {
		t.Fatalf("signed with session %#v", transport.signSes)
	}
}

func TestSignPartRefusesAmbiguousInitiationAndNeverStartsASecondSession(t *testing.T) {
	reservation := multipartReservation()
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		beginSessionFn: func(context.Context, uploads.BeginMultipartSessionCommand) (uploads.MultipartSessionClaim, error) {
			return uploads.MultipartSessionClaim{Reservation: reservation, InitiatedAt: uploadTestNow}, uploads.ErrInitiationAttempted
		},
	}
	transport := &fakeMultipartTransport{}
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), &uploadTransportRecorder{multipart: transport})
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadPartsPath, map[string]any{"part_number": 1})
	if response.Status != http.StatusConflict || !strings.Contains(response.Body, `"code":"initiation_pending"`) {
		t.Fatalf("response = %d %s", response.Status, response.Body)
	}
	if transport.beginCalls != 0 || transport.signCalls != 0 {
		t.Fatal("an ambiguous initiation reached the provider again")
	}
}

func TestSignPartRevalidatesPolicyParentAndLivenessBeforeProviderWork(t *testing.T) {
	for _, tt := range []struct {
		name      string
		mutate    func(*uploads.Reservation, *fakeUploadReader)
		status    int
		code      string
		wantCalls int32
	}{
		{name: "direct upload disabled", mutate: func(_ *uploads.Reservation, reader *fakeUploadReader) { reader.policy.DirectUpload = false }, status: http.StatusConflict, code: "direct_upload_disabled"},
		{name: "parent stale", mutate: func(_ *uploads.Reservation, reader *fakeUploadReader) { reader.parentRef = "moved/" }, status: http.StatusConflict, code: "parent_stale"},
		{name: "expired", mutate: func(reservation *uploads.Reservation, _ *fakeUploadReader) {
			reservation.ExpiresAt = uploadTestNow.Add(-time.Second)
		}, status: http.StatusGone, code: "expired"},
		{name: "completed", mutate: func(reservation *uploads.Reservation, _ *fakeUploadReader) {
			reservation.Status = uploads.StatusCompleted
		}, status: http.StatusConflict, code: "completed"},
		{name: "part outside plan", mutate: func(_ *uploads.Reservation, _ *fakeUploadReader) {}, status: http.StatusUnprocessableEntity, code: "invalid_part"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reservation := multipartReservation()
			reader := activeUploadReader("s3", true)
			tt.mutate(&reservation, reader)
			service := &fakeUploadService{
				stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
			}
			transport := &fakeMultipartTransport{}
			handlers := newUploadTestHandlers(service, reader, &uploadTransportRecorder{multipart: transport})
			client := newUploadTestClient(t, handlers)
			part := 1
			if tt.name == "part outside plan" {
				part = 3
			}

			response := client.PostJSON(uploadPartsPath, map[string]any{"part_number": part})
			if response.Status != tt.status || (tt.code != "" && !strings.Contains(response.Body, `"code":"`+tt.code+`"`)) {
				t.Fatalf("response = %d %s, want %d %s", response.Status, response.Body, tt.status, tt.code)
			}
			if transport.beginCalls != 0 || transport.signCalls != 0 {
				t.Fatal("an unauthorized capability reached the transport")
			}
			if tt.name == "part outside plan" && atomic.LoadInt32(&service.beginSessionCalls) != 0 {
				t.Fatal("an invalid part claimed a provider session")
			}
		})
	}
}

func uploadPlanParts() []uploads.Part {
	return []uploads.Part{
		{Number: 1, SizeBytes: 8 << 20, ETag: "etag-1"},
		{Number: 2, SizeBytes: 4 << 20, ETag: "etag-2"},
	}
}

func uploadPlanBrowserParts() []uploads.Part {
	return []uploads.Part{
		{Number: 1, ETag: "etag-1"},
		{Number: 2, ETag: "etag-2"},
	}
}

func uploadPlanPayload() map[string]any {
	return map[string]any{"parts": []map[string]any{
		{"part_number": 1, "etag": "etag-1"},
		{"part_number": 2, "etag": "etag-2"},
	}}
}

func completedMultipartReservation() uploads.Reservation {
	reservation := multipartReservation()
	reservation.Status = uploads.StatusCompleted
	reservation.ProviderUploadID = "session-1"
	reservation.CompletionAttempted = timePointer(uploadTestNow)
	reservation.ItemID = int64Pointer(77)
	completedAt := uploadTestNow
	reservation.CompletedAt = &completedAt
	return reservation
}

func multipartObject() uploads.ObjectMetadata {
	return uploads.ObjectMetadata{
		SizeBytes: 12 << 20, ContentType: "application/pdf", Nonce: "nonce-secret",
		ProviderRef: "docs/report.pdf",
	}
}

func proxyObject() uploads.ObjectMetadata {
	return uploads.ObjectMetadata{
		SizeBytes: 10, ContentType: "text/plain", Nonce: "nonce-proxy",
		ProviderRef: "docs/zero.txt",
	}
}

func uploadTestItem() item {
	return item{
		ID: 77, ParentID: int64Pointer(9), Kind: "file", Name: "report.pdf",
		MIMEType: stringPointer("application/pdf"), SizeBytes: int64Pointer(12 << 20),
		IndexedAt: uploadTestNow,
	}
}

func TestFinalizeMultipartWinnerListsCompletesThenIndexes(t *testing.T) {
	reservation := multipartReservation()
	reservation.ProviderUploadID = "session-1"
	claim := reservation
	claim.CompletionAttempted = timePointer(uploadTestNow)
	var transport *fakeMultipartTransport
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		beginCompletionFn: func(context.Context, uploads.BeginCompletionCommand) (uploads.Reservation, error) {
			if transport.listCalls != 1 || transport.compCalls != 0 {
				t.Fatalf("begin completion before authoritative list: list=%d complete=%d", transport.listCalls, transport.compCalls)
			}
			return claim, nil
		},
		finalizeFn: func(_ context.Context, command uploads.FinalizeCommand) (uploads.FinalizeResult, error) {
			if command.Object.Nonce != "nonce-secret" || len(command.ListedParts) != 2 || len(command.BrowserParts) != 0 {
				t.Fatalf("finalize command = %#v", command)
			}
			return uploads.FinalizeResult{Reservation: completedMultipartReservation(), ItemID: 77}, nil
		},
	}
	transport = &fakeMultipartTransport{
		listFn: func(context.Context, uploads.Reservation, uploads.MultipartSession) ([]uploads.Part, error) {
			return uploadPlanParts(), nil
		},
		completeFn: func(context.Context, uploads.Reservation, uploads.MultipartSession, []uploads.Part) (uploads.ObjectMetadata, error) {
			return multipartObject(), nil
		},
	}
	reader := activeUploadReader("s3", true)
	reader.item = uploadTestItem()
	handlers := newUploadTestHandlers(service, reader, &uploadTransportRecorder{multipart: transport})
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadFinalizePath, map[string]any{})
	if response.Status != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	events := transport.events()
	if strings.Join(events, ",") != "list,complete" {
		t.Fatalf("transport events = %v, want list then complete", events)
	}
	if atomic.LoadInt32(&service.finalizeCalls) != 1 {
		t.Fatalf("finalize calls = %d", service.finalizeCalls)
	}
	body := decodeUploadBody(t, response)
	if body["status"] != "completed" || body["already_completed"] != false {
		t.Fatalf("body = %s", response.Body)
	}
	itemView, ok := body["item"].(map[string]any)
	if !ok || itemView["id"] != float64(77) {
		t.Fatalf("item view = %#v", body["item"])
	}
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", response.Header.Get("Cache-Control"))
	}
	for _, forbidden := range []string{"session-1", "nonce-secret", "X-Amz-Signature"} {
		if strings.Contains(response.Body, forbidden) {
			t.Fatalf("finalize response exposed %q: %s", forbidden, response.Body)
		}
	}
}

func TestFinalizeReplayOnlyStatsAndReconciles(t *testing.T) {
	reservation := multipartReservation()
	reservation.ProviderUploadID = "session-1"
	reservation.CompletionAttempted = timePointer(uploadTestNow)
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		finalizeFn: func(_ context.Context, command uploads.FinalizeCommand) (uploads.FinalizeResult, error) {
			if len(command.ListedParts) != 0 || len(command.BrowserParts) != 0 {
				t.Fatalf("replay parts = %#v", command.BrowserParts)
			}
			return uploads.FinalizeResult{Reservation: completedMultipartReservation(), ItemID: 77}, nil
		},
	}
	transport := &fakeMultipartTransport{
		statFn: func(context.Context, uploads.Reservation) (uploads.ObjectMetadata, error) {
			return multipartObject(), nil
		},
	}
	reader := activeUploadReader("s3", true)
	reader.item = uploadTestItem()
	handlers := newUploadTestHandlers(service, reader, &uploadTransportRecorder{multipart: transport})
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadFinalizePath, map[string]any{})
	if response.Status != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if transport.listCalls != 0 || transport.compCalls != 0 {
		t.Fatalf("replay listed=%d completed=%d, want neither", transport.listCalls, transport.compCalls)
	}
	if transport.statCalls != 1 {
		t.Fatalf("replay Stat calls = %d", transport.statCalls)
	}
	if atomic.LoadInt32(&service.beginCompletionCalls) != 0 {
		t.Fatal("a claimed replay called BeginCompletion again")
	}
}

func TestFinalizeReplayDoesNotDemoteOnMissingOrUnrelatedObject(t *testing.T) {
	for _, tt := range []struct {
		name string
		stat func(context.Context, uploads.Reservation) (uploads.ObjectMetadata, error)
	}{
		{name: "missing", stat: func(context.Context, uploads.Reservation) (uploads.ObjectMetadata, error) {
			return uploads.ObjectMetadata{}, errors.Join(uploads.ErrProviderObjectNotFound, errors.New("provider 404"))
		}},
		{name: "unrelated", stat: func(context.Context, uploads.Reservation) (uploads.ObjectMetadata, error) {
			object := multipartObject()
			object.Nonce = "some-other-upload"
			return object, nil
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reservation := multipartReservation()
			reservation.ProviderUploadID = "session-1"
			reservation.CompletionAttempted = timePointer(uploadTestNow)
			service := &fakeUploadService{
				stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
			}
			transport := &fakeMultipartTransport{statFn: tt.stat}
			handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), &uploadTransportRecorder{multipart: transport})
			client := newUploadTestClient(t, handlers)

			response := client.PostJSON(uploadFinalizePath, map[string]any{})
			if response.Status != http.StatusConflict || !strings.Contains(response.Body, `"code":"completion_pending"`) {
				t.Fatalf("response = %d %s", response.Status, response.Body)
			}
			if atomic.LoadInt32(&service.finalizeCalls) != 0 {
				t.Fatal("an ambiguous replay demoted or indexed the reservation")
			}
			if transport.compCalls != 0 {
				t.Fatal("an ambiguous replay attempted completion")
			}
			if atomic.LoadInt32(&service.beginCompletionCalls) != 0 {
				t.Fatal("an ambiguous replay claimed completion again")
			}
		})
	}
}

func TestFinalizeWinnerValidatesBrowserPartsBeforeCompletion(t *testing.T) {
	reservation := multipartReservation()
	reservation.ProviderUploadID = "session-1"
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
	}
	transport := &fakeMultipartTransport{
		listFn: func(context.Context, uploads.Reservation, uploads.MultipartSession) ([]uploads.Part, error) {
			return uploadPlanParts(), nil
		},
	}
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), &uploadTransportRecorder{multipart: transport})
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadFinalizePath, map[string]any{"parts": []map[string]any{
		{"part_number": 1, "etag": "wrong"},
		{"part_number": 2, "etag": "etag-2"},
	}})
	if response.Status != http.StatusConflict || !strings.Contains(response.Body, `"code":"part_mismatch"`) {
		t.Fatalf("response = %d %s", response.Status, response.Body)
	}
	if transport.compCalls != 0 || atomic.LoadInt32(&service.finalizeCalls) != 0 {
		t.Fatal("a mismatched browser part list reached completion or finalize")
	}
	if atomic.LoadInt32(&service.beginCompletionCalls) != 0 {
		t.Fatal("a mismatched browser part list claimed completion")
	}
}

func TestFinalizeCompletedReplayReturnsTheSameItemWithoutProviderCalls(t *testing.T) {
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) {
			return completedMultipartReservation(), nil
		},
		finalizeFn: func(context.Context, uploads.FinalizeCommand) (uploads.FinalizeResult, error) {
			return uploads.FinalizeResult{Reservation: completedMultipartReservation(), ItemID: 77, AlreadyCompleted: true}, nil
		},
	}
	transport := &fakeMultipartTransport{}
	reader := activeUploadReader("s3", true)
	reader.item = uploadTestItem()
	handlers := newUploadTestHandlers(service, reader, &uploadTransportRecorder{multipart: transport})
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadFinalizePath, map[string]any{})
	if response.Status != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if atomic.LoadInt32(&service.beginCompletionCalls) != 0 || transport.beginCalls+transport.listCalls+transport.compCalls+transport.statCalls != 0 {
		t.Fatal("a completed replay called the provider")
	}
	body := decodeUploadBody(t, response)
	if body["already_completed"] != true || body["status"] != "completed" {
		t.Fatalf("body = %s", response.Body)
	}
}

func TestFinalizeProxyReadsBackWithoutWriting(t *testing.T) {
	reservation := proxyReservation()
	reservation.CompletionAttempted = timePointer(uploadTestNow)
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		finalizeFn: func(_ context.Context, command uploads.FinalizeCommand) (uploads.FinalizeResult, error) {
			if command.Object.Nonce != "nonce-proxy" {
				t.Fatalf("object = %#v", command.Object)
			}
			return uploads.FinalizeResult{ItemID: 77}, nil
		},
	}
	stream := &fakeStreamTransport{statFn: func(context.Context, uploads.Reservation) (uploads.ObjectMetadata, error) {
		return proxyObject(), nil
	}}
	reader := activeUploadReader("s3", false)
	reader.item = uploadTestItem()
	handlers := newUploadTestHandlers(service, reader, &uploadTransportRecorder{stream: stream})
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadFinalizePath, map[string]any{})
	if response.Status != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if atomic.LoadInt32(&stream.writeCalls) != 0 || atomic.LoadInt32(&stream.statCalls) != 1 {
		t.Fatalf("proxy finalize write=%d stat=%d", stream.writeCalls, stream.statCalls)
	}
	if atomic.LoadInt32(&service.beginCompletionCalls) != 0 {
		t.Fatal("proxy finalize burned a completion claim")
	}
}

func TestFinalizeRequiresACompletionClaimBeforeProxyReadback(t *testing.T) {
	reservation := proxyReservation()
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
	}
	stream := &fakeStreamTransport{}
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", false), &uploadTransportRecorder{stream: stream})
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadFinalizePath, map[string]any{})
	if response.Status != http.StatusConflict || !strings.Contains(response.Body, `"code":"completion_not_allowed"`) {
		t.Fatalf("response = %d %s", response.Status, response.Body)
	}
	if atomic.LoadInt32(&stream.statCalls) != 0 {
		t.Fatal("an unclaimed proxy finalize read the provider")
	}
	if atomic.LoadInt32(&service.beginCompletionCalls) != 0 {
		t.Fatal("an unclaimed proxy finalize claimed completion")
	}
}

func TestFinalizeMapsTerminalReservationStates(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status uploads.Status
		want   int
		code   string
	}{
		{name: "expired", status: uploads.StatusExpired, want: http.StatusGone, code: "expired"},
		{name: "aborted", status: uploads.StatusAborted, want: http.StatusConflict, code: "aborted"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reservation := multipartReservation()
			reservation.Status = tt.status
			service := &fakeUploadService{
				stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
			}
			handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), &uploadTransportRecorder{})
			client := newUploadTestClient(t, handlers)

			response := client.PostJSON(uploadFinalizePath, map[string]any{})
			if response.Status != tt.want || !strings.Contains(response.Body, `"code":"`+tt.code+`"`) {
				t.Fatalf("response = %d %s", response.Status, response.Body)
			}
			if atomic.LoadInt32(&service.beginCompletionCalls) != 0 {
				t.Fatal("a terminal reservation claimed completion")
			}
		})
	}
}

type uploadBodyReader struct {
	reader io.Reader
	reads  atomic.Int64
	bytes  atomic.Int64
}

func newUploadBodyReader(text string) *uploadBodyReader {
	return &uploadBodyReader{reader: strings.NewReader(text)}
}

func (b *uploadBodyReader) Read(p []byte) (int, error) {
	b.reads.Add(1)
	n, err := b.reader.Read(p)
	b.bytes.Add(int64(n))
	return n, err
}

func (b *uploadBodyReader) Close() error { return nil }

func uploadBodyRequest(contentType string, body io.Reader, contentLength int64) *http.Request {
	request := httptest.NewRequest(http.MethodPost, uploadBodyPath, body)
	if contentType == "" {
		request.Header.Del("Content-Type")
	} else {
		request.Header.Set("Content-Type", contentType)
	}
	request.ContentLength = contentLength
	return request
}

func TestRawBodyWritesExactlyOnceAfterClaimAndIndexes(t *testing.T) {
	reservation := proxyReservation()
	claim := reservation
	claim.CompletionAttempted = timePointer(uploadTestNow)
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		beginCompletionFn: func(context.Context, uploads.BeginCompletionCommand) (uploads.Reservation, error) {
			return claim, nil
		},
		finalizeFn: func(_ context.Context, command uploads.FinalizeCommand) (uploads.FinalizeResult, error) {
			if command.Object.Nonce != "nonce-proxy" || command.Object.SizeBytes != 10 {
				t.Fatalf("finalize object = %#v", command.Object)
			}
			return uploads.FinalizeResult{ItemID: 77}, nil
		},
	}
	stream := &fakeStreamTransport{}
	reader := activeUploadReader("s3", false)
	reader.item = uploadTestItem()
	handlers := newUploadTestHandlers(service, reader, &uploadTransportRecorder{stream: stream})
	client := newUploadTestClient(t, handlers)
	body := newUploadBodyReader("0123456789")

	response := client.Do(uploadBodyRequest("application/octet-stream", body, 10))

	if response.Status != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if atomic.LoadInt32(&stream.writeCalls) != 1 || body.bytes.Load() != 10 {
		t.Fatalf("write calls = %d bytes = %d", stream.writeCalls, body.bytes.Load())
	}
	if atomic.LoadInt32(&service.finalizeCalls) != 1 {
		t.Fatalf("finalize calls = %d", service.finalizeCalls)
	}
}

func TestRawBodyReplayNeverReadsTheBodyOrWrites(t *testing.T) {
	reservation := proxyReservation()
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		beginCompletionFn: func(context.Context, uploads.BeginCompletionCommand) (uploads.Reservation, error) {
			return uploads.Reservation{}, uploads.ErrCompletionAttempted
		},
	}
	stream := &fakeStreamTransport{}
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", false), &uploadTransportRecorder{stream: stream})
	client := newUploadTestClient(t, handlers)
	body := newUploadBodyReader("0123456789")

	response := client.Do(uploadBodyRequest("application/octet-stream", body, 10))

	if response.Status != http.StatusConflict || !strings.Contains(response.Body, `"code":"completion_pending"`) {
		t.Fatalf("response = %d %s", response.Status, response.Body)
	}
	if body.reads.Load() != 0 || body.bytes.Load() != 0 {
		t.Fatalf("replay read body: reads=%d bytes=%d", body.reads.Load(), body.bytes.Load())
	}
	if atomic.LoadInt32(&stream.writeCalls) != 0 {
		t.Fatal("replay wrote provider data")
	}
}

func TestRawBodyRejectsFramingBeforeClaimOrRead(t *testing.T) {
	for _, tt := range []struct {
		name          string
		contentType   string
		contentLength int64
		reservation   uploads.Reservation
		status        int
		code          string
	}{
		{name: "content length mismatch", contentType: "application/octet-stream", contentLength: 9, reservation: proxyReservation(), status: http.StatusUnprocessableEntity, code: "content_length_mismatch"},
		{name: "wrong media type", contentType: "text/plain", contentLength: 10, reservation: proxyReservation(), status: http.StatusUnsupportedMediaType, code: "unsupported_media_type"},
		{name: "multipart reservation", contentType: "application/octet-stream", contentLength: 10, reservation: multipartReservation(), status: http.StatusUnprocessableEntity, code: "unsupported_transport"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			service := &fakeUploadService{
				stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return tt.reservation, nil },
			}
			stream := &fakeStreamTransport{}
			handlers := newUploadTestHandlers(service, activeUploadReader("s3", false), &uploadTransportRecorder{stream: stream})
			client := newUploadTestClient(t, handlers)
			body := newUploadBodyReader("0123456789")

			response := client.Do(uploadBodyRequest(tt.contentType, body, tt.contentLength))

			if response.Status != tt.status || !strings.Contains(response.Body, `"code":"`+tt.code+`"`) {
				t.Fatalf("response = %d %s", response.Status, response.Body)
			}
			if atomic.LoadInt32(&service.beginCompletionCalls) != 0 {
				t.Fatal("an invalid body claimed completion")
			}
			if body.reads.Load() != 0 || body.bytes.Load() != 0 {
				t.Fatalf("invalid body was read: reads=%d bytes=%d", body.reads.Load(), body.bytes.Load())
			}
			if atomic.LoadInt32(&stream.writeCalls) != 0 {
				t.Fatal("an invalid body reached the transport")
			}
		})
	}
}

func TestRawBodyRequiresAResolvedTransportBeforeClaim(t *testing.T) {
	reservation := proxyReservation()
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
	}
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", false), &uploadTransportRecorder{})
	client := newUploadTestClient(t, handlers)
	body := newUploadBodyReader("0123456789")

	response := client.Do(uploadBodyRequest("application/octet-stream", body, 10))

	if response.Status != http.StatusServiceUnavailable || !strings.Contains(response.Body, `"code":"unavailable"`) {
		t.Fatalf("response = %d %s", response.Status, response.Body)
	}
	if atomic.LoadInt32(&service.beginCompletionCalls) != 0 || body.reads.Load() != 0 {
		t.Fatal("a missing transport claimed or read the body")
	}
}

func TestRawBodyAmbiguousWriteReportsWithoutFinalizing(t *testing.T) {
	reservation := proxyReservation()
	claim := reservation
	claim.CompletionAttempted = timePointer(uploadTestNow)
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		beginCompletionFn: func(context.Context, uploads.BeginCompletionCommand) (uploads.Reservation, error) {
			return claim, nil
		},
	}
	stream := &fakeStreamTransport{writeFn: func(context.Context, uploads.Reservation, io.Reader) (uploads.ObjectMetadata, error) {
		return uploads.ObjectMetadata{}, errors.Join(uploads.ErrAmbiguousOutcome, context.DeadlineExceeded)
	}}
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", false), &uploadTransportRecorder{stream: stream})
	client := newUploadTestClient(t, handlers)

	response := client.Do(uploadBodyRequest("application/octet-stream", newUploadBodyReader("0123456789"), 10))
	if response.Status != http.StatusBadGateway || !strings.Contains(response.Body, `"code":"ambiguous"`) {
		t.Fatalf("response = %d %s", response.Status, response.Body)
	}
	if atomic.LoadInt32(&service.finalizeCalls) != 0 {
		t.Fatal("an ambiguous write was finalized")
	}
	if strings.Contains(response.Body, "provider") || strings.Contains(response.Body, "http") {
		t.Fatalf("ambiguous response leaked provider detail: %s", response.Body)
	}
}

func TestCancelAbortsLocallyWithoutProviderCalls(t *testing.T) {
	reservation := multipartReservation()
	reservation.ProviderUploadID = "session-1"
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		abortFn: func(_ context.Context, command uploads.AbortCommand) error {
			if command.UserID != 5 || command.ConnectionID != 42 || command.ReservationID != 7 {
				t.Fatalf("abort command = %#v", command)
			}
			return nil
		},
	}
	transport := &fakeMultipartTransport{}
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), &uploadTransportRecorder{multipart: transport})
	client := newUploadTestClient(t, handlers)

	response := client.Delete(uploadCancelPath)
	if response.Status != http.StatusOK || !strings.Contains(response.Body, `"status":"aborted"`) {
		t.Fatalf("response = %d %s", response.Status, response.Body)
	}
	if len(transport.events()) != 0 {
		t.Fatalf("cancel called the provider: %v", transport.events())
	}
}

func TestCancelRefusesWhileCompletionCanStillBeInFlight(t *testing.T) {
	reservation := multipartReservation()
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		abortFn: func(context.Context, uploads.AbortCommand) error { return uploads.ErrCompletionAttempted },
	}
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), &uploadTransportRecorder{})
	client := newUploadTestClient(t, handlers)

	response := client.Delete(uploadCancelPath)
	if response.Status != http.StatusConflict || !strings.Contains(response.Body, `"code":"completion_pending"`) {
		t.Fatalf("response = %d %s", response.Status, response.Body)
	}
}

func TestUploadFailuresAreStableAndSanitized(t *testing.T) {
	leaky := errors.New("https://storage.example/bucket/key?X-Amz-Signature=deadbeef secret_key=AKIA")
	for _, tt := range []struct {
		err    error
		status int
		code   string
	}{
		{err: errConnectionNotFound, status: http.StatusNotFound, code: "not_found"},
		{err: uploads.ErrReservationNotFound, status: http.StatusNotFound, code: "not_found"},
		{err: uploads.ErrParentNotFound, status: http.StatusNotFound, code: "not_found"},
		{err: errConnectionInactive, status: http.StatusConflict, code: "inactive"},
		{err: uploads.ErrConnectionInactive, status: http.StatusConflict, code: "inactive"},
		{err: uploads.ErrCredentialsExpired, status: http.StatusConflict, code: "reconnect"},
		{err: uploads.ErrUploadPending, status: http.StatusConflict, code: "uploads_pending"},
		{err: uploads.ErrFolderWorkPending, status: http.StatusConflict, code: "folder_work_pending"},
		{err: uploads.ErrDestinationPending, status: http.StatusConflict, code: "destination_pending"},
		{err: uploads.ErrIdempotencyConflict, status: http.StatusConflict, code: "idempotency_conflict"},
		{err: uploads.ErrReservationExpired, status: http.StatusGone, code: "expired"},
		{err: uploads.ErrReservationCompleted, status: http.StatusConflict, code: "completed"},
		{err: uploads.ErrReservationAborted, status: http.StatusConflict, code: "aborted"},
		{err: uploads.ErrSessionMissing, status: http.StatusConflict, code: "session_missing"},
		{err: uploads.ErrInitiationRequired, status: http.StatusConflict, code: "initiation_required"},
		{err: uploads.ErrInitiationAttempted, status: http.StatusConflict, code: "initiation_pending"},
		{err: uploads.ErrSessionConflict, status: http.StatusConflict, code: "session_conflict"},
		{err: uploads.ErrCompletionAttempted, status: http.StatusConflict, code: "completion_pending"},
		{err: uploads.ErrCompletionNotAllowed, status: http.StatusConflict, code: "completion_not_allowed"},
		{err: uploads.ErrPartMismatch, status: http.StatusConflict, code: "part_mismatch"},
		{err: uploads.ErrMetadataMismatch, status: http.StatusConflict, code: "metadata_mismatch"},
		{err: uploads.ErrParentStale, status: http.StatusConflict, code: "parent_stale"},
		{err: uploads.ErrUniqueConflict, status: http.StatusConflict, code: "conflict"},
		{err: uploads.ErrDestinationConflict, status: http.StatusConflict, code: "destination_exists"},
		{err: uploads.ErrUnsupportedTransport, status: http.StatusUnprocessableEntity, code: "unsupported_transport"},
		{err: uploads.ErrInvalidReservation, status: http.StatusUnprocessableEntity, code: "invalid"},
		{err: uploads.ErrAmbiguousOutcome, status: http.StatusBadGateway, code: "ambiguous"},
		{err: uploads.ErrConditionalWriteUnsupported, status: http.StatusBadGateway, code: "conditional_unsupported"},
		{err: uploads.ErrCompletionRejected, status: http.StatusBadGateway, code: "completion_rejected"},
		{err: uploads.ErrProviderObjectNotFound, status: http.StatusConflict, code: "object_not_found"},
		{err: errDirectUploadDisabled, status: http.StatusConflict, code: "direct_upload_disabled"},
		{err: uploads.ErrDirectUploadDisabled, status: http.StatusConflict, code: "direct_upload_disabled"},
		{err: errUploadTransportUnavailable, status: http.StatusServiceUnavailable, code: "unavailable"},
		{err: errContentLengthMismatch, status: http.StatusUnprocessableEntity, code: "content_length_mismatch"},
		{err: errUploadPartInvalid, status: http.StatusUnprocessableEntity, code: "invalid_part"},
		{err: uploadUnsupportedMediaError{}, status: http.StatusUnsupportedMediaType, code: "unsupported_media_type"},
		{err: errors.Join(uploads.ErrAmbiguousOutcome, context.DeadlineExceeded), status: http.StatusBadGateway, code: "ambiguous"},
		{err: errors.Join(uploads.ErrAmbiguousOutcome, leaky), status: http.StatusBadGateway, code: "ambiguous"},
		{err: leaky, status: http.StatusInternalServerError, code: "upload_failed"},
	} {
		response := uploadFailure(tt.err)
		if response.Status != tt.status || !bytes.Contains(response.Body, []byte(`"code":"`+tt.code+`"`)) {
			t.Fatalf("%v => %d %s, want %d %s", tt.err, response.Status, response.Body, tt.status, tt.code)
		}
		if bytes.Contains(response.Body, []byte("X-Amz")) || bytes.Contains(response.Body, []byte("storage.example")) ||
			bytes.Contains(response.Body, []byte("AKIA")) || bytes.Contains(response.Body, []byte("https://")) {
			t.Fatalf("failure leaked provider detail: %s", response.Body)
		}
	}
}

func TestIndexUploadedItemUpsertsAgainstBrowse(t *testing.T) {
	for _, fragment := range []string{
		"insert into cloud_items",
		"on conflict (connection_id,kind,provider_ref)",
		"do update set",
		"returning id",
	} {
		if !strings.Contains(indexUploadedItemQuery, fragment) {
			t.Fatalf("query is missing %q: %s", fragment, indexUploadedItemQuery)
		}
	}
}

func TestSignPartRejectsCapabilityBeyondTheReservation(t *testing.T) {
	reservation := multipartReservation()
	reservation.ProviderUploadID = "existing-session"
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
	}
	signURL := "https://provider.example/part"
	transport := &fakeMultipartTransport{signFn: func(context.Context, uploads.Reservation, uploads.MultipartSession, int) (uploads.SignedPart, error) {
		return uploads.SignedPart{Number: 1, URL: signURL, ExpiresAt: reservation.ExpiresAt.Add(time.Hour)}, nil
	}}
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), &uploadTransportRecorder{multipart: transport})
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadPartsPath, map[string]any{"part_number": 1})
	if response.Status != http.StatusBadGateway || !strings.Contains(response.Body, `"code":"ambiguous"`) {
		t.Fatalf("response = %d %s", response.Status, response.Body)
	}
	if strings.Contains(response.Body, signURL) {
		t.Fatalf("rejected capability leaked its URL: %s", response.Body)
	}
}

func TestCancelIsIdempotentForAnAlreadyAbortedReservation(t *testing.T) {
	reservation := multipartReservation()
	reservation.Status = uploads.StatusAborted
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		abortFn: func(context.Context, uploads.AbortCommand) error { return nil },
	}
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), &uploadTransportRecorder{})
	client := newUploadTestClient(t, handlers)

	response := client.Delete(uploadCancelPath)
	if response.Status != http.StatusOK || !strings.Contains(response.Body, `"status":"aborted"`) {
		t.Fatalf("response = %d %s", response.Status, response.Body)
	}
}

func TestUploadEndpointsRejectForeignReservations(t *testing.T) {
	for _, tt := range []struct {
		name    string
		path    string
		payload map[string]any
		state   error
	}{
		{name: "parts", path: uploadPartsPath, payload: map[string]any{"part_number": 1}, state: uploads.ErrConnectionNotFound},
		{name: "finalize", path: uploadFinalizePath, payload: map[string]any{}, state: uploads.ErrReservationNotFound},
		{name: "body", path: uploadBodyPath, state: uploads.ErrConnectionNotFound},
		{name: "cancel", path: uploadCancelPath, state: uploads.ErrConnectionNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			service := &fakeUploadService{
				stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) {
					return uploads.Reservation{}, tt.state
				},
			}
			transportRecorder := &uploadTransportRecorder{}
			handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), transportRecorder)
			client := newUploadTestClient(t, handlers)
			var response *webtest.Response
			switch tt.name {
			case "body":
				response = client.Do(uploadBodyRequest("application/octet-stream", newUploadBodyReader("0123456789"), 10))
			case "cancel":
				response = client.Delete(tt.path)
			default:
				response = client.PostJSON(tt.path, tt.payload)
			}
			if response.Status != http.StatusNotFound || !strings.Contains(response.Body, `"code":"not_found"`) {
				t.Fatalf("response = %d %s", response.Status, response.Body)
			}
			if transportRecorder.calls != 0 || atomic.LoadInt32(&service.beginCompletionCalls) != 0 {
				t.Fatal("a foreign reservation reached state or the provider")
			}
		})
	}
}

func TestFinalizeMultipartStillCompletesAnInFlightUploadAfterDirectWasDisabled(t *testing.T) {
	reservation := multipartReservation()
	reservation.ProviderUploadID = "session-1"
	claim := reservation
	claim.CompletionAttempted = timePointer(uploadTestNow)
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		beginCompletionFn: func(context.Context, uploads.BeginCompletionCommand) (uploads.Reservation, error) {
			return claim, nil
		},
		finalizeFn: func(context.Context, uploads.FinalizeCommand) (uploads.FinalizeResult, error) {
			return uploads.FinalizeResult{ItemID: 77}, nil
		},
	}
	transport := &fakeMultipartTransport{
		listFn: func(context.Context, uploads.Reservation, uploads.MultipartSession) ([]uploads.Part, error) {
			return uploadPlanParts(), nil
		},
		completeFn: func(context.Context, uploads.Reservation, uploads.MultipartSession, []uploads.Part) (uploads.ObjectMetadata, error) {
			return multipartObject(), nil
		},
	}
	reader := activeUploadReader("s3", false)
	reader.item = uploadTestItem()
	handlers := newUploadTestHandlers(service, reader, &uploadTransportRecorder{multipart: transport})
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadFinalizePath, map[string]any{})
	if response.Status != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if transport.compCalls != 1 {
		t.Fatalf("completion calls = %d", transport.compCalls)
	}
}

func TestCancelCompletedReservationIsRejected(t *testing.T) {
	reservation := multipartReservation()
	reservation.Status = uploads.StatusCompleted
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		abortFn: func(context.Context, uploads.AbortCommand) error { return uploads.ErrReservationCompleted },
	}
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), &uploadTransportRecorder{})
	client := newUploadTestClient(t, handlers)

	response := client.Delete(uploadCancelPath)
	if response.Status != http.StatusConflict || !strings.Contains(response.Body, `"code":"completed"`) {
		t.Fatalf("response = %d %s", response.Status, response.Body)
	}
}

func TestFinalizePreClaimListFailureCanRetry(t *testing.T) {
	reservation := multipartReservation()
	reservation.ProviderUploadID = "session-1"
	claim := reservation
	claim.CompletionAttempted = timePointer(uploadTestNow)
	listAttempts := 0
	transport := &fakeMultipartTransport{
		listFn: func(context.Context, uploads.Reservation, uploads.MultipartSession) ([]uploads.Part, error) {
			listAttempts++
			if listAttempts == 1 {
				return nil, errors.New("provider listing unavailable")
			}
			return uploadPlanParts(), nil
		},
		completeFn: func(context.Context, uploads.Reservation, uploads.MultipartSession, []uploads.Part) (uploads.ObjectMetadata, error) {
			return multipartObject(), nil
		},
	}
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		beginCompletionFn: func(context.Context, uploads.BeginCompletionCommand) (uploads.Reservation, error) {
			return claim, nil
		},
		finalizeFn: func(context.Context, uploads.FinalizeCommand) (uploads.FinalizeResult, error) {
			return uploads.FinalizeResult{Reservation: completedMultipartReservation(), ItemID: 77}, nil
		},
	}
	reader := activeUploadReader("s3", true)
	reader.item = uploadTestItem()
	handlers := newUploadTestHandlers(service, reader, &uploadTransportRecorder{multipart: transport})
	client := newUploadTestClient(t, handlers)

	first := client.PostJSON(uploadFinalizePath, uploadPlanPayload())
	if first.Status != http.StatusInternalServerError || !strings.Contains(first.Body, `"code":"upload_failed"`) {
		t.Fatalf("first response = %d %s", first.Status, first.Body)
	}
	if atomic.LoadInt32(&service.beginCompletionCalls) != 0 || transport.compCalls != 0 || atomic.LoadInt32(&service.finalizeCalls) != 0 {
		t.Fatal("a failed pre-claim listing reached the claim, completion, or finalize")
	}

	second := client.PostJSON(uploadFinalizePath, uploadPlanPayload())
	if second.Status != http.StatusOK {
		t.Fatalf("retry response = %d %s", second.Status, second.Body)
	}
	if atomic.LoadInt32(&service.beginCompletionCalls) != 1 || transport.compCalls != 1 || atomic.LoadInt32(&service.finalizeCalls) != 1 {
		t.Fatal("a successful retry did not claim and complete once")
	}
}

func TestFinalizePreClaimPartMismatchCanRetry(t *testing.T) {
	reservation := multipartReservation()
	reservation.ProviderUploadID = "session-1"
	claim := reservation
	claim.CompletionAttempted = timePointer(uploadTestNow)
	listAttempts := 0
	transport := &fakeMultipartTransport{
		listFn: func(context.Context, uploads.Reservation, uploads.MultipartSession) ([]uploads.Part, error) {
			listAttempts++
			parts := uploadPlanParts()
			if listAttempts == 1 {
				parts[0].ETag = "different-provider-etag"
			}
			return parts, nil
		},
		completeFn: func(context.Context, uploads.Reservation, uploads.MultipartSession, []uploads.Part) (uploads.ObjectMetadata, error) {
			return multipartObject(), nil
		},
	}
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
		beginCompletionFn: func(context.Context, uploads.BeginCompletionCommand) (uploads.Reservation, error) {
			return claim, nil
		},
		finalizeFn: func(context.Context, uploads.FinalizeCommand) (uploads.FinalizeResult, error) {
			return uploads.FinalizeResult{Reservation: completedMultipartReservation(), ItemID: 77}, nil
		},
	}
	reader := activeUploadReader("s3", true)
	reader.item = uploadTestItem()
	handlers := newUploadTestHandlers(service, reader, &uploadTransportRecorder{multipart: transport})
	client := newUploadTestClient(t, handlers)

	first := client.PostJSON(uploadFinalizePath, uploadPlanPayload())
	if first.Status != http.StatusConflict || !strings.Contains(first.Body, `"code":"part_mismatch"`) {
		t.Fatalf("first response = %d %s", first.Status, first.Body)
	}
	if atomic.LoadInt32(&service.beginCompletionCalls) != 0 || transport.compCalls != 0 || atomic.LoadInt32(&service.finalizeCalls) != 0 {
		t.Fatal("a pre-claim part mismatch reached the claim, completion, or finalize")
	}

	second := client.PostJSON(uploadFinalizePath, uploadPlanPayload())
	if second.Status != http.StatusOK {
		t.Fatalf("retry response = %d %s", second.Status, second.Body)
	}
	if atomic.LoadInt32(&service.beginCompletionCalls) != 1 || transport.compCalls != 1 || atomic.LoadInt32(&service.finalizeCalls) != 1 {
		t.Fatal("a corrected retry did not claim and complete once")
	}
}

func TestFinalizeCompetingClaimReconcilesWithoutCompleting(t *testing.T) {
	for _, tt := range []struct {
		name       string
		stat       func(context.Context, uploads.Reservation) (uploads.ObjectMetadata, error)
		wantStatus int
		wantCode   string
		wantFinal  int32
	}{
		{name: "object reconciled", stat: func(context.Context, uploads.Reservation) (uploads.ObjectMetadata, error) {
			return multipartObject(), nil
		}, wantStatus: http.StatusOK, wantFinal: 1},
		{name: "object still missing", stat: func(context.Context, uploads.Reservation) (uploads.ObjectMetadata, error) {
			return uploads.ObjectMetadata{}, errors.Join(uploads.ErrProviderObjectNotFound, errors.New("provider 404"))
		}, wantStatus: http.StatusConflict, wantCode: "completion_pending"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reservation := multipartReservation()
			reservation.ProviderUploadID = "session-1"
			claim := reservation
			claim.CompletionAttempted = timePointer(uploadTestNow)
			transport := &fakeMultipartTransport{
				listFn: func(context.Context, uploads.Reservation, uploads.MultipartSession) ([]uploads.Part, error) {
					return uploadPlanParts(), nil
				},
				statFn: tt.stat,
			}
			service := &fakeUploadService{
				stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
				beginCompletionFn: func(context.Context, uploads.BeginCompletionCommand) (uploads.Reservation, error) {
					return claim, uploads.ErrCompletionAttempted
				},
				finalizeFn: func(context.Context, uploads.FinalizeCommand) (uploads.FinalizeResult, error) {
					return uploads.FinalizeResult{Reservation: completedMultipartReservation(), ItemID: 77}, nil
				},
			}
			reader := activeUploadReader("s3", true)
			reader.item = uploadTestItem()
			handlers := newUploadTestHandlers(service, reader, &uploadTransportRecorder{multipart: transport})
			client := newUploadTestClient(t, handlers)

			response := client.PostJSON(uploadFinalizePath, uploadPlanPayload())
			if response.Status != tt.wantStatus {
				t.Fatalf("response = %d %s", response.Status, response.Body)
			}
			if tt.wantCode != "" && !strings.Contains(response.Body, `"code":"`+tt.wantCode+`"`) {
				t.Fatalf("response = %s, want code %q", response.Body, tt.wantCode)
			}
			if transport.compCalls != 0 {
				t.Fatal("a competing claim loser called Complete")
			}
			if atomic.LoadInt32(&service.finalizeCalls) != tt.wantFinal {
				t.Fatalf("finalize calls = %d, want %d", service.finalizeCalls, tt.wantFinal)
			}
		})
	}
}

func TestFinalizePostClaimCompletionFailureIsNotTerminalized(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		code string
	}{
		{name: "ambiguous", err: errors.Join(uploads.ErrAmbiguousOutcome, context.DeadlineExceeded), code: "ambiguous"},
		{name: "rejected", err: uploads.ErrCompletionRejected, code: "completion_rejected"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reservation := multipartReservation()
			reservation.ProviderUploadID = "session-1"
			claim := reservation
			claim.CompletionAttempted = timePointer(uploadTestNow)
			transport := &fakeMultipartTransport{
				listFn: func(context.Context, uploads.Reservation, uploads.MultipartSession) ([]uploads.Part, error) {
					return uploadPlanParts(), nil
				},
				completeFn: func(context.Context, uploads.Reservation, uploads.MultipartSession, []uploads.Part) (uploads.ObjectMetadata, error) {
					return uploads.ObjectMetadata{}, tt.err
				},
			}
			service := &fakeUploadService{
				stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
				beginCompletionFn: func(context.Context, uploads.BeginCompletionCommand) (uploads.Reservation, error) {
					return claim, nil
				},
			}
			handlers := newUploadTestHandlers(service, activeUploadReader("s3", true), &uploadTransportRecorder{multipart: transport})
			client := newUploadTestClient(t, handlers)

			response := client.PostJSON(uploadFinalizePath, uploadPlanPayload())
			if response.Status != http.StatusBadGateway || !strings.Contains(response.Body, `"code":"`+tt.code+`"`) {
				t.Fatalf("response = %d %s", response.Status, response.Body)
			}
			if atomic.LoadInt32(&service.finalizeCalls) != 0 || atomic.LoadInt32(&service.abortCalls) != 0 {
				t.Fatal("a post-claim completion failure was finalized or terminalized")
			}
			if transport.statCalls != 0 {
				t.Fatal("a post-claim completion failure was treated as a HEAD absence")
			}
		})
	}
}

func TestFinalizeProxyClaimMissingObjectDoesNotDemote(t *testing.T) {
	reservation := proxyReservation()
	reservation.CompletionAttempted = timePointer(uploadTestNow)
	service := &fakeUploadService{
		stateFn: func(context.Context, int64, int64, int64) (uploads.Reservation, error) { return reservation, nil },
	}
	stream := &fakeStreamTransport{statFn: func(context.Context, uploads.Reservation) (uploads.ObjectMetadata, error) {
		return uploads.ObjectMetadata{}, errors.Join(uploads.ErrProviderObjectNotFound, errors.New("provider 404"))
	}}
	handlers := newUploadTestHandlers(service, activeUploadReader("s3", false), &uploadTransportRecorder{stream: stream})
	client := newUploadTestClient(t, handlers)

	response := client.PostJSON(uploadFinalizePath, map[string]any{})
	if response.Status != http.StatusConflict || !strings.Contains(response.Body, `"code":"completion_pending"`) {
		t.Fatalf("response = %d %s", response.Status, response.Body)
	}
	if atomic.LoadInt32(&service.finalizeCalls) != 0 || atomic.LoadInt32(&service.abortCalls) != 0 || atomic.LoadInt32(&stream.writeCalls) != 0 {
		t.Fatal("a missing proxy object was demoted or written")
	}
}
