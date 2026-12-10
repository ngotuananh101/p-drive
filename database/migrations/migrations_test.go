package migrations

import "testing"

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
