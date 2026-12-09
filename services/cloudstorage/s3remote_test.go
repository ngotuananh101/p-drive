package cloudstorage

import (
	"errors"
	"io"
	"io/fs"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type s3RemoteRoundTrip func(*http.Request) (*http.Response, error)

func (f s3RemoteRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func newS3RemoteTestClient(t *testing.T, transport s3RemoteRoundTrip) *S3Client {
	t.Helper()
	client, err := NewS3Client(S3Settings{
		Endpoint: "https://s3.example.com", Region: "us-east-1", Bucket: "test-bucket", AddressingStyle: "path",
	}, S3Credentials{AccessKeyID: "fake-id", SecretAccessKey: "fake-secret"})
	if err != nil {
		t.Fatal(err)
	}
	client.client.Transport = transport
	return client
}

type s3RemoteTestBody struct {
	io.Reader
	closed bool
}

func (b *s3RemoteTestBody) Close() error { b.closed = true; return nil }

func TestS3RemoteListExactKeysAndPagination(t *testing.T) {
	const parent = "a+B %/"
	// MinIO's encoding-type=url is form style: space -> "+", literal "+" -> "%2B".
	const encodedParent = "a%2BB+%25/"
	const cursor = "opaque+/==%2B&"
	responses := []string{
		`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
		<EncodingType>url</EncodingType><IsTruncated>true</IsTruncated><NextContinuationToken>opaque+/==%2B&amp;</NextContinuationToken>
		<Contents><Key>` + encodedParent + `</Key><Size>0</Size></Contents>
		<Contents><Key>` + minioEscape(parent+"résumé+%2F ?#") + `</Key><Size>42</Size><LastModified>2026-01-02T03:04:05.678Z</LastModified></Contents>
		<Contents><Key>` + encodedParent + `folder/</Key><Size>0</Size></Contents>
		<Contents><Key>` + encodedParent + `%2Epdrive-trash</Key></Contents>
		<Contents><Key>` + encodedParent + `bad%FF</Key></Contents>
		<Contents><Key>` + encodedParent + `bad%XX</Key></Contents>
		<Contents><Key>` + encodedParent + `bad%0A</Key></Contents>
		<Contents><Key>` + encodedParent + `bad%5C</Key></Contents>
		<Contents><Key>` + encodedParent + `deep%2Fchild</Key></Contents>
		<Contents><Key>other%2Ffile</Key></Contents>
		<CommonPrefixes><Prefix>` + encodedParent + `folder/</Prefix></CommonPrefixes>
		<CommonPrefixes><Prefix>` + encodedParent + `.PDRIVE-TRASH/</Prefix></CommonPrefixes>
		<CommonPrefixes><Prefix>` + encodedParent + `..%2F</Prefix></CommonPrefixes>
		<CommonPrefixes><Prefix>` + encodedParent + `%2F</Prefix></CommonPrefixes>
		</ListBucketResult>`,
		`<ListBucketResult><EncodingType>url</EncodingType><IsTruncated>false</IsTruncated>
		<CommonPrefixes><Prefix>` + minioEscape(parent+"next folder/") + `</Prefix></CommonPrefixes></ListBucketResult>`,
	}
	var bodies []*s3RemoteTestBody
	client := newS3RemoteTestClient(t, func(req *http.Request) (*http.Response, error) {
		call := len(bodies)
		if call >= len(responses) {
			t.Fatalf("unexpected additional List request: %v", req.URL)
		}
		query := req.URL.Query()
		wantCursor := ""
		if call != 0 {
			wantCursor = cursor
		}
		if req.Method != http.MethodGet || strings.TrimSuffix(req.URL.Path, "/") != "/test-bucket" ||
			query.Get("list-type") != "2" || query.Get("max-keys") != "100" || query.Get("delimiter") != "/" ||
			query.Get("encoding-type") != "url" || query.Get("prefix") != parent || query.Get("continuation-token") != wantCursor {
			t.Fatalf("unexpected List request: %s %s", req.Method, req.URL)
		}
		body := &s3RemoteTestBody{Reader: strings.NewReader(responses[call])}
		bodies = append(bodies, body)
		return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
	})

	first, err := client.List(t.Context(), parent, "")
	modified := time.Date(2026, time.January, 2, 3, 4, 5, 678000000, time.UTC)
	want := []S3Entry{
		{Ref: parent + "résumé+%2F ?#", Name: "résumé+%2F ?#", Size: 42, Modified: &modified},
		{Ref: parent + "folder/", Name: "folder", Folder: true},
	}
	if err != nil || first.Next != cursor || !reflect.DeepEqual(first.Items, want) || !bodies[0].closed {
		t.Fatalf("first List() = %+v, %v; want %+v / %q and closed body", first, err, want, cursor)
	}
	second, err := client.List(t.Context(), parent, first.Next)
	want = []S3Entry{{Ref: parent + "next folder/", Name: "next folder", Folder: true}}
	if err != nil || second.Next != "" || !reflect.DeepEqual(second.Items, want) || !bodies[1].closed {
		t.Fatalf("second List() = %+v, %v; want %+v and closed body", second, err, want)
	}
}

func TestS3RemoteListFiltersWithoutLosingCursor(t *testing.T) {
	client := newS3RemoteTestClient(t, func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("prefix") != "" {
			t.Fatalf("root List prefix: %v", req.URL)
		}
		body := `<ListBucketResult><EncodingType>url</EncodingType><IsTruncated>true</IsTruncated><NextContinuationToken>next</NextContinuationToken>
		<CommonPrefixes><Prefix>.pdrive-trash/</Prefix></CommonPrefixes></ListBucketResult>`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	if page, err := client.List(t.Context(), "", ""); err != nil || len(page.Items) != 0 || page.Next != "next" {
		t.Fatalf("List() = %+v, %v; want empty page with cursor", page, err)
	}
}

func TestS3RemoteListRejectsInvalidPages(t *testing.T) {
	for name, payload := range map[string]string{
		"wrong root":      "<Error><Code>AccessDenied</Code></Error>",
		"wrong namespace": `<ListBucketResult xmlns="https://example.com/"/>`,
		"too many rows":   "<ListBucketResult>" + strings.Repeat("<Contents><Key>duplicate</Key></Contents>", 100) + "<CommonPrefixes><Prefix>folder/</Prefix></CommonPrefixes></ListBucketResult>",
		"missing cursor":  "<ListBucketResult><IsTruncated>true</IsTruncated></ListBucketResult>",
		"repeated cursor": "<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>cursor</NextContinuationToken></ListBucketResult>",
	} {
		t.Run(name, func(t *testing.T) {
			body := &s3RemoteTestBody{Reader: strings.NewReader(payload)}
			client := newS3RemoteTestClient(t, func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
			})
			if _, err := client.List(t.Context(), "", "cursor"); err == nil || !body.closed {
				t.Fatalf("List() err = %v; response body closed: %v", err, body.closed)
			}
		})
	}
}

func TestS3RemotePutsAreConditional(t *testing.T) {
	statuses := []int{http.StatusOK, http.StatusCreated, http.StatusPreconditionFailed, http.StatusConflict, http.StatusNotImplemented}
	var bodies []*s3RemoteTestBody
	client := newS3RemoteTestClient(t, func(req *http.Request) (*http.Response, error) {
		call := len(bodies)
		if call >= len(statuses) || req.Method != http.MethodPut || req.Header.Get("If-None-Match") != "*" {
			t.Fatalf("unexpected nonconditional/fallback write: %s %s", req.Method, req.URL)
		}
		var data []byte
		if req.Body != nil {
			defer req.Body.Close()
			var err error
			data, err = io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
		}
		wantPath, wantBody := "/test-bucket/folder%20%2B/a%25%2B%3F%23", "payload"
		if call == 1 {
			wantPath, wantBody = "/test-bucket/folder%20%2B/b%25/", ""
		}
		if req.URL.EscapedPath() != wantPath || string(data) != wantBody {
			t.Fatalf("PUT path and body = %q %q, want %q %q", req.URL.EscapedPath(), data, wantPath, wantBody)
		}
		body := &s3RemoteTestBody{Reader: strings.NewReader("provider error details")}
		bodies = append(bodies, body)
		return &http.Response{StatusCode: statuses[call], Body: body}, nil
	})
	ctx := t.Context()
	upload := func() (Ref, error) { return client.Upload(ctx, "folder +/", "a%+?#", strings.NewReader("payload")) }
	if ref, err := upload(); ref != "folder +/a%+?#" || err != nil {
		t.Fatalf("Upload() = %q, %v", ref, err)
	}
	if ref, err := client.CreateFolder(ctx, "folder +/", "b%"); ref != "folder +/b%/" || err != nil {
		t.Fatalf("CreateFolder() = %q, %v", ref, err)
	}
	for range 2 {
		if ref, err := upload(); ref != "" || !errors.Is(err, ErrConflict) {
			t.Fatalf("conflicting Upload() = %q, %v", ref, err)
		}
	}
	if ref, err := upload(); ref != "" || err == nil || strings.Contains(err.Error(), "provider error details") {
		t.Fatalf("conditional unsupported Upload() = %q, %v", ref, err)
	}
	if len(bodies) != len(statuses) {
		t.Fatalf("got %d write requests, want %d", len(bodies), len(statuses))
	}
	for _, body := range bodies {
		if !body.closed {
			t.Fatal("response body not closed")
		}
	}
}

func TestS3RemoteOpenStreamsAndClosesFailures(t *testing.T) {
	var received []*s3RemoteTestBody
	client := newS3RemoteTestClient(t, func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.EscapedPath() != "/test-bucket/a/%252F%2B" {
			t.Fatalf("unexpected open: %s %s", req.Method, req.URL)
		}
		status := http.StatusOK
		if len(received) > 0 {
			status = http.StatusNotFound
		}
		body := &s3RemoteTestBody{Reader: strings.NewReader("payload")}
		received = append(received, body)
		return &http.Response{StatusCode: status, Body: body}, nil
	})
	stream, err := client.Open(t.Context(), "a/%2F+")
	if err != nil || stream == nil || received[0].closed {
		t.Fatalf("Open() = %v, %v; want open stream", stream, err)
	}
	data, err := io.ReadAll(stream)
	if err != nil || string(data) != "payload" {
		t.Fatalf("read stream = %q, %v", data, err)
	}
	if err := stream.Close(); err != nil || !received[0].closed {
		t.Fatalf("close stream: %v", err)
	}
	if stream, err := client.Open(t.Context(), "a/%2F+"); stream != nil || !errors.Is(err, fs.ErrNotExist) || !received[1].closed {
		t.Fatalf("missing Open() = %v, %v; want fs.ErrNotExist with closed body", stream, err)
	}
}

type s3RemoteZeroReader struct{}

func (s3RemoteZeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestS3RemoteRejectsWritesAndRefsWithoutTransport(t *testing.T) {
	client := &S3Client{}
	ctx := t.Context()
	for _, ref := range []Ref{"", "/bad", "a/../b", "a//b", "a\\b", ".pdrive-trash/file", "a/.PDRIVE-TRASH/file", Ref(strings.Repeat("é", 513))} {
		if _, err := client.Open(ctx, ref); !errors.Is(err, ErrInvalidRef) {
			t.Errorf("Open(%q) = %v", ref, err)
		}
	}
	if _, err := client.Open(ctx, "folder/"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Open(folder) = %v", err)
	}
	for _, ref := range []Ref{"file", "folder//", ".pdrive-trash/"} {
		if _, err := client.List(ctx, ref, ""); !errors.Is(err, ErrInvalidRef) {
			t.Errorf("List(%q) = %v", ref, err)
		}
	}
	if _, err := client.CreateFolder(ctx, "", strings.Repeat("é", 512)); !errors.Is(err, ErrInvalidRef) {
		t.Errorf("CreateFolder(oversized key) = %v", err)
	}
	if _, err := client.Upload(ctx, "", "file", io.LimitReader(s3RemoteZeroReader{}, s3RemoteMaxUpload+1)); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Upload(oversized payload) = %v", err)
	}
	if _, err := client.Rename(ctx, "folder/", "new"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Rename() = %v", err)
	}
	if _, err := client.Move(ctx, "folder/", "other/", "new"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Move() = %v", err)
	}
	if err := client.Delete(ctx, "folder/"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Delete() = %v", err)
	}
}
