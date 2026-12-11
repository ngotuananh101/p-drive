package jobs

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"app/services/uploads"
)

// Legacy connections predate the transfer preferences and direct upload, so a
// queued snapshot may omit direct_download, max_upload_bytes, or direct_upload
// while the locked current row has them.
const folderOperationLegacySettings = `{"bucket":"files-bucket","region":"us-east-1","endpoint":"https://s3.us-east-1.amazonaws.com","addressing_style":"virtual","skip_tls_verify":false}`

func TestFolderOperationAccountQueryOnlyExcludesNonDestinationSettings(t *testing.T) {
	const guard = `c.settings - 'direct_download'::text - 'max_upload_bytes'::text - 'direct_upload'::text = ?::jsonb - 'direct_download'::text - 'max_upload_bytes'::text - 'direct_upload'::text`
	if !strings.Contains(folderOperationAccountQuery, guard) {
		t.Fatalf("destination guard must compare snapshots without the non-destination settings on both sides:\n%s", folderOperationAccountQuery)
	}
	// direct_upload only gates future transports; it cannot redirect work that
	// was already queued, so a queued legacy snapshot and a row that has since
	// gained the key must still compare equal.
	for _, key := range []string{"'direct_download'", "'max_upload_bytes'", "'direct_upload'"} {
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
	// Excluding only the non-destination settings keeps every other key —
	// including destination keys and ones added later — inside the exact JSONB
	// guard. Do not replace it with an allowlist.
	for _, key := range []string{"bucket", "region", "endpoint", "addressing_style", "skip_tls_verify", "jsonb_build_object", "jsonb_object_agg"} {
		if strings.Contains(folderOperationAccountQuery, key) {
			t.Fatalf("guard must compare the full snapshot minus the non-destination settings, found %q", key)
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

func TestGuardFolderOperationUploadForwardsLockedConnectionAndTime(t *testing.T) {
	ctx := context.WithValue(context.Background(), folderGuardKey{}, "inside-locked-transaction")
	locked := time.Date(2026, 12, 10, 9, 30, 15, 0, time.FixedZone("UTC+7", 7*60*60))
	var calls int
	var gotCtx context.Context
	var gotConnection int64
	var gotAt time.Time
	lookup := func(ctx context.Context, connectionID int64, at time.Time) (bool, error) {
		calls++
		gotCtx, gotConnection, gotAt = ctx, connectionID, at
		return false, nil
	}

	if err := guardFolderOperationUploadWith(ctx, 42, lookup, func(context.Context) time.Time { return locked }); err != nil {
		t.Fatalf("guard without a pending reservation = %v, want nil", err)
	}
	if calls != 1 {
		t.Fatalf("reservation lookups = %d, want exactly 1", calls)
	}
	if gotCtx != ctx {
		t.Fatal("guard did not forward the caller's transaction context")
	}
	if gotConnection != 42 {
		t.Fatalf("checked connection = %d, want 42", gotConnection)
	}
	if !gotAt.Equal(locked) || gotAt.Location() != time.UTC {
		t.Fatalf("checked time = %s, want the lock-time instant in UTC", gotAt)
	}
}

func TestGuardFolderOperationUploadFailsClosed(t *testing.T) {
	pending := func(context.Context, int64, time.Time) (bool, error) { return true, nil }
	if err := guardFolderOperationUploadWith(context.Background(), 42, pending, func(context.Context) time.Time { return time.Now() }); !errors.Is(err, uploads.ErrUploadPending) {
		t.Fatalf("pending guard error = %v, want ErrUploadPending", err)
	}
	storeErr := errors.New("reservation store unavailable")
	failing := func(context.Context, int64, time.Time) (bool, error) { return false, storeErr }
	err := guardFolderOperationUploadWith(context.Background(), 42, failing, func(context.Context) time.Time { return time.Now() })
	if !errors.Is(err, storeErr) {
		t.Fatalf("failing guard error = %v, want the store failure", err)
	}
	if errors.Is(err, uploads.ErrUploadPending) {
		t.Fatal("a failed check must not report a pending reservation")
	}
}

func TestFolderOperationReportsPendingUploadAsBusyWithoutPartialSideEffects(t *testing.T) {
	if got := folderError(uploads.ErrUploadPending); got != "busy" {
		t.Fatalf("folderError(pending upload) = %q, want busy", got)
	}
	if got := folderError(errOperationChanged); got != "conflict" {
		t.Fatalf("folderError(operation changed) = %q, want conflict", got)
	}
}

func TestRunS3FolderOperationGuardsAfterTheParentLockAndBeforeProviderWork(t *testing.T) {
	body := jobFunctionBody(t, "s3_folders.go", "func RunS3FolderOperation(")

	if got := strings.Count(body, "guardFolderOperationUpload(tx, op.ConnectionID)"); got != 1 {
		t.Fatalf("worker guard calls = %d, want exactly 1", got)
	}
	runStart := mustJobIndex(t, "s3_folders.go", body, "db.TransactionValue(timeout,")
	accountLock := mustJobIndex(t, "s3_folders.go", body, "folderOperationAccountQuery")
	guard := mustJobIndex(t, "s3_folders.go", body, "guardFolderOperationUpload(tx, op.ConnectionID)")
	resolve := mustJobIndex(t, "s3_folders.go", body, "cloudstorage.ResolveS3(")
	transfer := mustJobIndex(t, "s3_folders.go", body, "client.TransferTree(")
	remove := mustJobIndex(t, "s3_folders.go", body, "client.DeleteTreePermanently(")
	if !(runStart < accountLock && accountLock < guard && guard < resolve && guard < transfer && guard < remove) {
		t.Fatalf("worker guard order is wrong: runStart=%d accountLock=%d guard=%d resolve=%d transfer=%d remove=%d",
			runStart, accountLock, guard, resolve, transfer, remove)
	}
	if got := strings.Count(body, "db.TransactionValue("); got != 2 {
		t.Fatalf("worker transactions = %d, want the existing run and finish transactions", got)
	}
	if !strings.Contains(folderOperationAccountQuery, "for update of c") {
		t.Fatal("the parent row lock must stay part of the account query")
	}
}

type folderGuardKey struct{}

func jobFunctionBody(t *testing.T, file, signature string) string {
	t.Helper()
	source, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	text := string(source)
	start := strings.Index(text, signature)
	if start < 0 {
		t.Fatalf("%s: missing %s", file, signature)
	}
	rest := text[start+len(signature):]
	end := strings.Index(rest, "\nfunc ")
	if end < 0 {
		end = len(rest)
	}
	return text[start : start+len(signature)+end]
}

func mustJobIndex(t *testing.T, name, source, marker string) int {
	t.Helper()
	index := strings.Index(source, marker)
	if index < 0 {
		t.Fatalf("%s: missing %q", name, marker)
	}
	return index
}
