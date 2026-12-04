package cloudstorage

import (
	"context"
	"encoding/xml"
	"errors"
	"net/url"
	"strings"
)

// A bounded manifest is built before any remote mutations. Refuse oversized
// trees rather than deleting items from an incomplete listing.
const maxS3TreeObjects = 10000

var ErrS3TreeLimit = errors.New("S3 tree exceeds the operation limit")
var ErrS3TreeListing = errors.New("cannot verify S3 tree listing")

type TreeProgress func(phase string, completed, total int) error

type treeObject struct {
	key, etag string
	size      int64
}

func treePrefix(s string) bool {
	return strings.HasSuffix(s, "/") && (s3RemoteValidKey(s) || validS3Trash(strings.TrimSuffix(s, "/")))
}

func MoveTreeDestination(source, parent Ref, name string) (Ref, error) {
	if source == "" || !treePrefix(string(source)) || !s3RemoteValidKey(string(source)) {
		return "", ErrInvalidRef
	}
	key, err := s3RemoteDestination(parent, name, true)
	if err != nil {
		return "", err
	}
	if treesOverlap(string(source), key) {
		return "", ErrInvalidTarget
	}
	return Ref(key), nil
}

func RestoreTreeDestination(source, parent Ref, name string) (Ref, error) {
	if !strings.HasSuffix(string(source), "/") || !validS3Trash(strings.TrimSuffix(string(source), "/")) {
		return "", ErrInvalidRef
	}
	destination, err := s3RemoteDestination(parent, name, true)
	return Ref(destination), err
}

func treesOverlap(a, b string) bool { return strings.HasPrefix(a, b) || strings.HasPrefix(b, a) }

func (c *S3Client) TransferTree(ctx context.Context, source, destination Ref, progress TreeProgress) error {
	src, dst := string(source), string(destination)
	if !treePrefix(src) || !treePrefix(dst) || treesOverlap(src, dst) {
		return ErrInvalidTarget
	}
	objects, err := c.treeObjects(ctx, src, false)
	if err != nil {
		return err
	}
	if len(objects) == 0 {
		return ErrS3TreeListing
	}
	for _, obj := range objects {
		if len(dst)+len(obj.key)-len(src) > s3RemoteMaxKey {
			return ErrInvalidTarget
		}
		if obj.size > s3RemoteMaxUpload {
			return ErrS3CopySize
		}
	}
	existing, err := c.treeObjects(ctx, dst, true)
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		return ErrConflict
	}
	if err := reportTreeProgress(progress, "copying", 0, len(objects)); err != nil {
		return err
	}
	for i, obj := range objects {
		if _, err = c.copyS3(ctx, obj.key, dst+obj.key[len(src):], obj.etag); err != nil {
			if i > 0 || errors.Is(err, ErrS3Partial) {
				return errors.Join(ErrS3Partial, err)
			}
			return err
		}
		if err := reportTreeProgress(progress, "copying", i+1, len(objects)); err != nil {
			return errors.Join(ErrS3Partial, err)
		}
	}
	// Recheck the source manifest to avoid beginning removal if an external writer
	// has changed the tree while it was being copied. Each delete is conditional too.
	latest, err := c.treeObjects(ctx, src, false)
	if err != nil || !sameS3Tree(objects, latest) {
		return errors.Join(ErrS3Partial, ErrConflict, err)
	}
	if err := reportTreeProgress(progress, "removing", 0, len(objects)); err != nil {
		return errors.Join(ErrS3Partial, err)
	}
	for i, obj := range objects {
		if err = c.deleteS3(ctx, obj.key, "", obj.etag); err != nil {
			return errors.Join(ErrS3Partial, err)
		}
		if err := reportTreeProgress(progress, "removing", i+1, len(objects)); err != nil {
			return ErrS3Partial
		}
	}
	remaining, err := c.treeObjects(ctx, src, true)
	if err != nil || len(remaining) != 0 {
		return errors.Join(ErrS3Partial, err)
	}
	return nil
}

func sameS3Tree(a, b []treeObject) bool {
	if len(a) != len(b) {
		return false
	}
	m := make(map[string]treeObject, len(a))
	for _, o := range a {
		m[o.key] = o
	}
	for _, o := range b {
		if m[o.key] != o {
			return false
		}
	}
	return true
}

