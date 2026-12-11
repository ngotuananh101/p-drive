package uploads

import (
	"testing"

	"app/services/cloudstorage"
)

// A stored max_upload_bytes value is legacy data, not a policy. It must not
// reject a new upload on either the proxy or the direct multipart transport;
// only real provider and transport limits still bound the request.
func TestReserveIgnoresLegacyConnectionUploadLimit(t *testing.T) {
	for _, test := range []struct {
		name      string
		provider  string
		transport TransportKind
		settings  string
	}{
		{name: "proxy google", provider: "google", transport: TransportProxy, settings: `{"max_upload_bytes":10}`},
		{name: "proxy dropbox", provider: "dropbox", transport: TransportProxy, settings: `{"max_upload_bytes":1}`},
		{name: "proxy onedrive", provider: "onedrive", transport: TransportProxy, settings: `{"max_upload_bytes":10}`},
		{name: "proxy s3", provider: "s3", transport: TransportProxy, settings: `{"max_upload_bytes":10}`},
		{name: "multipart s3", provider: "s3", transport: TransportMultipart, settings: `{"max_upload_bytes":10,"direct_upload":true}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			f.store.connection.Provider = test.provider
			f.store.connection.Settings = test.settings
			f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}

			reservation, err := f.reserve(ReserveCommand{
				Transport: test.transport, ParentID: ptrInt64(3), Name: "legacy-large.bin", SizeBytes: 4096,
				ContentType: "application/octet-stream", IdempotencyKey: f.nextKey(),
			})
			if err != nil {
				t.Fatalf("Reserve() error = %v, want the legacy stored limit ignored", err)
			}
			if reservation.SizeBytes != 4096 {
				t.Fatalf("reservation size = %d, want 4096", reservation.SizeBytes)
			}
		})
	}
}

func TestReserveStillAppliesTheProviderObjectCeiling(t *testing.T) {
	f := newFixture(t)
	f.store.connection.Settings = `{"max_upload_bytes":10}`

	_, err := f.reserve(ReserveCommand{
		Transport: TransportProxy, Name: "too-large.bin", SizeBytes: cloudstorage.MaxUploadObjectBytes + 1,
		ContentType: "application/octet-stream", IdempotencyKey: f.nextKey(),
	})
	requireError(t, err, ErrInvalidReservation)
}
