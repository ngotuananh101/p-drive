package cloudstorage

import "testing"

func TestDirectUploadEnabledReadsOnlyAnExplicitTrue(t *testing.T) {
	for _, tt := range []struct {
		settings string
		want     bool
	}{
		{settings: ``, want: false},
		{settings: `{}`, want: false},
		{settings: `{"direct_upload":false}`, want: false},
		{settings: `{"direct_upload":true}`, want: true},
		{settings: `{"direct_upload":true,"max_upload_bytes":1024}`, want: true},
		{settings: `not json`, want: false},
		{settings: `{"direct_upload":"true"}`, want: false},
	} {
		if got := DirectUploadEnabled(tt.settings); got != tt.want {
			t.Fatalf("DirectUploadEnabled(%q) = %v, want %v", tt.settings, got, tt.want)
		}
	}
}
