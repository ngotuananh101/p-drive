package cloudstorage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const (
	googleStreamTestUploadID = "upload-token-1"
	googleStreamTestNonce    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	googleStreamTestToken    = "test-token"
)

func googleStreamTestSessionLocation() string {
	return googleUploadURL + "?uploadType=resumable&upload_id=" + googleStreamTestUploadID
}

type googleStreamTestExchange struct {
	Request *http.Request
	Body    []byte
}

type googleStreamTestServer struct {
	t     *testing.T
	steps []func(googleStreamTestExchange) (*http.Response, error)
	calls []googleStreamTestExchange
}

func (s *googleStreamTestServer) RoundTrip(request *http.Request) (*http.Response, error) {
	var body []byte
	if request.Body != nil {
		data, err := io.ReadAll(request.Body)
		if err != nil {
			s.t.Fatalf("read request body: %v", err)
		}
		_ = request.Body.Close()
		body = data
	}
	exchange := googleStreamTestExchange{Request: request, Body: body}
	s.calls = append(s.calls, exchange)
	if len(s.calls) > len(s.steps) {
		s.t.Fatalf("unexpected request: %s %s", request.Method, request.URL)
	}
	return s.steps[len(s.calls)-1](exchange)
}

func newGoogleStreamTestClient(t *testing.T, steps ...func(googleStreamTestExchange) (*http.Response, error)) (*GoogleStreamClient, *googleStreamTestServer) {
	t.Helper()
	server := &googleStreamTestServer{t: t, steps: steps}
	client, err := NewGoogleStreamClient(&http.Client{Transport: server}, googleStreamTestToken)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if len(server.calls) != len(server.steps) {
			t.Errorf("got %d requests; want %d", len(server.calls), len(server.steps))
		}
	})
	return client, server
}

func googleStreamTestResponse(status int, body string, headers map[string][]string) *http.Response {
	header := make(http.Header)
	for name, values := range headers {
		for _, value := range values {
			header.Add(name, value)
		}
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}
}

func googleStreamTestLocationResponse(locations ...string) *http.Response {
	headers := map[string][]string{}
	if len(locations) > 0 {
		headers["Location"] = locations
	}
	return googleStreamTestResponse(http.StatusOK, "", headers)
}

func googleStreamTestBeginStep(t *testing.T) func(googleStreamTestExchange) (*http.Response, error) {
	t.Helper()
	return func(exchange googleStreamTestExchange) (*http.Response, error) {
		if exchange.Request.Method != http.MethodPost || exchange.Request.URL.Path != "/upload/drive/v3/files" {
			t.Fatalf("unexpected initiation request: %s %s", exchange.Request.Method, exchange.Request.URL)
		}
		return googleStreamTestLocationResponse(googleStreamTestSessionLocation()), nil
	}
}

func googleStreamTestBegin(t *testing.T, client *GoogleStreamClient, size int64) GoogleResumableSession {
	t.Helper()
	session, err := client.BeginResumableUpload(t.Context(), "parent-1", "file.bin", "application/octet-stream", size, googleStreamTestNonce)
	if err != nil {
		t.Fatalf("BeginResumableUpload() error = %v", err)
	}
	return session
}

func googleStreamTestChunk() []byte {
	chunk := make([]byte, GoogleStreamChunkBytes)
	for index := range chunk {
		chunk[index] = byte('a' + index%26)
	}
	return chunk
}

