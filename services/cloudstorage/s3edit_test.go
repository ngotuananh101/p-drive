package cloudstorage

import (
	"encoding/json"
	"testing"
)

func TestEditS3DestinationPersistsUploadLimitAndKeepsOtherSettings(t *testing.T) {
	cipher := newTestCredentialCipher(t, 9)
	settings := S3Settings{
		Bucket: "files", Region: "us-east-1", Endpoint: "https://s3.example.com",
		AddressingStyle: "path", DirectDownload: true,
	}
	credentials := S3Credentials{AccessKeyID: "key", SecretAccessKey: "secret", SessionToken: "session"}
	payload, err := json.Marshal(S3CredentialPayload{Settings: settings, Credentials: credentials})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := cipher.Seal(5, "s3", payload)
	if err != nil {
		t.Fatal(err)
	}
	plaintext, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}

	limit := int64(1 << 20)
	settingsJSON, editedSealed, err := EditS3Destination(cipher, 5, string(plaintext), sealed, S3Edit{MaxUploadBytes: &limit})
	if err != nil {
		t.Fatal(err)
	}
	edit, accessKey, temporary, err := ResolveS3Details(cipher, 5, settingsJSON, editedSealed)
	if err != nil {
		t.Fatal(err)
	}
	if edit.MaxUploadBytes != limit || !edit.DirectDownload || edit.Endpoint != settings.Endpoint {
		t.Fatalf("edited settings = %#v", edit)
	}
	if accessKey != "key" || !temporary {
		t.Fatalf("credentials changed: %q temporary=%v", accessKey, temporary)
	}
	if got := UploadLimit(settingsJSON); got != limit {
		t.Fatalf("stored upload limit = %d", got)
	}
	sealedPayload := openedS3Payload(t, cipher, 5, editedSealed)
	if sealedPayload.Settings != edit {
		t.Fatalf("sealed settings = %#v, want %#v", sealedPayload.Settings, edit)
	}

	zero := int64(0)
	clearedJSON, clearedSealed, err := EditS3Destination(cipher, 5, settingsJSON, editedSealed, S3Edit{MaxUploadBytes: &zero})
	if err != nil {
		t.Fatal(err)
	}
	if got := UploadLimit(clearedJSON); got != 0 {
		t.Fatalf("cleared upload limit = %d", got)
	}
	if cleared, _, _, err := ResolveS3Details(cipher, 5, clearedJSON, clearedSealed); err != nil || cleared.MaxUploadBytes != 0 {
		t.Fatalf("cleared settings = %#v, %v", cleared, err)
	}

	unchangedJSON, unchangedSealed, err := EditS3Destination(cipher, 5, clearedJSON, clearedSealed, S3Edit{})
	if err != nil || unchangedJSON != clearedJSON {
		t.Fatalf("empty edit changed settings: %q %v", unchangedJSON, err)
	}
	if _, _, _, err := ResolveS3Details(cipher, 5, unchangedJSON, unchangedSealed); err != nil {
		t.Fatalf("empty edit left unreadable credentials: %v", err)
	}
}

func TestEditS3DestinationUpgradesLegacyPayloadWithoutTheLimit(t *testing.T) {
	cipher := newTestCredentialCipher(t, 3)
	settings := S3Settings{Bucket: "files", Region: "us-east-1", Endpoint: "https://s3.example.com", AddressingStyle: "path"}
	credentials := S3Credentials{AccessKeyID: "key", SecretAccessKey: "secret"}
	payload, err := json.Marshal(S3CredentialPayload{Settings: settings, Credentials: credentials})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := cipher.Seal(8, "s3", payload)
	if err != nil {
		t.Fatal(err)
	}
	const legacySettings = `{"bucket":"files","region":"us-east-1","endpoint":"https://s3.example.com","addressing_style":"path","skip_tls_verify":false}`

	limit := int64(4096)
	settingsJSON, editedSealed, err := EditS3Destination(cipher, 8, legacySettings, sealed, S3Edit{MaxUploadBytes: &limit})
	if err != nil {
		t.Fatal(err)
	}
	edit, _, _, err := ResolveS3Details(cipher, 8, settingsJSON, editedSealed)
	if err != nil || edit.MaxUploadBytes != limit {
		t.Fatalf("legacy upgrade = %#v, %v", edit, err)
	}
	if UploadLimit(legacySettings) != 0 {
		t.Fatal("legacy settings must read as unlimited before the edit")
	}
	if sealedPayload := openedS3Payload(t, cipher, 8, editedSealed); sealedPayload.Settings != edit {
		t.Fatalf("sealed settings = %#v, want %#v", sealedPayload.Settings, edit)
	}
}

func openedS3Payload(t *testing.T, cipher *CredentialCipher, connectionID int64, sealed []byte) S3CredentialPayload {
	t.Helper()
	plaintext, err := cipher.Open(connectionID, "s3", sealed)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(plaintext)
	var payload S3CredentialPayload
	if err := json.Unmarshal(plaintext, &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func TestEditS3DestinationPersistsDirectUploadInBothCopies(t *testing.T) {
	cipher := newTestCredentialCipher(t, 11)
	settings := S3Settings{
		Bucket: "files", Region: "us-east-1", Endpoint: "https://s3.example.com",
		AddressingStyle: "path", DirectDownload: true, MaxUploadBytes: 4096,
	}
	credentials := S3Credentials{AccessKeyID: "key", SecretAccessKey: "secret"}
	payload, err := json.Marshal(S3CredentialPayload{Settings: settings, Credentials: credentials})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := cipher.Seal(11, "s3", payload)
	if err != nil {
		t.Fatal(err)
	}
	plaintext, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}

	enabled := true
	settingsJSON, editedSealed, err := EditS3Destination(cipher, 11, string(plaintext), sealed, S3Edit{DirectUpload: &enabled})
	if err != nil {
		t.Fatal(err)
	}
	edit, accessKey, _, err := ResolveS3Details(cipher, 11, settingsJSON, editedSealed)
	if err != nil {
		t.Fatal(err)
	}
	if !edit.DirectUpload || !edit.DirectDownload || edit.MaxUploadBytes != 4096 || edit.Endpoint != settings.Endpoint {
		t.Fatalf("edited settings = %#v", edit)
	}
	if accessKey != "key" {
		t.Fatalf("access key = %q", accessKey)
	}
	if sealedPayload := openedS3Payload(t, cipher, 11, editedSealed); sealedPayload.Settings != edit {
		t.Fatalf("sealed settings = %#v, want %#v", sealedPayload.Settings, edit)
	}

	disabled := false
	clearedJSON, clearedSealed, err := EditS3Destination(cipher, 11, settingsJSON, editedSealed, S3Edit{DirectUpload: &disabled})
	if err != nil {
		t.Fatal(err)
	}
	cleared, _, _, err := ResolveS3Details(cipher, 11, clearedJSON, clearedSealed)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.DirectUpload {
		t.Fatal("direct upload stayed enabled after an explicit false")
	}
	if cleared.MaxUploadBytes != 4096 || !cleared.DirectDownload {
		t.Fatalf("unrelated settings changed: %#v", cleared)
	}
}
