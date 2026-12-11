package cloudfiles

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"app/services/cloudstorage"
)

func TestDecodeConnectionUpdateRejectsTheRemovedUploadLimitField(t *testing.T) {
	for _, raw := range []string{`1024`, `0`, `null`} {
		_, err := decodeConnectionUpdate(map[string]json.RawMessage{
			"name":             json.RawMessage(`"Files"`),
			"revision":         json.RawMessage(`"revision-token"`),
			"max_upload_bytes": json.RawMessage(raw),
		})
		var fieldErr connectionFieldError
		if !errors.As(err, &fieldErr) || string(fieldErr) != "max_upload_bytes" {
			t.Fatalf("%s: error = %v, want the removed field rejected as an unknown field", raw, err)
		}
	}
}

func TestEditConnectionDetailsOmitsTheRemovedUploadLimit(t *testing.T) {
	cipher := testConnectionCipher(t)
	legacySettings := `{"bucket":"files-bucket","region":"us-east-1","endpoint":"https://s3.us-east-1.amazonaws.com","addressing_style":"virtual","skip_tls_verify":false,"max_upload_bytes":1024}`
	record := testS3ConnectionRecordWithRawSettings(t, cipher, 51, 5, legacySettings, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	oauthRecord := connectionRecord{
		ID: 52, UserID: 5, Provider: "google", DisplayName: "Drive", Status: "active",
		Settings: `{"folder_id":"root","max_upload_bytes":2048}`, UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
	}

	for _, test := range []struct {
		name   string
		record connectionRecord
		cipher *cloudstorage.CredentialCipher
	}{
		{name: "s3 legacy", record: record, cipher: cipher},
		{name: "oauth legacy", record: oauthRecord},
	} {
		t.Run(test.name, func(t *testing.T) {
			details, err := editConnectionDetails(t.Context(), &fakeConnectionStore{record: test.record}, test.cipher, 5, test.record.ID)
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(details)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(data, []byte("max_upload_bytes")) {
				t.Fatalf("edit details still expose the removed field: %s", data)
			}
			if test.name == "s3 legacy" {
				if details.S3 == nil || details.S3.Bucket != "files-bucket" || details.S3.Endpoint != testS3Settings().Endpoint {
					t.Fatalf("s3 details = %#v", details.S3)
				}
			}
		})
	}
}

func TestNameOnlyEditOfLegacySettingsDoesNotRewriteThePersistedLimit(t *testing.T) {
	cipher := testConnectionCipher(t)
	legacySettings := `{"bucket":"files-bucket","region":"us-east-1","endpoint":"https://s3.us-east-1.amazonaws.com","addressing_style":"virtual","skip_tls_verify":false,"max_upload_bytes":1024}`
	records := []connectionRecord{
		testS3ConnectionRecordWithRawSettings(t, cipher, 53, 5, legacySettings, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"}),
		{
			ID: 54, UserID: 5, Provider: "google", DisplayName: "Drive", Status: "active",
			Settings: `{"folder_id":"root","max_upload_bytes":2048}`, UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		},
	}

	for _, record := range records {
		t.Run(record.Provider, func(t *testing.T) {
			store := &fakeConnectionStore{record: record}
			if _, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 5, record.ID, updateInput(record, connectionUpdateRequest{Name: "Renamed"})); err != nil {
				t.Fatal(err)
			}
			if len(store.updateCalls) != 1 {
				t.Fatalf("update calls = %d", len(store.updateCalls))
			}
			if update := store.updateCalls[0]; update.Settings != nil || update.SealedPayload != nil {
				t.Fatalf("name-only edit rewrote legacy settings: %#v", update)
			}
		})
	}
}
