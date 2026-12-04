package cloudstorage

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"

	"go.laravel.com/config"
	"go.laravel.com/storage"
)

func TestS3FileLifecycle(t *testing.T) {
	ctx := t.Context()
	driver, disk := s3TestDriver(t)
	folder, err := driver.CreateFolder(ctx, "", "reports")
	if err != nil || folder != "reports/" {
		t.Fatalf("CreateFolder() = %q, %v", folder, err)
	}
	file, err := driver.Upload(ctx, folder, "q1.txt", strings.NewReader("revenue"))
	if err != nil || file != "reports/q1.txt" {
		t.Fatalf("Upload() = %q, %v", file, err)
	}
	renamed, err := driver.Rename(ctx, file, "q2.txt")
	if err != nil || renamed != "reports/q2.txt" {
		t.Fatalf("Rename() = %q, %v", renamed, err)
	}
	if exists, err := disk.Exists(ctx, string(file)); err != nil || exists {
		t.Fatalf("source exists after rename = %v, %v", exists, err)
	}
	same, err := driver.Rename(ctx, renamed, "q2.txt")
	if err != nil || same != renamed {
		t.Fatalf("same-key Rename() = %q, %v", same, err)
	}
	moved, err := driver.Move(ctx, renamed, "", "report.txt")
	if err != nil || moved != "report.txt" {
		t.Fatalf("Move() = %q, %v", moved, err)
	}
	if exists, err := disk.Exists(ctx, string(renamed)); err != nil || exists {
		t.Fatalf("source exists after move = %v, %v", exists, err)
	}

	stream, err := driver.Open(ctx, moved)
	if err != nil {
		t.Fatal(err)
	}
	contents, err := io.ReadAll(stream)
	closeErr := stream.Close()
	if err != nil || closeErr != nil || string(contents) != "revenue" {
		t.Fatalf("reading moved stream = %q, read error %v, close error %v", contents, err, closeErr)
	}
	if err := driver.Delete(ctx, moved); err != nil {
		t.Fatal(err)
	}
	if _, err := driver.Open(ctx, moved); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("open after delete = %v", err)
	}
}

