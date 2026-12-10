package cloudstorage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	s3StreamTestKey      = "docs/file.bin"
	s3StreamTestUploadID = "upload-123"
)

var s3StreamTestNow = time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)

func s3StreamTestMetadata() map[string]string {
	return map[string]string{
		"pdrive-upload-nonce":       "0123456789abcdef",
		"pdrive-upload-reservation": "42",
	}
}

// s3StreamBodyReader yields deterministic bytes in small chunks and records how
// much data was pulled from it.
type s3StreamBodyReader struct {
	remaining int64
	read      int64
	chunk     int
}

func newS3StreamBodyReader(size int64) *s3StreamBodyReader {
	return &s3StreamBodyReader{remaining: size, chunk: 13}
}

func (r *s3StreamBodyReader) Read(buffer []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	if len(buffer) > r.chunk {
		buffer = buffer[:r.chunk]
	}
	if int64(len(buffer)) > r.remaining {
		buffer = buffer[:r.remaining]
	}
	for index := range buffer {
		buffer[index] = byte('a' + (r.read+int64(index))%26)
	}
	r.remaining -= int64(len(buffer))
	r.read += int64(len(buffer))
	return len(buffer), nil
}

type s3StreamPanicReader struct{ t *testing.T }

func (r s3StreamPanicReader) Read([]byte) (int, error) {
	r.t.Error("body was read before validation")
	return 0, io.EOF
}

// s3StreamDrainBody consumes a request body the way a transport does and returns
// its bytes plus the read error.
func s3StreamDrainBody(t *testing.T, body io.Reader) ([]byte, error) {
	t.Helper()
	var buffer bytes.Buffer
	chunk := make([]byte, 7)
	for {
		n, err := body.Read(chunk)
		buffer.Write(chunk[:n])
		switch {
		case err == io.EOF:
			return buffer.Bytes(), nil
		case err != nil:
			return buffer.Bytes(), err
		}
	}
}

func TestUploadMultipartPartStreamsExactSignedPart(t *testing.T) {
	const length = int64(96)
	var captured *http.Request
	var rawURL string
	client := newS3MultipartTestClient(t, func(req *http.Request) (*http.Response, error) {
		captured = req
		rawURL = req.URL.String()
		body, err := s3StreamDrainBody(t, req.Body)
		if err != nil {
			return nil, err
		}
		if int64(len(body)) != length {
			t.Errorf("part body = %d bytes, want %d", len(body), length)
		}
		res := s3MultipartHTTPResponse(http.StatusOK, "")
		res.Header.Set("ETag", ` "etag-part-1" `)
		return res, nil
	})

	part, err := client.UploadMultipartPart(t.Context(), s3StreamTestKey, s3StreamTestUploadID, 1, length, newS3StreamBodyReader(length), s3StreamTestNow)
	if err != nil {
		t.Fatalf("UploadMultipartPart() error = %v", err)
	}
	if want := (S3MultipartPart{Number: 1, SizeBytes: length, ETag: `"etag-part-1"`}); part != want {
		t.Fatalf("part = %#v, want %#v", part, want)
	}
	if captured == nil {
		t.Fatal("no request was made")
	}
	if captured.Method != http.MethodPut || captured.URL.Scheme != "https" || captured.URL.Host != client.host || captured.URL.Path != "/docs/file.bin" {
		t.Fatalf("request = %s %s", captured.Method, captured.URL.String())
	}
	if captured.ContentLength != length {
		t.Fatalf("content length = %d, want %d", captured.ContentLength, length)
	}
	if captured.GetBody != nil {
		t.Fatal("part request must not be replayable through GetBody")
	}
	if got := captured.Header.Get("Authorization"); got != "" {
		t.Fatalf("part request carries manual authorization %q", got)
	}
	for _, name := range []string{"Cookie", "Referer"} {
		if got := captured.Header.Get(name); got != "" {
			t.Fatalf("part request carries ambient header %s=%q", name, got)
		}
	}
	query := captured.URL.Query()
	if got := query.Get("partNumber"); got != "1" {
		t.Fatalf("partNumber = %q", got)
	}
	if got := query.Get("uploadId"); got != s3StreamTestUploadID {
		t.Fatalf("uploadId = %q", got)
	}
	if got := query.Get("X-Amz-Expires"); got != "600" {
		t.Fatalf("X-Amz-Expires = %q, want 600", got)
	}
	if got := query.Get("X-Amz-SignedHeaders"); got != "content-length;host" {
		t.Fatalf("X-Amz-SignedHeaders = %q", got)
	}
	assertSignedUploadPart(t, rawURL, presignTestCredentials, "us-east-1", length)
	if strings.Contains(rawURL, presignTestCredentials.SecretAccessKey) {
		t.Fatal("secret access key appeared in the presigned part URL")
	}
}

