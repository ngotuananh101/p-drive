package cloudfiles

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"app/services/cloudstorage"
)

func TestDecodeConnectionUpdateAcceptsOnlyAnIntegerUploadLimit(t *testing.T) {
	input, err := decodeConnectionUpdate(map[string]json.RawMessage{
		"name":             json.RawMessage(`"Files"`),
		"revision":         json.RawMessage(`"revision-token"`),
		"max_upload_bytes": json.RawMessage(`1024`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if input.MaxUploadBytes == nil || *input.MaxUploadBytes != 1024 {
		t.Fatalf("max_upload_bytes = %v", input.MaxUploadBytes)
	}

	for _, raw := range []string{`null`, `"1024"`, `10.5`, `true`, `[1]`, `{}`} {
		_, err := decodeConnectionUpdate(map[string]json.RawMessage{
			"name":             json.RawMessage(`"Files"`),
			"revision":         json.RawMessage(`"revision-token"`),
			"max_upload_bytes": json.RawMessage(raw),
		})
		var fieldErr connectionFieldError
		if !errors.As(err, &fieldErr) || string(fieldErr) != "max_upload_bytes" {
			t.Fatalf("%s: error = %v", raw, err)
		}
	}
}

func TestValidateConnectionUpdateBoundsTheUploadLimit(t *testing.T) {
	for _, value := range []int64{0, 1, cloudstorage.MaxUploadObjectBytes} {
		limit := value
		if _, err := validateConnectionUpdate(connectionUpdateRequest{Name: "Files", Revision: "rev", MaxUploadBytes: &limit}); err != nil {
			t.Fatalf("limit %d rejected: %v", value, err)
		}
	}
	for _, value := range []int64{-1, cloudstorage.MaxUploadObjectBytes + 1} {
		limit := value
		_, err := validateConnectionUpdate(connectionUpdateRequest{Name: "Files", Revision: "rev", MaxUploadBytes: &limit})
		var fieldErr connectionFieldError
		if !errors.As(err, &fieldErr) || string(fieldErr) != "max_upload_bytes" {
			t.Fatalf("limit %d: error = %v", value, err)
		}
	}
	plan, err := validateConnectionUpdate(connectionUpdateRequest{Name: "Files", Revision: "rev"})
	if err != nil || plan.MaxUploadBytes != nil {
		t.Fatalf("omitted limit = %v, %v", plan.MaxUploadBytes, err)
	}
}

func TestUpdateConnectionPersistsS3UploadLimitInBothSettingsCopies(t *testing.T) {
	cipher := testConnectionCipher(t)
	settings := testS3Settings()
	settings.DirectDownload = true
	record := testS3ConnectionRecordWithSettings(t, cipher, 31, 5, settings, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	store := &fakeConnectionStore{record: record}

	limit := int64(2048)
	if _, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 5, 31, updateInput(record, connectionUpdateRequest{Name: "Files", MaxUploadBytes: &limit})); err != nil {
		t.Fatal(err)
	}
	if len(store.updateCalls) != 1 {
		t.Fatalf("update calls = %d", len(store.updateCalls))
	}
	update := store.updateCalls[0]
	if update.Settings == nil || update.SealedPayload == nil {
		t.Fatal("limit edit did not rewrite both settings copies")
	}
	if cloudstorage.UploadLimit(*update.Settings) != limit {
		t.Fatalf("persisted settings = %s", *update.Settings)
	}
	got, accessKey, _, err := cloudstorage.ResolveS3Details(cipher, 31, *update.Settings, update.SealedPayload)
	if err != nil || got.MaxUploadBytes != limit || !got.DirectDownload || accessKey != "AKIAOLD" {
		t.Fatalf("persisted payload = %#v key=%q err=%v", got, accessKey, err)
	}
	sealed := openedS3Payload(t, cipher, 31, update.SealedPayload)
	if sealed.Settings != got {
		t.Fatalf("sealed settings = %#v, want %#v", sealed.Settings, got)
	}
	if sealed.Credentials.AccessKeyID != "AKIAOLD" || sealed.Credentials.SecretAccessKey != "old-secret" {
		t.Fatalf("credentials changed: %#v", sealed.Credentials)
	}
}

func TestUpdateConnectionPersistsUploadLimitForOAuthProvider(t *testing.T) {
	const originalSettings = `{"folder_id":"root"}`
	record := connectionRecord{
		ID: 15, UserID: 8, Provider: "google", DisplayName: "Drive", Status: "active",
		Settings: originalSettings, UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
	}
	store := &fakeConnectionStore{record: record}

	limit := int64(4096)
	if _, err := updateConnection(t.Context(), store, unexpectedVerifier(t), nil, 8, 15, updateInput(record, connectionUpdateRequest{Name: "Drive", MaxUploadBytes: &limit})); err != nil {
		t.Fatal(err)
	}
	if len(store.updateCalls) != 1 {
		t.Fatalf("update calls = %d", len(store.updateCalls))
	}
	update := store.updateCalls[0]
	if update.Settings == nil {
		t.Fatal("limit edit did not rewrite settings")
	}
	if update.SealedPayload != nil {
		t.Fatal("non-S3 limit edit wrote an S3 sealed payload")
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(*update.Settings), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["folder_id"] != "root" || decoded["max_upload_bytes"] != float64(limit) {
		t.Fatalf("settings = %s", *update.Settings)
	}
}

func TestUpdateConnectionUploadLimitOnS3RequiresReadableCredentials(t *testing.T) {
	record := connectionRecord{
		ID: 16, UserID: 8, Provider: "s3", DisplayName: "Files", Status: "active",
		Settings: testSettingsJSON(t, testS3Settings()), UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
	}
	store := &fakeConnectionStore{record: record}
	limit := int64(4096)
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), nil, 8, 16, updateInput(record, connectionUpdateRequest{Name: "Files", MaxUploadBytes: &limit}))
	if !errors.Is(err, errConnectionUnavailable) {
		t.Fatalf("error = %v", err)
	}
	if len(store.updateCalls) != 0 {
		t.Fatal("unreadable S3 limit edit was written")
	}
}

func TestUpdateConnectionRejectsUploadLimitForNonObjectSettings(t *testing.T) {
	record := connectionRecord{
		ID: 17, UserID: 8, Provider: "google", DisplayName: "Drive", Status: "active",
		Settings: `[]`, UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
	}
	store := &fakeConnectionStore{record: record}
	limit := int64(4096)
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), nil, 8, 17, updateInput(record, connectionUpdateRequest{Name: "Drive", MaxUploadBytes: &limit}))
	var fieldErr connectionFieldError
	if !errors.As(err, &fieldErr) || string(fieldErr) != "max_upload_bytes" {
		t.Fatalf("error = %v", err)
	}
	if len(store.updateCalls) != 0 {
		t.Fatal("invalid non-S3 settings were written")
	}
}

