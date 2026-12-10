package cloudstorage

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

const multipartTestKey = "docs/file.bin"

func newS3MultipartTestClient(t *testing.T, transport s3HTTPTestRoundTrip) *S3Client {
	t.Helper()
	return newS3MultipartTestClientWithSettings(t, S3Settings{Bucket: "documents", Endpoint: "https://storage.example"}, transport)
}

func newS3MultipartTestClientWithSettings(t *testing.T, settings S3Settings, transport s3HTTPTestRoundTrip) *S3Client {
	t.Helper()
	client := newTestS3HTTP(t, settings, presignTestCredentials)
	if transport != nil {
		client.client.Transport = transport
	}
	return client
}

func s3MultipartHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

var multipartTestParts = []S3MultipartPart{
	{Number: 1, SizeBytes: 8 << 20, ETag: `"etag-1"`},
	{Number: 2, SizeBytes: 1024, ETag: `"etag-2"`},
}

func TestBeginMultipartUploadSignsExactMetadata(t *testing.T) {
	var captured *http.Request
	client := newS3MultipartTestClient(t, func(req *http.Request) (*http.Response, error) {
		captured = req
		return s3MultipartHTTPResponse(http.StatusOK, `<InitiateMultipartUploadResult><Bucket>documents</Bucket><Key>docs/file.bin</Key><UploadId>upload-123</UploadId></InitiateMultipartUploadResult>`), nil
	})

	uploadID, err := client.BeginMultipartUpload(t.Context(), multipartTestKey, "video/mp4", map[string]string{
		"pdrive-upload-nonce":       "0123456789abcdef",
		"pdrive-upload-reservation": "42",
	})
	if err != nil || uploadID != "upload-123" {
		t.Fatalf("BeginMultipartUpload() = %q, %v", uploadID, err)
	}
	if captured.Method != http.MethodPost || captured.URL.Path != "/docs/file.bin" || !captured.URL.Query().Has("uploads") {
		t.Fatalf("request = %s %s?%s", captured.Method, captured.URL.Path, captured.URL.RawQuery)
	}
	if got := captured.Header.Get("Content-Type"); got != "video/mp4" {
		t.Fatalf("content type = %q", got)
	}
	if got := captured.Header.Get("X-Amz-Meta-Pdrive-Upload-Nonce"); got != "0123456789abcdef" {
		t.Fatalf("nonce metadata = %q", got)
	}
	if got := captured.Header.Get("X-Amz-Meta-Pdrive-Upload-Reservation"); got != "42" {
		t.Fatalf("reservation metadata = %q", got)
	}
	if captured.Header.Get("Authorization") == "" || captured.Header.Get("X-Amz-Content-Sha256") == "" {
		t.Fatal("initiate request is not SigV4 signed")
	}
}

