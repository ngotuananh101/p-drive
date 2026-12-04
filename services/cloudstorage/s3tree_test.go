package cloudstorage

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestS3TreePartialCopyNeverDeletesSource(t *testing.T) {
	c := newS3RemoteTestClient(t, func(r *http.Request) (*http.Response, error) {
		code, body := 200, ""
		h := make(http.Header)
		switch r.Method {
		case "GET":
			if p := r.URL.Query().Get("prefix"); p != "" {
				body = `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`
				if p == "a/" {
					body = `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>a/x</Key><Size>1</Size><ETag>old</ETag></Contents><Contents><Key>a/y</Key><Size>1</Size><ETag>old</ETag></Contents></ListBucketResult>`
				}
			} else {
				body = "a"
				h.Set("ETag", "old")
			}
		case "PUT":
			if r.Header.Get("If-None-Match") != "*" {
				t.Fatal("not a conditional copy")
			}
			h.Set("ETag", "new")
			if strings.HasSuffix(r.URL.Path, "/y") {
				code = 412
			}
		case "HEAD":
			h.Set("Content-Length", "1")
			h.Set("ETag", "new")
		default:
			t.Fatal("unexpected request, no DELETE allowed", r.Method, r.URL)
		}
		return &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	err := c.TransferTree(t.Context(), "a/", "b/", nil)
	if !errors.Is(err, ErrS3Partial) || !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}

func TestS3TreeMoveDestination(t *testing.T) {
	tests := []struct {
		name    string
		source  Ref
		parent  Ref
		folder  string
		want    Ref
		wantErr error
	}{
		{name: "root", source: "old/", parent: "", folder: "new", want: "new/"},
		{name: "nested", source: "parent/old/", parent: "parent/", folder: "new", want: "parent/new/"},
		{name: "same name", source: "old/", parent: "", folder: "old", wantErr: ErrInvalidTarget},
		{name: "nested same name", source: "parent/old/", parent: "parent/", folder: "old", wantErr: ErrInvalidTarget},
		{name: "slash", source: "old/", parent: "", folder: "a/b", wantErr: ErrInvalidRef},
		{name: "blank", source: "old/", parent: "", folder: " ", wantErr: ErrInvalidRef},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := MoveTreeDestination(tt.source, tt.parent, tt.folder)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("destination = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestS3TreeOccupiedDestinationNeverDeletesSource(t *testing.T) {
	c := newS3RemoteTestClient(t, func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			t.Fatal("unexpected write, no PUT or DELETE allowed", r.Method, r.URL)
		}
		body := ""
		switch r.URL.Query().Get("prefix") {
		case "a/":
			body = `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>a/x</Key><Size>1</Size><ETag>old</ETag></Contents></ListBucketResult>`
		case "b/":
			if r.URL.Query().Get("max-keys") != "1" {
				t.Fatal("destination occupancy was not checked with a bounded listing")
			}
			body = `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>b/y</Key><Size>1</Size><ETag>old</ETag></Contents></ListBucketResult>`
		default:
			t.Fatal("unexpected listing", r.URL)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	if err := c.TransferTree(t.Context(), "a/", "b/", nil); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}

func TestS3TreeVersionedDeleteUsesExactPrefix(t *testing.T) {
	for _, outside := range []bool{false, true} {
		listCalls := 0
		var removed []string
		client := newS3RemoteTestClient(t, func(r *http.Request) (*http.Response, error) {
			body := ""
			code := 200
			switch {
			case r.URL.Query().Has("versioning"):
				body = "<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>"
			case r.URL.Query().Has("versions"):
				if r.URL.Query().Get("prefix") != "a/" {
					t.Fatal(r.URL)
				}
				listCalls++
				body = "<ListVersionsResult><IsTruncated>false</IsTruncated>"
				if listCalls == 1 {
					body += "<Version><Key>a/x</Key><VersionId>null</VersionId></Version><DeleteMarker><Key>a/y</Key><VersionId>null</VersionId></DeleteMarker>"
					if outside {
						body += "<Version><Key>a-old/x</Key><VersionId>other</VersionId></Version>"
					}
				}
				body += "</ListVersionsResult>"
			case r.Method == "DELETE":
				removed = append(removed, r.URL.Path+":"+r.URL.Query().Get("versionId"))
				code = 204
			default:
				t.Fatal(r.Method, r.URL)
			}
			return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		err := client.DeleteTreePermanently(t.Context(), "a/", nil)
		if outside {
			if err == nil || len(removed) > 0 {
				t.Fatalf("outside listing: %v %v", err, removed)
			}
		} else if err != nil || listCalls != 2 || strings.Join(removed, ",") != "/test-bucket/a/x:null,/test-bucket/a/y:null" {
			t.Fatalf("validated listing: %v %v", err, removed)
		}
	}
}

func TestS3TreeRejectsPrefixEscape(t *testing.T) {
	c := newS3RemoteTestClient(t, func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.Query().Get("prefix") != "a/" {
			t.Fatal("unexpected request", r.Method, r.URL)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>ab/file</Key><Size>1</Size><ETag>old</ETag></Contents></ListBucketResult>`))}, nil
	})
	if err := c.TransferTree(t.Context(), "a/", "b/", nil); err == nil {
		t.Fatal("accepted another prefix")
	}
}
