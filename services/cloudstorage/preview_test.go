package cloudstorage

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestPreviewRejectsActiveContentAndClosesStream(t *testing.T) {
	link := &previewFixture{content: "<html><script>alert(1)</script></html>"}
	files, err := NewFiles(1, link)
	if err != nil {
		t.Fatal(err)
	}
	stream, _, err := files.Preview(t.Context(), Item{ID: 2, ConnectionID: 1, Ref: "item"})
	if stream != nil || !errors.Is(err, ErrUnsupported) || !link.closed {
		t.Fatalf("stream=%v, closed=%t, error=%v", stream, link.closed, err)
	}
}

func TestPreviewReturnsCompleteStreamAndDetectsText(t *testing.T) {
	link := &previewFixture{content: strings.Repeat("sample text ", 100)}
	files, err := NewFiles(1, link)
	if err != nil {
		t.Fatal(err)
	}
	stream, mimeType, err := files.Preview(t.Context(), Item{ID: 2, ConnectionID: 1, Ref: "item"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(stream)
	if err != nil || string(data) != link.content || mimeType != "text/plain; charset=utf-8" {
		t.Fatalf("read %d bytes, type=%q, err=%v", len(data), mimeType, err)
	}
	if err := stream.Close(); err != nil || !link.closed {
		t.Fatalf("closed=%t, err=%v", link.closed, err)
	}
}

type previewFixture struct {
	Driver
	content string
	closed  bool
}

func (f *previewFixture) Open(context.Context, Ref) (io.ReadCloser, error) {
	return &previewStream{Reader: strings.NewReader(f.content), Closer: f}, nil
}

func (f *previewFixture) Close() error { f.closed = true; return nil }