func TestGoogleStreamBeginBuildsExactResumableRequest(t *testing.T) {
	nonce := googleStreamTestNonce
	client, server := newGoogleStreamTestClient(t, func(exchange googleStreamTestExchange) (*http.Response, error) {
		request := exchange.Request
		if request.Method != http.MethodPost || request.URL.Scheme != "https" || request.URL.Host != "www.googleapis.com" || request.URL.Path != "/upload/drive/v3/files" {
			t.Fatalf("unexpected request: %s %s", request.Method, request.URL)
		}
		query := request.URL.Query()
		if query.Get("uploadType") != "resumable" {
			t.Fatalf("uploadType = %q", query.Get("uploadType"))
		}
		for _, field := range []string{"id", "name", "parents", "size", "mimeType", "appProperties"} {
			if !strings.Contains(query.Get("fields"), field) {
				t.Fatalf("fields = %q does not include %q", query.Get("fields"), field)
			}
		}
		if got := request.Header.Get("Authorization"); got != "Bearer "+googleStreamTestToken {
			t.Fatalf("Authorization = %q", got)
		}
		if got := request.Header.Get("X-Upload-Content-Type"); got != "application/pdf" {
			t.Fatalf("X-Upload-Content-Type = %q", got)
		}
		if got := request.Header.Get("X-Upload-Content-Length"); got != "1024" {
			t.Fatalf("X-Upload-Content-Length = %q", got)
		}
		if got := request.Header.Get("Content-Type"); got != "application/json; charset=UTF-8" {
			t.Fatalf("Content-Type = %q", got)
		}
		if got := request.Header.Get("If-None-Match"); got != "" {
			t.Fatalf("Google create-only initiation must not invent a conditional-overwrite header, got %q", got)
		}
		if request.GetBody != nil {
			t.Fatal("initiation request must not be replayable")
		}
		var metadata struct {
			Name          string            `json:"name"`
			Parents       []string          `json:"parents"`
			MIMEType      string            `json:"mimeType"`
			AppProperties map[string]string `json:"appProperties"`
		}
		if err := json.Unmarshal(exchange.Body, &metadata); err != nil {
			t.Fatalf("metadata JSON: %v", err)
		}
		want := struct {
			Name          string            `json:"name"`
			Parents       []string          `json:"parents"`
			MIMEType      string            `json:"mimeType"`
			AppProperties map[string]string `json:"appProperties"`
		}{
			Name:          "report.pdf",
			Parents:       []string{"parent-1"},
			MIMEType:      "application/pdf",
			AppProperties: map[string]string{GoogleUploadNonceProperty: nonce},
		}
		if !reflect.DeepEqual(metadata, want) {
			t.Fatalf("metadata = %+v, want %+v", metadata, want)
		}
		return googleStreamTestLocationResponse(googleStreamTestSessionLocation()), nil
	})

	session, err := client.BeginResumableUpload(t.Context(), "parent-1", "report.pdf", "application/pdf", 1024, nonce)
	if err != nil {
		t.Fatalf("BeginResumableUpload() error = %v", err)
	}
	if len(server.calls) != 1 {
		t.Fatalf("requests = %d, want 1", len(server.calls))
	}
	for _, formatted := range []string{fmt.Sprintf("%v", session), fmt.Sprintf("%#v", session), fmt.Sprintf("%s", session)} {
		if strings.Contains(formatted, googleStreamTestUploadID) || strings.Contains(formatted, googleUploadURL) {
			t.Fatalf("session formatting exposed the resumable URL: %q", formatted)
		}
	}
}

func TestGoogleStreamBeginRejectsInvalidSessionURL(t *testing.T) {
	valid := googleStreamTestSessionLocation()
	for _, test := range []struct {
		name      string
		locations []string
	}{
		{"empty", nil},
		{"relative", []string{"/upload/drive/v3/files?uploadType=resumable&upload_id=" + googleStreamTestUploadID}},
		{"insecure", []string{strings.Replace(valid, "https://", "http://", 1)}},
		{"foreign host", []string{strings.Replace(valid, "www.googleapis.com", "evil.example", 1)}},
		{"host suffix", []string{strings.Replace(valid, "www.googleapis.com", "www.googleapis.com.evil.example", 1)}},
		{"userinfo", []string{strings.Replace(valid, "https://", "https://user@", 1)}},
		{"port", []string{strings.Replace(valid, "www.googleapis.com", "www.googleapis.com:443", 1)}},
		{"wrong path", []string{strings.Replace(valid, "/upload/drive/v3/files", "/drive/v3/files", 1)}},
		{"encoded path", []string{strings.Replace(valid, "/upload/drive/v3/files", "/upload/drive/v3/%66iles", 1)}},
		{"fragment", []string{valid + "#fragment"}},
		{"missing uploadType", []string{strings.Replace(valid, "uploadType=resumable&", "", 1)}},
		{"wrong uploadType", []string{strings.Replace(valid, "uploadType=resumable", "uploadType=multipart", 1)}},
		{"missing upload id", []string{strings.Replace(valid, "&upload_id="+googleStreamTestUploadID, "", 1)}},
		{"duplicate upload id", []string{valid + "&upload_id=other-token"}},
		{"extra query parameter", []string{valid + "&other=value"}},
		{"space in token", []string{strings.Replace(valid, googleStreamTestUploadID, "bad token", 1)}},
		{"quote in token", []string{strings.Replace(valid, googleStreamTestUploadID, "bad%27token", 1)}},
		{"path traversal token", []string{strings.Replace(valid, googleStreamTestUploadID, "..%2Fother", 1)}},
		{"oversized token", []string{strings.Replace(valid, googleStreamTestUploadID, strings.Repeat("a", 2049), 1)}},
		{"multiple locations", []string{valid, valid}},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, _ := newGoogleStreamTestClient(t, func(googleStreamTestExchange) (*http.Response, error) {
				return googleStreamTestLocationResponse(test.locations...), nil
			})
			session, err := client.BeginResumableUpload(t.Context(), "parent-1", "file.bin", "application/octet-stream", 1024, googleStreamTestNonce)
			if !errors.Is(err, ErrGoogleStreamSessionInvalid) {
				t.Fatalf("BeginResumableUpload() error = %v, want ErrGoogleStreamSessionInvalid", err)
			}
			if session.String() != "Google Drive resumable upload session" {
				t.Fatalf("session = %q, want a redacted value", session.String())
			}
			message := err.Error()
			for _, secret := range []string{googleStreamTestUploadID, "other-token", "evil.example", "bad token", "bad'token", "..\\x2Fother"} {
				if strings.Contains(message, secret) {
					t.Fatalf("error exposed %q: %q", secret, message)
				}
			}
		})
	}
}

