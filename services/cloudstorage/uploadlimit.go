package cloudstorage

import (
	"encoding/json"
	"errors"
	"strings"
)

// MaxUploadObjectBytes is the provider object-size ceiling and the upper bound
// for a connection's max_upload_bytes setting.
const MaxUploadObjectBytes int64 = 5 << 40

// UploadLimit reads max_upload_bytes from a connection settings JSON string.
// Missing, malformed, or negative values mean no pDrive ceiling.
func UploadLimit(settings string) int64 {
	var configuration struct {
		MaxUploadBytes int64 `json:"max_upload_bytes"`
	}
	if json.Unmarshal([]byte(settings), &configuration) != nil || configuration.MaxUploadBytes < 0 {
		return 0
	}
	return configuration.MaxUploadBytes
}

// SetUploadLimit returns a provider-agnostic settings object with the transfer
// preference applied. Unrelated keys are preserved; an empty string is treated
// as an empty object.
func SetUploadLimit(settings string, limit int64) (string, error) {
	values := map[string]json.RawMessage{}
	if strings.TrimSpace(settings) != "" {
		if err := json.Unmarshal([]byte(settings), &values); err != nil {
			return "", err
		}
		if values == nil {
			return "", errors.New("cloudstorage: connection settings must be an object")
		}
	}
	encoded, err := json.Marshal(limit)
	if err != nil {
		return "", err
	}
	values["max_upload_bytes"] = encoded
	merged, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	return string(merged), nil
}
