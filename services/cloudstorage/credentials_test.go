package cloudstorage

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func TestNewCredentialCipherDerivesFromLaravelAppKey(t *testing.T) {
	for _, size := range []int{16, 32} {
		raw := strings.Repeat("K", size)
		writer, err := NewCredentialCipher("base64:" + base64.StdEncoding.EncodeToString([]byte(raw)))
		if err != nil {
			t.Fatal(err)
		}
		reader, err := NewCredentialCipher(raw)
		if err != nil {
			t.Fatal(err)
		}
		sealed, err := writer.Seal(42, "google", []byte("credential"))
		if err != nil {
			t.Fatal(err)
		}
		plain, err := reader.Open(42, "google", sealed)
		if err != nil || string(plain) != "credential" {
			t.Fatalf("raw and encoded keys disagree: %v", err)
		}
	}
	for _, input := range []string{"", "base64:*", "base64:" + base64.StdEncoding.EncodeToString(make([]byte, 24)), strings.Repeat("K", 31)} {
		if c, err := NewCredentialCipher(input); err == nil || c != nil {
			t.Fatal("accepted invalid APP_KEY")
		}
	}
}
func TestCredentialCipherRoundTrip(t *testing.T) {
	c := newTestCredentialCipher(t, 1)
	reader := newTestCredentialCipher(t, 1)
	const connectionID int64 = 1<<40 + 42
	const provider = "google"

	for name, plaintext := range map[string][]byte{
		"binary": {0, 0xfe, 0xff, 'a', 0},
		"empty":  {},
	} {
		t.Run(name, func(t *testing.T) {
			first, err := c.Seal(connectionID, provider, plaintext)
			if err != nil {
				t.Fatal(err)
			}
			second, err := c.Seal(connectionID, provider, plaintext)
			if err != nil {
				t.Fatal(err)
			}
			if len(first) != 1+12+len(plaintext)+16 || first[0] != 2 {
				t.Fatal("invalid v2 envelope layout")
			}
			if bytes.Equal(first[1:13], second[1:13]) {
				t.Fatal("repeated seal reused the nonce")
			}
			for _, envelope := range [][]byte{first, second} {
				opened, err := reader.Open(connectionID, provider, envelope)
				if err != nil || !bytes.Equal(opened, plaintext) {
					t.Fatalf("round trip failed: %v", err)
				}
			}
		})
	}
}

func TestCredentialCipherRejectsWrongBindingOrKey(t *testing.T) {
	c := newTestCredentialCipher(t, 1)
	envelope, err := c.Seal(42, "google", []byte("credential"))
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name         string
		cipher       *CredentialCipher
		connectionID int64
		provider     string
	}{
		{"connection", c, 1<<40 + 42, "google"},
		{"provider", c, 42, "dropbox"},
		{"provider case", c, 42, "Google"},
		{"provider whitespace", c, 42, "google "},
		{"key", newTestCredentialCipher(t, 2), 42, "google"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if plaintext, err := tt.cipher.Open(tt.connectionID, tt.provider, envelope); err == nil || plaintext != nil {
				t.Fatal("returned plaintext without authenticating the key and binding")
			}
		})
	}
}

func TestCredentialCipherRejectsInvalidBinding(t *testing.T) {
	c := newTestCredentialCipher(t, 1)
	envelope, err := c.Seal(42, "google", []byte("credential"))
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name         string
		connectionID int64
		provider     string
	}{
		{"zero ID", 0, "google"},
		{"negative ID", -1, "google"},
		{"empty provider", 42, ""},
		{"blank provider", 42, " \t"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if sealed, err := c.Seal(tt.connectionID, tt.provider, nil); err == nil || sealed != nil {
				t.Fatal("sealed with invalid binding")
			}
			if plaintext, err := c.Open(tt.connectionID, tt.provider, envelope); err == nil || plaintext != nil {
				t.Fatal("opened with invalid binding")
			}
		})
	}
}

func TestCredentialCipherRejectsCorruptEnvelope(t *testing.T) {
	c := newTestCredentialCipher(t, 1)
	envelope, err := c.Seal(42, "s3", []byte("credential"))
	if err != nil {
		t.Fatal(err)
	}

	for n := range len(envelope) {
		if plaintext, err := c.Open(42, "s3", envelope[:n]); err == nil || plaintext != nil {
			t.Fatalf("opened truncated envelope of length %d", n)
		}
	}
	for name, index := range map[string]int{
		"version":    0,
		"nonce":      1,
		"ciphertext": 13,
		"tag":        len(envelope) - 1,
	} {
		t.Run(name, func(t *testing.T) {
			corrupt := bytes.Clone(envelope)
			corrupt[index] ^= 0x01
			if plaintext, err := c.Open(42, "s3", corrupt); err == nil || plaintext != nil {
				t.Fatal("opened corrupted envelope")
			}
		})
	}
}

func newTestCredentialCipher(t *testing.T, keyByte byte) *CredentialCipher {
	t.Helper()
	c, err := NewCredentialCipher("base64:" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{keyByte}, 32)))
	if err != nil {
		t.Fatalf("create credential cipher: %v", err)
	}
	return c
}
