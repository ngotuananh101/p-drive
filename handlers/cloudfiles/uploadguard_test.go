package cloudfiles

import (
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
	"app/services/cloudstorage"
)

const rawUploadTestPath = "/clouds/42/items/upload-stream"

type countingBody struct {
	reader io.Reader
	reads  atomic.Int64
	bytes  atomic.Int64
}

func newCountingBody(text string) *countingBody {
	return &countingBody{reader: strings.NewReader(text)}
}

func (b *countingBody) Read(p []byte) (int, error) {
	b.reads.Add(1)
	n, err := b.reader.Read(p)
	b.bytes.Add(int64(n))

	return n, err
}

func (b *countingBody) Close() error { return nil }

type rawUploadProbe struct {
	calls        atomic.Int64
	bytes        atomic.Int64
	entryReads   atomic.Int64
	bodyLimit    atomic.Int64
	uploadsLimit atomic.Int64
}

func (p *rawUploadProbe) handler(source *countingBody) web.Handler {
	return func(r *web.Request) *web.Response {
		p.calls.Add(1)
		if source != nil {
			p.entryReads.Store(source.reads.Load())
		}
		limits := r.Limits()
		p.bodyLimit.Store(limits.Body)
		p.uploadsLimit.Store(limits.Uploads)
		body, err := io.ReadAll(r.Body)
		p.bytes.Store(int64(len(body)))
		if err != nil {
			return web.Fail(err)
		}

		return web.NoContent()
	}
}

func rawUploadResolver(destination RawUploadDestination, err error) RawUploadResolver {
	return func(context.Context, int64, int64) (RawUploadDestination, error) {
		return destination, err
	}
}

func newRawUploadStack(t *testing.T, acting func() *models.User, resolve RawUploadResolver, slots int, handler web.Handler) *webtest.Client {
	t.Helper()

	cfg := config.Default()
	cfg.Session.Encrypt = false
	cfg.Session.Cookie = "pdrive_test_session"
	cfg.Session.Lifetime = time.Hour

	router := routing.New()
	group := router.JSON().Middleware(
		middleware.StartSession{Store: session.NewMemoryStore(time.Hour)},
		middleware.ValidateCSRFToken{},
		auth.Via(func(*web.Request) (*models.User, error) { return acting(), nil }),
	)
	group.Get("/token", func(r *web.Request) *web.Response {
		return web.Text(r.Session().Token())
	})
	group.Get("/limits", func(r *web.Request) *web.Response {
		limits := r.Limits()

		return web.JSON(map[string]int64{"body": limits.Body, "uploads": limits.Uploads})
	})
	group.Post("/clouds/{connection}/items/upload-stream", handler).
		Middleware(auth.Authenticate{}, NewRawUploadGuard(resolve, slots)).
		Name("test.raw-upload")

	handlerFunc, err := router.Handler()
	if err != nil {
		t.Fatal(err)
	}

	return webtest.New(t, &web.Kernel{Config: cfg, Handler: handlerFunc, Logger: slog.New(slog.DiscardHandler)})
}

func rawUploadToken(t *testing.T, client *webtest.Client) string {
	t.Helper()

	return client.Get("/token").AssertOK().Body
}

func newRawUploadRequest(contentType string, body io.Reader, contentLength int64) *http.Request {
	request := httptest.NewRequest(http.MethodPost, rawUploadTestPath, body)
	if contentType == "" {
		request.Header.Del("Content-Type")
	} else {
		request.Header.Set("Content-Type", contentType)
	}
	request.ContentLength = contentLength

	return request
}