func TestGoogleStreamChunkSendsExactRangeAndAcceptsResume(t *testing.T) {
	chunk := googleStreamTestChunk()
	client, server := newGoogleStreamTestClient(t,
		googleStreamTestBeginStep(t),
		func(exchange googleStreamTestExchange) (*http.Response, error) {
			request := exchange.Request
			if request.Method != http.MethodPut || request.URL.String() != googleStreamTestSessionLocation() {
				t.Fatalf("unexpected chunk request: %s %s", request.Method, request.URL)
			}
			if got := request.Header.Get("Content-Range"); got != "bytes 0-262143/524288" {
				t.Fatalf("Content-Range = %q", got)
			}
			if request.ContentLength != GoogleStreamChunkBytes {
				t.Fatalf("ContentLength = %d", request.ContentLength)
			}
			if got := request.Header.Get("Content-Type"); got != "application/octet-stream" {
				t.Fatalf("Content-Type = %q", got)
			}
			if got := request.Header.Get("Authorization"); got != "" {
				t.Fatalf("session request must not carry the bearer token, got %q", got)
			}
			if got := request.Header.Get("If-None-Match"); got != "" {
				t.Fatalf("resumable chunk must not invent a conditional-overwrite header, got %q", got)
			}
			if request.GetBody != nil {
				t.Fatal("chunk request must not be replayable")
			}
			if !bytes.Equal(exchange.Body, chunk) {
				t.Fatal("chunk body differs")
			}
			return googleStreamTestResponse(http.StatusPermanentRedirect, "", map[string][]string{"Range": {"bytes=0-262143"}}), nil
		},
		func(exchange googleStreamTestExchange) (*http.Response, error) {
			request := exchange.Request
			if got := request.Header.Get("Content-Range"); got != "bytes 262144-524287/524288" {
				t.Fatalf("final Content-Range = %q", got)
			}
			if !bytes.Equal(exchange.Body, chunk) {
				t.Fatal("final chunk body differs")
			}
			return googleStreamTestResponse(http.StatusOK, `{"id":"file-1"}`, nil), nil
		},
	)
	session := googleStreamTestBegin(t, client, 2*GoogleStreamChunkBytes)

	result, err := client.UploadResumableChunk(t.Context(), session, 0, 2*GoogleStreamChunkBytes, chunk)
	if err != nil {
		t.Fatalf("first chunk error = %v", err)
	}
	if result.FileID != "" {
		t.Fatalf("first chunk completed unexpectedly: %+v", result)
	}
	result, err = client.UploadResumableChunk(t.Context(), session, GoogleStreamChunkBytes, 2*GoogleStreamChunkBytes, chunk)
	if err != nil || result.FileID != "file-1" {
		t.Fatalf("final chunk = %+v, %v", result, err)
	}
	if len(server.calls) != 3 {
		t.Fatalf("requests = %d, want 3", len(server.calls))
	}
}

func TestGoogleStreamChunkStatusHandling(t *testing.T) {
	chunk := googleStreamTestChunk()
	for _, test := range []struct {
		name    string
		final   bool
		status  int
		headers map[string][]string
		body    string
		want    error
	}{
		{"resume without range", false, http.StatusPermanentRedirect, nil, "", ErrGoogleStreamAmbiguous},
		{"resume wrong range", false, http.StatusPermanentRedirect, map[string][]string{"Range": {"bytes=0-262142"}}, "", ErrGoogleStreamAmbiguous},
		{"resume range beyond body", false, http.StatusPermanentRedirect, map[string][]string{"Range": {"bytes=0-262144"}}, "", ErrGoogleStreamAmbiguous},
		{"resume range bad prefix", false, http.StatusPermanentRedirect, map[string][]string{"Range": {"bytes 0-262143"}}, "", ErrGoogleStreamAmbiguous},
		{"resume redirect", false, http.StatusPermanentRedirect, map[string][]string{"Range": {"bytes=0-262143"}, "Location": {"https://evil.example/"}}, "", ErrGoogleStreamRedirect},
		{"redirect", false, http.StatusMovedPermanently, map[string][]string{"Location": {"https://evil.example/"}}, "", ErrGoogleStreamRedirect},
		{"server error", false, http.StatusInternalServerError, nil, "private provider detail", ErrGoogleStreamAmbiguous},
		{"rate limited", false, http.StatusTooManyRequests, nil, "private provider detail", ErrGoogleStreamAmbiguous},
		{"bad request", false, http.StatusBadRequest, nil, "private provider detail", ErrGoogleStreamRejected},
		{"unauthorized", false, http.StatusUnauthorized, nil, "private provider detail", ErrGoogleStreamRejected},
		{"early completion", false, http.StatusOK, nil, `{"id":"file-1"}`, ErrGoogleStreamAmbiguous},
		{"final incomplete", true, http.StatusPermanentRedirect, map[string][]string{"Range": {"bytes=0-262143"}}, "", ErrGoogleStreamAmbiguous},
		{"final missing id", true, http.StatusOK, nil, `{}`, ErrGoogleStreamAmbiguous},
		{"final malformed id", true, http.StatusOK, nil, `{"id":"root"}`, ErrGoogleStreamAmbiguous},
		{"final server error", true, http.StatusBadGateway, nil, "private provider detail", ErrGoogleStreamAmbiguous},
		{"final rejected", true, http.StatusForbidden, nil, "private provider detail", ErrGoogleStreamRejected},
	} {
		t.Run(test.name, func(t *testing.T) {
			total := 2 * GoogleStreamChunkBytes
			if test.final {
				total = GoogleStreamChunkBytes
			}
			client, _ := newGoogleStreamTestClient(t,
				googleStreamTestBeginStep(t),
				func(googleStreamTestExchange) (*http.Response, error) {
					return googleStreamTestResponse(test.status, test.body, test.headers), nil
				},
			)
			session := googleStreamTestBegin(t, client, total)
			_, err := client.UploadResumableChunk(t.Context(), session, 0, total, chunk)
			if !errors.Is(err, test.want) {
				t.Fatalf("UploadResumableChunk() error = %v, want %v", err, test.want)
			}
			for _, secret := range []string{googleStreamTestUploadID, googleUploadURL} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error exposed %q: %q", secret, err)
				}
			}
			for _, private := range []string{"private provider detail", "evil.example"} {
				if strings.Contains(err.Error(), private) {
					t.Fatalf("error exposed provider detail %q: %q", private, err)
				}
			}
		})
	}
}