func TestBeginMultipartUploadRejectsInvalidInputAndResponses(t *testing.T) {
	client := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		return s3MultipartHTTPResponse(http.StatusOK, `<InitiateMultipartUploadResult><UploadId></UploadId></InitiateMultipartUploadResult>`), nil
	})
	for name, tc := range map[string]struct {
		key         string
		contentType string
		metadata    map[string]string
	}{
		"empty key":               {key: "", contentType: "video/mp4"},
		"folder key":              {key: "docs/", contentType: "video/mp4"},
		"escape key":              {key: "docs/../file.bin", contentType: "video/mp4"},
		"empty content type":      {key: multipartTestKey, contentType: ""},
		"control content type":    {key: multipartTestKey, contentType: "video/mp4\r\nX-Injected: 1"},
		"upper metadata key":      {key: multipartTestKey, contentType: "video/mp4", metadata: map[string]string{"Bad Key": "value"}},
		"control metadata value":  {key: multipartTestKey, contentType: "video/mp4", metadata: map[string]string{"nonce": "bad\r\nvalue"}},
		"empty metadata value":    {key: multipartTestKey, contentType: "video/mp4", metadata: map[string]string{"nonce": ""}},
		"reserved metadata value": {key: multipartTestKey, contentType: "video/mp4", metadata: map[string]string{"nonce": strings.Repeat("a", 1025)}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := client.BeginMultipartUpload(t.Context(), tc.key, tc.contentType, tc.metadata); !errors.Is(err, ErrMultipartInvalid) {
				t.Fatalf("BeginMultipartUpload() error = %v, want ErrMultipartInvalid", err)
			}
		})
	}

	malformed := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		return s3MultipartHTTPResponse(http.StatusOK, `<InitiateMultipartUploadResult><UploadId>upload-123</UploadId></InitiateMultipartUploadResult>`), nil
	})
	if _, err := malformed.BeginMultipartUpload(t.Context(), multipartTestKey, "video/mp4", nil); err != nil {
		t.Fatalf("BeginMultipartUpload() with omitted metadata error = %v", err)
	}

	broken := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		return s3MultipartHTTPResponse(http.StatusOK, `<InitiateMultipartUploadResult><UploadId>upload-123`), nil
	})
	if _, err := broken.BeginMultipartUpload(t.Context(), multipartTestKey, "video/mp4", nil); !errors.Is(err, ErrMultipartInvalid) {
		t.Fatalf("truncated response error = %v, want ErrMultipartInvalid", err)
	}

	denied := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		return s3MultipartHTTPResponse(http.StatusForbidden, `<Error><Code>AccessDenied</Code></Error>`), nil
	})
	_, err := denied.BeginMultipartUpload(t.Context(), multipartTestKey, "video/mp4", nil)
	if !errors.Is(err, ErrMultipartRejected) {
		t.Fatalf("denied error = %v, want ErrMultipartRejected", err)
	}
	var providerErr *S3MultipartError
	if !errors.As(err, &providerErr) || providerErr.Status != http.StatusForbidden || providerErr.Code != "AccessDenied" {
		t.Fatalf("provider error = %#v", providerErr)
	}
}