func TestRawUploadGuardAcceptsExactBoundaryAndKeepsParserLimitsFinite(t *testing.T) {
	probe := &rawUploadProbe{}
	source := newCountingBody("1234567890")
	client := newRawUploadStack(t,
		func() *models.User { return &models.User{ID: 7} },
		rawUploadResolver(RawUploadDestination{Provider: "s3", Settings: `{"max_upload_bytes":10}`}, nil),
		2,
		probe.handler(source),
	)

	response := client.Do(newRawUploadRequest("application/octet-stream", source, 10))

	if response.Status != http.StatusNoContent {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if got := probe.calls.Load(); got != 1 {
		t.Fatalf("handler calls = %d, want 1", got)
	}
	if got := probe.bytes.Load(); got != 10 {
		t.Fatalf("handler read %d bytes, want 10", got)
	}
	if got := probe.entryReads.Load(); got != 0 {
		t.Fatalf("guard read the body %d times before the handler", got)
	}
	if got := probe.bodyLimit.Load(); got != cloudstorage.MaxUploadObjectBytes {
		t.Fatalf("effective Body limit = %d, want the provider object ceiling", got)
	}
	if got := probe.uploadsLimit.Load(); got != 16<<20 {
		t.Fatalf("Uploads limit = %d, want the 16 MiB static default", got)
	}
}

func TestRawUploadGuardRejectsOverLimitBeforeReadingTheBody(t *testing.T) {
	probe := &rawUploadProbe{}
	source := newCountingBody("x")
	client := newRawUploadStack(t,
		func() *models.User { return &models.User{ID: 7} },
		rawUploadResolver(RawUploadDestination{Provider: "s3", Settings: `{"max_upload_bytes":10}`}, nil),
		2,
		probe.handler(source),
	)

	response := client.Do(newRawUploadRequest("application/octet-stream", source, cloudstorage.MaxUploadObjectBytes+1))

	if response.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if got := probe.calls.Load(); got != 0 {
		t.Fatalf("handler calls = %d, want 0", got)
	}
	if got := source.reads.Load(); got != 0 {
		t.Fatalf("body reads = %d, want 0 before the over-limit response", got)
	}
}

func TestRawUploadGuardAcceptsDeclaredLengthAtTheS3ObjectCeiling(t *testing.T) {
	probe := &rawUploadProbe{}
	source := newCountingBody("payload")
	client := newRawUploadStack(t,
		func() *models.User { return &models.User{ID: 7} },
		rawUploadResolver(RawUploadDestination{Provider: "s3"}, nil),
		2,
		probe.handler(source),
	)

	response := client.Do(newRawUploadRequest("application/octet-stream", source, cloudstorage.MaxUploadObjectBytes))

	if response.Status != http.StatusNoContent {
		t.Fatalf("status = %d body = %s, want the exact S3 object ceiling accepted", response.Status, response.Body)
	}
	if got := probe.bytes.Load(); got != 7 {
		t.Fatalf("handler read %d bytes, want 7", got)
	}
	if got := probe.bodyLimit.Load(); got != cloudstorage.MaxUploadObjectBytes {
		t.Fatalf("effective Body limit = %d, want the S3 object ceiling %d", got, cloudstorage.MaxUploadObjectBytes)
	}
}

func TestRawUploadGuardDoesNotApplyTheS3CeilingToOtherProviders(t *testing.T) {
	declared := cloudstorage.MaxUploadObjectBytes + 1
	probe := &rawUploadProbe{}
	source := newCountingBody("payload")
	client := newRawUploadStack(t,
		func() *models.User { return &models.User{ID: 7} },
		rawUploadResolver(RawUploadDestination{Provider: "google"}, nil),
		2,
		probe.handler(source),
	)

	response := client.Do(newRawUploadRequest("application/octet-stream", source, declared))

	if response.Status != http.StatusNoContent {
		t.Fatalf("status = %d body = %s, want no shared pDrive ceiling for a non-S3 provider", response.Status, response.Body)
	}
	if got := probe.calls.Load(); got != 1 {
		t.Fatalf("handler calls = %d, want 1", got)
	}
	if got := probe.bodyLimit.Load(); got != declared {
		t.Fatalf("effective Body limit = %d, want the declared length %d", got, declared)
	}
}

func TestRawUploadGuardRejectsUnknownOrChunkedLengths(t *testing.T) {
	for _, tt := range []struct {
		name          string
		contentLength int64
		chunked       bool
	}{
		{name: "missing length", contentLength: -1},
		{name: "chunked", contentLength: -1, chunked: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			probe := &rawUploadProbe{}
			source := newCountingBody("payload")
			client := newRawUploadStack(t,
				func() *models.User { return &models.User{ID: 7} },
				rawUploadResolver(RawUploadDestination{Settings: `{"max_upload_bytes":100}`}, nil),
				2,
				probe.handler(source),
			)
			request := newRawUploadRequest("application/octet-stream", source, tt.contentLength)
			if tt.chunked {
				request.TransferEncoding = []string{"chunked"}
			}

			response := client.Do(request)

			if response.Status != http.StatusLengthRequired {
				t.Fatalf("status = %d body = %s", response.Status, response.Body)
			}
			if got := probe.calls.Load(); got != 0 {
				t.Fatalf("handler calls = %d, want 0", got)
			}
			if got := source.reads.Load(); got != 0 {
				t.Fatalf("body reads = %d, want 0", got)
			}
		})
	}
}

