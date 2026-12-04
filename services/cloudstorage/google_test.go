package cloudstorage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

type googleTestTransport func(*http.Request) (*http.Response, error)

func (f googleTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type googleTestBody struct {
	io.Reader
	closed bool
}

func (b *googleTestBody) Close() error {
	b.closed = true
	return nil
}

func googleTestDriver(t *testing.T, steps ...func(*http.Request) *http.Response) *GoogleDriver {
	t.Helper()
	calls := 0
	t.Cleanup(func() {
		if calls != len(steps) {
			t.Errorf("got %d requests; want %d", calls, len(steps))
		}
	})
	client := &http.Client{Transport: googleTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			defer r.Body.Close()
		}
		if calls >= len(steps) {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
		}
		if r.URL.Scheme != "https" || r.URL.Host != "www.googleapis.com" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Fatalf("unexpected request endpoint or auth: %s", r.URL)
		}
		step := steps[calls]
		calls++
		return step(r), nil
	})}
	driver, err := NewGoogleDriver(client, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	return driver
}

func googleTestResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func googleTestRequest(t *testing.T, r *http.Request, method, uri string) {
	t.Helper()
	if r.Method != method || r.URL.RequestURI() != uri {
		t.Fatalf("got %s %s; want %s %s", r.Method, r.URL.RequestURI(), method, uri)
	}
}

func googleTestJSON(t *testing.T, body io.Reader, want googleFile) {
	t.Helper()
	var got googleFile
	if err := json.NewDecoder(body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got metadata %+v; want %+v", got, want)
	}
}

func TestGoogleDriverOpenStreamsBody(t *testing.T) {
	body := &googleTestBody{Reader: strings.NewReader("file data")}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	driver := googleTestDriver(t, func(r *http.Request) *http.Response {
		googleTestRequest(t, r, http.MethodGet, "/drive/v3/files/file-1?alt=media")
		if r.Context().Done() != ctx.Done() {
			t.Fatal("request did not inherit caller context")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: body}
	})
	stream, err := driver.Open(ctx, "file-1")
	if err != nil {
		t.Fatal(err)
	}
	if stream != body || body.closed {
		t.Fatal("Open must pass ownership of the live response body to the caller")
	}
	if data, err := io.ReadAll(stream); err != nil || string(data) != "file data" {
		t.Fatalf("got payload %q, %v", data, err)
	}
	if err := stream.Close(); err != nil || !body.closed {
		t.Fatal("closing stream did not close response body")
	}
}

func TestGoogleDriverUpload(t *testing.T) {
	const payload = "\x00\xff\r\nmedia payload"
	driver := googleTestDriver(t, func(r *http.Request) *http.Response {
		googleTestRequest(t, r, http.MethodPost, "/upload/drive/v3/files?fields=id&uploadType=multipart")
		mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "multipart/related" || params["boundary"] == "" {
			t.Fatalf("invalid multipart content type: %v, %v, %v", mediaType, params, err)
		}
		reader := multipart.NewReader(r.Body, params["boundary"])
		metadata, err := reader.NextPart()
		if err != nil || metadata.Header.Get("Content-Type") != "application/json; charset=UTF-8" {
			t.Fatalf("invalid metadata part: %v, %v", metadata, err)
		}
		googleTestJSON(t, metadata, googleFile{Name: "a & b.bin", Parents: []Ref{"root"}})
		media, err := reader.NextPart()
		if err != nil || media.Header.Get("Content-Type") != "application/octet-stream" {
			t.Fatalf("invalid media part: %v, %v", media, err)
		}
		if data, err := io.ReadAll(media); err != nil || string(data) != payload {
			t.Fatalf("got payload %q, %v", data, err)
		}
		if _, err := reader.NextPart(); err != io.EOF {
			t.Fatalf("multipart body did not end: %v", err)
		}
		return googleTestResponse(http.StatusOK, `{"id":"new-file"}`)
	})

	got, err := driver.Upload(context.Background(), "", "a & b.bin", strings.NewReader(payload))
	if err != nil || got != "new-file" {
		t.Fatalf("got reference %q, %v", got, err)
	}
}

func TestGoogleDriverUploadStreamsReaderErrors(t *testing.T) {
	broken := errors.New("source failed")
	started := false
	client := &http.Client{Transport: googleTestTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		started = true
		_, err := io.Copy(io.Discard, r.Body)
		return nil, err
	})}
	driver, err := NewGoogleDriver(client, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	source := googleTestReader(func([]byte) (int, error) {
		if !started {
			t.Fatal("upload read media before the HTTP transport started")
		}
		return 0, broken
	})
	if _, err := driver.Upload(context.Background(), "parent", "test.bin", source); !errors.Is(err, broken) {
		t.Fatalf("Upload got %v; want source error", err)
	}
}

type googleTestReader func([]byte) (int, error)

func (r googleTestReader) Read(p []byte) (int, error) { return r(p) }

