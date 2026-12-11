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

func TestReserveAcceptsS3SizeAtTheProviderObjectCeiling(t *testing.T) {
	f := newFixture(t)

	reservation, err := f.reserve(ReserveCommand{
		Transport: TransportProxy, Name: "at-ceiling.bin", SizeBytes: cloudstorage.MaxUploadObjectBytes,
		ContentType: "application/octet-stream", IdempotencyKey: f.nextKey(),
	})
	if err != nil {
		t.Fatalf("Reserve() error = %v, want the exact S3 object ceiling accepted", err)
	}
	if reservation.SizeBytes != cloudstorage.MaxUploadObjectBytes {
		t.Fatalf("reservation size = %d, want %d", reservation.SizeBytes, cloudstorage.MaxUploadObjectBytes)
	}
}

func TestReserveRejectsS3SizeOverTheProviderObjectCeiling(t *testing.T) {
	f := newFixture(t)

	_, err := f.reserve(ReserveCommand{
		Transport: TransportProxy, Name: "too-large.bin", SizeBytes: cloudstorage.MaxUploadObjectBytes + 1,
		ContentType: "application/octet-stream", IdempotencyKey: f.nextKey(),
	})
	requireError(t, err, ErrInvalidReservation)
	if f.store.count() != 0 {
		t.Fatal("an over-ceiling S3 upload must not create a reservation")
	}
}

// Other providers do not share the S3-compatible object ceiling. Their own
// adapter and transport bounds decide whether a declared size can be uploaded.
func TestReserveDoesNotApplyTheS3CeilingToOtherProviders(t *testing.T) {
	for _, provider := range []string{"google", "dropbox", "onedrive"} {
		t.Run(provider, func(t *testing.T) {
			f := newFixture(t)
			f.store.connection.Provider = provider

			reservation, err := f.reserve(ReserveCommand{
				Transport: TransportProxy, Name: "large.bin", SizeBytes: cloudstorage.MaxUploadObjectBytes + 1,
				ContentType: "application/octet-stream", IdempotencyKey: f.nextKey(),
			})
			if err != nil {
				t.Fatalf("Reserve() error = %v, want no shared pDrive size ceiling for %s", err, provider)
			}
			if reservation.SizeBytes != cloudstorage.MaxUploadObjectBytes+1 {
				t.Fatalf("reservation size = %d, want the declared size", reservation.SizeBytes)
			}
		})
	}
}