func TestRawUploadGuardAcceptsZeroLengthFile(t *testing.T) {
	probe := &rawUploadProbe{}
	client := newRawUploadStack(t,
		func() *models.User { return &models.User{ID: 7} },
		rawUploadResolver(RawUploadDestination{Provider: "s3", Settings: `{"max_upload_bytes":10}`}, nil),
		2,
		probe.handler(nil),
	)

	response := client.Do(newRawUploadRequest("application/octet-stream", nil, 0))

	if response.Status != http.StatusNoContent {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if got := probe.bytes.Load(); got != 0 {
		t.Fatalf("handler read %d bytes, want 0", got)
	}
	if got := probe.bodyLimit.Load(); got != cloudstorage.MaxUploadObjectBytes {
		t.Fatalf("effective Body limit = %d, want the provider object ceiling", got)
	}
}

func TestRawUploadGuardAcceptsZeroLengthFileForANonS3Provider(t *testing.T) {
	probe := &rawUploadProbe{}
	client := newRawUploadStack(t,
		func() *models.User { return &models.User{ID: 7} },
		rawUploadResolver(RawUploadDestination{Provider: "google"}, nil),
		2,
		probe.handler(nil),
	)

	response := client.Do(newRawUploadRequest("application/octet-stream", nil, 0))

	if response.Status != http.StatusNoContent {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if got := probe.bytes.Load(); got != 0 {
		t.Fatalf("handler read %d bytes, want 0", got)
	}
	if got := probe.bodyLimit.Load(); got != 0 {
		t.Fatalf("effective Body limit = %d, want the declared zero length", got)
	}
}

func TestRawUploadGuardValidatesAfterAuthentication(t *testing.T) {
	user := &models.User{ID: 7}
	acting := user
	var probe rawUploadProbe
	var resolveCalls atomic.Int64
	resolve := func(context.Context, int64, int64) (RawUploadDestination, error) {
		resolveCalls.Add(1)

		return RawUploadDestination{Settings: `{"max_upload_bytes":10}`}, nil
	}
	client := newRawUploadStack(t,
		func() *models.User { return acting },
		resolve,
		2,
		probe.handler(nil),
	)
	token := rawUploadToken(t, client)

	acting = nil
	guest := client.WithHeader("Sec-Fetch-Site", "").WithHeader("X-CSRF-TOKEN", token)
	response := guest.Do(newRawUploadRequest("application/json", strings.NewReader(`{}`), 2))
	if response.Status != http.StatusUnauthorized {
		t.Fatalf("guest status = %d body = %s, want 401 before content-type validation", response.Status, response.Body)
	}
	if got := probe.calls.Load(); got != 0 {
		t.Fatalf("guest handler calls = %d, want 0", got)
	}

	acting = user
	jsonSource := newCountingBody(`{}`)
	response = client.Do(newRawUploadRequest("application/json", jsonSource, 2))
	if response.Status != http.StatusUnsupportedMediaType {
		t.Fatalf("authenticated JSON status = %d body = %s", response.Status, response.Body)
	}
	if got := probe.calls.Load(); got != 0 {
		t.Fatalf("JSON handler calls = %d, want 0", got)
	}
	if got := jsonSource.reads.Load(); got != 0 {
		t.Fatalf("guard read the rejected JSON body %d times, want 0", got)
	}
	if got := resolveCalls.Load(); got != 0 {
		t.Fatalf("content-type validation resolved the connection %d times, want 0", got)
	}
}

func TestRawUploadGuardMapsConnectionResolutionFailures(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want int
	}{
		{name: "not found", err: ErrRawUploadNotFound, want: http.StatusNotFound},
		{name: "inactive", err: ErrRawUploadInactive, want: http.StatusConflict},
		{name: "store failure", err: errors.New("store failed"), want: http.StatusInternalServerError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var probe rawUploadProbe
			client := newRawUploadStack(t,
				func() *models.User { return &models.User{ID: 7} },
				rawUploadResolver(RawUploadDestination{}, tt.err),
				2,
				probe.handler(nil),
			)

			response := client.Do(newRawUploadRequest("application/octet-stream", strings.NewReader("x"), 1))

			if response.Status != tt.want {
				t.Fatalf("status = %d body = %s, want %d", response.Status, response.Body, tt.want)
			}
			if got := probe.calls.Load(); got != 0 {
				t.Fatalf("handler calls = %d, want 0", got)
			}
		})
	}
}