func TestUploadMultipartPartValidatesBeforeReadingBodyOrRequest(t *testing.T) {
	calls := 0
	client := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("unexpected provider request")
	})
	panicBody := func() io.Reader { return s3StreamPanicReader{t: t} }
	cases := map[string]struct {
		key      string
		uploadID string
		number   int
		length   int64
		body     io.Reader
	}{
		"empty key":           {key: "", uploadID: s3StreamTestUploadID, number: 1, length: 16, body: panicBody()},
		"folder key":          {key: "docs/", uploadID: s3StreamTestUploadID, number: 1, length: 16, body: panicBody()},
		"escaping key":        {key: "docs/../secret.bin", uploadID: s3StreamTestUploadID, number: 1, length: 16, body: panicBody()},
		"empty upload ID":     {key: s3StreamTestKey, uploadID: "", number: 1, length: 16, body: panicBody()},
		"control upload ID":   {key: s3StreamTestKey, uploadID: "upload\r\nID", number: 1, length: 16, body: panicBody()},
		"part number zero":    {key: s3StreamTestKey, uploadID: s3StreamTestUploadID, number: 0, length: 16, body: panicBody()},
		"part number overrun": {key: s3StreamTestKey, uploadID: s3StreamTestUploadID, number: MaxMultipartParts + 1, length: 16, body: panicBody()},
		"zero length":         {key: s3StreamTestKey, uploadID: s3StreamTestUploadID, number: 1, length: 0, body: panicBody()},
		"negative length":     {key: s3StreamTestKey, uploadID: s3StreamTestUploadID, number: 1, length: -1, body: panicBody()},
		"oversized length":    {key: s3StreamTestKey, uploadID: s3StreamTestUploadID, number: 1, length: MaxMultipartPartBytes + 1, body: panicBody()},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := client.UploadMultipartPart(t.Context(), test.key, test.uploadID, test.number, test.length, test.body, s3StreamTestNow)
			if !errors.Is(err, ErrMultipartInvalid) {
				t.Fatalf("UploadMultipartPart() error = %v, want ErrMultipartInvalid", err)
			}
		})
	}
	if _, err := client.UploadMultipartPart(t.Context(), s3StreamTestKey, s3StreamTestUploadID, 1, 16, nil, s3StreamTestNow); !errors.Is(err, ErrMultipartInvalid) {
		t.Fatalf("nil body error = %v, want ErrMultipartInvalid", err)
	}
	if calls != 0 {
		t.Fatalf("provider requests = %d, want 0", calls)
	}
}

func TestUploadMultipartPartTreatsInterruptedBodyAsAmbiguous(t *testing.T) {
	client := newS3MultipartTestClient(t, func(req *http.Request) (*http.Response, error) {
		if _, err := s3StreamDrainBody(t, req.Body); err != nil {
			return nil, err
		}
		return s3MultipartHTTPResponse(http.StatusOK, ""), nil
	})

	_, err := client.UploadMultipartPart(t.Context(), s3StreamTestKey, s3StreamTestUploadID, 1, 64, bytes.NewReader([]byte("short")), s3StreamTestNow)
	if !errors.Is(err, ErrMultipartAmbiguous) {
		t.Fatalf("short body error = %v, want ErrMultipartAmbiguous", err)
	}
	assertNoSignedURLLeak(t, err)
}

