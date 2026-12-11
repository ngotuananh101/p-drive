package cloudfiles

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"go.laravel.com/web"

	"app/services/cloudstorage"
	"app/services/uploads"
)

type contextKey struct{}

func TestGuardPendingUploadForwardsLockedConnectionAndTime(t *testing.T) {
	ctx := context.WithValue(context.Background(), contextKey{}, "inside-locked-transaction")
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

	if err := guardPendingUploadWith(ctx, 42, lookup, func(context.Context) time.Time { return locked }); err != nil {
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
	if !gotAt.Equal(locked) {
		t.Fatalf("checked time = %s, want the lock-time instant %s", gotAt, locked)
	}
	if gotAt.Location() != time.UTC {
		t.Fatalf("checked time location = %s, want UTC", gotAt.Location())
	}
}

func TestGuardPendingUploadFailsClosedWhenAReservationIsPending(t *testing.T) {
	lookup := func(context.Context, int64, time.Time) (bool, error) { return true, nil }

	err := guardPendingUploadWith(context.Background(), 42, lookup, func(context.Context) time.Time { return time.Now() })
	if !errors.Is(err, uploads.ErrUploadPending) {
		t.Fatalf("guard error = %v, want ErrUploadPending", err)
	}
}

func TestGuardPendingUploadFailsClosedWhenTheCheckFails(t *testing.T) {
	storeErr := errors.New("reservation store unavailable")
	lookup := func(context.Context, int64, time.Time) (bool, error) { return false, storeErr }

	err := guardPendingUploadWith(context.Background(), 42, lookup, func(context.Context) time.Time { return time.Now() })
	if !errors.Is(err, storeErr) {
		t.Fatalf("guard error = %v, want the store failure", err)
	}
	if errors.Is(err, uploads.ErrUploadPending) {
		t.Fatal("a failed check must not report a pending reservation")
	}
}

func TestPendingUploadFailureIsTheStableUploadsPendingContract(t *testing.T) {
	response := pendingUploadFailure()

	if response.Status != 409 {
		t.Fatalf("status = %d, want 409", response.Status)
	}
	if !bytes.Contains(response.Body, []byte(`"code":"uploads_pending"`)) {
		t.Fatalf("body = %s, want the uploads_pending code", response.Body)
	}
	for _, leaked := range []string{"cloud_upload_reservations", "SQL", "pq:", "reservation is pending"} {
		if bytes.Contains(response.Body, []byte(leaked)) {
			t.Fatalf("body leaked %q: %s", leaked, response.Body)
		}
	}
}

func TestS3MutationFailureKeepsPartialHonestWhenCleanupAlsoFailed(t *testing.T) {
	joined := errors.Join(cloudstorage.ErrS3Partial, uploads.ErrUploadPending)

	response := s3MutationFailure(joined)
	if response.Status != 502 || !bytes.Contains(response.Body, []byte(`"code":"partial"`)) {
		t.Fatalf("joined pending+partial = %d %s, want the existing partial mapping", response.Status, response.Body)
	}
}

func TestTrashCheckpointFailureClassifiesOnlyPendingReservations(t *testing.T) {
	pending := trashCheckpointFailure(uploads.ErrUploadPending)
	if pending.Status != http.StatusConflict || !bytes.Contains(pending.Body, []byte(`"code":"uploads_pending"`)) {
		t.Fatalf("pending reservation = %d %s, want the stable uploads_pending conflict", pending.Status, pending.Body)
	}

	storeErr := errors.New("reservation store unavailable")
	failed := trashCheckpointFailure(fmt.Errorf("check pending upload reservation: %w", storeErr))
	if failed.Status == http.StatusConflict || bytes.Contains(failed.Body, []byte("uploads_pending")) {
		t.Fatalf("lookup failure = %d %s, want TrashFile's existing failure mapping, not a retryable pending conflict", failed.Status, failed.Body)
	}
	if failed.Status != http.StatusBadGateway || !bytes.Contains(failed.Body, []byte(`"code":"provider_failure"`)) {
		t.Fatalf("lookup failure = %d %s, want the existing S3 mutation failure", failed.Status, failed.Body)
	}
	if bytes.Contains(failed.Body, []byte("reservation store unavailable")) {
		t.Fatalf("lookup failure leaked the store error: %s", failed.Body)
	}
}

func TestConnectionHandlersMapPendingReservationsToUploadsPending(t *testing.T) {
	response := deleteFailure(uploads.ErrUploadPending)
	assertUploadsPending(t, "delete", response)

	response = updateFailure(uploads.ErrUploadPending)
	assertUploadsPending(t, "connection update", response)

	response = s3MutationFailure(uploads.ErrUploadPending)
	assertUploadsPending(t, "s3 mutation", response)
}

func assertUploadsPending(t *testing.T, name string, response *web.Response) {
	t.Helper()
	if response == nil {
		t.Fatalf("%s mapped a pending reservation to no response", name)
	}
	if response.Status != 409 {
		t.Fatalf("%s status = %d, want 409", name, response.Status)
	}
	if !bytes.Contains(response.Body, []byte(`"code":"uploads_pending"`)) {
		t.Fatalf("%s body = %s, want the uploads_pending code", name, response.Body)
	}
	for _, leaked := range []string{"SQL", "pq:", "cloud_upload_reservations"} {
		if bytes.Contains(response.Body, []byte(leaked)) {
			t.Fatalf("%s body leaked %q: %s", name, leaked, response.Body)
		}
	}
}

func TestSettingsWithoutTransferPreferencesKeepsEveryOtherKey(t *testing.T) {
	for _, tt := range []struct {
		name     string
		settings string
		want     string
	}{
		{name: "empty", settings: "", want: "{}"},
		{name: "transfer preferences only", settings: `{"direct_download":true,"max_upload_bytes":1024}`, want: "{}"},
		{name: "keeps destination", settings: `{"bucket":"b","direct_download":false,"max_upload_bytes":5,"region":"x"}`, want: `{"bucket":"b","region":"x"}`},
		{name: "keeps unknown keys", settings: `{"future_setting":"keep","max_upload_bytes":0}`, want: `{"future_setting":"keep"}`},
		{name: "drops an explicit disabled direct upload", settings: `{"bucket":"b","direct_upload":false}`, want: `{"bucket":"b"}`},
		{name: "treats a null direct upload as disabled", settings: `{"bucket":"b","direct_upload":null}`, want: `{"bucket":"b"}`},
		{name: "keeps an enabled direct upload", settings: `{"bucket":"b","direct_upload":true}`, want: `{"bucket":"b","direct_upload":true}`},
		{name: "canonicalizes key order", settings: `{"max_upload_bytes":1,"region":"x","bucket":"b","direct_download":false}`, want: `{"bucket":"b","region":"x"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := settingsWithoutTransferPreferences(tt.settings)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("neutral settings = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestSettingsWithoutTransferPreferencesRejectsMalformedInput(t *testing.T) {
	for _, settings := range []string{`not json`, `[]`, `{"bucket":`, `{"bucket":"b","direct_upload":"yes"}`, `{"bucket":"b","direct_upload":1}`} {
		if _, err := settingsWithoutTransferPreferences(settings); err == nil {
			t.Fatalf("settings %q accepted", settings)
		}
	}
}

func TestOnlyTransferPreferencesChangedComparesExactSemanticSettings(t *testing.T) {
	for _, tt := range []struct {
		name         string
		stored       string
		next         string
		onlyTransfer bool
	}{
		{name: "direct download", stored: `{"bucket":"b"}`, next: `{"bucket":"b","direct_download":true}`, onlyTransfer: true},
		{name: "upload limit", stored: `{"bucket":"b","direct_download":true}`, next: `{"bucket":"b","direct_download":true,"max_upload_bytes":10}`, onlyTransfer: true},
		{name: "legacy settings gain both", stored: `{"bucket":"b"}`, next: `{"bucket":"b","direct_download":false,"max_upload_bytes":0}`, onlyTransfer: true},
		{name: "legacy settings gain an explicit disabled direct upload", stored: `{"bucket":"b"}`, next: `{"bucket":"b","direct_upload":false}`, onlyTransfer: true},
		{name: "enabling direct upload", stored: `{"bucket":"b"}`, next: `{"bucket":"b","direct_upload":true}`, onlyTransfer: false},
		{name: "disabling direct upload", stored: `{"bucket":"b","direct_upload":true}`, next: `{"bucket":"b","direct_upload":false}`, onlyTransfer: false},
		{name: "destination bucket", stored: `{"bucket":"b"}`, next: `{"bucket":"c"}`, onlyTransfer: false},
		{name: "unknown destination key", stored: `{"bucket":"b","future":"one"}`, next: `{"bucket":"b","future":"two"}`, onlyTransfer: false},
		{name: "new destination key", stored: `{"bucket":"b"}`, next: `{"bucket":"b","region":"x"}`, onlyTransfer: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := onlyTransferPreferencesChanged(tt.stored, tt.next)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.onlyTransfer {
				t.Fatalf("onlyTransferPreferencesChanged(%s, %s) = %t, want %t", tt.stored, tt.next, got, tt.onlyTransfer)
			}
		})
	}
}

func TestConnectionWriteRequiresIdleForPinnedTransportChanges(t *testing.T) {
	next := `{"bucket":"b","direct_download":true}`
	for _, tt := range []struct {
		name     string
		stored   string
		update   connectionUpdate
		rotate   bool
		requires bool
	}{
		{name: "display name only", stored: `{"bucket":"b"}`, update: connectionUpdate{Name: "Renamed"}, requires: false},
		{name: "transfer preferences", stored: `{"bucket":"b"}`, update: connectionUpdate{Name: "Files", Settings: &next}, requires: false},
		{name: "legacy settings gain a disabled direct upload", stored: `{"bucket":"b"}`, update: connectionUpdate{Name: "Files", Settings: stringPointer(`{"bucket":"b","direct_download":false,"direct_upload":false}`)}, requires: false},
		{name: "direct upload toggle", stored: `{"bucket":"b","direct_upload":true}`, update: connectionUpdate{Name: "Files", Settings: stringPointer(`{"bucket":"b","direct_upload":false}`)}, requires: true},
		{name: "unreadable stored direct upload fails closed", stored: `{"bucket":"b","direct_upload":"yes"}`, update: connectionUpdate{Name: "Files", Settings: &next}, requires: true},
		{name: "credential rotation", stored: `{"bucket":"b"}`, update: connectionUpdate{Name: "Files"}, rotate: true, requires: true},
		{name: "destination settings", stored: `{"bucket":"b"}`, update: connectionUpdate{Name: "Files", Settings: stringPointer(`{"bucket":"moved"}`)}, requires: true},
		{name: "unreadable stored settings fail closed", stored: `not json`, update: connectionUpdate{Name: "Files", Settings: &next}, requires: true},
		{name: "unreadable next settings fail closed", stored: `{"bucket":"b"}`, update: connectionUpdate{Name: "Files", Settings: stringPointer(`not json`)}, requires: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := connectionWriteRequiresIdle(tt.stored, tt.update, tt.rotate); got != tt.requires {
				t.Fatalf("connectionWriteRequiresIdle = %t, want %t", got, tt.requires)
			}
		})
	}
}

func TestUpdateConnectionBlocksCredentialRotationWhileAnUploadIsPending(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 31, 5, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	store := &fakeConnectionStore{record: record, liveReservation: true}
	verifiers := &verifierRecorder{}
	newAccess, newSecret := "AKIANEW", "new-secret"

	_, err := updateConnection(t.Context(), store, verifiers.factory, cipher, 5, 31, updateInput(record, connectionUpdateRequest{
		Name: "Files", AccessKey: &newAccess, SecretKey: &newSecret,
	}))

	if !errors.Is(err, uploads.ErrUploadPending) {
		t.Fatalf("err = %v, want ErrUploadPending", err)
	}
	if len(store.writes) != 0 {
		t.Fatal("credential rotation was persisted during a live upload")
	}
	if !verifiers.verifier.called {
		t.Fatal("expected the read-only replacement verification that precedes the atomic write gate")
	}
	response := updateFailure(err)
	assertUploadsPending(t, "rotation during upload", response)
}

func TestUpdateConnectionAllowsDisplayNameAndTransferPreferenceEditsDuringUpload(t *testing.T) {
	cipher := testConnectionCipher(t)
	directDownload, limit := true, int64(1024)
	for _, tt := range []struct {
		name    string
		request connectionUpdateRequest
	}{
		{name: "display name only", request: connectionUpdateRequest{Name: "Renamed"}},
		{name: "direct download", request: connectionUpdateRequest{Name: "Files", DirectDownload: &directDownload}},
		{name: "upload limit", request: connectionUpdateRequest{Name: "Files", MaxUploadBytes: &limit}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			record := testS3ConnectionRecord(t, cipher, 32, 5, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
			store := &fakeConnectionStore{record: record, liveReservation: true}

			if _, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 5, 32, updateInput(record, tt.request)); err != nil {
				t.Fatalf("edit during upload error = %v, want it allowed", err)
			}
			if len(store.writes) != 1 {
				t.Fatalf("writes = %d, want 1", len(store.writes))
			}
			if store.writes[0].RequireIdle {
				t.Fatal("transfer-preference edit required an idle connection")
			}
		})
	}
}

func TestUpdateConnectionAllowsTransferEditOnLegacySettingsDuringUpload(t *testing.T) {
	cipher := testConnectionCipher(t)
	legacySettings := `{"bucket":"files-bucket","region":"us-east-1","endpoint":"https://s3.us-east-1.amazonaws.com","addressing_style":"virtual","skip_tls_verify":false}`
	record := testS3ConnectionRecordWithRawSettings(t, cipher, 44, 5, legacySettings, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	store := &fakeConnectionStore{record: record, liveReservation: true}
	directDownload := true

	if _, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 5, 44, updateInput(record, connectionUpdateRequest{
		Name: "Files", DirectDownload: &directDownload,
	})); err != nil {
		t.Fatalf("legacy transfer edit during upload error = %v, want it allowed", err)
	}
	if len(store.writes) != 1 {
		t.Fatalf("writes = %d, want 1", len(store.writes))
	}
	if store.writes[0].RequireIdle {
		t.Fatal("a legacy row missing direct_upload must not require an idle connection to change a transfer preference")
	}
	if store.writes[0].Settings == nil || !strings.Contains(*store.writes[0].Settings, `"direct_upload":false`) {
		t.Fatalf("settings = %v, want the upgraded explicit disabled direct upload", store.writes[0].Settings)
	}
	var plaintext cloudstorage.S3Settings
	if err := json.Unmarshal([]byte(*store.writes[0].Settings), &plaintext); err != nil {
		t.Fatal(err)
	}
	if !plaintext.DirectDownload || plaintext.Bucket != "files-bucket" {
		t.Fatalf("settings = %#v, want only the download preference changed", plaintext)
	}
	sealed, err := cipher.Open(44, "s3", store.writes[0].SealedPayload)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(sealed)
	var payload cloudstorage.S3CredentialPayload
	if err := json.Unmarshal(sealed, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Settings != plaintext || payload.Credentials.AccessKeyID != "AKIAOLD" {
		t.Fatalf("sealed settings mirror diverged from the plaintext row: %#v", payload)
	}
}

func TestUpdateConnectionAllowsUploadLimitEditForNonS3DuringUpload(t *testing.T) {
	record := connectionRecord{
		ID: 33, UserID: 5, Provider: "google", DisplayName: "Drive", Status: "active",
		Settings: `{"folder_id":"root"}`, UpdatedAt: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
	}
	store := &fakeConnectionStore{record: record, liveReservation: true}
	limit := int64(2048)

	if _, err := updateConnection(t.Context(), store, unexpectedVerifier(t), nil, 5, 33, updateInput(record, connectionUpdateRequest{Name: "Drive", MaxUploadBytes: &limit})); err != nil {
		t.Fatalf("non-S3 upload limit error = %v, want it allowed", err)
	}
	if len(store.writes) != 1 {
		t.Fatalf("writes = %d, want 1", len(store.writes))
	}
	if store.writes[0].RequireIdle {
		t.Fatal("transfer preference update required an idle connection")
	}
	if store.writes[0].Settings == nil || !strings.Contains(*store.writes[0].Settings, `"max_upload_bytes":2048`) {
		t.Fatalf("settings = %v, want the upload limit written", store.writes[0].Settings)
	}
}

func TestUpdateConnectionRotationWithoutReservationWritesOnce(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 34, 5, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	store := &fakeConnectionStore{record: record}
	verifiers := &verifierRecorder{}
	newAccess, newSecret := "AKIANEW", "new-secret"

	if _, err := updateConnection(t.Context(), store, verifiers.factory, cipher, 5, 34, updateInput(record, connectionUpdateRequest{
		Name: "Files", AccessKey: &newAccess, SecretKey: &newSecret,
	})); err != nil {
		t.Fatal(err)
	}
	if len(store.writes) != 1 {
		t.Fatalf("writes = %d, want 1", len(store.writes))
	}
	if !store.writes[0].RequireIdle {
		t.Fatal("rotation must ask the store to check for live reservations")
	}
}

func TestMutationFailurePreservesStatusesAndAddsUploadsPending(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		body   string
	}{
		{name: "pending reservation", err: uploads.ErrUploadPending, status: 409, body: `"code":"uploads_pending"`},
		// web.Invalid responses render at send time, so only the status is
		// observable here; the request-level shape is unchanged.
		{name: "missing file", err: errMissingFile, status: 422},
		{name: "invalid name", err: cloudstorage.ErrInvalidName, status: 422},
		{name: "invalid target", err: cloudstorage.ErrInvalidTarget, status: 422},
		{name: "inactive connection", err: errCloudInactive, status: 409},
		{name: "conflict", err: cloudstorage.ErrConflict, status: 409},
		{name: "partial s3 write", err: cloudstorage.ErrS3Partial, status: 502, body: `"code":"partial"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := mutationFailure(tt.err)
			if response.Status != tt.status {
				t.Fatalf("status = %d, want %d", response.Status, tt.status)
			}
			if tt.body != "" && !bytes.Contains(response.Body, []byte(tt.body)) {
				t.Fatalf("body = %s, want %s", response.Body, tt.body)
			}
		})
	}
}

func TestMutateGuardsBeforeResolvingTheRemoteWriter(t *testing.T) {
	body := functionBody(t, "mutations.go", "func mutate(")

	assertCount(t, "mutate", body, "guardPendingUpload(ctx, connectionID)", 1)
	assertOrder(t, "mutate", body,
		"for update of c",
		"guardPendingUpload(ctx, connectionID)",
		"cloudstorage.ResolveFiles(",
		"apply(ctx, files, connectionID, input)",
	)
	assertCount(t, "mutate", body, "db.TransactionValue(", 1)
	assertCount(t, "mutate", body, "db.Transaction(", 0)
}

func TestDisconnectGuardsBeforeDeletingTheConnection(t *testing.T) {
	body := functionBody(t, "disconnect.go", "func disconnectConnection(")

	assertCount(t, "disconnectConnection", body, "guardPendingUpload(ctx, connectionID)", 1)
	assertOrder(t, "disconnectConnection", body,
		"lockConnectionForDelete(ctx, userID, connectionID)",
		"guardPendingUpload(ctx, connectionID)",
		`db.Table("cloud_connections")`,
	)
	assertCount(t, "disconnectConnection", body, "db.Transaction(", 1)
	assertCount(t, "disconnectConnection", body, "db.TransactionValue(", 0)
}

func TestTrashFileGuardsBothCheckpointsBeforeTheProviderMove(t *testing.T) {
	body := functionBody(t, "trash.go", "func TrashFile(")

	if got := strings.Count(body, "guardPendingUpload(ctx, id)"); got != 2 {
		t.Fatalf("TrashFile guard calls = %d, want one per transaction", got)
	}
	if got := strings.Count(body, "db.TransactionValue("); got != 2 {
		t.Fatalf("TrashFile transactions = %d, want the two existing checkpoints and no extra transaction", got)
	}
	firstLock := mustIndex(t, "trash.go", body, "lockS3(r, ctx, id)")
	firstGuard := mustIndex(t, "trash.go", body, "guardPendingUpload(ctx, id)")
	checkpoint := mustIndex(t, "trash.go", body, "insert into cloud_trash_entries")
	secondLock := mustIndexFrom(t, "trash.go", body, "lockS3(r, ctx, id)", firstLock+1)
	secondGuard := mustIndexFrom(t, "trash.go", body, "guardPendingUpload(ctx, id)", firstGuard+1)
	remoteMove := mustIndex(t, "trash.go", body, "client.TrashFile(")
	if !(firstLock < firstGuard && firstGuard < checkpoint && checkpoint < secondLock && secondLock < secondGuard && secondGuard < remoteMove) {
		t.Fatalf("TrashFile guard order is wrong: firstLock=%d firstGuard=%d checkpoint=%d secondLock=%d secondGuard=%d remoteMove=%d",
			firstLock, firstGuard, checkpoint, secondLock, secondGuard, remoteMove)
	}
	guardBlock := body[secondGuard:remoteMove]
	for _, want := range []string{"checkpointErr: guardErr}, nil", "delete from cloud_trash_entries"} {
		if !strings.Contains(guardBlock, want) {
			t.Fatalf("second guard must undo the moving checkpoint and commit that cleanup; missing %q in:\n%s", want, guardBlock)
		}
	}
	if !strings.Contains(body, "trashCheckpointFailure(latest.checkpointErr)") {
		t.Fatal("TrashFile must classify the second checkpoint's guard failure instead of assuming a pending reservation")
	}
}

func TestPermanentlyDeleteAndRestoreGuardBeforeProviderCalls(t *testing.T) {
	for _, tt := range []struct {
		name       string
		signature  string
		remoteCall string
	}{
		{name: "PermanentlyDeleteFile", signature: "func PermanentlyDeleteFile(", remoteCall: "client.DeletePermanently("},
		{name: "RestoreTrash", signature: "func RestoreTrash(", remoteCall: "client.RestoreFile("},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := functionBody(t, "trash.go", tt.signature)
			assertCount(t, tt.name, body, "guardPendingUpload(ctx, id)", 1)
			assertOrder(t, tt.name, body,
				"lockS3(r, ctx, id)",
				"guardPendingUpload(ctx, id)",
				tt.remoteCall,
			)
			assertCount(t, tt.name, body, "db.TransactionValue(", 1)
		})
	}
}

