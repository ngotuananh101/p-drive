package jobs

import (
	"strings"
	"testing"
)

// Legacy connections predate the transfer preferences, so a queued snapshot may
// omit direct_download or max_upload_bytes while the locked current row has them.
const folderOperationLegacySettings = `{"bucket":"files-bucket","region":"us-east-1","endpoint":"https://s3.us-east-1.amazonaws.com","addressing_style":"virtual","skip_tls_verify":false}`

func TestFolderOperationAccountQueryOnlyExcludesTransferSettings(t *testing.T) {
	const guard = `c.settings - 'direct_download'::text - 'max_upload_bytes'::text = ?::jsonb - 'direct_download'::text - 'max_upload_bytes'::text`
	if !strings.Contains(folderOperationAccountQuery, guard) {
		t.Fatalf("destination guard must compare snapshots without the transfer settings on both sides:\n%s", folderOperationAccountQuery)
	}
	for _, key := range []string{"'direct_download'", "'max_upload_bytes'"} {
		if got := strings.Count(folderOperationAccountQuery, key); got != 2 {
			t.Fatalf("guard must exclude %s exactly once per side, found %d references", key, got)
		}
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
	// Excluding only the transfer settings keeps every other key — including
	// destination keys and ones added later — inside the exact JSONB guard.
	// Do not replace it with an allowlist.
	for _, key := range []string{"bucket", "region", "endpoint", "addressing_style", "skip_tls_verify", "jsonb_build_object", "jsonb_object_agg"} {
		if strings.Contains(folderOperationAccountQuery, key) {
			t.Fatalf("guard must compare the full snapshot minus the transfer settings, found %q", key)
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