func TestUploadMultipartPartRejectsInvalidSuccessResponses(t *testing.T) {
	for name, etag := range map[string]string{
		"missing etag":    "",
		"control etag":    "\"etag\"\nX-Injected: 1",
		"oversized etag":  strings.Repeat("a", s3MultipartMaxETagBytes+1),
		"unreadable etag": "\xff\xfe",
	} {
		t.Run(name, func(t *testing.T) {
			client := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
				res := s3MultipartHTTPResponse(http.StatusOK, "")
				if etag != "" {
					res.Header.Set("ETag", etag)
				}
				return res, nil
			})
			_, err := client.UploadMultipartPart(t.Context(), s3StreamTestKey, s3StreamTestUploadID, 1, 16, newS3StreamBodyReader(16), s3StreamTestNow)
			if !errors.Is(err, ErrMultipartAmbiguous) {
				t.Fatalf("invalid success response error = %v, want ErrMultipartAmbiguous", err)
			}
			assertNoSignedURLLeak(t, err)
		})
	}
}

func TestUploadMultipartPartClassifiesProviderFailures(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"precondition failed", http.StatusPreconditionFailed, `<Error><Code>PreconditionFailed</Code></Error>`, ErrConflict},
		{"conflict", http.StatusConflict, `<Error><Code>ConditionalRequestConflict</Code></Error>`, ErrConflict},
		{"not implemented", http.StatusNotImplemented, `<Error><Code>NotImplemented</Code></Error>`, ErrConditionalUnsupported},
		{"embedded not implemented", http.StatusBadRequest, `<Error><Code>NotImplemented</Code></Error>`, ErrConditionalUnsupported},
		{"server error", http.StatusInternalServerError, `<Error><Code>InternalError</Code></Error>`, ErrMultipartAmbiguous},
		{"unavailable", http.StatusServiceUnavailable, ``, ErrMultipartAmbiguous},
		{"forbidden", http.StatusForbidden, `<Error><Code>AccessDenied</Code></Error>`, ErrMultipartRejected},
		{"invalid argument", http.StatusBadRequest, `<Error><Code>InvalidArgument</Code></Error>`, ErrMultipartRejected},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			client := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
				return s3MultipartHTTPResponse(test.status, test.body), nil
			})
			_, err := client.UploadMultipartPart(t.Context(), s3StreamTestKey, s3StreamTestUploadID, 1, 16, newS3StreamBodyReader(16), s3StreamTestNow)
			if !errors.Is(err, test.want) {
				t.Fatalf("provider failure error = %v, want %v", err, test.want)
			}
			assertNoSignedURLLeak(t, err)
		})
	}
}

func TestUploadMultipartPartDoesNotFollowRedirects(t *testing.T) {
	calls := 0
	client := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		calls++
		res := s3MultipartHTTPResponse(http.StatusTemporaryRedirect, "")
		res.Header.Set("Location", "https://evil.example/steal")
		return res, nil
	})
	_, err := client.UploadMultipartPart(t.Context(), s3StreamTestKey, s3StreamTestUploadID, 1, 16, newS3StreamBodyReader(16), s3StreamTestNow)
	if err == nil {
		t.Fatal("redirected part upload reported success")
	}
	if calls != 1 {
		t.Fatalf("provider requests = %d, want 1 (no redirect replay)", calls)
	}
	if strings.Contains(err.Error(), "evil.example") {
		t.Fatalf("redirect target leaked into error: %v", err)
	}
	assertNoSignedURLLeak(t, err)
}