func TestPresignUploadPartSignsExactLengthPartNumberAndUploadID(t *testing.T) {
	client := newS3MultipartTestClient(t, nil)
	now := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	raw, err := client.PresignUploadPart(multipartTestKey, "up+id/=1", 3, 8<<20, now, 300*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	link, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if link.Scheme != "https" || link.Host != "documents.storage.example" || link.EscapedPath() != "/docs/file.bin" {
		t.Fatalf("url = %s", raw)
	}
	query := link.Query()
	if got := query.Get("partNumber"); got != "3" {
		t.Fatalf("partNumber = %q", got)
	}
	if got := query.Get("uploadId"); got != "up+id/=1" {
		t.Fatalf("uploadId = %q", got)
	}
	if got := query.Get("X-Amz-Expires"); got != "300" {
		t.Fatalf("expires = %q", got)
	}
	if got := query.Get("X-Amz-SignedHeaders"); got != "content-length;host" {
		t.Fatalf("signed headers = %q", got)
	}
	if got := query.Get("X-Amz-Date"); got != "20261210T060000Z" {
		t.Fatalf("date = %q", got)
	}
	if got := query.Get("X-Amz-Credential"); got != "AKIAIOSFODNN7EXAMPLE/20261210/us-east-1/s3/aws4_request" {
		t.Fatalf("credential = %q", got)
	}
	if strings.Contains(raw, presignTestCredentials.SecretAccessKey) {
		t.Fatal("secret access key appeared in the presigned URL")
	}
	assertSignedUploadPart(t, raw, presignTestCredentials, "us-east-1", 8<<20)
}

func TestPresignUploadPartUsesStoredAddressingStyle(t *testing.T) {
	now := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	path := newS3MultipartTestClientWithSettings(t, S3Settings{
		Bucket: "documents", Endpoint: "https://minio.example.com:9000", AddressingStyle: "path",
	}, nil)
	raw, err := path.PresignUploadPart(multipartTestKey, "upload-1", 1, 1024, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	link, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if link.Host != "minio.example.com:9000" || link.EscapedPath() != "/documents/docs/file.bin" {
		t.Fatalf("path-style url = %s", raw)
	}
	assertSignedUploadPart(t, raw, presignTestCredentials, "us-east-1", 1024)
}

func TestPresignUploadPartSignsSessionToken(t *testing.T) {
	credentials := presignTestCredentials
	credentials.SessionToken = "temporary-token"
	client := newTestS3HTTP(t, S3Settings{Bucket: "documents", Endpoint: "https://storage.example"}, credentials)
	raw, err := client.PresignUploadPart(multipartTestKey, "upload-1", 1, 1024, time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	query, err := url.ParseQuery(strings.SplitN(raw, "?", 2)[1])
	if err != nil {
		t.Fatal(err)
	}
	if got := query.Get("X-Amz-Security-Token"); got != "temporary-token" {
		t.Fatalf("security token = %q", got)
	}
	assertSignedUploadPart(t, raw, credentials, "us-east-1", 1024)
}

func TestPresignUploadPartRejectsInvalidPartsAndLifetimes(t *testing.T) {
	client := newS3MultipartTestClient(t, nil)
	now := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		key           string
		uploadID      string
		partNumber    int
		contentLength int64
		lifetime      time.Duration
	}{
		"empty key":           {key: "", uploadID: "upload-1", partNumber: 1, contentLength: 1, lifetime: time.Minute},
		"folder key":          {key: "docs/", uploadID: "upload-1", partNumber: 1, contentLength: 1, lifetime: time.Minute},
		"empty upload ID":     {key: multipartTestKey, uploadID: "", partNumber: 1, contentLength: 1, lifetime: time.Minute},
		"oversized upload ID": {key: multipartTestKey, uploadID: strings.Repeat("a", 2049), partNumber: 1, contentLength: 1, lifetime: time.Minute},
		"control upload ID":   {key: multipartTestKey, uploadID: "upload\n1", partNumber: 1, contentLength: 1, lifetime: time.Minute},
		"zero part":           {key: multipartTestKey, uploadID: "upload-1", partNumber: 0, contentLength: 1, lifetime: time.Minute},
		"part too large":      {key: multipartTestKey, uploadID: "upload-1", partNumber: 10001, contentLength: 1, lifetime: time.Minute},
		"zero length":         {key: multipartTestKey, uploadID: "upload-1", partNumber: 1, contentLength: 0, lifetime: time.Minute},
		"negative length":     {key: multipartTestKey, uploadID: "upload-1", partNumber: 1, contentLength: -1, lifetime: time.Minute},
		"zero lifetime":       {key: multipartTestKey, uploadID: "upload-1", partNumber: 1, contentLength: 1, lifetime: 0},
		"sub-second lifetime": {key: multipartTestKey, uploadID: "upload-1", partNumber: 1, contentLength: 1, lifetime: 999 * time.Millisecond},
		"over 600 seconds":    {key: multipartTestKey, uploadID: "upload-1", partNumber: 1, contentLength: 1, lifetime: 601 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := client.PresignUploadPart(tc.key, tc.uploadID, tc.partNumber, tc.contentLength, now, tc.lifetime); err == nil || got != "" {
				t.Fatalf("PresignUploadPart() = %q, %v, want error", got, err)
			}
		})
	}
	if _, err := client.PresignUploadPart(multipartTestKey, "upload-1", 1, 1, now, 600*time.Second); err != nil {
		t.Fatalf("600 second lifetime error = %v", err)
	}
}

func TestListMultipartPartsPaginatesInOrder(t *testing.T) {
	var requests []*http.Request
	client := newS3MultipartTestClient(t, func(req *http.Request) (*http.Response, error) {
		requests = append(requests, req)
		switch marker := req.URL.Query().Get("part-number-marker"); marker {
		case "":
			return s3MultipartHTTPResponse(http.StatusOK, `<ListPartsResult><IsTruncated>true</IsTruncated><NextPartNumberMarker>2</NextPartNumberMarker><Part><PartNumber>1</PartNumber><ETag>"etag-1"</ETag><Size>8388608</Size></Part><Part><PartNumber>2</PartNumber><ETag>"etag-2"</ETag><Size>8388608</Size></Part></ListPartsResult>`), nil
		case "2":
			return s3MultipartHTTPResponse(http.StatusOK, `<ListPartsResult><IsTruncated>false</IsTruncated><Part><PartNumber>3</PartNumber><ETag>"etag-3"</ETag><Size>1024</Size></Part></ListPartsResult>`), nil
		default:
			t.Fatalf("unexpected part-number-marker %q", marker)
			return nil, errors.New("unexpected marker")
		}
	})

	parts, err := client.ListMultipartParts(t.Context(), multipartTestKey, "upload-1")
	if err != nil {
		t.Fatal(err)
	}
	want := []S3MultipartPart{
		{Number: 1, SizeBytes: 8388608, ETag: `"etag-1"`},
		{Number: 2, SizeBytes: 8388608, ETag: `"etag-2"`},
		{Number: 3, SizeBytes: 1024, ETag: `"etag-3"`},
	}
	if !slices.Equal(parts, want) {
		t.Fatalf("parts = %#v, want %#v", parts, want)
	}
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	if requests[0].Method != http.MethodGet || requests[0].URL.Query().Get("uploadId") != "upload-1" || requests[0].URL.Query().Get("max-parts") != "1000" {
		t.Fatalf("first request = %s?%s", requests[0].Method, requests[0].URL.RawQuery)
	}
	if requests[1].URL.Query().Get("part-number-marker") != "2" {
		t.Fatalf("second marker = %q", requests[1].URL.Query().Get("part-number-marker"))
	}
}

func TestListMultipartPartsRejectsInvalidProviderResponses(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
		want   error
	}{
		"truncated without marker": {status: http.StatusOK, body: `<ListPartsResult><IsTruncated>true</IsTruncated></ListPartsResult>`, want: ErrMultipartInvalid},
		"zero part number":         {status: http.StatusOK, body: `<ListPartsResult><Part><PartNumber>0</PartNumber><ETag>"e"</ETag><Size>1</Size></Part></ListPartsResult>`, want: ErrMultipartInvalid},
		"missing etag":             {status: http.StatusOK, body: `<ListPartsResult><Part><PartNumber>1</PartNumber><Size>1</Size></Part></ListPartsResult>`, want: ErrMultipartInvalid},
		"missing size":             {status: http.StatusOK, body: `<ListPartsResult><Part><PartNumber>1</PartNumber><ETag>"e"</ETag></Part></ListPartsResult>`, want: ErrMultipartInvalid},
		"denied":                   {status: http.StatusForbidden, body: `<Error><Code>AccessDenied</Code></Error>`, want: ErrMultipartRejected},
		"missing upload":           {status: http.StatusNotFound, body: `<Error><Code>NoSuchUpload</Code></Error>`, want: ErrMultipartRejected},
		"server error":             {status: http.StatusBadGateway, body: ``, want: ErrMultipartAmbiguous},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			client := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
				return s3MultipartHTTPResponse(tc.status, tc.body), nil
			})
			if _, err := client.ListMultipartParts(t.Context(), multipartTestKey, "upload-1"); !errors.Is(err, tc.want) {
				t.Fatalf("ListMultipartParts() error = %v, want %v", err, tc.want)
			}
		})
	}

	repeat := newS3MultipartTestClient(t, func(req *http.Request) (*http.Response, error) {
		return s3MultipartHTTPResponse(http.StatusOK, `<ListPartsResult><IsTruncated>true</IsTruncated><NextPartNumberMarker>1</NextPartNumberMarker></ListPartsResult>`), nil
	})
	if _, err := repeat.ListMultipartParts(t.Context(), multipartTestKey, "upload-1"); !errors.Is(err, ErrMultipartInvalid) {
		t.Fatalf("repeated marker error = %v, want ErrMultipartInvalid", err)
	}
}

