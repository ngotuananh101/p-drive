package cloudstorage

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

type recordingDriver struct {
	Driver
	calls  int
	ref    Ref
	parent Ref
	name   string
}

func (d *recordingDriver) Move(_ context.Context, ref, parent Ref, name string) (Ref, error) {
	d.calls++
	d.ref, d.parent, d.name = ref, parent, name
	return "updated-ref", nil
}

func (d *recordingDriver) Upload(_ context.Context, parent Ref, name string, body io.Reader) (Ref, error) {
	d.calls++
	d.parent, d.name = parent, name
	b, err := io.ReadAll(body)
	return Ref(b), err
}

func TestFilesMoveIsScopedToConnection(t *testing.T) {
	d := new(recordingDriver)
	files, err := NewFiles(5, d)
	if err != nil {
		t.Fatal(err)
	}
	item := Item{ID: 1, ConnectionID: 5, Ref: "file", Name: "report.pdf"}
	cross := Folder{ID: 2, ConnectionID: 6, Ref: "other"}
	if _, err := files.Move(t.Context(), item, cross); !errors.Is(err, ErrInvalidTarget) || d.calls != 0 {
		t.Fatalf("cross-connection move: calls=%d, err=%v", d.calls, err)
	}
	self := Folder{ID: item.ID, ConnectionID: 5, Ref: item.Ref}
	if _, err := files.Move(t.Context(), item, self); !errors.Is(err, ErrInvalidTarget) || d.calls != 0 {
		t.Fatalf("self move: calls=%d, err=%v", d.calls, err)
	}
	ref, err := files.Move(t.Context(), item, Folder{ConnectionID: 5})
	if err != nil || ref != "updated-ref" || d.ref != item.Ref || d.parent != "" || d.name != item.Name || d.calls != 1 {
		t.Fatalf("move to root: ref=%q, err=%v, driver=%+v", ref, err, d)
	}
}

func TestFilesValidateUploadNameBeforeCallingProvider(t *testing.T) {
	d := new(recordingDriver)
	files, err := NewFiles(5, d)
	if err != nil {
		t.Fatal(err)
	}
	root := Folder{ConnectionID: 5}
	for _, name := range []string{"", "..", "folder/report.pdf", ".PDRIVE-TRASH", "a\x00b"} {
		if _, err := files.Upload(t.Context(), root, name, strings.NewReader("contents")); !errors.Is(err, ErrInvalidName) || d.calls != 0 {
			t.Fatalf("upload %q: %v; calls=%d", name, err, d.calls)
		}
	}
	ref, err := files.Upload(t.Context(), root, "Báo cáo.pdf", strings.NewReader("contents"))
	if err != nil || ref != "contents" || d.calls != 1 {
		t.Fatalf("upload ref=%q err=%v calls=%d", ref, err, d.calls)
	}
}