func TestSharedLockS3StaysReadFriendlyForBrowse(t *testing.T) {
	lockBody := functionBody(t, "trash.go", "func lockS3(")
	if strings.Contains(lockBody, "guardPendingUpload") {
		t.Fatal("lockS3 is shared with read-only BrowseS3 and must not guard uploads itself")
	}
	if strings.Contains(packageSource(t, "s3.go"), "guardPendingUpload") {
		t.Fatal("BrowseS3/reindex is the documented read exception and must stay unguarded")
	}
}

func TestQueueFolderOperationGuardsBeforeInsertingLocalWork(t *testing.T) {
	body := functionBody(t, "folders.go", "func queueFolderOperation(")

	assertCount(t, "queueFolderOperation", body, "guardPendingUpload(ctx, connectionID)", 1)
	assertOrder(t, "queueFolderOperation", body,
		"lockS3(r, ctx, connectionID)",
		"guardPendingUpload(ctx, connectionID)",
		"insert into cloud_folder_operations(",
	)
	assertCount(t, "queueFolderOperation", body, "db.TransactionValue(", 1)
}

func TestConnectionCredentialStoreGuardsUnderItsOwnRowLock(t *testing.T) {
	body := functionBody(t, "connections.go", "func (dbConnectionStore) Update(")

	assertCount(t, "dbConnectionStore.Update", body, "guardPendingUpload(ctx, connectionID)", 1)
	assertOrder(t, "dbConnectionStore.Update", body,
		"findOwnedConnection(ctx, connectionID, userID, true)",
		"guardPendingUpload(ctx, connectionID)",
		"update cloud_credentials set",
		"update cloud_connections set",
	)
	assertCount(t, "dbConnectionStore.Update", body, "db.TransactionValue(", 1)
}