func TestUpdateConnectionNameOnlyEditDoesNotRewriteSettings(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 32, 5, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	store := &fakeConnectionStore{record: record}
	if _, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 5, 32, updateInput(record, connectionUpdateRequest{Name: "Renamed"})); err != nil {
		t.Fatal(err)
	}
	if len(store.updateCalls) != 1 || store.updateCalls[0].Settings != nil || store.updateCalls[0].SealedPayload != nil {
		t.Fatalf("name-only edit rewrote settings: %#v", store.updateCalls)
	}
}

func TestEditConnectionDetailsReportsTopLevelUploadLimitForEveryProvider(t *testing.T) {
	cipher := testConnectionCipher(t)
	s3Settings := testS3Settings()
	s3Settings.MaxUploadBytes = 1024
	s3Record := testS3ConnectionRecordWithSettings(t, cipher, 41, 4, s3Settings, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	oauthRecord := connectionRecord{
		ID: 42, UserID: 4, Provider: "google", DisplayName: "Drive", Status: "active",
		Settings: `{"folder_id":"root","max_upload_bytes":2048}`, UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
	}
	legacyRecord := connectionRecord{
		ID: 43, UserID: 4, Provider: "s3", DisplayName: "Files", Status: "active",
		Settings:  `{"bucket":"files-bucket","region":"us-east-1","endpoint":"https://s3.us-east-1.amazonaws.com","addressing_style":"virtual","skip_tls_verify":false}`,
		UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
	}

	for _, tc := range []struct {
		name   string
		record connectionRecord
		cipher *cloudstorage.CredentialCipher
		want   int64
	}{
		{"s3", s3Record, cipher, 1024},
		{"oauth", oauthRecord, nil, 2048},
		{"legacy", legacyRecord, nil, 0},
	} {
		details, err := editConnectionDetails(t.Context(), &fakeConnectionStore{record: tc.record}, tc.cipher, 4, tc.record.ID)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if details.MaxUploadBytes != tc.want {
			t.Fatalf("%s: max_upload_bytes = %d, want %d", tc.name, details.MaxUploadBytes, tc.want)
		}
		payload, err := json.Marshal(map[string]any{"connection": details})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(payload, []byte(`"max_upload_bytes":`)) {
			t.Fatalf("%s: top-level key missing: %s", tc.name, payload)
		}
	}
}

func testSettingsJSON(t *testing.T, settings cloudstorage.S3Settings) string {
	t.Helper()
	encoded, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
