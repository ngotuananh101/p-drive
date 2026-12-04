package cloudstorage

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestS3PermanentDeleteFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name, versioning, listing string
		code                      int
	}{
		{"unknown versioning", "<VersioningConfiguration><Status>Other</Status></VersioningConfiguration>", "", 200},
		{"versioning permission denied", "", "", 403},
		{"incomplete listing", "<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>", "<ListVersionsResult><IsTruncated>true</IsTruncated><Version><Key>file</Key><VersionId>v1</VersionId></Version></ListVersionsResult>", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newS3RemoteTestClient(t, func(r *http.Request) (*http.Response, error) {
				if r.Method != "GET" {
					t.Fatalf("unexpected write %s", r.Method)
				}
				code, body := tc.code, tc.versioning
				if r.URL.Query().Has("versions") {
					code, body = 200, tc.listing
				}
				return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			if err := client.DeletePermanently(t.Context(), "file"); !errors.Is(err, ErrS3Versions) {
				t.Fatal(err)
			}
		})
	}
}

func TestS3PermanentDeleteUnversionedVerifiesAbsence(t *testing.T) {
	for _, status := range []int{404, 200, 403} {
		count := 0
		client := newS3RemoteTestClient(t, func(r *http.Request) (*http.Response, error) {
			count++
			code, body := status, ""
			switch count {
			case 1:
				if r.Method != "GET" || !r.URL.Query().Has("versioning") {
					t.Fatal(r.Method, r.URL)
				}
				code, body = 200, "<VersioningConfiguration/>"
			case 2:
				if r.Method != "DELETE" || r.URL.Path != "/test-bucket/file" || r.URL.RawQuery != "" {
					t.Fatal(r.Method, r.URL)
				}
				code = 204
			case 3:
				if r.Method != "HEAD" || r.URL.Path != "/test-bucket/file" {
					t.Fatal(r.Method, r.URL)
				}
			default:
				t.Fatal("unexpected request")
			}
			return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		err := client.DeletePermanently(t.Context(), "file")
		if count != 3 || (status == 404 && err != nil) || (status != 404 && !errors.Is(err, ErrS3Partial)) {
			t.Fatalf("status %d: %d calls, %v", status, count, err)
		}
	}
}

func TestS3PermanentDeleteExactVersionsAcrossPages(t *testing.T) {
	steps := []struct {
		method, query, body string
		status              int
	}{
		{"GET", "versioning=", "<VersioningConfiguration><Status>Suspended</Status></VersioningConfiguration>", 200},
		{"GET", "encoding-type=url&max-keys=1000&prefix=a%2Bb&versions=", "<ListVersionsResult><IsTruncated>true</IsTruncated><EncodingType>url</EncodingType><NextKeyMarker>a%2Bb</NextKeyMarker><NextVersionIdMarker>v1</NextVersionIdMarker><Version><Key>a%2Bb</Key><VersionId>v1</VersionId></Version><Version><Key>a%2Bb.bak</Key><VersionId>not-mine</VersionId></Version></ListVersionsResult>", 200},
		{"GET", "encoding-type=url&key-marker=a%2Bb&max-keys=1000&prefix=a%2Bb&version-id-marker=v1&versions=", "<ListVersionsResult><IsTruncated>false</IsTruncated><EncodingType>url</EncodingType><DeleteMarker><Key>a%2Bb</Key><VersionId>null</VersionId><IsLatest>true</IsLatest></DeleteMarker></ListVersionsResult>", 200},
		{"DELETE", "versionId=v1", "", 204}, {"DELETE", "versionId=null", "", 204},
		{"GET", "encoding-type=url&max-keys=1000&prefix=a%2Bb&versions=", "<ListVersionsResult><IsTruncated>false</IsTruncated></ListVersionsResult>", 200},
	}
	calls := 0
	client := newS3RemoteTestClient(t, func(r *http.Request) (*http.Response, error) {
		if calls >= len(steps) {
			t.Fatalf("unexpected request %s", r.Method)
		}
		s := steps[calls]
		calls++
		if r.Method != s.method || r.URL.RawQuery != s.query || (r.Method == "DELETE" && r.URL.Path != "/test-bucket/a+b") {
			t.Fatalf("step %d: %s %s", calls, r.Method, r.URL)
		}
		return &http.Response{StatusCode: s.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(s.body))}, nil
	})
	if err := client.DeletePermanently(t.Context(), "a+b"); err != nil || calls != len(steps) {
		t.Fatalf("calls %d, error %v", calls, err)
	}
}

func TestS3MoveChecksDestinationBeforeRemovingSource(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		calls := 0
		client := newS3RemoteTestClient(t, func(r *http.Request) (*http.Response, error) {
			calls++
			hdr := make(http.Header)
			code, body := 200, ""
			switch calls {
			case 1:
				if r.Method != "GET" || r.URL.Path != "/test-bucket/old" {
					t.Fatal(r.Method, r.URL)
				}
				body = "abc"
				hdr.Set("ETag", `"old"`)
			case 2:
				if r.Method != "PUT" || r.URL.Path != "/test-bucket/folder/old" || r.Header.Get("If-None-Match") != "*" {
					t.Fatal(r.Method, r.URL)
				}
				hdr.Set("ETag", `"new"`)
			case 3:
				if r.Method != "HEAD" || r.URL.Path != "/test-bucket/folder/old" {
					t.Fatal(r.Method, r.URL)
				}
				hdr.Set("Content-Length", "3")
				if confirmed {
					hdr.Set("ETag", `"new"`)
				}
			case 4:
				if !confirmed || r.Method != "DELETE" || r.URL.Path != "/test-bucket/old" || r.Header.Get("If-Match") != `"old"` {
					t.Fatal("unsafe removal", r.Method, r.URL)
				}
				code = 204
			default:
				t.Fatal("unexpected request")
			}
			return &http.Response{StatusCode: code, Header: hdr, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		ref, err := client.Move(t.Context(), "old", "folder/", "old")
		if confirmed && (calls != 4 || err != nil || ref != "folder/old") {
			t.Fatalf("success: %d %s %v", calls, ref, err)
		}
		if !confirmed && (calls != 3 || !errors.Is(err, ErrS3Partial)) {
			t.Fatalf("failure: %d %v", calls, err)
		}
	}
}

func TestS3RenameDoesNotDeleteWhenDestinationExists(t *testing.T) {
	var calls int
	client := newS3RemoteTestClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		hdr := make(http.Header)
		code, body := 200, "abc"
		if calls == 1 {
			if r.Method != "GET" {
				t.Fatal(r.Method)
			}
			hdr.Set("ETag", `"source"`)
		} else if calls == 2 {
			if r.Method != "PUT" || r.URL.Path != "/test-bucket/dir/new" || r.Header.Get("If-None-Match") != "*" {
				t.Fatal("destination write must be conditional")
			}
			code = 412
		} else {
			t.Fatal("source must not be deleted")
		}
		return &http.Response{StatusCode: code, Header: hdr, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	if _, err := client.Rename(t.Context(), "dir/old", "new"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}