func TestGoogleStreamChunkContextCancellationPreservesAmbiguity(t *testing.T) {
	for _, test := range []struct {
		name  string
		cause error
	}{
		{"canceled", context.Canceled},
		{"deadline exceeded", context.DeadlineExceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			chunk := googleStreamTestChunk()
			client, server := newGoogleStreamTestClient(t,
				googleStreamTestBeginStep(t),
				func(googleStreamTestExchange) (*http.Response, error) {
					return nil, test.cause
				},
			)
			session := googleStreamTestBegin(t, client, GoogleStreamChunkBytes)
			_, err := client.UploadResumableChunk(t.Context(), session, 0, GoogleStreamChunkBytes, chunk)
			if !errors.Is(err, ErrGoogleStreamAmbiguous) {
				t.Fatalf("UploadResumableChunk() error = %v, want ambiguity", err)
			}
			if !errors.Is(err, test.cause) {
				t.Fatalf("UploadResumableChunk() error = %v, want cause %v", err, test.cause)
			}
			if len(server.calls) != 2 {
				t.Fatalf("requests = %d, want 2 (no retry)", len(server.calls))
			}
			for _, secret := range []string{googleStreamTestUploadID, googleUploadURL} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error exposed %q: %q", secret, err)
				}
			}
		})
	}
}

func TestGoogleStreamChunkFinalCreated(t *testing.T) {
	chunk := googleStreamTestChunk()
	client, _ := newGoogleStreamTestClient(t,
		googleStreamTestBeginStep(t),
		func(googleStreamTestExchange) (*http.Response, error) {
			return googleStreamTestResponse(http.StatusCreated, `{"id":"file-1"}`, nil), nil
		},
	)
	session := googleStreamTestBegin(t, client, GoogleStreamChunkBytes)
	result, err := client.UploadResumableChunk(t.Context(), session, 0, GoogleStreamChunkBytes, chunk)
	if err != nil || result.FileID != "file-1" {
		t.Fatalf("final chunk = %+v, %v", result, err)
	}
}

func TestGoogleStreamChunkValidatesInputBeforeRequest(t *testing.T) {
	chunk := googleStreamTestChunk()
	location := googleStreamTestSessionLocation()
	valid := GoogleResumableSession{endpoint: location, uploadID: googleStreamTestUploadID, total: 2 * GoogleStreamChunkBytes, contentType: "application/octet-stream"}
	for _, test := range []struct {
		name    string
		session GoogleResumableSession
		start   int64
		total   int64
		chunk   []byte
		want    error
	}{
		{"negative start", valid, -1, valid.total, chunk, ErrGoogleStreamInvalid},
		{"unaligned start", valid, 1, valid.total, chunk, ErrGoogleStreamInvalid},
		{"start at total", valid, valid.total, valid.total, chunk, ErrGoogleStreamInvalid},
		{"total mismatch", valid, 0, valid.total + 1, chunk, ErrGoogleStreamInvalid},
		{"empty chunk", valid, 0, valid.total, nil, ErrGoogleStreamInvalid},
		{"oversized chunk", valid, 0, valid.total, append(chunk, 0), ErrGoogleStreamInvalid},
		{"misaligned non-final chunk", valid, 0, valid.total, chunk[:GoogleStreamChunkBytes/2], ErrGoogleStreamInvalid},
		{"foreign session URL", GoogleResumableSession{endpoint: strings.Replace(location, "www.googleapis.com", "evil.example", 1), uploadID: googleStreamTestUploadID, total: valid.total, contentType: valid.contentType}, 0, valid.total, chunk, ErrGoogleStreamSessionInvalid},
		{"session token mismatch", GoogleResumableSession{endpoint: location, uploadID: "other-token", total: valid.total, contentType: valid.contentType}, 0, valid.total, chunk, ErrGoogleStreamSessionInvalid},
		{"missing session content type", GoogleResumableSession{endpoint: location, uploadID: googleStreamTestUploadID, total: valid.total}, 0, valid.total, chunk, ErrGoogleStreamInvalid},
		{"zero session total", GoogleResumableSession{endpoint: location, uploadID: googleStreamTestUploadID, total: 0, contentType: valid.contentType}, 0, 0, chunk, ErrGoogleStreamInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, _ := newGoogleStreamTestClient(t)
			_, err := client.UploadResumableChunk(t.Context(), test.session, test.start, test.total, test.chunk)
			if !errors.Is(err, test.want) {
				t.Fatalf("UploadResumableChunk() error = %v, want %v", err, test.want)
			}
		})
	}
}