func TestRawUploadGuardResolvesTheAuthenticatedOwnerAndPathVariable(t *testing.T) {
	var gotUserID, gotConnectionID atomic.Int64
	resolve := func(_ context.Context, userID, connectionID int64) (RawUploadDestination, error) {
		gotUserID.Store(userID)
		gotConnectionID.Store(connectionID)

		return RawUploadDestination{Settings: `{"max_upload_bytes":10}`}, nil
	}
	var probe rawUploadProbe
	client := newRawUploadStack(t,
		func() *models.User { return &models.User{ID: 7} },
		resolve,
		2,
		probe.handler(nil),
	)

	response := client.Do(newRawUploadRequest("application/octet-stream", strings.NewReader("x"), 1))
	if response.Status != http.StatusNoContent {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if got := gotUserID.Load(); got != 7 {
		t.Fatalf("resolver user id = %d, want 7", got)
	}
	if got := gotConnectionID.Load(); got != 42 {
		t.Fatalf("resolver connection id = %d, want 42", got)
	}
}

func TestRawUploadGuardDoesNotCapAStreamedBodyAtALegacyStoredLimit(t *testing.T) {
	probe := &rawUploadProbe{}
	source := newCountingBody("12345678901")
	client := newRawUploadStack(t,
		func() *models.User { return &models.User{ID: 7} },
		rawUploadResolver(RawUploadDestination{Settings: `{"max_upload_bytes":10}`}, nil),
		2,
		probe.handler(source),
	)

	response := client.Do(newRawUploadRequest("application/octet-stream", source, 11))

	if response.Status != http.StatusNoContent {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if got := probe.bytes.Load(); got != 11 {
		t.Fatalf("handler accepted %d bytes, want the legacy limit ignored", got)
	}
}

func TestRawUploadGuardParserOrderingLeavesOctetStreamUnparsed(t *testing.T) {
	source := newCountingBody("payload")
	var readsAtParse atomic.Int64
	handler := func(r *web.Request) *web.Response {
		readsAtParse.Store(source.reads.Load())
		if err := r.ParseInput(); err != nil {
			return web.Fail(err)
		}
		if got := source.reads.Load(); got != readsAtParse.Load() {
			t.Fatalf("ParseInput read the octet-stream body %d more times", got-readsAtParse.Load())
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return web.Fail(err)
		}
		if string(body) != "payload" {
			return web.Abortf(http.StatusBadRequest, "unexpected body %q", body)
		}

		return web.NoContent()
	}
	client := newRawUploadStack(t,
		func() *models.User { return &models.User{ID: 7} },
		rawUploadResolver(RawUploadDestination{Settings: `{"max_upload_bytes":10}`}, nil),
		2,
		handler,
	)

	response := client.Do(newRawUploadRequest("application/octet-stream", source, 7))
	if response.Status != http.StatusNoContent {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if got := readsAtParse.Load(); got != 0 {
		t.Fatalf("body reads before ParseInput = %d, want 0", got)
	}
	if got := source.bytes.Load(); got != 7 {
		t.Fatalf("body bytes read = %d, want 7", got)
	}
}

func TestRawUploadGuardKeepsInheritedCSRFUnmodified(t *testing.T) {
	var probe rawUploadProbe
	client := newRawUploadStack(t,
		func() *models.User { return &models.User{ID: 7} },
		rawUploadResolver(RawUploadDestination{Settings: `{"max_upload_bytes":10}`}, nil),
		2,
		probe.handler(nil),
	)
	token := rawUploadToken(t, client)

	badSource := newCountingBody("payload")
	bad := client.WithHeader("Sec-Fetch-Site", "").WithHeader("X-CSRF-TOKEN", "wrong")
	response := bad.Do(newRawUploadRequest("application/octet-stream", badSource, 7))
	if response.Status != 419 {
		t.Fatalf("bad token status = %d body = %s", response.Status, response.Body)
	}
	if got := badSource.reads.Load(); got != 0 {
		t.Fatalf("CSRF read the octet-stream body %d times, want 0", got)
	}
	if got := probe.calls.Load(); got != 0 {
		t.Fatalf("bad token handler calls = %d, want 0", got)
	}

	goodSource := newCountingBody("payload")
	good := client.WithHeader("Sec-Fetch-Site", "").WithHeader("X-CSRF-TOKEN", token)
	response = good.Do(newRawUploadRequest("application/octet-stream", goodSource, 7))
	if response.Status != http.StatusNoContent {
		t.Fatalf("good token status = %d body = %s", response.Status, response.Body)
	}
	if got := probe.calls.Load(); got != 1 {
		t.Fatalf("good token handler calls = %d, want 1", got)
	}
}

func TestRawUploadGuardLeavesJSONAndMultipartParserLimitsAtStaticDefaults(t *testing.T) {
	probe := &rawUploadProbe{}
	client := newRawUploadStack(t,
		func() *models.User { return &models.User{ID: 7} },
		rawUploadResolver(RawUploadDestination{Settings: `{"max_upload_bytes":10}`}, nil),
		2,
		probe.handler(nil),
	)

	limitsResponse := client.Get("/limits").AssertOK()
	var limits struct {
		Body    int64 `json:"body"`
		Uploads int64 `json:"uploads"`
	}
	if err := json.Unmarshal([]byte(limitsResponse.Body), &limits); err != nil {
		t.Fatal(err)
	}
	if limits.Body != 2<<20 {
		t.Fatalf("route Body limit = %d, want the 2 MiB static default", limits.Body)
	}
	if limits.Uploads != 16<<20 {
		t.Fatalf("route Uploads limit = %d, want the 16 MiB static default", limits.Uploads)
	}

	largeJSON := `{"note":"` + strings.Repeat("a", 2<<20) + `"}`
	response := client.WithHeader("Sec-Fetch-Site", "").PostBody(rawUploadTestPath, "application/json", []byte(largeJSON))
	if response.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized JSON status = %d body = %s", response.Status, response.Body)
	}
	if got := probe.calls.Load(); got != 0 {
		t.Fatalf("oversized JSON handler calls = %d, want 0", got)
	}
}

func TestRawUploadGuardBoundsConcurrentUploads(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	handler := func(*web.Request) *web.Response {
		once.Do(func() { close(entered) })
		<-release

		return web.NoContent()
	}
	client := newRawUploadStack(t,
		func() *models.User { return &models.User{ID: 7} },
		rawUploadResolver(RawUploadDestination{Settings: `{"max_upload_bytes":10}`}, nil),
		1,
		handler,
	)

	first := make(chan int, 1)
	go func() {
		first <- client.Do(newRawUploadRequest("application/octet-stream", strings.NewReader("x"), 1)).Status
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first upload did not reach the handler")
	}

	second := client.Do(newRawUploadRequest("application/octet-stream", strings.NewReader("x"), 1))
	if second.Status != http.StatusTooManyRequests {
		t.Fatalf("second upload status = %d body = %s, want 429", second.Status, second.Body)
	}

	close(release)
	if status := <-first; status != http.StatusNoContent {
		t.Fatalf("first upload status = %d, want 204", status)
	}

	third := client.Do(newRawUploadRequest("application/octet-stream", strings.NewReader("x"), 1))
	if third.Status != http.StatusNoContent {
		t.Fatalf("third upload status = %d body = %s, want the released slot", third.Status, third.Body)
	}
}

func TestRawUploadGuardRejectsGuestsWithoutAuthGuard(t *testing.T) {
	request := newRawUploadRequest("application/octet-stream", strings.NewReader("x"), 1)
	guard := NewRawUploadGuard(rawUploadResolver(RawUploadDestination{}, nil), 1)
	response := guard.Handle(web.NewRequest(request), func(*web.Request) *web.Response {
		t.Fatal("unauthenticated request reached the handler")

		return nil
	})

	if response.Status != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.Status)
	}
}