func TestPutEmptyUploadSendsConditionalEmptyWrite(t *testing.T) {
	var captured *http.Request
	var body []byte
	client := newS3MultipartTestClient(t, func(req *http.Request) (*http.Response, error) {
		captured = req
		body, _ = io.ReadAll(req.Body)
		return s3MultipartHTTPResponse(http.StatusOK, ""), nil
	})

	if err := client.PutEmptyUpload(t.Context(), s3StreamTestKey, "text/plain", s3StreamTestMetadata()); err != nil {
		t.Fatalf("PutEmptyUpload() error = %v", err)
	}
	if captured == nil {
		t.Fatal("no request was made")
	}
	if captured.Method != http.MethodPut || captured.URL.Path != "/docs/file.bin" || captured.URL.RawQuery != "" {
		t.Fatalf("request = %s %s?%s", captured.Method, captured.URL.Path, captured.URL.RawQuery)
	}
	if got := captured.Header.Get("Content-Type"); got != "text/plain" {
		t.Fatalf("content type = %q", got)
	}
	if got := captured.Header.Get("If-None-Match"); got != "*" {
		t.Fatalf("If-None-Match = %q, want *", got)
	}
	if got := captured.Header.Get("X-Amz-Meta-Pdrive-Upload-Nonce"); got != "0123456789abcdef" {
		t.Fatalf("nonce metadata = %q", got)
	}
	if got := captured.Header.Get("X-Amz-Meta-Pdrive-Upload-Reservation"); got != "42" {
		t.Fatalf("reservation metadata = %q", got)
	}
	if captured.ContentLength != 0 || len(body) != 0 {
		t.Fatalf("empty write body = %d bytes, content length %d", len(body), captured.ContentLength)
	}
	for _, name := range []string{"Cookie", "Referer"} {
		if got := captured.Header.Get(name); got != "" {
			t.Fatalf("empty write carries ambient header %s=%q", name, got)
		}
	}
	if captured.Header.Get("Authorization") == "" || captured.Header.Get("X-Amz-Content-Sha256") == "" {
		t.Fatal("empty write is not SigV4 signed")
	}
}

func TestPutEmptyUploadValidatesBeforeRequest(t *testing.T) {
	calls := 0
	client := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		calls++
		return s3MultipartHTTPResponse(http.StatusOK, ""), nil
	})
	cases := map[string]struct {
		key         string
		contentType string
		metadata    map[string]string
	}{
		"empty key":          {key: "", contentType: "text/plain", metadata: s3StreamTestMetadata()},
		"folder key":         {key: "docs/", contentType: "text/plain", metadata: s3StreamTestMetadata()},
		"empty content type": {key: s3StreamTestKey, contentType: "", metadata: s3StreamTestMetadata()},
		"control type":       {key: s3StreamTestKey, contentType: "text/plain\r\nX-Injected: 1", metadata: s3StreamTestMetadata()},
		"empty nonce value":  {key: s3StreamTestKey, contentType: "text/plain", metadata: map[string]string{"pdrive-upload-nonce": ""}},
		"control nonce":      {key: s3StreamTestKey, contentType: "text/plain", metadata: map[string]string{"pdrive-upload-nonce": "bad\r\nvalue"}},
		"uppercase key":      {key: s3StreamTestKey, contentType: "text/plain", metadata: map[string]string{"Pdrive-Upload-Nonce": "0123456789abcdef"}},
		"too many keys":      {key: s3StreamTestKey, contentType: "text/plain", metadata: map[string]string{"a": "1", "b": "2", "c": "3", "d": "4", "e": "5", "f": "6", "g": "7", "h": "8", "i": "9"}},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			if err := client.PutEmptyUpload(t.Context(), test.key, test.contentType, test.metadata); !errors.Is(err, ErrMultipartInvalid) {
				t.Fatalf("PutEmptyUpload() error = %v, want ErrMultipartInvalid", err)
			}
		})
	}
	if calls != 0 {
		t.Fatalf("provider requests = %d, want 0", calls)
	}
}

func TestPutEmptyUploadClassifiesProviderFailures(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"precondition failed", http.StatusPreconditionFailed, `<Error><Code>PreconditionFailed</Code></Error>`, ErrConflict},
		{"conflict", http.StatusConflict, `<Error><Code>ConditionalRequestConflict</Code></Error>`, ErrConflict},
		{"not implemented", http.StatusNotImplemented, `<Error><Code>NotImplemented</Code></Error>`, ErrConditionalUnsupported},
		{"server error", http.StatusInternalServerError, ``, ErrMultipartAmbiguous},
		{"forbidden", http.StatusForbidden, `<Error><Code>AccessDenied</Code></Error>`, ErrMultipartRejected},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			client := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
				calls++
				return s3MultipartHTTPResponse(test.status, test.body), nil
			})
			err := client.PutEmptyUpload(t.Context(), s3StreamTestKey, "text/plain", s3StreamTestMetadata())
			if !errors.Is(err, test.want) {
				t.Fatalf("provider failure error = %v, want %v", err, test.want)
			}
			if calls != 1 {
				t.Fatalf("provider requests = %d, want 1 (no fallback)", calls)
			}
		})
	}
}