func TestGoogleDriverMetadataMutations(t *testing.T) {
	deleted := &googleTestBody{Reader: strings.NewReader("")}
	driver := googleTestDriver(t,
		func(r *http.Request) *http.Response {
			googleTestRequest(t, r, http.MethodPost, "/drive/v3/files?fields=id")
			googleTestJSON(t, r.Body, googleFile{Name: "Folder", Parents: []Ref{"parent-1"}, MIMEType: "application/vnd.google-apps.folder"})
			return googleTestResponse(http.StatusOK, `{"id":"folder"}`)
		},
		func(r *http.Request) *http.Response {
			googleTestRequest(t, r, http.MethodPatch, "/drive/v3/files/folder?fields=id")
			googleTestJSON(t, r.Body, googleFile{Name: "Renamed"})
			return googleTestResponse(http.StatusOK, `{"id":"folder"}`)
		},
		func(r *http.Request) *http.Response {
			googleTestRequest(t, r, http.MethodDelete, "/drive/v3/files/folder")
			if r.Body != nil {
				t.Fatal("DELETE must not send a body")
			}
			return &http.Response{StatusCode: http.StatusNoContent, Body: deleted}
		},
	)
	ctx := context.Background()
	if ref, err := driver.CreateFolder(ctx, "parent-1", "Folder"); err != nil || ref != "folder" {
		t.Fatalf("CreateFolder got %q, %v", ref, err)
	}
	if ref, err := driver.Rename(ctx, "folder", "Renamed"); err != nil || ref != "folder" {
		t.Fatalf("Rename got %q, %v", ref, err)
	}
	if err := driver.Delete(ctx, "folder"); err != nil || !deleted.closed {
		t.Fatalf("Delete got %v; response closed: %v", err, deleted.closed)
	}
}

func TestGoogleDriverMove(t *testing.T) {
	for _, test := range []struct {
		name    string
		parent  Ref
		current string
		query   string
	}{
		{"change parent", "target", `{"parents":["source"]}`, "addParents=target&fields=id&removeParents=source"},
		{"no existing parent", "target", `{}`, "addParents=target&fields=id"},
		{"move to root", "", `{"parents":["source"]}`, "addParents=root-id&fields=id&removeParents=source"},
		{"already in root", "", `{"parents":["root-id"]}`, "fields=id"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var steps []func(*http.Request) *http.Response
			if test.parent == "" {
				steps = append(steps, func(r *http.Request) *http.Response {
					googleTestRequest(t, r, http.MethodGet, "/drive/v3/files/root?fields=id")
					return googleTestResponse(http.StatusOK, `{"id":"root-id"}`)
				})
			}
			steps = append(steps, func(r *http.Request) *http.Response {
				googleTestRequest(t, r, http.MethodGet, "/drive/v3/files/item?fields=parents")
				return googleTestResponse(http.StatusOK, test.current)
			}, func(r *http.Request) *http.Response {
				googleTestRequest(t, r, http.MethodPatch, "/drive/v3/files/item?"+test.query)
				googleTestJSON(t, r.Body, googleFile{Name: "New name"})
				return googleTestResponse(http.StatusOK, `{"id":"item"}`)
			})
			driver := googleTestDriver(t, steps...)
			ref, err := driver.Move(context.Background(), "item", test.parent, "New name")
			if err != nil || ref != "item" {
				t.Fatalf("Move got %q, %v", ref, err)
			}
		})
	}
}

func TestGoogleDriverRejectsInvalidInputsBeforeRequest(t *testing.T) {
	for _, token := range []string{"", "contains whitespace", "invalid\r\nheader"} {
		if _, err := NewGoogleDriver(&http.Client{}, token); err == nil {
			t.Fatal("accepted invalid bearer token")
		}
	}
	if _, err := NewGoogleDriver(nil, "valid-token"); err == nil {
		t.Fatal("accepted nil HTTP client")
	}
	driver := googleTestDriver(t)
	ctx := context.Background()
	for _, ref := range []Ref{"", "root", "../other", "a/b", "a?alt=media", "bad%2Fref"} {
		if _, err := driver.Open(ctx, ref); !errors.Is(err, ErrInvalidRef) {
			t.Fatalf("Open(%q) got %v; want ErrInvalidRef", ref, err)
		}
	}
	if _, err := driver.Move(ctx, "item", "x,y", "Name"); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("Move got %v; want ErrInvalidRef", err)
	}
	if _, err := driver.Upload(ctx, "", "name", nil); err == nil {
		t.Fatal("accepted missing upload content")
	}
	if _, err := driver.CreateFolder(ctx, "", "  "); err == nil {
		t.Fatal("accepted blank folder name")
	}
}

func TestGoogleDriverHTTPFailures(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
		cause  error
	}{
		{"missing", http.StatusNotFound, "private provider detail", ErrInvalidRef},
		{"conflict", http.StatusConflict, "private provider detail", ErrConflict},
		{"native export required", http.StatusForbidden, `{"error":{"errors":[{"reason":"fileNotDownloadable"}],"message":"private provider detail"}}`, ErrUnsupported},
		{"permission denied", http.StatusForbidden, "private provider detail", nil},
		{"redirect not followed", http.StatusTemporaryRedirect, "private provider detail", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := &googleTestBody{Reader: strings.NewReader(test.body)}
			driver := googleTestDriver(t, func(*http.Request) *http.Response {
				return &http.Response{StatusCode: test.status, Body: body, Header: http.Header{"Location": {"https://elsewhere.example"}}}
			})
			stream, err := driver.Open(context.Background(), "file")
			if stream != nil || err == nil || strings.Contains(err.Error(), "private provider detail") || !body.closed {
				t.Fatalf("Open got %v, %v; response closed: %v", stream, err, body.closed)
			}
			if test.cause != nil && !errors.Is(err, test.cause) {
				t.Fatalf("got %v; want %v", err, test.cause)
			}
			if test.cause == nil && (errors.Is(err, ErrInvalidRef) || errors.Is(err, ErrUnsupported) || errors.Is(err, ErrConflict)) {
				t.Fatalf("unexpected error classification: %v", err)
			}
		})
	}
}
