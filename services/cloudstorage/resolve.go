package cloudstorage

import (
	"encoding/json"
	"errors"
	"time"
)

var ErrReconnect = errors.New("cloud connection requires authorization")

// ResolveFiles opens a driver using the settings and credentials of an owned connection.
func ResolveFiles(cipher *CredentialCipher, connectionID int64, provider, settings string, encrypted []byte, expiresAt *time.Time) (*Files, error) {
	if provider != "s3" {
		return ResolveOAuth(cipher, connectionID, provider, encrypted, expiresAt)
	}
	if expiresAt != nil && !expiresAt.After(time.Now()) {
		return nil, ErrReconnect
	}
	client, err := ResolveS3(cipher, connectionID, settings, encrypted)
	if err != nil {
		return nil, err
	}
	return NewFiles(connectionID, client)
}

// S3CredentialPayload protects the destination along with its keys. Plain
// settings are useful as metadata but cannot independently redirect requests.
type S3CredentialPayload struct {
	Settings    S3Settings    `json:"settings"`
	Credentials S3Credentials `json:"credentials"`
}

// S3Edit changes a stored destination without exposing credential material.
// Nil fields keep the stored value.
type S3Edit struct {
	Credentials    *S3Credentials
	DirectDownload *bool
	DirectUpload   *bool
	MaxUploadBytes *int64
}

// EditS3Destination applies edit to the stored destination and returns the new
// plaintext settings and a re-sealed credential payload. Both copies of the
// settings must stay identical for the connection to remain readable.
func EditS3Destination(cipher *CredentialCipher, connectionID int64, settings string, encrypted []byte, edit S3Edit) (string, []byte, error) {
	stored, err := openS3Credentials(cipher, connectionID, settings, encrypted)
	if err != nil {
		return "", nil, err
	}
	if edit.Credentials != nil {
		stored.Credentials = *edit.Credentials
	}
	if edit.DirectDownload != nil {
		stored.Settings.DirectDownload = *edit.DirectDownload
	}
	if edit.DirectUpload != nil {
		stored.Settings.DirectUpload = *edit.DirectUpload
	}
	if edit.MaxUploadBytes != nil {
		stored.Settings.MaxUploadBytes = *edit.MaxUploadBytes
	}
	settingsJSON, err := json.Marshal(stored.Settings)
	if err != nil {
		return "", nil, err
	}
	payload, err := json.Marshal(stored)
	if err != nil {
		return "", nil, err
	}
	defer clear(payload)
	sealed, err := cipher.Seal(connectionID, "s3", payload)
	if err != nil {
		return "", nil, err
	}
	return string(settingsJSON), sealed, nil
}

func ResolveS3(cipher *CredentialCipher, connectionID int64, settings string, encrypted []byte) (*S3Client, error) {
	stored, err := openS3Credentials(cipher, connectionID, settings, encrypted)
	if err != nil {
		return nil, err
	}
	client, err := NewS3Client(stored.Settings, stored.Credentials)
	if err != nil {
		return nil, ErrReconnect
	}
	return client, nil
}

// ResolveS3Details returns the exact persisted settings and the access key
// identifier without exposing the rest of the credentials object.
func ResolveS3Details(cipher *CredentialCipher, connectionID int64, settings string, encrypted []byte) (S3Settings, string, bool, error) {
	stored, err := openS3Credentials(cipher, connectionID, settings, encrypted)
	if err != nil {
		return S3Settings{}, "", false, err
	}
	if _, err := NewS3Client(stored.Settings, stored.Credentials); err != nil {
		return S3Settings{}, "", false, ErrReconnect
	}
	return stored.Settings, stored.Credentials.AccessKeyID, stored.Credentials.SessionToken != "", nil
}

func openS3Credentials(cipher *CredentialCipher, connectionID int64, settings string, encrypted []byte) (S3CredentialPayload, error) {
	if cipher == nil || len(encrypted) == 0 {
		return S3CredentialPayload{}, ErrReconnect
	}
	var configuration S3Settings
	if json.Unmarshal([]byte(settings), &configuration) != nil {
		return S3CredentialPayload{}, ErrReconnect
	}
	payload, err := cipher.Open(connectionID, "s3", encrypted)
	if err != nil {
		return S3CredentialPayload{}, ErrReconnect
	}
	defer clear(payload)
	var stored S3CredentialPayload
	if json.Unmarshal(payload, &stored) != nil || stored.Settings != configuration {
		return S3CredentialPayload{}, ErrReconnect
	}
	return stored, nil
}

type OAuthCredential struct {
	AccessToken string `json:"access_token"`
}

// ResolveOAuth opens an existing OAuth connection. Provider registration,
// token rotation, and S3 network configuration are separate concerns.
func ResolveOAuth(cipher *CredentialCipher, connectionID int64, provider string, encrypted []byte, expiresAt *time.Time) (*Files, error) {
	if provider == "s3" {
		return nil, ErrUnsupported
	}
	if cipher == nil || len(encrypted) == 0 || (expiresAt != nil && !expiresAt.After(time.Now())) {
		return nil, ErrReconnect
	}
	payload, err := cipher.Open(connectionID, provider, encrypted)
	if err != nil {
		return nil, ErrReconnect
	}
	defer clear(payload)
	var token OAuthCredential
	if json.Unmarshal(payload, &token) != nil || token.AccessToken == "" {
		return nil, ErrReconnect
	}
	var driver Driver
	switch provider {
	case "google":
		driver, err = NewGoogleDriver(nil, token.AccessToken)
	case "onedrive":
		driver, err = NewOneDrive(token.AccessToken, nil)
	case "dropbox":
		driver, err = NewDropboxDriver(token.AccessToken, nil)
	default:
		return nil, ErrUnsupported
	}
	if err != nil {
		return nil, ErrReconnect
	}
	return NewFiles(connectionID, driver)
}