func TestHeadMultipartObjectAcceptsExplicitZeroLength(t *testing.T) {
	client := newS3MultipartTestClient(t, func(req *http.Request) (*http.Response, error) {
		res := s3MultipartHTTPResponse(http.StatusOK, "")
		res.Header.Set("Content-Length", "0")
		res.Header.Set("Content-Type", "text/plain")
		res.Header.Set("ETag", `"empty-etag"`)
		res.Header.Set("X-Amz-Meta-Pdrive-Upload-Nonce", "nonce-1")
		return res, nil
	})
	object, err := client.HeadMultipartObject(t.Context(), s3StreamTestKey)
	if err != nil {
		t.Fatalf("HeadMultipartObject() error = %v", err)
	}
	want := S3MultipartObject{Key: s3StreamTestKey, SizeBytes: 0, ContentType: "text/plain", Nonce: "nonce-1", ETag: `"empty-etag"`}
	if object != want {
		t.Fatalf("HeadMultipartObject() = %#v, want %#v", object, want)
	}

	missingLength := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		return s3MultipartHTTPResponse(http.StatusOK, ""), nil
	})
	if _, err := missingLength.HeadMultipartObject(t.Context(), s3StreamTestKey); !errors.Is(err, ErrMultipartInvalid) {
		t.Fatalf("missing length error = %v, want ErrMultipartInvalid", err)
	}

	negativeLength := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		res := s3MultipartHTTPResponse(http.StatusOK, "")
		res.Header.Set("Content-Length", "-1")
		return res, nil
	})
	if _, err := negativeLength.HeadMultipartObject(t.Context(), s3StreamTestKey); !errors.Is(err, ErrMultipartInvalid) {
		t.Fatalf("negative length error = %v, want ErrMultipartInvalid", err)
	}
}

func assertNoSignedURLLeak(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	for _, fragment := range []string{"X-Amz-Signature", "X-Amz-Credential", "https://", "storage.example", presignTestCredentials.SecretAccessKey} {
		if strings.Contains(err.Error(), fragment) {
			t.Fatalf("provider URL detail %q leaked into error: %v", fragment, err)
		}
	}
}

func TestUploadMultipartPartKeepsInterruptedRequestAmbiguous(t *testing.T) {
	for name, cause := range map[string]error{
		"transport canceled": context.Canceled,
		"transport deadline": context.DeadlineExceeded,
	} {
		t.Run(name, func(t *testing.T) {
			client := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
				return nil, cause
			})
			_, err := client.UploadMultipartPart(t.Context(), s3StreamTestKey, s3StreamTestUploadID, 1, 16, newS3StreamBodyReader(16), s3StreamTestNow)
			if !errors.Is(err, ErrMultipartAmbiguous) || !errors.Is(err, cause) {
				t.Fatalf("interrupted part error = %v, want ambiguous and %v", err, cause)
			}
			assertNoSignedURLLeak(t, err)
		})
	}

	t.Run("request context already canceled", func(t *testing.T) {
		client := newS3MultipartTestClient(t, func(req *http.Request) (*http.Response, error) {
			return nil, req.Context().Err()
		})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := client.UploadMultipartPart(ctx, s3StreamTestKey, s3StreamTestUploadID, 1, 16, newS3StreamBodyReader(16), s3StreamTestNow)
		if !errors.Is(err, ErrMultipartAmbiguous) || !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled part error = %v, want ambiguous and context.Canceled", err)
		}
		assertNoSignedURLLeak(t, err)
	})
}

func TestPutEmptyUploadKeepsInterruptedRequestAmbiguous(t *testing.T) {
	for name, cause := range map[string]error{
		"transport canceled": context.Canceled,
		"transport deadline": context.DeadlineExceeded,
	} {
		t.Run(name, func(t *testing.T) {
			client := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
				return nil, cause
			})
			err := client.PutEmptyUpload(t.Context(), s3StreamTestKey, "text/plain", s3StreamTestMetadata())
			if !errors.Is(err, ErrMultipartAmbiguous) || !errors.Is(err, cause) {
				t.Fatalf("interrupted empty write error = %v, want ambiguous and %v", err, cause)
			}
			assertNoSignedURLLeak(t, err)
		})
	}
}
