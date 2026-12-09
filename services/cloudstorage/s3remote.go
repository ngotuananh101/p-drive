package cloudstorage

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	s3RemoteMaxUpload  = 16 << 20
	s3RemoteMaxListing = 4 << 20
	s3RemoteMaxKey     = 1024
	s3RemotePageSize   = 100
	s3ListNamespace    = "http://s3.amazonaws.com/doc/2006-03-01/"
)

var _ Driver = (*S3Client)(nil)

type S3Page struct {
	Items []S3Entry
	Next  string
}

type S3Entry struct {
	Ref      Ref
	Name     string
	Folder   bool
	Size     int64
	Modified *time.Time
}

func (c *S3Client) Open(ctx context.Context, ref Ref) (io.ReadCloser, error) {
	key := string(ref)
	if !s3RemoteValidKey(key) {
		return nil, ErrInvalidRef
	}
	if strings.HasSuffix(key, "/") {
		return nil, ErrUnsupported
	}
	res, err := c.request(ctx, http.MethodGet, key, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, s3RemoteStatusError("open", res.StatusCode)
	}
	return res.Body, nil
}

func (c *S3Client) Upload(ctx context.Context, parent Ref, name string, content io.Reader) (Ref, error) {
	key, err := s3RemoteDestination(parent, name, false)
	if err != nil {
		return "", err
	}
	if content == nil {
		return "", ErrInvalidTarget
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(content, s3RemoteMaxUpload+1))
	if err != nil {
		return "", fmt.Errorf("read S3 upload: %w", err)
	}
	if len(data) > s3RemoteMaxUpload {
		return "", fmt.Errorf("S3 upload exceeds 16 MiB: %w", ErrUnsupported)
	}
	return c.s3PutNew(ctx, key, data)
}

func (c *S3Client) CreateFolder(ctx context.Context, parent Ref, name string) (Ref, error) {
	key, err := s3RemoteDestination(parent, name, true)
	if err != nil {
		return "", err
	}
	return c.s3PutNew(ctx, key, nil)
}