// The shared S3-compatible object ceiling is an S3 upload bound, not a Google
// request limit: a Google resumable session must be able to declare its own
// exact size above it.
func TestGoogleStreamBeginAcceptsSizesAboveTheSharedObjectCeiling(t *testing.T) {
	size := MaxUploadObjectBytes + 1
	var declared string
	client, _ := newGoogleStreamTestClient(t, func(exchange googleStreamTestExchange) (*http.Response, error) {
		declared = exchange.Request.Header.Get("X-Upload-Content-Length")

		return googleStreamTestLocationResponse(googleStreamTestSessionLocation()), nil
	})

	session, err := client.BeginResumableUpload(t.Context(), "parent-1", "file.bin", "application/octet-stream", size, googleStreamTestNonce)
	if err != nil || session.total != size {
		t.Fatalf("BeginResumableUpload() = total %d, %v; want %d", session.total, err, size)
	}
	if declared != strconv.FormatInt(size, 10) {
		t.Fatalf("X-Upload-Content-Length = %q, want %d", declared, size)
	}
}

func TestGoogleStreamChunkAcceptsTotalsAboveTheSharedObjectCeiling(t *testing.T) {
	total := MaxUploadObjectBytes + 1
	session := GoogleResumableSession{
		endpoint: googleStreamTestSessionLocation(), uploadID: googleStreamTestUploadID,
		total: total, contentType: "application/octet-stream",
	}

	if err := googleStreamValidateChunk(session, 0, total, googleStreamTestChunk()); err != nil {
		t.Fatalf("googleStreamValidateChunk() error = %v, want the shared object ceiling ignored", err)
	}
}

func TestGoogleStreamBeginRejectsInvalidArguments(t *testing.T) {
	for _, test := range []struct {
		name        string
		parent      string
		fileName    string
		contentType string
		size        int64
		nonce       string
		want        error
	}{
		{"empty parent", "", "file.bin", "application/octet-stream", 1, googleStreamTestNonce, ErrGoogleStreamInvalid},
		{"root alias parent", "root", "file.bin", "application/octet-stream", 1, googleStreamTestNonce, ErrGoogleStreamInvalid},
		{"path parent", "a/b", "file.bin", "application/octet-stream", 1, googleStreamTestNonce, ErrGoogleStreamInvalid},
		{"control parent", "parent\n1", "file.bin", "application/octet-stream", 1, googleStreamTestNonce, ErrGoogleStreamInvalid},
		{"blank name", "parent-1", " ", "application/octet-stream", 1, googleStreamTestNonce, ErrGoogleStreamInvalid},
		{"slash name", "parent-1", "a/b", "application/octet-stream", 1, googleStreamTestNonce, ErrGoogleStreamInvalid},
		{"blank content type", "parent-1", "file.bin", "", 1, googleStreamTestNonce, ErrGoogleStreamInvalid},
		{"invalid content type", "parent-1", "file.bin", "not a media type\r\n", 1, googleStreamTestNonce, ErrGoogleStreamInvalid},
		{"empty nonce", "parent-1", "file.bin", "application/octet-stream", 1, "", ErrGoogleStreamInvalid},
		{"quoted nonce", "parent-1", "file.bin", "application/octet-stream", 1, "bad'nonce", ErrGoogleStreamInvalid},
		{"oversized nonce", "parent-1", "file.bin", "application/octet-stream", 1, strings.Repeat("a", 129), ErrGoogleStreamInvalid},
		{"negative size", "parent-1", "file.bin", "application/octet-stream", -1, googleStreamTestNonce, ErrGoogleStreamInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, _ := newGoogleStreamTestClient(t)
			_, err := client.BeginResumableUpload(t.Context(), test.parent, test.fileName, test.contentType, test.size, test.nonce)
			if !errors.Is(err, test.want) {
				t.Fatalf("BeginResumableUpload() error = %v, want %v", err, test.want)
			}
		})
	}
	client, _ := newGoogleStreamTestClient(t)
	if _, err := client.BeginResumableUpload(t.Context(), "parent-1", "file.bin", "application/octet-stream", 0, googleStreamTestNonce); !errors.Is(err, ErrGoogleZeroByteUnsupported) {
		t.Fatalf("zero-byte initiation error = %v, want ErrGoogleZeroByteUnsupported", err)
	}
}

