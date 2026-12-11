package cloudfiles

import (
	"net/http"
	"testing"

	"app/models"
	"app/services/cloudstorage"
)

// The raw body guard still bounds the request at the provider object ceiling,
// but a legacy stored max_upload_bytes value no longer rejects or caps it.
func TestRawUploadGuardIgnoresALegacyStoredUploadLimit(t *testing.T) {
	probe := &rawUploadProbe{}
	source := newCountingBody("12345678901")
	client := newRawUploadStack(t,
		func() *models.User { return &models.User{ID: 7} },
		rawUploadResolver(RawUploadDestination{Provider: "s3", Settings: `{"max_upload_bytes":10}`}, nil),
		2,
		probe.handler(source),
	)

	response := client.Do(newRawUploadRequest("application/octet-stream", source, 11))

	if response.Status != http.StatusNoContent {
		t.Fatalf("status = %d body = %s, want the legacy stored limit ignored", response.Status, response.Body)
	}
	if got := probe.bytes.Load(); got != 11 {
		t.Fatalf("handler read %d bytes, want 11", got)
	}
	if got := probe.bodyLimit.Load(); got != cloudstorage.MaxUploadObjectBytes {
		t.Fatalf("effective Body limit = %d, want the provider object ceiling %d", got, cloudstorage.MaxUploadObjectBytes)
	}
}