func packageSource(t *testing.T, file string) string {
	t.Helper()
	source, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	return string(source)
}

func functionBody(t *testing.T, file, signature string) string {
	t.Helper()
	source := packageSource(t, file)
	start := strings.Index(source, signature)
	if start < 0 {
		t.Fatalf("%s: missing %s", file, signature)
	}
	rest := source[start+len(signature):]
	end := strings.Index(rest, "\nfunc ")
	if end < 0 {
		end = len(rest)
	}
	return source[start : start+len(signature)+end]
}

func assertCount(t *testing.T, name, source, marker string, want int) {
	t.Helper()
	if got := strings.Count(source, marker); got != want {
		t.Fatalf("%s: %q occurrences = %d, want %d", name, marker, got, want)
	}
}

func assertOrder(t *testing.T, name, source string, markers ...string) {
	t.Helper()
	from := 0
	for _, marker := range markers {
		index := mustIndexFrom(t, name, source, marker, from)
		from = index + len(marker)
	}
}

func mustIndex(t *testing.T, name, source, marker string) int {
	t.Helper()
	return mustIndexFrom(t, name, source, marker, 0)
}

func mustIndexFrom(t *testing.T, name, source, marker string, from int) int {
	t.Helper()
	if from > len(source) {
		t.Fatalf("%s: no room for %q after offset %d", name, marker, from)
	}
	index := strings.Index(source[from:], marker)
	if index < 0 {
		t.Fatalf("%s: missing %q after offset %d", name, marker, from)
	}
	return from + index
}
