package migrations

import (
	"strings"
	"testing"
)

func TestCloudUploadReservationsMigrationIsRegistered(t *testing.T) {
	const name = "0001_01_01_000012_create_cloud_upload_reservations"
	seen := 0
	names := make(map[string]bool, len(All))
	for _, migration := range All {
		if names[migration.Name] {
			t.Errorf("migration %q is registered twice", migration.Name)
		}
		names[migration.Name] = true
		if migration.Name == name {
			seen++
			if migration.Run == nil {
				t.Errorf("migration %q has no run function", name)
			}
		}
	}
	if seen != 1 {
		t.Errorf("migration %q registered %d times, want 1", name, seen)
	}
}

func TestCloudUploadReservationsExpiryWindowIsTransportSpecific(t *testing.T) {
	if !strings.Contains(cloudUploadReservationsTableSQL, "case when transport = 'proxy' then interval '600 seconds' else interval '86400 seconds' end") {
		t.Fatal("reservation table must allow 600s for proxy and 24h for multipart reservations")
	}
	if strings.Contains(cloudUploadReservationsTableSQL, "check (expires_at <= created_at + interval '600 seconds')") {
		t.Fatal("reservation table still has the single 600s check for every transport")
	}
	if !strings.Contains(cloudUploadReservationsTableSQL, "expires_at >= created_at + interval '1 second'") {
		t.Fatal("reservation table lost the minimum lifetime check")
	}
}
