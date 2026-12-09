package cloudfiles

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"app/services/cloudstorage"
)

func TestPreviewLimitIs16MiB(t *testing.T) {
	if previewLimit != 16<<20 {
		t.Fatalf("previewLimit = %d", previewLimit)
	}
}

func TestReadPreviewAcceptsTheLimitAndRejectsOneByteOver(t *testing.T) {
	data, err := readPreview(strings.NewReader("1234"), 4)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "1234" {
		t.Fatalf("data = %q", data)
	}

	_, err = readPreview(strings.NewReader("12345"), 4)
	if !errors.Is(err, errPreviewTooLarge) {
		t.Fatalf("error = %v, want errPreviewTooLarge", err)
	}
}

func TestPreviewSizeIsOnlyRejectedWhenMetadataExceedsTheLimit(t *testing.T) {
	over := int64(5)
	atLimit := int64(4)
	zero := int64(0)

	if !previewSizeExceeded(&over, 4) {
		t.Fatal("declared size over the limit was accepted")
	}
	for _, size := range []*int64{nil, &atLimit, &zero} {
		if previewSizeExceeded(size, 4) {
			t.Fatalf("declared size %v was rejected", size)
		}
	}
}

func TestPreviewMIMEPreservesSpecificHints(t *testing.T) {
	unknown := "application/x-pdrive-unknown"
	parameterized := "Application/Vnd.PDrive+XML; charset=binary"
	active := "text/html"

	cases := []struct {
		name string
		hint *string
		want string
	}{
		{"file.unknown", &unknown, unknown},
		{"Test_Hangdoi.xlsx", &parameterized, "application/vnd.pdrive+xml"},
		{"Test_Hangdoi.xlsx", &active, active},
	}
	for _, tc := range cases {
		if got := previewMIME(tc.name, tc.hint); got != tc.want {
			t.Fatalf("previewMIME(%q, %v) = %q, want %q", tc.name, tc.hint, got, tc.want)
		}
	}
}

func TestPreviewMIMEFallsBackToFilenameForGenericMissingAndInvalidHints(t *testing.T) {
	const (
		xlsx = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
		pdf  = "application/pdf"
		png  = "image/png"
	)
	hints := []*string{
		nil,
		stringPointer(""),
		stringPointer("application/octet-stream"),
		stringPointer("Application/Octet-Stream; charset=binary"),
		stringPointer("binary/octet-stream"),
		stringPointer("not a mime"),
		stringPointer("text/html\r\nX-Evil: 1"),
	}
	cases := []struct {
		name string
		want string
	}{
		{"Test_Hangdoi.xlsx", xlsx},
		{"REPORT.XLSX", xlsx},
		{"report.pdf", pdf},
		{"photo.PNG", png},
	}
	for _, tc := range cases {
		for i, hint := range hints {
			if got := previewMIME(tc.name, hint); got != tc.want {
				t.Fatalf("previewMIME(%q, hint %d) = %q, want %q", tc.name, i, got, tc.want)
			}
		}
	}
}

func TestPreviewMIMEUnknownExtensionIsOctetStream(t *testing.T) {
	for _, name := range []string{"archive.unknownext", "extensionless", ""} {
		for _, hint := range []*string{nil, stringPointer(""), stringPointer("application/octet-stream"), stringPointer("not a mime")} {
			if got := previewMIME(name, hint); got != "application/octet-stream" {
				t.Fatalf("previewMIME(%q, %v) = %q, want octet-stream", name, hint, got)
			}
		}
	}
}

func TestPreviewTransportRejectsDeclaredOversizeWithoutOpening(t *testing.T) {
	driver := &transportFixture{content: "12345"}
	files, err := cloudstorage.NewFiles(1, driver)
	if err != nil {
		t.Fatal(err)
	}
	size := int64(5)

	_, err = readAttachment(t.Context(), files, cloudstorage.Item{ID: 2, ConnectionID: 1, Ref: "item"}, &size, 4)
	if !errors.Is(err, errPreviewTooLarge) {
		t.Fatalf("error = %v, want errPreviewTooLarge", err)
	}
	if driver.opened {
		t.Fatal("provider was opened before the declared size was rejected")
	}
}

func TestPreviewTransportReturnsArbitraryBytesUnfiltered(t *testing.T) {
	driver := &transportFixture{content: "<html><script>alert(1)</script></html>"}
	files, err := cloudstorage.NewFiles(1, driver)
	if err != nil {
		t.Fatal(err)
	}

	data, err := readAttachment(t.Context(), files, cloudstorage.Item{ID: 2, ConnectionID: 1, Ref: "item"}, nil, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != driver.content || !driver.opened || !driver.closed {
		t.Fatalf("data = %q, opened=%t, closed=%t", data, driver.opened, driver.closed)
	}
}

func TestPreviewResponseIsAnAttachmentWithRenderingHintsOnly(t *testing.T) {
	res := previewResponse("report.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", []byte("xlsx"))
	if res.Status != http.StatusOK {
		t.Fatalf("status = %d", res.Status)
	}
	if got := res.Header.Get("Content-Disposition"); !strings.HasPrefix(got, "attachment;") {
		t.Fatalf("Content-Disposition = %q", got)
	}
	if got := res.Header.Get("Content-Type"); got != "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet" {
		t.Fatalf("Content-Type = %q", got)
	}
	for key, want := range map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"Cache-Control":           "no-store",
		"Content-Security-Policy": "sandbox; default-src 'none'",
	} {
		if got := res.Header.Get(key); got != want {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
}

func stringPointer(value string) *string { return &value }

type transportFixture struct {
	cloudstorage.Driver
	content string
	opened  bool
	closed  bool
}

func (f *transportFixture) Open(context.Context, cloudstorage.Ref) (io.ReadCloser, error) {
	f.opened = true
	return &transportStream{Reader: strings.NewReader(f.content), close: func() { f.closed = true }}, nil
}

type transportStream struct {
	io.Reader
	close func()
}

func (s *transportStream) Close() error {
	s.close()
	return nil
}