func TestGoogleStreamResolveRoot(t *testing.T) {
	client, _ := newGoogleStreamTestClient(t, func(exchange googleStreamTestExchange) (*http.Response, error) {
		request := exchange.Request
		if request.Method != http.MethodGet || request.URL.Path != "/drive/v3/files/root" || request.URL.Query().Get("fields") != "id" {
			t.Fatalf("unexpected root request: %s %s", request.Method, request.URL)
		}
		if got := request.Header.Get("Authorization"); got != "Bearer "+googleStreamTestToken {
			t.Fatalf("Authorization = %q", got)
		}
		return googleStreamTestResponse(http.StatusOK, `{"id":"root-id"}`, nil), nil
	})
	id, err := client.ResolveRoot(t.Context())
	if err != nil || id != "root-id" {
		t.Fatalf("ResolveRoot() = %q, %v", id, err)
	}
}

func TestGoogleStreamResolveRootFailures(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"missing", http.StatusNotFound, "private provider detail", ErrGoogleStreamRejected},
		{"server", http.StatusInternalServerError, "private provider detail", ErrGoogleStreamAmbiguous},
		{"malformed", http.StatusOK, `{"id":`, ErrGoogleStreamAmbiguous},
		{"empty id", http.StatusOK, `{}`, ErrGoogleStreamAmbiguous},
		{"root alias", http.StatusOK, `{"id":"root"}`, ErrGoogleStreamAmbiguous},
		{"invalid id", http.StatusOK, `{"id":"a/b"}`, ErrGoogleStreamAmbiguous},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, _ := newGoogleStreamTestClient(t, func(googleStreamTestExchange) (*http.Response, error) {
				return googleStreamTestResponse(test.status, test.body, nil), nil
			})
			_, err := client.ResolveRoot(t.Context())
			if !errors.Is(err, test.want) {
				t.Fatalf("ResolveRoot() error = %v, want %v", err, test.want)
			}
			if strings.Contains(err.Error(), "private provider detail") {
				t.Fatalf("error exposed provider detail: %q", err)
			}
		})
	}
}

func googleStreamTestObjectBody(id, name, parent, size, contentType, nonce string) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"parents":[%q],"size":%q,"mimeType":%q,"appProperties":{"%s":%q}}`,
		id, name, parent, size, contentType, GoogleUploadNonceProperty, nonce)
}

func TestGoogleStreamReadObject(t *testing.T) {
	client, _ := newGoogleStreamTestClient(t, func(exchange googleStreamTestExchange) (*http.Response, error) {
		request := exchange.Request
		if request.Method != http.MethodGet || request.URL.Path != "/drive/v3/files/file-1" {
			t.Fatalf("unexpected read request: %s %s", request.Method, request.URL)
		}
		fields := request.URL.Query().Get("fields")
		for _, field := range []string{"id", "name", "parents", "size", "mimeType", "appProperties"} {
			if !strings.Contains(fields, field) {
				t.Fatalf("fields = %q does not include %q", fields, field)
			}
		}
		if got := request.Header.Get("Authorization"); got != "Bearer "+googleStreamTestToken {
			t.Fatalf("Authorization = %q", got)
		}
		return googleStreamTestResponse(http.StatusOK, googleStreamTestObjectBody("file-1", "file.bin", "parent-1", "1024", "application/octet-stream", googleStreamTestNonce), nil), nil
	})
	object, err := client.ReadGoogleObject(t.Context(), "file-1")
	if err != nil {
		t.Fatalf("ReadGoogleObject() error = %v", err)
	}
	want := GoogleObject{ID: "file-1", Name: "file.bin", ParentIDs: []string{"parent-1"}, SizeBytes: 1024, HasSize: true, ContentType: "application/octet-stream", Nonce: googleStreamTestNonce}
	if !reflect.DeepEqual(object, want) {
		t.Fatalf("object = %+v, want %+v", object, want)
	}
}

func TestGoogleStreamReadObjectSizePresence(t *testing.T) {
	for _, test := range []struct {
		name     string
		sizeJSON string
		wantSize int64
		wantHas  bool
		wantErr  bool
	}{
		{"string", `"2048"`, 2048, true, false},
		{"number", `2048`, 2048, true, false},
		{"zero", `"0"`, 0, true, false},
		{"missing", `null`, 0, false, false},
		{"negative", `"-1"`, 0, false, true},
		{"fraction", `"1.5"`, 0, false, true},
		{"object", `{}`, 0, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"id":"file-1","name":"file.bin","parents":["parent-1"],"size":%s,"mimeType":"application/octet-stream","appProperties":{"%s":%q}}`, test.sizeJSON, GoogleUploadNonceProperty, googleStreamTestNonce)
			client, _ := newGoogleStreamTestClient(t, func(googleStreamTestExchange) (*http.Response, error) {
				return googleStreamTestResponse(http.StatusOK, body, nil), nil
			})
			object, err := client.ReadGoogleObject(t.Context(), "file-1")
			if test.wantErr {
				if !errors.Is(err, ErrGoogleStreamAmbiguous) {
					t.Fatalf("ReadGoogleObject() error = %v, want ambiguous", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadGoogleObject() error = %v", err)
			}
			if object.HasSize != test.wantHas || object.SizeBytes != test.wantSize {
				t.Fatalf("size = %d/%v, want %d/%v", object.SizeBytes, object.HasSize, test.wantSize, test.wantHas)
			}
		})
	}
}