func TestCompleteMultipartUploadSignsConditionalRequestAndParsesResult(t *testing.T) {
	var captured *http.Request
	var body []byte
	client := newS3MultipartTestClient(t, func(req *http.Request) (*http.Response, error) {
		captured = req
		data, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		body = data
		return s3MultipartHTTPResponse(http.StatusOK, `<CompleteMultipartUploadResult><Bucket>documents</Bucket><Key>docs/file.bin</Key><ETag>"final-etag"</ETag></CompleteMultipartUploadResult>`), nil
	})

	result, err := client.CompleteMultipartUpload(t.Context(), multipartTestKey, "upload-1", multipartTestParts)
	if err != nil || result.ETag != `"final-etag"` {
		t.Fatalf("CompleteMultipartUpload() = %#v, %v", result, err)
	}
	if captured.Method != http.MethodPost || captured.URL.Path != "/docs/file.bin" || captured.URL.Query().Get("uploadId") != "upload-1" {
		t.Fatalf("request = %s %s?%s", captured.Method, captured.URL.Path, captured.URL.RawQuery)
	}
	if got := captured.Header.Get("If-None-Match"); got != "*" {
		t.Fatalf("If-None-Match = %q, want *", got)
	}
	if got := captured.Header.Get("Content-Type"); got != "application/xml" {
		t.Fatalf("content type = %q", got)
	}
	if captured.Header.Get("Authorization") == "" {
		t.Fatal("completion request is not signed")
	}
	var request struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Parts   []struct {
			Number int    `xml:"PartNumber"`
			ETag   string `xml:"ETag"`
		} `xml:"Part"`
	}
	if err := xml.Unmarshal(body, &request); err != nil {
		t.Fatalf("completion body = %q: %v", body, err)
	}
	if request.XMLName.Local != "CompleteMultipartUpload" || len(request.Parts) != 2 ||
		request.Parts[0].Number != 1 || request.Parts[0].ETag != `"etag-1"` ||
		request.Parts[1].Number != 2 || request.Parts[1].ETag != `"etag-2"` {
		t.Fatalf("completion body = %q", body)
	}
}