// List returns one provider page. Next can be nonempty even when all items were filtered out.
func (c *S3Client) List(ctx context.Context, parent Ref, after string) (S3Page, error) {
	if !s3RemoteValidParent(parent) {
		return S3Page{}, ErrInvalidRef
	}
	query := url.Values{
		"list-type":     {"2"},
		"max-keys":      {strconv.Itoa(s3RemotePageSize)},
		"delimiter":     {"/"},
		"encoding-type": {"url"},
	}
	if parent != "" {
		query.Set("prefix", string(parent))
	}
	if after != "" {
		query.Set("continuation-token", after)
	}
	res, err := c.request(ctx, http.MethodGet, "", query, nil, nil)
	if err != nil {
		return S3Page{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return S3Page{}, s3RemoteStatusError("list", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, s3RemoteMaxListing+1))
	if err != nil {
		return S3Page{}, fmt.Errorf("read S3 listing: %w", err)
	}
	var list s3ListResult
	if len(data) > s3RemoteMaxListing || xml.Unmarshal(data, &list) != nil ||
		(list.XMLName.Space != "" && list.XMLName.Space != s3ListNamespace) ||
		(list.Encoding != "" && list.Encoding != "url") ||
		len(list.Contents)+len(list.Prefixes) > s3RemotePageSize {
		return S3Page{}, fmt.Errorf("invalid S3 listing response")
	}
	page := S3Page{Items: make([]S3Entry, 0, len(list.Contents)+len(list.Prefixes))}
	if list.Truncated {
		if list.Next == "" || list.Next == after {
			return S3Page{}, fmt.Errorf("invalid S3 listing continuation")
		}
		page.Next = list.Next
	}

	seen := make(map[Ref]bool, cap(page.Items))
	add := func(rawKey string, prefix bool, size int64, lastModified string) {
		entry, ok := s3ListEntry(parent, rawKey, list.Encoding == "url", prefix)
		if !ok || seen[entry.Ref] || (!entry.Folder && size < 0) {
			return
		}
		if !entry.Folder {
			entry.Size = size
			if timestamp, err := time.Parse(time.RFC3339Nano, lastModified); err == nil {
				modified := timestamp.UTC()
				entry.Modified = &modified
			}
		}
		seen[entry.Ref] = true
		page.Items = append(page.Items, entry)
	}
	for _, object := range list.Contents {
		add(object.Key, false, object.Size, object.Modified)
	}
	for _, prefix := range list.Prefixes {
		add(prefix.Key, true, 0, "")
	}
	return page, nil
}

type s3ListResult struct {
	XMLName   xml.Name `xml:"ListBucketResult"`
	Encoding  string   `xml:"EncodingType"`
	Truncated bool     `xml:"IsTruncated"`
	Next      string   `xml:"NextContinuationToken"`
	Contents  []struct {
		Key      string `xml:"Key"`
		Size     int64  `xml:"Size"`
		Modified string `xml:"LastModified"`
	} `xml:"Contents"`
	Prefixes []struct {
		Key string `xml:"Prefix"`
	} `xml:"CommonPrefixes"`
}

// s3DecodeListingValue reverses encoding-type=url for keys and prefixes. S3
// providers encode those fields as form values, where "+" is a space and a
// literal "+" is "%2B". Opaque tokens never pass through this decoding.
func s3DecodeListingValue(encoded bool, value string) (string, error) {
	if !encoded {
		return value, nil
	}
	return url.QueryUnescape(value)
}

func s3ListEntry(parent Ref, raw string, encoded, prefix bool) (S3Entry, bool) {
	key, err := s3DecodeListingValue(encoded, raw)
	if err != nil {
		return S3Entry{}, false
	}
	if !s3RemoteValidKey(key) {
		return S3Entry{}, false
	}
	child, ok := strings.CutPrefix(key, string(parent))
	folder := strings.HasSuffix(key, "/")
	name := strings.TrimSuffix(child, "/")
	if !ok || name == "" || strings.Contains(name, "/") || (prefix && !folder) {
		return S3Entry{}, false
	}
	return S3Entry{Ref: Ref(key), Name: name, Folder: folder}, true
}

func (c *S3Client) s3PutNew(ctx context.Context, key string, data []byte) (Ref, error) {
	headers := make(http.Header)
	headers.Set("Content-Type", "application/octet-stream")
	headers.Set("If-None-Match", "*")
	res, err := c.request(ctx, http.MethodPut, key, nil, headers, data)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusConflict, http.StatusPreconditionFailed:
		return "", ErrConflict
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
		return Ref(key), nil
	default:
		return "", s3RemoteStatusError("put", res.StatusCode)
	}
}

func s3RemoteStatusError(operation string, status int) error {
	if status == http.StatusNotFound {
		return fmt.Errorf("S3 %s: %w", operation, fs.ErrNotExist)
	}
	return fmt.Errorf("S3 %s: HTTP %d", operation, status)
}

func s3RemoteDestination(parent Ref, name string, folder bool) (string, error) {
	if !s3RemoteValidParent(parent) || validateName(name) != nil {
		return "", ErrInvalidRef
	}
	key := string(parent) + name
	if folder {
		key += "/"
	}
	if len(key) > s3RemoteMaxKey {
		return "", ErrInvalidRef
	}
	return key, nil
}

func s3RemoteValidParent(parent Ref) bool {
	return parent == "" || (strings.HasSuffix(string(parent), "/") && s3RemoteValidKey(string(parent)))
}

func s3RemoteValidKey(key string) bool {
	if len(key) == 0 || len(key) > s3RemoteMaxKey {
		return false
	}
	for segment := range strings.SplitSeq(strings.TrimSuffix(key, "/"), "/") {
		if validateName(segment) != nil {
			return false
		}
	}
	return true
}
