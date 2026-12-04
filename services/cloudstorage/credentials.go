package cloudstorage

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

const credentialEnvelopeVersion byte = 2
const credentialKeyInfo = "pdrive/cloud-credentials/aes-256-gcm/v2"

// CredentialCipher protects credential bytes at rest. Construct it with NewCredentialCipher.
// A key must not be used to seal more than 2^32 messages across all instances.
type CredentialCipher struct {
	aead cipher.AEAD
}

// NewCredentialCipher derives a dedicated key from Laravel's configured APP_KEY.
func NewCredentialCipher(appKey string) (*CredentialCipher, error) {
	var rootKey []byte
	if encoded, ok := strings.CutPrefix(appKey, "base64:"); ok {
		var err error
		rootKey, err = base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, errors.New("APP_KEY is not valid base64")
		}
	} else {
		rootKey = []byte(appKey)
	}
	defer clear(rootKey)
	if len(rootKey) != 16 && len(rootKey) != 32 {
		return nil, errors.New("APP_KEY must contain 16 or 32 bytes to derive the cloud credential key")
	}
	key, err := hkdf.Key(sha256.New, rootKey, nil, credentialKeyInfo, 32)
	if err != nil {
		return nil, fmt.Errorf("derive cloud credential key: %w", err)
	}
	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create cloud credential AES cipher: %w", err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, fmt.Errorf("create cloud credential GCM cipher: %w", err)
	}
	return &CredentialCipher{aead: aead}, nil
}

// Seal returns a binary envelope: version, random nonce, ciphertext, and tag.
func (c *CredentialCipher) Seal(connectionID int64, provider string, plaintext []byte) ([]byte, error) {
	if c == nil || c.aead == nil {
		return nil, errors.New("cloud credential cipher is not initialized")
	}
	aad, err := credentialAAD(connectionID, provider)
	if err != nil {
		return nil, err
	}
	return c.aead.Seal([]byte{credentialEnvelopeVersion}, nil, plaintext, aad), nil
}

// Open authenticates the envelope and its connection and provider before returning credential bytes.
func (c *CredentialCipher) Open(connectionID int64, provider string, envelope []byte) ([]byte, error) {
	if c == nil || c.aead == nil {
		return nil, errors.New("cloud credential cipher is not initialized")
	}
	aad, err := credentialAAD(connectionID, provider)
	if err != nil {
		return nil, err
	}
	if len(envelope) < 1+c.aead.Overhead() {
		return nil, errors.New("truncated cloud credential envelope")
	}
	if envelope[0] != credentialEnvelopeVersion {
		return nil, errors.New("unsupported cloud credential envelope version")
	}
	plaintext, err := c.aead.Open(nil, nil, envelope[1:], aad)
	if err != nil {
		return nil, errors.New("cloud credential authentication failed")
	}
	return plaintext, nil
}

func credentialAAD(connectionID int64, provider string) ([]byte, error) {
	if connectionID <= 0 || strings.TrimSpace(provider) == "" {
		return nil, errors.New("cloud credentials require a positive connection ID and a nonblank provider")
	}

	// The fixed-width ID keeps the binding unambiguous without normalizing provider bytes.
	aad := append([]byte("pdrive/cloud-credentials\x00"), credentialEnvelopeVersion)
	aad = binary.BigEndian.AppendUint64(aad, uint64(connectionID))
	return append(aad, provider...), nil
}
