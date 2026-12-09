package cloudstorage

import (
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// minioEscape mirrors MinIO's s3EncodeName for encoding-type=url responses:
// spaces become "+", a literal "+" becomes "%2B", "/" and "*" stay raw, and
// every other non-unreserved byte is percent encoded.
func minioEscape(value string) string {
	const digits = "0123456789ABCDEF"
	var encoded strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
			c == '-' || c == '_' || c == '.' || c == '/' || c == '*':
			encoded.WriteByte(c)
		case c == ' ':
			encoded.WriteByte('+')
		default:
			encoded.WriteByte('%')
			encoded.WriteByte(digits[c>>4])
			encoded.WriteByte(digits[c&15])
		}
	}
	return encoded.String()
}

func s3EncodingResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
}

func TestS3ListDecodesMinIOEncodedKeys(t *testing.T) {
	const folder = "thư mục + con/"
	const spaceFile = "ảnh + đẹp.png"
	const plusFile = "a+b c%2F.txt"
	const nestedFile = folder + "ảnh + đẹp.png"
	const token = "opaque+/==%2B&"
	responses := []string{
		`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">` +
			`<EncodingType>url</EncodingType><IsTruncated>true</IsTruncated>` +
			`<NextContinuationToken>opaque+/==%2B&amp;</NextContinuationToken>` +
			`<Contents><Key>` + minioEscape(spaceFile) + `</Key><Size>7</Size></Contents>` +
			`<Contents><Key>` + minioEscape(plusFile) + `</Key><Size>9</Size></Contents>` +
			`<CommonPrefixes><Prefix>` + minioEscape(folder) + `</Prefix></CommonPrefixes>` +
			`</ListBucketResult>`,
		`<ListBucketResult><EncodingType>url</EncodingType><IsTruncated>false</IsTruncated>` +
			`<Contents><Key>` + minioEscape(nestedFile) + `</Key><Size>5</Size></Contents>` +
			`<CommonPrefixes><Prefix>` + minioEscape(folder+"nested + folder/") + `</Prefix></CommonPrefixes></ListBucketResult>`,
	}
	calls := 0
	client := newS3RemoteTestClient(t, func(req *http.Request) (*http.Response, error) {
		if calls >= len(responses) {
			t.Fatalf("unexpected List request: %v", req.URL)
		}
		query := req.URL.Query()
		if query.Get("encoding-type") != "url" {
			t.Fatalf("encoding-type = %q", query.Get("encoding-type"))
		}
		if calls == 0 {
			if query.Get("prefix") != "" || query.Get("continuation-token") != "" {
				t.Fatalf("unexpected root List request: %v", req.URL)
			}
		} else if query.Get("prefix") != folder || query.Get("continuation-token") != token {
			t.Fatalf("unexpected nested List request: %v", req.URL)
		}
		body := responses[calls]
		calls++
		return s3EncodingResponse(body), nil
	})

	first, err := client.List(t.Context(), "", "")
	want := []S3Entry{
		{Ref: spaceFile, Name: "ảnh + đẹp.png", Size: 7},
		{Ref: plusFile, Name: "a+b c%2F.txt", Size: 9},
		{Ref: folder, Name: "thư mục + con", Folder: true},
	}
	if err != nil || first.Next != token || !reflect.DeepEqual(first.Items, want) {
		t.Fatalf("List() = %+v, %v; want %+v with opaque token %q", first, err, want, token)
	}

	second, err := client.List(t.Context(), folder, first.Next)
	want = []S3Entry{
		{Ref: nestedFile, Name: "ảnh + đẹp.png", Size: 5},
		{Ref: folder + "nested + folder/", Name: "nested + folder", Folder: true},
	}
	if err != nil || second.Next != "" || !reflect.DeepEqual(second.Items, want) {
		t.Fatalf("nested List() = %+v, %v; want %+v", second, err, want)
	}
	if calls != len(responses) {
		t.Fatalf("got %d List requests, want %d", calls, len(responses))
	}
}

func TestS3ListDoesNotDecodeUnencodedKeys(t *testing.T) {
	client := newS3RemoteTestClient(t, func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("encoding-type") != "url" {
			t.Fatalf("the client still requests encoded listings: %v", req.URL)
		}
		return s3EncodingResponse(`<ListBucketResult><IsTruncated>false</IsTruncated>` +
			`<Contents><Key>a+b c%2F.txt</Key><Size>1</Size></Contents></ListBucketResult>`), nil
	})
	page, err := client.List(t.Context(), "", "")
	want := []S3Entry{{Ref: "a+b c%2F.txt", Name: "a+b c%2F.txt", Size: 1}}
	if err != nil || !reflect.DeepEqual(page.Items, want) {
		t.Fatalf("List() = %+v, %v; want undecoded %+v", page.Items, err, want)
	}
}

