package cloudstorage

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

type onedriveTestTransport func(*http.Request) (*http.Response, error)

func (f onedriveTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func onedriveTestDriver(t *testing.T, f onedriveTestTransport) *OneDrive {
	t.Helper()
	driver, err := NewOneDrive("test.Token-123", &http.Client{Transport: f})
	if err != nil {
		t.Fatal(err)
	}
	return driver
}

func onedriveTestResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestOneDriveMutations(t *testing.T) {
	tests := []struct {
		name        string
		method      string
		path        string
		contentType string
		body        string
		rootLookup  bool
		operation   func(*OneDrive) (Ref, error)
	}{
		{
			name:        "upload to root",
			method:      http.MethodPut,
			path:        "/root:/report%20%23%25.txt:/content?%40microsoft.graph.conflictBehavior=fail",
			contentType: "application/octet-stream", body: "payload",
			operation: func(d *OneDrive) (Ref, error) {
				return d.Upload(t.Context(), "", "report #%.txt", strings.NewReader("payload"))
			},
		},
		{
			name: "upload to folder", method: http.MethodPut,
			path:        "/items/folder%3Fid:/note.txt:/content?%40microsoft.graph.conflictBehavior=fail",
			contentType: "application/octet-stream", body: "",
			operation: func(d *OneDrive) (Ref, error) {
				return d.Upload(t.Context(), "folder?id", "note.txt", strings.NewReader(""))
			},
		},
		{
			name: "create root folder", method: http.MethodPost, path: "/root/children",
			contentType: "application/json", body: `{"name":"New Folder","folder":{},"@microsoft.graph.conflictBehavior":"fail"}`,
			operation: func(d *OneDrive) (Ref, error) { return d.CreateFolder(t.Context(), "", "New Folder") },
		},
		{
			name: "create nested folder", method: http.MethodPost, path: "/items/parent/children",
			contentType: "application/json", body: `{"name":"Nested","folder":{},"@microsoft.graph.conflictBehavior":"fail"}`,
			operation: func(d *OneDrive) (Ref, error) { return d.CreateFolder(t.Context(), "parent", "Nested") },
		},
		{
			name: "rename", method: http.MethodPatch, path: "/items/abc%23id",
			contentType: "application/json", body: `{"name":"new.txt"}`,
			operation: func(d *OneDrive) (Ref, error) { return d.Rename(t.Context(), "abc#id", "new.txt") },
		},
		{
			name: "move to folder", method: http.MethodPatch, path: "/items/item",
			contentType: "application/json", body: `{"name":"moved.txt","parentReference":{"id":"folder"}}`,
			operation: func(d *OneDrive) (Ref, error) { return d.Move(t.Context(), "item", "folder", "moved.txt") },
		},
		{
			name: "move to root", method: http.MethodPatch, path: "/items/item",
			contentType: "application/json", body: `{"name":"moved.txt","parentReference":{"id":"actual-root-id"}}`, rootLookup: true,
			operation: func(d *OneDrive) (Ref, error) { return d.Move(t.Context(), "item", "", "moved.txt") },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			d := onedriveTestDriver(t, func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.Scheme != "https" || req.URL.Host != "graph.microsoft.com" || req.Header.Get("Authorization") != "Bearer test.Token-123" {
					t.Fatalf("unexpected Graph request %s (authorization header present: %t)", req.URL, req.Header.Get("Authorization") != "")
				}
				if tt.rootLookup && calls == 1 {
					if req.Method != http.MethodGet || req.URL.RequestURI() != "/v1.0/me/drive/root?$select=id" {
						t.Fatalf("unexpected root lookup: %s %s", req.Method, req.URL)
					}
					return onedriveTestResponse(http.StatusOK, `{"id":"actual-root-id"}`), nil
				}
				if req.Method != tt.method || req.URL.RequestURI() != "/v1.0/me/drive"+tt.path || req.Header.Get("Content-Type") != tt.contentType {
					t.Fatalf("unexpected request: %s %s (%s)", req.Method, req.URL, req.Header.Get("Content-Type"))
				}
				defer req.Body.Close()
				got, err := io.ReadAll(req.Body)
				if err != nil || req.ContentLength != int64(len(got)) {
					t.Fatalf("invalid request body: %v, content length %d", err, req.ContentLength)
				}
				if tt.contentType == "application/json" {
					var actual, expected any
					if json.Unmarshal(got, &actual) != nil || json.Unmarshal([]byte(tt.body), &expected) != nil || !reflect.DeepEqual(actual, expected) {
						t.Fatalf("body = %s, want %s", got, tt.body)
					}
				} else if string(got) != tt.body {
					t.Fatalf("body = %q, want %q", got, tt.body)
				}
				return onedriveTestResponse(http.StatusCreated, `{"id":"new-id"}`), nil
			})
			wantCalls := 1
			if tt.rootLookup {
				wantCalls++
			}
			if ref, err := tt.operation(d); err != nil || ref != "new-id" || calls != wantCalls {
				t.Fatalf("operation = %q, %v (%d requests)", ref, err, calls)
			}
		})
	}
}