func TestCompleteMultipartUploadClassifiesProviderOutcomes(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
		want   error
		code   string
	}{
		"no clobber conflict":  {status: http.StatusPreconditionFailed, body: `<Error><Code>PreconditionFailed</Code></Error>`, want: ErrConflict},
		"conditional conflict": {status: http.StatusConflict, body: `<Error><Code>ConditionalRequestConflict</Code></Error>`, want: ErrMultipartAmbiguous},
		"invalid part":         {status: http.StatusBadRequest, body: `<Error><Code>InvalidPart</Code></Error>`, want: ErrMultipartRejected, code: "InvalidPart"},
		"entity too small":     {status: http.StatusBadRequest, body: `<Error><Code>EntityTooSmall</Code></Error>`, want: ErrMultipartRejected, code: "EntityTooSmall"},
		"not implemented":      {status: http.StatusBadRequest, body: `<Error><Code>NotImplemented</Code></Error>`, want: ErrConditionalUnsupported, code: "NotImplemented"},
		"not implemented 501":  {status: http.StatusNotImplemented, body: `<Error><Code>NotImplemented</Code></Error>`, want: ErrConditionalUnsupported, code: "NotImplemented"},
		"missing upload":       {status: http.StatusNotFound, body: `<Error><Code>NoSuchUpload</Code></Error>`, want: ErrMultipartAmbiguous, code: "NoSuchUpload"},
		"server error":         {status: http.StatusServiceUnavailable, body: `<Error><Code>SlowDown</Code></Error>`, want: ErrMultipartAmbiguous},
		"embedded internal":    {status: http.StatusOK, body: `<Error><Code>InternalError</Code><Message>try again</Message></Error>`, want: ErrMultipartAmbiguous, code: "InternalError"},
		"embedded access":      {status: http.StatusOK, body: `<Error><Code>AccessDenied</Code></Error>`, want: ErrMultipartAmbiguous, code: "AccessDenied"},
		"embedded unsupported": {status: http.StatusOK, body: `<Error><Code>NotImplemented</Code></Error>`, want: ErrConditionalUnsupported, code: "NotImplemented"},
		"embedded conflict":    {status: http.StatusOK, body: `<Error><Code>PreconditionFailed</Code></Error>`, want: ErrConflict, code: "PreconditionFailed"},
		"unknown success body": {status: http.StatusOK, body: `<NotAS3Response/>`, want: ErrMultipartAmbiguous},
		"malformed success":    {status: http.StatusOK, body: `<CompleteMultipartUploadResult>`, want: ErrMultipartAmbiguous},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			client := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
				return s3MultipartHTTPResponse(tc.status, tc.body), nil
			})
			_, err := client.CompleteMultipartUpload(t.Context(), multipartTestKey, "upload-1", multipartTestParts)
			if !errors.Is(err, tc.want) {
				t.Fatalf("CompleteMultipartUpload() error = %v, want %v", err, tc.want)
			}
			if tc.code != "" {
				var providerErr *S3MultipartError
				if !errors.As(err, &providerErr) || providerErr.Code != tc.code {
					t.Fatalf("provider error = %#v, want code %q", providerErr, tc.code)
				}
			}
		})
	}
}

