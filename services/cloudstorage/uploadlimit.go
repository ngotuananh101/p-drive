package cloudstorage

import "encoding/json"

// MaxUploadObjectBytes is the provider object-size ceiling used by the
// S3-compatible stream transports and reservation validation. It is a finite
// request bound, not a pDrive total-size or per-connection policy.
const MaxUploadObjectBytes int64 = 5 << 40

// DirectUploadEnabled reads the direct_upload preference from a connection
// settings JSON string. Only an explicit JSON boolean true enables it; missing,
// malformed, or non-boolean values keep the default-off behavior.
func DirectUploadEnabled(settings string) bool {
	var configuration S3Settings
	if json.Unmarshal([]byte(settings), &configuration) != nil {
		return false
	}
	return configuration.DirectUpload
}