func TestOneDriveOpen(t *testing.T) {
	for _, location := range []string{"", "https://public.dm.files.1drv.com/download?key=opaque", "https://tenant.sharepoint.com/file?key=opaque"} {
		t.Run(location, func(t *testing.T) {
			calls := 0
			d := onedriveTestDriver(t, func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != http.MethodGet || req.URL.Scheme != "https" {
					t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
				}
				if calls == 1 {
					if req.URL.String() != onedriveBaseURL+"/items/encoded%23id/content" || req.Header.Get("Authorization") != "Bearer test.Token-123" {
						t.Fatalf("unexpected Graph content request: %s", req.URL)
					}
					if location != "" {
						res := onedriveTestResponse(http.StatusFound, "")
						res.Header.Set("Location", location)
						return res, nil
					}
				} else if req.URL.String() != location || req.Header.Get("Authorization") != "" || req.Header.Get("Referer") != "" {
					t.Fatal("redirect did not use a fresh unauthenticated request")
				}
				return onedriveTestResponse(http.StatusOK, "file payload"), nil
			})
			stream, err := d.Open(t.Context(), "encoded#id")
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			data, err := io.ReadAll(stream)
			wantCalls := 1
			if location != "" {
				wantCalls++
			}
			if err != nil || string(data) != "file payload" || calls != wantCalls {
				t.Fatalf("read = %q, %v (%d requests)", data, err, calls)
			}
		})
	}
}

func TestOneDriveRejectsUntrustedRedirects(t *testing.T) {
	for _, location := range []string{
		"https://evil.example/file",
		"https://tenant.sharepoint.com.evil.example/file",
		"https://evilsharepoint.com/file",
		"https://user@tenant.sharepoint.com/file",
		"https://tenant.sharepoint.com:8443/file",
		"http://tenant.sharepoint.com/file",
		"//tenant.sharepoint.com/file",
		"/relative/file",
	} {
		t.Run(location, func(t *testing.T) {
			calls := 0
			d := onedriveTestDriver(t, func(req *http.Request) (*http.Response, error) {
				calls++
				if calls != 1 {
					t.Fatal("issued request to an untrusted redirect")
				}
				res := onedriveTestResponse(http.StatusFound, "")
				res.Header.Set("Location", location)
				return res, nil
			})
			if _, err := d.Open(t.Context(), "item"); err == nil {
				t.Fatal("accepted untrusted redirect")
			}
		})
	}
}

func TestOneDriveDoesNotFollowChainedOrMutationRedirects(t *testing.T) {
	for _, mutate := range []bool{false, true} {
		calls := 0
		d := onedriveTestDriver(t, func(req *http.Request) (*http.Response, error) {
			calls++
			res := onedriveTestResponse(http.StatusFound, "")
			switch calls {
			case 1:
				res.Header.Set("Location", "https://tenant.sharepoint.com/file?signature=secret")
			case 2:
				if req.Header.Get("Authorization") != "" {
					t.Fatal("forwarded OAuth token")
				}
				res.Header.Set("Location", "https://other.sharepoint.com/file")
			default:
				t.Fatal("followed a chained redirect")
			}
			return res, nil
		})
		if mutate {
			if _, err := d.Rename(t.Context(), "item", "name"); err == nil || calls != 1 {
				t.Fatalf("mutation did not reject redirect: %v (%d requests)", err, calls)
			}
		} else if _, err := d.Open(t.Context(), "item"); err == nil || calls != 2 {
			t.Fatalf("open did not reject chained redirect: %v (%d requests)", err, calls)
		}
	}
}

func TestOneDriveValidationAndPermanentDelete(t *testing.T) {
	for _, token := range []string{"", "token with spaces", " token", "token\r\nInjected: header", "Bearer token", "x=x"} {
		if _, err := NewOneDrive(token, nil); err == nil {
			t.Error("accepted invalid bearer token")
		}
	}
	d := onedriveTestDriver(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid or unsupported operations must not make requests")
		return nil, nil
	})
	for _, ref := range []Ref{"", "..", "folder/item", "item:/alternate"} {
		if _, err := d.Open(t.Context(), ref); !errors.Is(err, ErrInvalidRef) {
			t.Errorf("Open(%q) = %v", ref, err)
		}
	}
	if _, err := d.Upload(t.Context(), "", "a/b", strings.NewReader("")); !errors.Is(err, ErrInvalidName) {
		t.Errorf("upload name = %v", err)
	}
	if _, err := d.Upload(t.Context(), "", "file", io.LimitReader(onedriveZeroReader{}, onedriveMaxUpload+1)); !errors.Is(err, ErrUnsupported) {
		t.Errorf("oversize upload = %v", err)
	}
	if err := d.Delete(t.Context(), "item"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("delete = %v", err)
	}
}

type onedriveZeroReader struct{}

func (onedriveZeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestOneDriveDoesNotLeakGraphErrorBodies(t *testing.T) {
	d := onedriveTestDriver(t, func(*http.Request) (*http.Response, error) {
		return onedriveTestResponse(http.StatusConflict, "secret provider response"), nil
	})
	if _, err := d.CreateFolder(t.Context(), "", "name"); !errors.Is(err, ErrConflict) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("conflict = %v", err)
	}
}
