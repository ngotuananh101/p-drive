package cloudstorage

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestS3CredentialsBindSettingsAndConnection(t *testing.T) {
	cipher := newTestCredentialCipher(t, 7)
	settings := S3Settings{Bucket: "project-files", Region: "auto", Endpoint: "https://objects.example.com", AddressingStyle: "path"}
	creds := S3Credentials{AccessKeyID: "demo-key", SecretAccessKey: "demo-secret", SessionToken: "demo-token"}
	plaintext, err := json.Marshal(S3CredentialPayload{Settings: settings, Credentials: creds})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := cipher.Seal(3, "s3", plaintext)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	client, err := ResolveS3(cipher, 3, string(metadata), sealed)
	if err != nil || client.Settings() != settings {
		t.Fatalf("resolve valid settings: %v", err)
	}
	for _, tt := range []struct {
		id   int64
		json string
	}{
		{4, string(metadata)},
		{3, strings.ReplaceAll(string(metadata), "objects.example.com", "elsewhere.example.com")},
		{3, strings.ReplaceAll(string(metadata), "project-files", "another-bucket")},
		{3, strings.ReplaceAll(string(metadata), "auto", "us-east-1")},
		{3, strings.ReplaceAll(string(metadata), "path", "virtual")},
	} {
		if c, err := ResolveS3(cipher, tt.id, tt.json, sealed); c != nil || !errors.Is(err, ErrReconnect) {
			t.Fatalf("accepted modified settings or wrong connection: %v", err)
		}
	}
}
