package cloudstorage

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

var ErrS3Partial = errors.New("S3 mutation may have only partially completed")
var ErrS3Versions = errors.New("cannot verify S3 object versions")
var ErrS3Protected = errors.New("S3 refused to delete an object or version")
var ErrS3CopySize = errors.New("file exceeds safe single-request copy limit")

const s3TrashPrefix = ".pdrive-trash/"
const s3MaxVersions = 10000

func validS3File(key string) bool { return !strings.HasSuffix(key, "/") && s3RemoteValidKey(key) }
func validS3Trash(key string) bool {
	id, ok := strings.CutPrefix(key, s3TrashPrefix)
	return ok && len(id) == 32 && strings.Trim(id, "0123456789abcdef") == ""
}

func (c *S3Client) Rename(ctx context.Context, ref Ref, name string) (Ref, error) {
	i := strings.LastIndexByte(string(ref), '/')
	return c.Move(ctx, ref, ref[:i+1], name)
}
func (c *S3Client) Move(ctx context.Context, ref, parent Ref, name string) (Ref, error) {
	if !validS3File(string(ref)) {
		return "", ErrUnsupported
	}
	key, err := s3RemoteDestination(parent, name, false)
	if err != nil {
		return "", err
	}
	if key == string(ref) {
		return ref, nil
	}
	return Ref(key), c.transferS3(ctx, string(ref), key)
}
func (c *S3Client) TrashFile(ctx context.Context, ref, trash Ref) error {
	if !validS3File(string(ref)) || !validS3Trash(string(trash)) {
		return ErrInvalidRef
	}
	return c.transferS3(ctx, string(ref), string(trash))
}
func (c *S3Client) RestoreFile(ctx context.Context, trash, parent Ref, name string) (Ref, error) {
	if !validS3Trash(string(trash)) {
		return "", ErrInvalidRef
	}
	key, err := s3RemoteDestination(parent, name, false)
	if err != nil {
		return "", err
	}
	return Ref(key), c.transferS3(ctx, string(trash), key)
}

// CopyObject does not portably implement the destination no-overwrite condition.
// Use a bounded read and conditional PutObject; do not switch to an unsafe copy for large files.
func (c *S3Client) transferS3(ctx context.Context, source, dest string) error {
	etag, err := c.copyS3(ctx, source, dest, "")
	if err != nil {
		return err
	}
	if err = c.deleteS3(ctx, source, "", etag); err != nil {
		return errors.Join(ErrS3Partial, err)
	}
	return nil
}

func (c *S3Client) copyS3(ctx context.Context, source, dest, expected string) (string, error) {
	res, err := c.request(ctx, http.MethodGet, source, nil, nil, nil)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", s3RemoteStatusError("read source", res.StatusCode)
	}
	etag := res.Header.Get("ETag")
	if expected != "" && expected != etag {
		return "", ErrConflict
	}
	if etag == "" {
		return "", fmt.Errorf("S3 source is missing its ETag")
	}
	if res.ContentLength > s3RemoteMaxUpload {
		return "", ErrS3CopySize
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, s3RemoteMaxUpload+1))
	if err != nil {
		return "", err
	}
	if len(data) > s3RemoteMaxUpload {
		return "", ErrS3CopySize
	}
	headers := http.Header{"If-None-Match": {"*"}}
	for k, v := range res.Header {
		switch strings.ToLower(k) {
		case "content-type", "content-disposition", "content-encoding", "content-language", "cache-control", "expires":
			headers[k] = v
		default:
			if strings.HasPrefix(strings.ToLower(k), "x-amz-meta-") {
				headers[k] = v
			}
		}
	}
	put, err := c.request(ctx, http.MethodPut, dest, nil, headers, data)
	if err != nil {
		return "", ErrS3Partial
	}
	put.Body.Close()
	switch put.StatusCode {
	case http.StatusPreconditionFailed, http.StatusConflict:
		return "", ErrConflict
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
	default:
		return "", s3RemoteStatusError("write destination", put.StatusCode)
	}
	head, err := c.request(ctx, http.MethodHead, dest, nil, nil, nil)
	if err != nil {
		return "", ErrS3Partial
	}
	head.Body.Close()
	size, err := strconv.ParseInt(head.Header.Get("Content-Length"), 10, 64)
	if head.StatusCode != http.StatusOK || err != nil || size != int64(len(data)) || put.Header.Get("ETag") == "" || put.Header.Get("ETag") != head.Header.Get("ETag") {
		return "", ErrS3Partial
	}
	return etag, nil
}

func (c *S3Client) Delete(context.Context, Ref) error { return ErrUnsupported }

func (c *S3Client) deleteS3(ctx context.Context, key, version, etag string) error {
	q := url.Values{}
	if version != "" {
		q.Set("versionId", version)
	}
	h := http.Header{}
	if etag != "" {
		h.Set("If-Match", etag)
	}
	res, err := c.request(ctx, http.MethodDelete, key, q, h, nil)
	if err != nil {
		return err
	}
	res.Body.Close()
	switch res.StatusCode {
	case http.StatusNoContent:
		return nil
	case http.StatusForbidden, http.StatusUnauthorized:
		return ErrS3Protected
	case http.StatusConflict, http.StatusPreconditionFailed:
		return ErrConflict
	default:
		return s3RemoteStatusError("delete", res.StatusCode)
	}
}