func reportTreeProgress(fn TreeProgress, phase string, n, total int) error {
	if fn == nil {
		return nil
	}
	return fn(phase, n, total)
}

func (c *S3Client) treeObjects(ctx context.Context, prefix string, one bool) ([]treeObject, error) {
	q := url.Values{"list-type": {"2"}, "prefix": {prefix}, "max-keys": {"1000"}, "encoding-type": {"url"}}
	if one {
		q.Set("max-keys", "1")
	}
	tokens := map[string]bool{}
	seen := map[string]bool{}
	var objects []treeObject
	for range 100 {
		var page struct {
			XMLName   xml.Name `xml:"ListBucketResult"`
			Truncated *bool    `xml:"IsTruncated"`
			Next      string   `xml:"NextContinuationToken"`
			Encoding  string   `xml:"EncodingType"`
			Contents  []struct {
				Key  string
				Size *int64
				ETag string
			} `xml:"Contents"`
		}
		if err := c.readS3MutationXML(ctx, q, &page); err != nil {
			return nil, errors.Join(ErrS3TreeListing, err)
		}
		if page.Truncated == nil || (page.Encoding != "" && page.Encoding != "url") || len(page.Contents) > 1000 {
			return nil, ErrS3TreeListing
		}
		for _, obj := range page.Contents {
			key := obj.Key
			if page.Encoding == "url" {
				var err error
				key, err = url.PathUnescape(key)
				if err != nil {
					return nil, ErrS3TreeListing
				}
			}
			suffix, ok := strings.CutPrefix(key, prefix)
			if !ok || len(key) > s3RemoteMaxKey || seen[key] || obj.Size == nil || *obj.Size < 0 || obj.ETag == "" || (suffix != "" && !s3RemoteValidKey(suffix)) {
				return nil, ErrS3TreeListing
			}
			if len(objects) >= maxS3TreeObjects {
				return nil, ErrS3TreeLimit
			}
			seen[key] = true
			objects = append(objects, treeObject{key, obj.ETag, *obj.Size})
		}
		if one && len(objects) > 0 || !*page.Truncated {
			return objects, nil
		}
		if page.Next == "" || tokens[page.Next] {
			return nil, ErrS3TreeListing
		}
		tokens[page.Next] = true
		q.Set("continuation-token", page.Next)
	}
	return nil, ErrS3TreeLimit
}

func (c *S3Client) DeleteTreePermanently(ctx context.Context, ref Ref, progress TreeProgress) error {
	prefix := string(ref)
	if !treePrefix(prefix) {
		return ErrInvalidTarget
	}
	versioned, err := c.s3Versioned(ctx)
	if err != nil {
		return err
	}
	var entries []s3Version
	if versioned {
		entries, err = c.listS3VersionEntries(ctx, prefix, true)
	} else {
		var objs []treeObject
		objs, err = c.treeObjects(ctx, prefix, false)
		for _, obj := range objs {
			entries = append(entries, s3Version{Key: obj.key, ETag: obj.etag})
		}
	}
	if err != nil {
		return err
	}
	if err := reportTreeProgress(progress, "removing", 0, len(entries)); err != nil {
		return err
	}
	for i, v := range entries {
		if err = c.deleteS3(ctx, v.Key, v.ID, v.ETag); err != nil {
			if i != 0 || !(errors.Is(err, ErrS3Protected) || errors.Is(err, ErrConflict)) {
				return errors.Join(ErrS3Partial, err)
			}
			return err
		}
		if err := reportTreeProgress(progress, "removing", i+1, len(entries)); err != nil {
			return ErrS3Partial
		}
	}
	if versioned {
		entries, err = c.listS3VersionEntries(ctx, prefix, true)
		if err != nil || len(entries) > 0 {
			return errors.Join(ErrS3Partial, err)
		}
	} else {
		objects, err := c.treeObjects(ctx, prefix, true)
		if err != nil || len(objects) > 0 {
			return errors.Join(ErrS3Partial, err)
		}
	}
	return nil
}