func TestGoogleStreamReadObjectFailures(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"not found", http.StatusNotFound, "private provider detail", ErrGoogleObjectNotFound},
		{"server", http.StatusInternalServerError, "private provider detail", ErrGoogleStreamAmbiguous},
		{"forbidden", http.StatusForbidden, "private provider detail", ErrGoogleStreamRejected},
		{"malformed", http.StatusOK, `{"id":`, ErrGoogleStreamAmbiguous},
		{"missing id", http.StatusOK, `{}`, ErrGoogleStreamAmbiguous},
		{"wrong id", http.StatusOK, googleStreamTestObjectBody("other", "file.bin", "parent-1", "1", "application/octet-stream", googleStreamTestNonce), ErrGoogleStreamAmbiguous},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, _ := newGoogleStreamTestClient(t, func(googleStreamTestExchange) (*http.Response, error) {
				return googleStreamTestResponse(test.status, test.body, nil), nil
			})
			_, err := client.ReadGoogleObject(t.Context(), "file-1")
			if !errors.Is(err, test.want) {
				t.Fatalf("ReadGoogleObject() error = %v, want %v", err, test.want)
			}
			if strings.Contains(err.Error(), "private provider detail") {
				t.Fatalf("error exposed provider detail: %q", err)
			}
		})
	}
}

func TestGoogleStreamReadObjectRejectsInvalidIDBeforeRequest(t *testing.T) {
	for _, id := range []string{"", "root", "a/b", "file?fields=id", "bad\nid"} {
		client, _ := newGoogleStreamTestClient(t)
		if _, err := client.ReadGoogleObject(t.Context(), id); !errors.Is(err, ErrGoogleStreamInvalid) {
			t.Fatalf("ReadGoogleObject(%q) error = %v, want invalid", id, err)
		}
	}
}

func TestGoogleStreamFindObjectByNonce(t *testing.T) {
	nonce := googleStreamTestNonce
	client, _ := newGoogleStreamTestClient(t,
		func(exchange googleStreamTestExchange) (*http.Response, error) {
			request := exchange.Request
			if request.Method != http.MethodGet || request.URL.Path != "/drive/v3/files" {
				t.Fatalf("unexpected list request: %s %s", request.Method, request.URL)
			}
			query := request.URL.Query()
			wantQuery := "appProperties has { key='" + GoogleUploadNonceProperty + "' and value='" + nonce + "' }"
			if got := query.Get("q"); got != wantQuery {
				t.Fatalf("q = %q, want %q", got, wantQuery)
			}
			if got := query.Get("pageSize"); got != "100" {
				t.Fatalf("pageSize = %q", got)
			}
			for _, field := range []string{"files(id", "nextPageToken", "incompleteSearch"} {
				if !strings.Contains(query.Get("fields"), field) {
					t.Fatalf("fields = %q does not include %q", query.Get("fields"), field)
				}
			}
			if got := request.Header.Get("Authorization"); got != "Bearer "+googleStreamTestToken {
				t.Fatalf("Authorization = %q", got)
			}
			return googleStreamTestResponse(http.StatusOK, `{"files":[{"id":"file-1"}],"incompleteSearch":false}`, nil), nil
		},
		func(exchange googleStreamTestExchange) (*http.Response, error) {
			if exchange.Request.URL.Path != "/drive/v3/files/file-1" {
				t.Fatalf("unexpected readback request: %s", exchange.Request.URL)
			}
			return googleStreamTestResponse(http.StatusOK, googleStreamTestObjectBody("file-1", "file.bin", "parent-1", "1024", "application/octet-stream", nonce), nil), nil
		},
	)
	object, err := client.FindGoogleObjectByNonce(t.Context(), nonce)
	if err != nil {
		t.Fatalf("FindGoogleObjectByNonce() error = %v", err)
	}
	if object.ID != "file-1" || object.Nonce != nonce || !object.HasSize || object.SizeBytes != 1024 {
		t.Fatalf("object = %+v", object)
	}
}

