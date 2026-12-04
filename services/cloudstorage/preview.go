package cloudstorage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
)

// Preview returns a stream and a server-detected MIME type. Only passive formats
// are allowed inline; other files can still be downloaded as attachments.
func (f *Files) Preview(ctx context.Context, item Item) (io.ReadCloser, string, error) {
	stream, err := f.Open(ctx, item)
	if err != nil {
		return nil, "", err
	}
	var head [512]byte
	n, err := io.ReadFull(stream, head[:])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		_ = stream.Close()
		return nil, "", err
	}
	mimeType := http.DetectContentType(head[:n])
	switch mimeType {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp":
	default:
		if !strings.HasPrefix(mimeType, "text/plain;") {
			_ = stream.Close()
			return nil, "", ErrUnsupported
		}
		mimeType = "text/plain; charset=utf-8"
	}
	return &previewStream{Reader: io.MultiReader(bytes.NewReader(head[:n]), stream), Closer: stream}, mimeType, nil
}

type previewStream struct {
	io.Reader
	io.Closer
}