func TestS3RejectsCollisionsWithoutChangingFiles(t *testing.T) {
	ctx := t.Context()
	driver, disk := s3TestDriver(t)
	for key, value := range map[string]string{"source.txt": "source", "existing.txt": "existing", "folder/child.txt": "child"} {
		if err := disk.Put(ctx, key, []byte(value)); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := driver.Upload(ctx, "", "existing.txt", strings.NewReader("replacement")); !errors.Is(err, ErrConflict) {
		t.Fatalf("Upload() over object: %v", err)
	}
	if _, err := driver.CreateFolder(ctx, "", "existing.txt"); !errors.Is(err, ErrConflict) {
		t.Fatalf("CreateFolder() over object: %v", err)
	}
	if _, err := driver.CreateFolder(ctx, "", "folder"); !errors.Is(err, ErrConflict) {
		t.Fatalf("CreateFolder() over implicit folder: %v", err)
	}
	if _, err := driver.Upload(ctx, "", "folder", strings.NewReader("replacement")); !errors.Is(err, ErrConflict) {
		t.Fatalf("Upload() over implicit folder: %v", err)
	}
	for _, destination := range []string{"existing.txt", "folder"} {
		if _, err := driver.Move(ctx, "source.txt", "", destination); !errors.Is(err, ErrConflict) {
			t.Fatalf("Move() over %q: %v", destination, err)
		}
	}
	if _, err := driver.Upload(ctx, "existing.txt/", "child.txt", strings.NewReader("replacement")); !errors.Is(err, ErrConflict) {
		t.Fatalf("Upload() under object: %v", err)
	}
	if _, err := driver.Upload(ctx, "missing/", "child.txt", strings.NewReader("replacement")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Upload() under missing folder: %v", err)
	}

	for key, want := range map[string]string{"source.txt": "source", "existing.txt": "existing", "folder/child.txt": "child"} {
		s3AssertContents(t, disk, key, want)
	}
}

func TestS3RejectsNonCanonicalKeysAndUnsupportedFolderMutations(t *testing.T) {
	ctx := t.Context()
	driver := &S3{} // Any disk call for these inputs is a test failure.
	for _, ref := range []Ref{"", "/", "/abs", "a/../b", "a/./b", "a//b", "a//", "a\\b", "a\nb", Ref(string([]byte{0xff})), ".laravel-storage-temp", Ref(strings.Repeat("é", 513))} {
		if err := driver.Delete(ctx, ref); !errors.Is(err, ErrInvalidRef) {
			t.Errorf("Delete(%q) = %v", ref, err)
		}
	}
	if _, err := driver.Upload(ctx, "folder", "file", strings.NewReader("data")); !errors.Is(err, ErrInvalidRef) {
		t.Errorf("Upload() to non-folder ref: %v", err)
	}
	if _, err := driver.Upload(ctx, "folder/", "a/b", strings.NewReader("data")); !errors.Is(err, ErrInvalidRef) {
		t.Errorf("Upload() with multisegment name: %v", err)
	}
	if _, err := driver.CreateFolder(ctx, "", strings.Repeat("é", 512)); !errors.Is(err, ErrInvalidRef) {
		t.Errorf("CreateFolder() with oversized marker key: %v", err)
	}
	if err := driver.Delete(ctx, "folder/"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Delete() folder: %v", err)
	}
	if _, err := driver.Rename(ctx, "folder/", "renamed"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Rename() folder: %v", err)
	}
	if _, err := driver.Move(ctx, "folder/", "other/", "moved"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Move() folder: %v", err)
	}
}

func TestS3MoveRetainsSourceOnCopyFailureAndBothObjectsOnDeleteFailure(t *testing.T) {
	ctx := t.Context()
	driver, disk := s3TestDriver(t)
	if err := disk.Put(ctx, "source", []byte("data")); err != nil {
		t.Fatal(err)
	}
	rejected := errors.New("backend operation rejected")
	backend := &s3FailingTransferDisk{Disk: disk, copyErr: rejected}
	driver.disk = backend
	if _, err := driver.Move(ctx, "source", "", "destination"); !errors.Is(err, rejected) {
		t.Fatalf("Move() copy failure: %v", err)
	}
	s3AssertContents(t, disk, "source", "data")
	if exists, err := disk.Exists(ctx, "destination"); err != nil || exists {
		t.Fatalf("destination exists after failed copy = %v, %v", exists, err)
	}

	backend.copyErr = nil
	backend.deleteErr = rejected
	if _, err := driver.Move(ctx, "source", "", "destination"); !errors.Is(err, rejected) {
		t.Fatalf("Move() delete failure: %v", err)
	}
	s3AssertContents(t, disk, "source", "data")
	s3AssertContents(t, disk, "destination", "data")
}

type s3FailingTransferDisk struct {
	*storage.Disk
	copyErr   error
	deleteErr error
}

func (d *s3FailingTransferDisk) Copy(ctx context.Context, from, to string) error {
	if d.copyErr != nil {
		return d.copyErr
	}
	return d.Disk.Copy(ctx, from, to)
}

func (d *s3FailingTransferDisk) Delete(ctx context.Context, key string) error {
	if d.deleteErr != nil {
		return d.deleteErr
	}
	return d.Disk.Delete(ctx, key)
}

func s3TestDriver(t *testing.T) (*S3, *storage.Disk) {
	t.Helper()
	disk, err := storage.New(config.Filesystems{
		Default: "test",
		Disks:   map[string]config.Disk{"test": config.LocalDisk{Root: t.TempDir()}},
	}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	driver, err := NewS3(disk)
	if err != nil {
		t.Fatal(err)
	}
	return driver, disk
}

func s3AssertContents(t *testing.T, disk *storage.Disk, key, want string) {
	t.Helper()
	contents, err := disk.Get(t.Context(), key)
	if err != nil || string(contents) != want {
		t.Fatalf("contents of %q = %q, %v; want %q", key, contents, err, want)
	}
}