func TestGoogleStreamFindObjectByNonceFailures(t *testing.T) {
	nonce := googleStreamTestNonce
	for _, test := range []struct {
		name     string
		status   int
		body     string
		want     error
		readback bool
	}{
		{"empty", http.StatusOK, `{"files":[]}`, ErrGoogleNonceNotFound, false},
		{"duplicate", http.StatusOK, `{"files":[{"id":"file-1"},{"id":"file-2"}]}`, ErrGoogleNonceAmbiguous, false},
		{"incomplete search", http.StatusOK, `{"files":[{"id":"file-1"}],"incompleteSearch":true}`, ErrGoogleSearchIncomplete, false},
		{"next page", http.StatusOK, `{"files":[{"id":"file-1"}],"nextPageToken":"next"}`, ErrGoogleSearchIncomplete, false},
		{"invalid id", http.StatusOK, `{"files":[{"id":"root"}]}`, ErrGoogleStreamAmbiguous, false},
		{"malformed", http.StatusOK, `{"files":`, ErrGoogleStreamAmbiguous, false},
		{"server", http.StatusInternalServerError, "private provider detail", ErrGoogleStreamAmbiguous, false},
		{"rejected", http.StatusForbidden, "private provider detail", ErrGoogleStreamRejected, false},
		{"readback missing", http.StatusOK, `{"files":[{"id":"file-1"}]}`, ErrGoogleStreamAmbiguous, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			steps := []func(googleStreamTestExchange) (*http.Response, error){
				func(googleStreamTestExchange) (*http.Response, error) {
					return googleStreamTestResponse(test.status, test.body, nil), nil
				},
			}
			if test.readback {
				steps = append(steps, func(googleStreamTestExchange) (*http.Response, error) {
					return googleStreamTestResponse(http.StatusNotFound, "private provider detail", nil), nil
				})
			}
			client, _ := newGoogleStreamTestClient(t, steps...)
			_, err := client.FindGoogleObjectByNonce(t.Context(), nonce)
			if !errors.Is(err, test.want) {
				t.Fatalf("FindGoogleObjectByNonce() error = %v, want %v", err, test.want)
			}
			if strings.Contains(err.Error(), "private provider detail") {
				t.Fatalf("error exposed provider detail: %q", err)
			}
		})
	}
}

func TestGoogleStreamFindObjectByNonceRejectsInvalidNonce(t *testing.T) {
	for _, nonce := range []string{"", "bad'nonce", "bad nonce", strings.Repeat("a", 129)} {
		client, _ := newGoogleStreamTestClient(t)
		if _, err := client.FindGoogleObjectByNonce(t.Context(), nonce); !errors.Is(err, ErrGoogleStreamInvalid) {
			t.Fatalf("FindGoogleObjectByNonce(%q) error = %v, want invalid", nonce, err)
		}
	}
}

func TestGoogleStreamTransportErrorsDoNotExposeSessionURL(t *testing.T) {
	chunk := googleStreamTestChunk()
	client, _ := newGoogleStreamTestClient(t,
		googleStreamTestBeginStep(t),
		func(googleStreamTestExchange) (*http.Response, error) {
			return nil, &url.Error{Op: "Put", URL: googleStreamTestSessionLocation(), Err: errors.New("connection reset")}
		},
	)
	session := googleStreamTestBegin(t, client, GoogleStreamChunkBytes)
	_, err := client.UploadResumableChunk(t.Context(), session, 0, GoogleStreamChunkBytes, chunk)
	if !errors.Is(err, ErrGoogleStreamAmbiguous) {
		t.Fatalf("chunk error = %v, want ambiguous", err)
	}
	if strings.Contains(err.Error(), googleStreamTestUploadID) || strings.Contains(err.Error(), googleUploadURL) {
		t.Fatalf("error exposed the session URL: %q", err)
	}
}

func TestGoogleStreamValidators(t *testing.T) {
	for _, ref := range []string{"", "parent-1", "a_b-c"} {
		if !ValidGoogleParentRef(ref) {
			t.Errorf("ValidGoogleParentRef(%q) = false", ref)
		}
	}
	for _, ref := range []string{"root", "a/b", "a b", "../x"} {
		if ValidGoogleParentRef(ref) {
			t.Errorf("ValidGoogleParentRef(%q) = true", ref)
		}
	}
	for _, id := range []string{"file-1", "a_b-c"} {
		if !ValidGoogleFileID(id) {
			t.Errorf("ValidGoogleFileID(%q) = false", id)
		}
	}
	for _, id := range []string{"", "root", "a/b", "a b"} {
		if ValidGoogleFileID(id) {
			t.Errorf("ValidGoogleFileID(%q) = true", id)
		}
	}
	for _, nonce := range []string{"a", googleStreamTestNonce, "nonce-1"} {
		if !ValidGoogleNonce(nonce) {
			t.Errorf("ValidGoogleNonce(%q) = false", nonce)
		}
	}
	for _, nonce := range []string{"", "bad'nonce", "bad nonce", strings.Repeat("a", 129)} {
		if ValidGoogleNonce(nonce) {
			t.Errorf("ValidGoogleNonce(%q) = true", nonce)
		}
	}
}

func TestGoogleStreamSessionRedaction(t *testing.T) {
	session := GoogleResumableSession{endpoint: googleStreamTestSessionLocation(), uploadID: googleStreamTestUploadID, total: 1}
	for _, formatted := range []string{fmt.Sprintf("%v", session), fmt.Sprintf("%+v", session), fmt.Sprintf("%#v", session)} {
		if strings.Contains(formatted, googleStreamTestUploadID) {
			t.Fatalf("formatted session leaked token: %q", formatted)
		}
	}
	if strings.Contains(session.String(), strconv.Itoa(1)) {
		t.Fatal("redacted session should not describe its content")
	}
}
