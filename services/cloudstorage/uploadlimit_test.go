package cloudstorage

import (
	"encoding/json"
	"testing"
)

func TestUploadLimitReadsLegacyAndInvalidSettingsAsUnlimited(t *testing.T) {
	cases := map[string]string{
		"legacy":         `{"bucket":"b","region":"us-east-1","endpoint":"https://s3.example.com","addressing_style":"virtual","skip_tls_verify":false}`,
		"empty object":   `{}`,
		"empty string":   "",
		"invalid json":   `not-json`,
		"string value":   `{"max_upload_bytes":"1024"}`,
		"fraction":       `{"max_upload_bytes":10.5}`,
		"negative":       `{"max_upload_bytes":-1}`,
		"oauth settings": `{"folder_id":"abc"}`,
		"null value":     `{"max_upload_bytes":null}`,
	}
	for name, settings := range cases {
		if got := UploadLimit(settings); got != 0 {
			t.Fatalf("%s: UploadLimit = %d, want 0 (unlimited)", name, got)
		}
	}
	if got := UploadLimit(`{"max_upload_bytes":1048576}`); got != 1048576 {
		t.Fatalf("explicit limit = %d", got)
	}
	if got := UploadLimit(`{"max_upload_bytes":0}`); got != 0 {
		t.Fatalf("explicit zero = %d", got)
	}
}

func TestSetUploadLimitMergesIntoAnyProviderSettings(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings string
		want     map[string]any
	}{
		{
			name:     "s3 legacy",
			settings: `{"bucket":"b","region":"us-east-1"}`,
			want:     map[string]any{"bucket": "b", "region": "us-east-1", "max_upload_bytes": float64(1024)},
		},
		{
			name:     "oauth",
			settings: `{"folder_id":"root"}`,
			want:     map[string]any{"folder_id": "root", "max_upload_bytes": float64(1024)},
		},
		{
			name:     "empty object",
			settings: `{}`,
			want:     map[string]any{"max_upload_bytes": float64(1024)},
		},
	} {
		got, err := SetUploadLimit(tc.settings, 1024)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(got), &decoded); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(decoded) != len(tc.want) {
			t.Fatalf("%s: settings = %s", tc.name, got)
		}
		for key, want := range tc.want {
			if decoded[key] != want {
				t.Fatalf("%s: %s = %v, want %v", tc.name, key, decoded[key], want)
			}
		}
	}
}

func TestSetUploadLimitPersistsAnExplicitZero(t *testing.T) {
	got, err := SetUploadLimit(`{"folder_id":"root","max_upload_bytes":2048}`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != `{"folder_id":"root","max_upload_bytes":0}` {
		t.Fatalf("settings = %s", got)
	}
}

func TestSetUploadLimitRejectsSettingsThatAreNotAnObject(t *testing.T) {
	for _, settings := range []string{`not-json`, `null`, `[]`, `"text"`} {
		if _, err := SetUploadLimit(settings, 1024); err == nil {
			t.Fatalf("%s: expected an error", settings)
		}
	}
}