func TestS3TreeDecodesMinIOEncodedKeys(t *testing.T) {
	const source = "thư mục +/"
	const destination = "đích +/"
	keys := []string{source + "tệp 1.txt", source + "a+b c.txt", source + "giữ%2Fnguyên.txt"}
	etags := []string{"etag-a", "etag-b", "etag-c"}
	destinations := make([]string, len(keys))
	etagByKey := map[string]string{}
	etagByDestination := map[string]string{}
	sourceByPath := map[string]string{}
	destinationByPath := map[string]string{}
	for i, key := range keys {
		destinations[i] = destination + strings.TrimPrefix(key, source)
		etagByKey[key] = etags[i]
		etagByDestination[destinations[i]] = etags[i]
		sourceByPath["/test-bucket/"+s3URIEncode(key, true)] = key
		destinationByPath["/test-bucket/"+s3URIEncode(destinations[i], true)] = destinations[i]
	}
	listing := func(contents []string) string {
		var body strings.Builder
		body.WriteString(`<ListBucketResult><EncodingType>url</EncodingType><IsTruncated>false</IsTruncated>`)
		for _, key := range contents {
			body.WriteString(`<Contents><Key>` + minioEscape(key) + `</Key><Size>1</Size><ETag>` + etagByKey[key] + `</ETag></Contents>`)
		}
		body.WriteString(`</ListBucketResult>`)
		return body.String()
	}

	sourceLists := 0
	var copied, removed []string
	client := newS3RemoteTestClient(t, func(req *http.Request) (*http.Response, error) {
		query := req.URL.Query()
		if req.Method == http.MethodGet && query.Get("list-type") == "2" {
			switch query.Get("prefix") {
			case source:
				sourceLists++
				if sourceLists <= 2 {
					return s3EncodingResponse(listing(keys)), nil
				}
				if query.Get("max-keys") != "1" {
					t.Fatalf("final source check was not bounded: %v", req.URL)
				}
				return s3EncodingResponse(listing(nil)), nil
			case destination:
				if query.Get("max-keys") != "1" {
					t.Fatalf("destination check was not bounded: %v", req.URL)
				}
				return s3EncodingResponse(listing(nil)), nil
			default:
				t.Fatalf("unexpected list prefix: %q", query.Get("prefix"))
			}
		}
		path := req.URL.EscapedPath()
		switch req.Method {
		case http.MethodGet:
			key, ok := sourceByPath[path]
			if !ok {
				t.Fatalf("unexpected source read: %s", path)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Etag": {etagByKey[key]}}, Body: io.NopCloser(strings.NewReader("x"))}, nil
		case http.MethodPut:
			key, ok := destinationByPath[path]
			if !ok || req.Header.Get("If-None-Match") != "*" {
				t.Fatalf("unexpected destination write: %s", path)
			}
			copied = append(copied, key)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Etag": {etagByDestination[key]}}, Body: http.NoBody}, nil
		case http.MethodHead:
			key, ok := destinationByPath[path]
			if !ok {
				t.Fatalf("unexpected destination head: %s", path)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Length": {"1"}, "Etag": {etagByDestination[key]}}, Body: http.NoBody}, nil
		case http.MethodDelete:
			key, ok := sourceByPath[path]
			if !ok {
				t.Fatalf("unexpected source delete: %s", path)
			}
			removed = append(removed, key)
			return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
		default:
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
		}
		return nil, nil
	})

	if err := client.TransferTree(t.Context(), source, destination, nil); err != nil {
		t.Fatalf("TransferTree(): %v", err)
	}
	if !reflect.DeepEqual(copied, destinations) || !reflect.DeepEqual(removed, keys) || sourceLists != 3 {
		t.Fatalf("copied = %q, removed = %q, source lists = %d", copied, removed, sourceLists)
	}
}

func TestS3TreeVersionedDeleteDecodesMinIOEncodedKeys(t *testing.T) {
	const prefix = "thư mục +/"
	key := prefix + "tệp a+b.txt"
	markerKey := prefix + "a b.txt"
	outsideKey := "thư mục +x/ngoài.txt"
	for _, outside := range []bool{false, true} {
		listCalls := 0
		type deleted struct{ path, version string }
		var removed []deleted
		client := newS3RemoteTestClient(t, func(req *http.Request) (*http.Response, error) {
			query := req.URL.Query()
			switch {
			case query.Has("versioning"):
				return s3EncodingResponse(`<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`), nil
			case query.Has("versions"):
				if query.Get("prefix") != prefix {
					t.Fatalf("unexpected versions prefix: %q", query.Get("prefix"))
				}
				listCalls++
				if listCalls > 1 {
					return s3EncodingResponse(`<ListVersionsResult><IsTruncated>false</IsTruncated></ListVersionsResult>`), nil
				}
				body := `<ListVersionsResult><IsTruncated>false</IsTruncated><EncodingType>url</EncodingType>` +
					`<Version><Key>` + minioEscape(key) + `</Key><VersionId>v+/=%2B</VersionId></Version>` +
					`<DeleteMarker><Key>` + minioEscape(markerKey) + `</Key><VersionId>null</VersionId></DeleteMarker>`
				if outside {
					body += `<Version><Key>` + minioEscape(outsideKey) + `</Key><VersionId>outside</VersionId></Version>`
				}
				return s3EncodingResponse(body + `</ListVersionsResult>`), nil
			case req.Method == http.MethodDelete:
				removed = append(removed, deleted{req.URL.EscapedPath(), query.Get("versionId")})
				return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
			default:
				t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
			}
			return nil, nil
		})

		err := client.DeleteTreePermanently(t.Context(), prefix, nil)
		if outside {
			if err == nil || len(removed) != 0 {
				t.Fatalf("outside version was accepted: %v %v", err, removed)
			}
			continue
		}
		want := []deleted{
			{"/test-bucket/" + s3URIEncode(key, true), "v+/=%2B"},
			{"/test-bucket/" + s3URIEncode(markerKey, true), "null"},
		}
		if err != nil || listCalls != 2 || !reflect.DeepEqual(removed, want) {
			t.Fatalf("DeleteTreePermanently() = %v, lists %d, removed %v; want %v", err, listCalls, removed, want)
		}
	}
}

func TestS3PermanentDeleteDecodesMinIOKeysAndKeepsOpaqueMarkers(t *testing.T) {
	const key = "tệp + a b.txt"
	const firstVersion = "v+/=%2B"
	const nextMarker = "m+/=%2B"
	calls := 0
	client := newS3RemoteTestClient(t, func(req *http.Request) (*http.Response, error) {
		query := req.URL.Query()
		calls++
		switch calls {
		case 1:
			if !query.Has("versioning") {
				t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
			}
			return s3EncodingResponse(`<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`), nil
		case 2:
			if !query.Has("versions") || query.Get("prefix") != key || query.Get("key-marker") != "" {
				t.Fatalf("unexpected first versions request: %v", req.URL)
			}
			return s3EncodingResponse(`<ListVersionsResult><IsTruncated>true</IsTruncated><EncodingType>url</EncodingType>` +
				`<NextKeyMarker>` + minioEscape(key) + `</NextKeyMarker><NextVersionIdMarker>m+/=%2B</NextVersionIdMarker>` +
				`<Version><Key>` + minioEscape(key) + `</Key><VersionId>v+/=%2B</VersionId></Version>` +
				`<Version><Key>` + minioEscape(key+".bak") + `</Key><VersionId>not-mine</VersionId></Version>` +
				`</ListVersionsResult>`), nil
		case 3:
			if !query.Has("versions") || query.Get("prefix") != key || query.Get("key-marker") != key || query.Get("version-id-marker") != nextMarker {
				t.Fatalf("encoded key marker was not decoded exactly once or opaque marker was altered: %v", req.URL)
			}
			return s3EncodingResponse(`<ListVersionsResult><IsTruncated>false</IsTruncated><EncodingType>url</EncodingType>` +
				`<DeleteMarker><Key>` + minioEscape(key) + `</Key><VersionId>null</VersionId><IsLatest>true</IsLatest></DeleteMarker>` +
				`</ListVersionsResult>`), nil
		case 4:
			if req.Method != http.MethodDelete || req.URL.EscapedPath() != "/test-bucket/"+s3URIEncode(key, true) || query.Get("versionId") != firstVersion {
				t.Fatalf("unexpected first delete: %s %v", req.Method, req.URL)
			}
			return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
		case 5:
			if req.Method != http.MethodDelete || query.Get("versionId") != "null" {
				t.Fatalf("unexpected latest delete: %s %v", req.Method, req.URL)
			}
			return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
		case 6:
			if !query.Has("versions") || query.Get("prefix") != key {
				t.Fatalf("unexpected final versions request: %v", req.URL)
			}
			return s3EncodingResponse(`<ListVersionsResult><IsTruncated>false</IsTruncated></ListVersionsResult>`), nil
		default:
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
		}
		return nil, nil
	})

	if err := client.DeletePermanently(t.Context(), key); err != nil || calls != 6 {
		t.Fatalf("DeletePermanently() = %v after %d requests; want 6", err, calls)
	}
}
