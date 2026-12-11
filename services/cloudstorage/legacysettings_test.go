package cloudstorage

import (
	"encoding/json"
	"strings"
	"testing"
)

// Legacy rows may still carry max_upload_bytes in the plaintext settings and in
// the sealed payload. It is no longer a policy, but the persisted key must stay
// readable and untouched so removing the setting needs no backfill.
func TestLegacyMaxUploadBytesSettingsStayReadableWithoutABackfill(t *testing.T) {
	cipher := newTestCredentialCipher(t, 4)
	legacy := S3Settings{
		Bucket: "files", Region: "us-east-1", Endpoint: "https://s3.example.com",
		AddressingStyle: "path", DirectDownload: true, MaxUploadBytes: 1024,
	}
	credentials := S3Credentials{AccessKeyID: "key", SecretAccessKey: "secret"}
	payload, err := json.Marshal(S3CredentialPayload{Settings: legacy, Credentials: credentials})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := cipher.Seal(7, "s3", payload)
	if err != nil {
		t.Fatal(err)
	}
	plaintext, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}

	settings, accessKey, temporary, err := ResolveS3Details(cipher, 7, string(plaintext), sealed)
	if err != nil {
		t.Fatalf("legacy settings became unreadable: %v", err)
	}
	if settings.MaxUploadBytes != 1024 || !settings.DirectDownload || settings.Endpoint != legacy.Endpoint {
		t.Fatalf("legacy settings = %#v", settings)
	}
	if accessKey != "key" || temporary {
		t.Fatalf("access key = %q temporary = %v", accessKey, temporary)
	}
}

func TestEditS3DestinationKeepsLegacyMaxUploadBytesInBothCopies(t *testing.T) {
	cipher := newTestCredentialCipher(t, 5)
	legacy := S3Settings{
		Bucket: "files", Region: "us-east-1", Endpoint: "https://s3.example.com",
		AddressingStyle: "path", MaxUploadBytes: 1024,
	}
	payload, err := json.Marshal(S3CredentialPayload{Settings: legacy, Credentials: S3Credentials{AccessKeyID: "key", SecretAccessKey: "secret"}})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := cipher.Seal(9, "s3", payload)
	if err != nil {
		t.Fatal(err)
	}
	plaintext, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}

	enabled := true
	settingsJSON, editedSealed, err := EditS3Destination(cipher, 9, string(plaintext), sealed, S3Edit{DirectUpload: &enabled})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(settingsJSON, `"max_upload_bytes":1024`) {
		t.Fatalf("an edit dropped the legacy setting: %s", settingsJSON)
	}
	edit, _, _, err := ResolveS3Details(cipher, 9, settingsJSON, editedSealed)
	if err != nil {
		t.Fatalf("edited legacy settings unreadable: %v", err)
	}
	if !edit.DirectUpload || edit.MaxUploadBytes != 1024 || edit.Bucket != legacy.Bucket || edit.Endpoint != legacy.Endpoint {
		t.Fatalf("edited settings = %#v", edit)
	}
	sealedPayload := openedS3Payload(t, cipher, 9, editedSealed)
	if sealedPayload.Settings != edit {
		t.Fatalf("sealed settings = %#v, want %#v", sealedPayload.Settings, edit)
	}
}

func TestMaxUploadObjectBytesRemainsTheProviderObjectCeiling(t *testing.T) {
	if MaxUploadObjectBytes != 5<<40 {
		t.Fatalf("MaxUploadObjectBytes = %d, want the 5 TiB provider object ceiling", MaxUploadObjectBytes)
	}
}