func TestCompleteMultipartUploadReturnsAmbiguousOnLostResponse(t *testing.T) {
	client := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection reset")
	})
	if _, err := client.CompleteMultipartUpload(t.Context(), multipartTestKey, "upload-1", multipartTestParts); !errors.Is(err, ErrMultipartAmbiguous) {
		t.Fatalf("network error = %v, want ErrMultipartAmbiguous", err)
	}

	truncated := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(io.MultiReader(strings.NewReader(`<CompleteMultipartUploadResult>`), errReader{}))}, nil
	})
	if _, err := truncated.CompleteMultipartUpload(t.Context(), multipartTestKey, "upload-1", multipartTestParts); !errors.Is(err, ErrMultipartAmbiguous) {
		t.Fatalf("truncated success body error = %v, want ErrMultipartAmbiguous", err)
	}
}

func TestCompleteMultipartUploadRejectsInvalidPartsBeforeRequest(t *testing.T) {
	calls := 0
	client := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		calls++
		return s3MultipartHTTPResponse(http.StatusOK, `<CompleteMultipartUploadResult/>`), nil
	})
	cases := map[string][]S3MultipartPart{
		"empty":          nil,
		"starts at two":  {{Number: 2, SizeBytes: 1, ETag: `"e"`}},
		"reordered":      {{Number: 2, SizeBytes: 1, ETag: `"e"`}, {Number: 1, SizeBytes: 1, ETag: `"e"`}},
		"missing etag":   {{Number: 1, SizeBytes: 1}},
		"negative size":  {{Number: 1, SizeBytes: -1, ETag: `"e"`}},
		"control etag":   {{Number: 1, SizeBytes: 1, ETag: "e\r\nX: 1"}},
		"too many parts": make([]S3MultipartPart, MaxMultipartParts+1),
	}
	for name, parts := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := client.CompleteMultipartUpload(t.Context(), multipartTestKey, "upload-1", parts); !errors.Is(err, ErrMultipartInvalid) {
				t.Fatalf("CompleteMultipartUpload() error = %v, want ErrMultipartInvalid", err)
			}
		})
	}
	if calls != 0 {
		t.Fatalf("invalid parts made %d provider calls", calls)
	}
}

func TestAbortMultipartUploadNeverDeletesCompletedObject(t *testing.T) {
	var captured *http.Request
	client := newS3MultipartTestClient(t, func(req *http.Request) (*http.Response, error) {
		captured = req
		return s3MultipartHTTPResponse(http.StatusNoContent, ``), nil
	})
	if err := client.AbortMultipartUpload(t.Context(), multipartTestKey, "upload-1"); err != nil {
		t.Fatal(err)
	}
	if captured.Method != http.MethodDelete || captured.URL.Path != "/docs/file.bin" || captured.URL.Query().Get("uploadId") != "upload-1" {
		t.Fatalf("abort request = %s %s?%s", captured.Method, captured.URL.Path, captured.URL.RawQuery)
	}

	missing := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		return s3MultipartHTTPResponse(http.StatusNotFound, `<Error><Code>NoSuchUpload</Code></Error>`), nil
	})
	if err := missing.AbortMultipartUpload(t.Context(), multipartTestKey, "upload-1"); err != nil {
		t.Fatalf("missing abort error = %v", err)
	}

	failed := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		return s3MultipartHTTPResponse(http.StatusBadGateway, ``), nil
	})
	if err := failed.AbortMultipartUpload(t.Context(), multipartTestKey, "upload-1"); !errors.Is(err, ErrMultipartAmbiguous) {
		t.Fatalf("failed abort error = %v, want ErrMultipartAmbiguous", err)
	}
}

