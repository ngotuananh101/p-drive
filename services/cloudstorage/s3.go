package cloudstorage

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"go.laravel.com/storage"
)

// S3 uses canonical object keys as file refs and adds a trailing slash for
// folder refs. Only parent arguments accept the empty root ref.
type S3 struct {
	disk s3Disk
	mu   sync.Mutex
}

type s3Disk interface {
	ReadStream(context.Context, string) (*storage.File, error)
	WriteStream(context.Context, string, io.Reader) error
	Exists(context.Context, string) (bool, error)
	DirectoryExists(context.Context, string) (bool, error)
	MakeDirectory(context.Context, string) error
	Copy(context.Context, string, string) error
	Delete(context.Context, string) error
}

var _ Driver = (*S3)(nil)

// NewS3 accepts a resolved, trusted disk, not a lazy storage.Use disk or
// an endpoint from a connection record. Laravel's S3 options do not allow
// enforcing the public HTTPS policy on DNS resolution, dialing or redirects.
func NewS3(disk *storage.Disk) (*S3, error) {
	if disk == nil {
		return nil, fmt.Errorf("S3 requires a preconfigured disk: %w", fs.ErrInvalid)
	}

	return &S3{disk: disk}, nil
}

func (s *S3) Open(ctx context.Context, ref Ref) (io.ReadCloser, error) {
	key, err := s3FileKey(ref)
	if err != nil {
		return nil, err
	}
	file, err := s.disk.ReadStream(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("open S3 file: %w", err)
	}

	return file, nil
}

func (s *S3) Upload(ctx context.Context, parent Ref, name string, content io.Reader) (Ref, error) {
	key, err := s3Destination(parent, name)
	if err != nil {
		return "", err
	}
	if content == nil {
		return "", fmt.Errorf("upload S3 file: nil content: %w", fs.ErrInvalid)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkDestination(ctx, parent, key); err != nil {
		return "", err
	}
	if err := s.disk.WriteStream(ctx, key, content); err != nil {
		return "", fmt.Errorf("upload S3 file: %w", err)
	}

	return Ref(key), nil
}

func (s *S3) CreateFolder(ctx context.Context, parent Ref, name string) (Ref, error) {
	key, err := s3Destination(parent, name)
	if err != nil {
		return "", err
	}
	if len(key)+1 > s3MaxKeyBytes {
		return "", fmt.Errorf("S3 folder marker key is too long: %w", ErrInvalidRef)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkDestination(ctx, parent, key); err != nil {
		return "", err
	}
	if err := s.disk.MakeDirectory(ctx, key); err != nil {
		return "", fmt.Errorf("create S3 folder: %w", err)
	}

	return Ref(key + "/"), nil
}

func (s *S3) Rename(ctx context.Context, ref Ref, name string) (Ref, error) {
	key, err := s3FileKey(ref)
	if err != nil {
		return "", err
	}
	var parent Ref
	if at := strings.LastIndexByte(key, '/'); at >= 0 {
		parent = Ref(key[:at+1])
	}

	return s.Move(ctx, ref, parent, name)
}

func (s *S3) Move(ctx context.Context, ref Ref, parent Ref, name string) (Ref, error) {
	source, err := s3FileKey(ref)
	if err != nil {
		return "", err
	}
	destination, err := s3Destination(parent, name)
	if err != nil {
		return "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if source == destination {
		exists, err := s.disk.Exists(ctx, source)
		if err != nil {
			return "", fmt.Errorf("check S3 move source: %w", err)
		}
		if !exists {
			return "", fmt.Errorf("S3 move source is missing: %w", fs.ErrNotExist)
		}

		return ref, nil
	}
	if err := s.checkDestination(ctx, parent, destination); err != nil {
		return "", err
	}
	if err := s.disk.Copy(ctx, source, destination); err != nil {
		return "", fmt.Errorf("copy S3 move source: %w", err)
	}
	if err := s.disk.Delete(ctx, source); err != nil {
		return "", fmt.Errorf("S3 destination copied but source deletion failed: %w", err)
	}

	return Ref(destination), nil
}

func (s *S3) Delete(ctx context.Context, ref Ref) error {
	key, err := s3FileKey(ref)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.disk.Delete(ctx, key); err != nil {
		return fmt.Errorf("delete S3 file: %w", err)
	}

	return nil
}

// Laravel exposes no conditional writes here. The mutex serializes preflight
// checks and mutations on this instance only; other writers can still race.
func (s *S3) checkDestination(ctx context.Context, parent Ref, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if parent != "" {
		prefix := strings.TrimSuffix(string(parent), "/")
		for ancestor := prefix; ; {
			exists, err := s.disk.Exists(ctx, ancestor)
			if err != nil {
				return fmt.Errorf("check S3 parent object: %w", err)
			}
			if exists {
				return fmt.Errorf("S3 parent path overlaps an existing object: %w", ErrConflict)
			}
			at := strings.LastIndexByte(ancestor, '/')
			if at < 0 {
				break
			}
			ancestor = ancestor[:at]
		}
		exists, err := s.disk.DirectoryExists(ctx, prefix)
		if err != nil {
			return fmt.Errorf("check S3 parent folder: %w", err)
		}
		if !exists {
			return fmt.Errorf("S3 parent folder is missing: %w", fs.ErrNotExist)
		}
	}

	exists, err := s.disk.Exists(ctx, key)
	if err != nil {
		return fmt.Errorf("check S3 destination object: %w", err)
	}
	if exists {
		return fmt.Errorf("S3 destination object already exists: %w", ErrConflict)
	}
	exists, err = s.disk.DirectoryExists(ctx, key)
	if err != nil {
		return fmt.Errorf("check S3 destination folder: %w", err)
	}
	if exists {
		return fmt.Errorf("S3 destination folder already exists: %w", ErrConflict)
	}

	return nil
}

const s3MaxKeyBytes = 1024

func s3FileKey(ref Ref) (string, error) {
	key := string(ref)
	if !s3ValidKey(key) {
		return "", fmt.Errorf("invalid S3 key: %w", ErrInvalidRef)
	}
	if strings.HasSuffix(key, "/") {
		// Laravel normalizes literal marker keys and only supports recursive directory deletion.
		return "", fmt.Errorf("operation requires an S3 file, not a folder: %w", ErrUnsupported)
	}

	return key, nil
}

func s3Destination(parent Ref, name string) (string, error) {
	if !s3ValidSegment(name) {
		return "", fmt.Errorf("invalid S3 child name: %w", ErrInvalidRef)
	}
	if parent != "" && (!strings.HasSuffix(string(parent), "/") || !s3ValidKey(string(parent))) {
		return "", fmt.Errorf("invalid S3 parent folder reference: %w", ErrInvalidRef)
	}
	key := string(parent) + name
	if len(key) > s3MaxKeyBytes {
		return "", fmt.Errorf("S3 key is too long: %w", ErrInvalidRef)
	}

	return key, nil
}

func s3ValidKey(key string) bool {
	if len(key) > s3MaxKeyBytes {
		return false
	}
	for part := range strings.SplitSeq(strings.TrimSuffix(key, "/"), "/") {
		if !s3ValidSegment(part) {
			return false
		}
	}

	return true
}

func s3ValidSegment(segment string) bool {
	return segment != "" && segment != "." && segment != ".." && utf8.ValidString(segment) &&
		!strings.HasPrefix(segment, ".laravel-storage-") && !strings.ContainsAny(segment, "/\\") &&
		!strings.ContainsFunc(segment, unicode.IsControl)
}
