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

func TestCloudUploadReservationsDefensiveChecks(t *testing.T) {
	for _, fragment := range []string{
		"initiation_attempted_at timestamptz",
		"check (parent_id is null or parent_id > 0)",
		"check (octet_length(parent_ref) <= case when provider = 's3' then 1024 else 2048 end)",
		"check (transport <> 'multipart' or provider = 's3')",
		"check (status <> 'completed' or (completed_at is not null and item_id is not null and completion_attempted_at is not null))",
		"cloud_upload_reservations_pending_initiation",
		"where status = 'pending' and provider_upload_id = '' and initiation_attempted_at is not null",
	} {
		if !strings.Contains(cloudUploadReservationsTableSQL, fragment) && !strings.Contains(cloudUploadReservationsPendingInitiationIndexSQL, fragment) {
			t.Errorf("migration source is missing %q", fragment)
		}
	}
	if strings.Contains(cloudUploadReservationsTableSQL, "check (octet_length(parent_ref) <= 1024)") {
		t.Error("parent_ref still has the old 1024-only check; non-S3 provider refs index up to 2048")
	}
}

func TestCloudChunkIntakesMigrationIsRegistered(t *testing.T) {
	const name = "0001_01_01_000013_create_cloud_chunk_intakes"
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

func TestCloudChunkIntakesTableShape(t *testing.T) {
	for _, fragment := range []string{
		"reservation_id bigint not null references cloud_upload_reservations(id) on delete cascade",
		"unique (reservation_id)",
		"status text not null default 'receiving' check (status in ('receiving','queued','transferring','verified','cancelled','failed','unconfirmed'))",
		"manifest jsonb not null default '[]' check (jsonb_typeof(manifest) = 'array')",
		"lease_owner text not null default ''",
		"lease_expires_at timestamptz",
		"started_at timestamptz not null",
		"expires_at timestamptz not null",
		"queued_at timestamptz",
		"claimed_at timestamptz",
		"version bigint not null default 1 check (version > 0)",
		"check (size_bytes between 0 and 5497558138880)",
		"check (status <> 'queued' or queued_at is not null)",
		"check (status not in ('transferring','verified','unconfirmed') or claimed_at is not null)",
		"check (status <> 'failed' or failure_code <> '')",
		"check (lease_owner = '' or lease_expires_at is not null)",
	} {
		if !strings.Contains(cloudChunkIntakesTableSQL, fragment) {
			t.Errorf("chunk intake table is missing %q", fragment)
		}
	}
}

func TestCloudChunkIntakesExpiryIsAnchoredToTheStart(t *testing.T) {
	for _, fragment := range []string{
		"check (expires_at > started_at)",
		"check (expires_at <= started_at + interval '86400 seconds')",
		"created_at timestamptz not null default now()",
	} {
		if !strings.Contains(cloudChunkIntakesTableSQL, fragment) {
			t.Errorf("chunk intake table is missing %q", fragment)
		}
	}
	for _, stale := range []string{
		"check (expires_at > created_at)",
		"check (expires_at <= created_at + interval '86400 seconds')",
	} {
		if strings.Contains(cloudChunkIntakesTableSQL, stale) {
			t.Errorf("chunk intake deadline is still checked against created_at: %q", stale)
		}
	}
}

func TestCloudChunkIntakesIndexesCoverClaimAndExpiry(t *testing.T) {
	for _, fragment := range []string{
		"on cloud_chunk_intakes(queued_at, id)",
		"where status = 'queued'",
	} {
		if !strings.Contains(cloudChunkIntakesQueuedClaimIndexSQL, fragment) {
			t.Errorf("queued claim index is missing %q", fragment)
		}
	}
	for _, fragment := range []string{
		"on cloud_chunk_intakes(expires_at)",
		"where status = 'receiving'",
	} {
		if !strings.Contains(cloudChunkIntakesReceivingExpiryIndexSQL, fragment) {
			t.Errorf("receiving expiry index is missing %q", fragment)
		}
	}
}