func TestHeadMultipartObjectReadsVerifiedMetadata(t *testing.T) {
	var captured *http.Request
	client := newS3MultipartTestClient(t, func(req *http.Request) (*http.Response, error) {
		captured = req
		res := s3MultipartHTTPResponse(http.StatusOK, ``)
		res.Header.Set("Content-Length", "1048576")
		res.Header.Set("Content-Type", "application/octet-stream")
		res.Header.Set("ETag", `"object-etag"`)
		res.Header.Set("X-Amz-Meta-Pdrive-Upload-Nonce", "nonce-1")
		return res, nil
	})

	object, err := client.HeadMultipartObject(t.Context(), multipartTestKey)
	if err != nil {
		t.Fatal(err)
	}
	want := S3MultipartObject{Key: multipartTestKey, SizeBytes: 1048576, ContentType: "application/octet-stream", Nonce: "nonce-1", ETag: `"object-etag"`}
	if object != want {
		t.Fatalf("HeadMultipartObject() = %#v, want %#v", object, want)
	}
	if captured.Method != http.MethodHead || captured.URL.Path != "/docs/file.bin" {
		t.Fatalf("head request = %s %s", captured.Method, captured.URL.Path)
	}

	contentLengthField := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		res := s3MultipartHTTPResponse(http.StatusOK, ``)
		res.ContentLength = 2048
		return res, nil
	})
	fieldObject, err := contentLengthField.HeadMultipartObject(t.Context(), multipartTestKey)
	if err != nil || fieldObject.SizeBytes != 2048 {
		t.Fatalf("ContentLength-only HEAD = %#v, %v", fieldObject, err)
	}

	missing := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		return s3MultipartHTTPResponse(http.StatusNotFound, ``), nil
	})
	if _, err := missing.HeadMultipartObject(t.Context(), multipartTestKey); !errors.Is(err, ErrMultipartObjectNotFound) {
		t.Fatalf("missing head error = %v, want ErrMultipartObjectNotFound", err)
	}

	broken := newS3MultipartTestClient(t, func(*http.Request) (*http.Response, error) {
		return s3MultipartHTTPResponse(http.StatusOK, ``), nil
	})
	if _, err := broken.HeadMultipartObject(t.Context(), multipartTestKey); !errors.Is(err, ErrMultipartInvalid) {
		t.Fatalf("missing length error = %v, want ErrMultipartInvalid", err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func assertSignedUploadPart(t *testing.T, raw string, credentials S3Credentials, region string, contentLength int64) {
	t.Helper()
	link, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	query := link.Query()
	signature := query.Get("X-Amz-Signature")
	if signature == "" {
		t.Fatal("presigned part URL has no signature")
	}
	query.Del("X-Amz-Signature")
	names := make([]string, 0, len(query))
	for name := range query {
		names = append(names, name)
	}
	slices.Sort(names)
	canonicalPairs := make([]string, 0, len(names))
	for _, name := range names {
		values := slices.Clone(query[name])
		slices.Sort(values)
		for _, value := range values {
			canonicalPairs = append(canonicalPairs, testSigV4Escape(name)+"="+testSigV4Escape(value))
		}
	}
	signedHeaders := "content-length;host"
	canonicalHeaders := "content-length:" + fmt.Sprintf("%d", contentLength) + "\n" + "host:" + link.Host + "\n"
	canonicalRequest := strings.Join([]string{
		http.MethodPut, link.EscapedPath(), strings.Join(canonicalPairs, "&"),
		canonicalHeaders, signedHeaders, "UNSIGNED-PAYLOAD",
	}, "\n")
	stamp := query.Get("X-Amz-Date")
	scope := stamp[:8] + "/" + region + "/s3/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + testSHA256(canonicalRequest)
	key := testHMAC([]byte("AWS4"+credentials.SecretAccessKey), stamp[:8])
	for _, part := range []string{region, "s3", "aws4_request"} {
		key = testHMAC(key, part)
	}
	if want := testHex(testHMAC(key, toSign)); signature != want {
		t.Fatalf("signature = %q, want %q (canonical request %q)", signature, want, canonicalRequest)
	}
}