func (c *S3Client) DeletePermanently(ctx context.Context, ref Ref) error {
	key := string(ref)
	if !validS3File(key) && !validS3Trash(key) {
		return ErrUnsupported
	}
	versioned, err := c.s3Versioned(ctx)
	if err != nil {
		return err
	}
	if !versioned {
		if err := c.deleteS3(ctx, key, "", ""); err != nil {
			if errors.Is(err, ErrS3Protected) || errors.Is(err, ErrConflict) {
				return err
			}
			return errors.Join(ErrS3Partial, err)
		}
		head, err := c.request(ctx, http.MethodHead, key, nil, nil, nil)
		if err != nil {
			return ErrS3Partial
		}
		head.Body.Close()
		if head.StatusCode != http.StatusNotFound {
			return ErrS3Partial
		}
		return nil
	}
	versions, err := c.listS3Versions(ctx, key)
	if err != nil {
		return ErrS3Versions
	}
	for i, v := range versions {
		if err := c.deleteS3(ctx, key, v.ID, ""); err != nil {
			if i > 0 || !(errors.Is(err, ErrS3Protected) || errors.Is(err, ErrConflict)) {
				return errors.Join(ErrS3Partial, err)
			}
			return err
		}
	}
	remaining, err := c.listS3Versions(ctx, key)
	if err != nil || len(remaining) != 0 {
		return ErrS3Partial
	}
	return nil
}

func (c *S3Client) s3Versioned(ctx context.Context) (bool, error) {
	var cfg struct {
		XMLName xml.Name `xml:"VersioningConfiguration"`
		Status  string
	}
	if err := c.readS3MutationXML(ctx, url.Values{"versioning": {""}}, &cfg); err != nil {
		return false, ErrS3Versions
	}
	switch cfg.Status {
	case "Enabled", "Suspended":
		return true, nil
	case "":
		return false, nil
	default:
		return false, ErrS3Versions
	}
}

type s3Version struct {
	ETag   string `xml:"-"`
	Key    string
	ID     string `xml:"VersionId"`
	Latest bool   `xml:"IsLatest"`
}

func (c *S3Client) listS3Versions(ctx context.Context, key string) ([]s3Version, error) {
	return c.listS3VersionEntries(ctx, key, false)
}

func (c *S3Client) listS3VersionEntries(ctx context.Context, key string, tree bool) ([]s3Version, error) {
	q := url.Values{"versions": {""}, "prefix": {key}, "max-keys": {"1000"}, "encoding-type": {"url"}}
	all := make([]s3Version, 0)
	var latest []s3Version
	ids := map[[2]string]bool{}
	seen := map[[2]string]bool{}
	for range 100 {
		var page struct {
			XMLName       xml.Name    `xml:"ListVersionsResult"`
			Truncated     *bool       `xml:"IsTruncated"`
			Encoding      string      `xml:"EncodingType"`
			KeyMarker     string      `xml:"NextKeyMarker"`
			VersionMarker string      `xml:"NextVersionIdMarker"`
			Versions      []s3Version `xml:"Version"`
			Markers       []s3Version `xml:"DeleteMarker"`
		}
		if err := c.readS3MutationXML(ctx, q, &page); err != nil {
			return nil, err
		}
		if page.Truncated == nil || (page.Encoding != "" && page.Encoding != "url") || len(page.Versions)+len(page.Markers) > 1000 {
			return nil, ErrS3Versions
		}
		decode := func(s string) (string, error) {
			if page.Encoding == "url" {
				return url.PathUnescape(s)
			}
			return s, nil
		}
		for _, v := range append(page.Versions, page.Markers...) {
			decoded, err := decode(v.Key)
			if err != nil || decoded == "" {
				return nil, ErrS3Versions
			}
			if tree {
				suffix, ok := strings.CutPrefix(decoded, key)
				if !ok || len(decoded) > s3RemoteMaxKey || (suffix != "" && !s3RemoteValidKey(suffix)) {
					return nil, ErrS3Versions
				}
			} else if decoded != key {
				continue
			}
			v.Key = decoded
			identity := [2]string{decoded, v.ID}
			if v.ID == "" || len(v.ID) > 1024 || ids[identity] || len(ids) >= s3MaxVersions {
				return nil, ErrS3Versions
			}
			ids[identity] = true
			if v.Latest {
				latest = append(latest, v)
			} else {
				all = append(all, v)
			}
		}
		if !*page.Truncated {
			return append(all, latest...), nil
		}
		next, err := decode(page.KeyMarker)
		marker := [2]string{next, page.VersionMarker}
		if err != nil || next == "" || page.VersionMarker == "" || seen[marker] {
			return nil, ErrS3Versions
		}
		seen[marker] = true
		q.Set("key-marker", next)
		q.Set("version-id-marker", page.VersionMarker)
	}
	return nil, ErrS3Versions
}

func (c *S3Client) readS3MutationXML(ctx context.Context, q url.Values, dst any) error {
	res, err := c.request(ctx, http.MethodGet, "", q, nil, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return s3RemoteStatusError("read bucket metadata", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, s3RemoteMaxListing+1))
	if err != nil {
		return err
	}
	if len(data) > s3RemoteMaxListing || xml.Unmarshal(data, dst) != nil {
		return ErrS3Versions
	}
	return nil
}
