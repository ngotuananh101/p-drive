package jobs

import (
	"strings"
	"testing"
)

// Legacy connections predate the download preference, so a queued snapshot may
// omit direct_download entirely while the locked current row has it.
const folderOperationLegacySettings = `{"bucket":"files-bucket","region":"us-east-1","endpoint":"https://s3.us-east-1.amazonaws.com","addressing_style":"virtual","skip_tls_verify":false}`

func TestFolderOperationAccountQueryOnlyExcludesDownloadPreference(t *testing.T) {
	const guard = `c.settings - 'direct_download'::text = ?::jsonb - 'direct_download'::text`
	if !strings.Contains(folderOperationAccountQuery, guard) {
		t.Fatalf("destination guard must compare snapshots without direct_download on both sides:\n%s", folderOperationAccountQuery)
	}
	if got := strings.Count(folderOperationAccountQuery, "'direct_download'"); got != 2 {
		t.Fatalf("guard must exclude direct_download exactly once per side, found %d references", got)
	}
	if got := strings.Count(folderOperationAccountQuery, "?"); got != 2 {
		t.Fatalf("query must take the connection ID and queued snapshot, found %d placeholders", got)
	}
	for _, clause := range []string{
		"select c.settings::text as settings", // credentials resolve from the current row, not the snapshot
		"join cloud_credentials k on c.id=k.connection_id",
		"c.provider='s3'",
		"c.status='active'",
		"for update of c", // the guard and credential check stay under the row lock
	} {
		if !strings.Contains(folderOperationAccountQuery, clause) {
			t.Fatalf("query is missing %q", clause)
		}
	}
	if strings.Contains(folderOperationAccountQuery, "connection_settings") {
		t.Fatal("the queued snapshot must only feed the guard, never credential resolution")
	}
	// Excluding only direct_download keeps every other setting, including ones
	// added later, inside the exact JSONB guard. Do not replace it with an allowlist.
	for _, key := range []string{"bucket", "region", "endpoint", "addressing_style", "skip_tls_verify", "jsonb_build_object", "jsonb_object_agg"} {
		if strings.Contains(folderOperationAccountQuery, key) {
			t.Fatalf("guard must compare the full snapshot minus direct_download, found %q", key)
		}
	}
}

func TestFolderOperationAccountArgsKeepQueuedSnapshot(t *testing.T) {
	args := folderOperationAccountArgs(11, folderOperationLegacySettings)
	if len(args) != 2 {
		t.Fatalf("expected connection ID and queued snapshot, got %d args", len(args))
	}
	if args[0] != int64(11) {
		t.Fatalf("connection ID arg = %v", args[0])
	}
	if args[1] != folderOperationLegacySettings {
		t.Fatalf("queued snapshot arg changed: %v", args[1])
	}
}
