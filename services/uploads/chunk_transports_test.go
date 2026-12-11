package uploads

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"app/services/cloudstorage"
)

var (
	chunkTransportTestKey    = "0123456789abcdef0123456789abcdef"
	chunkTransportTestExpiry = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	chunkTransportTestNow    = time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
)

// The builder must cover exactly the providers that have a chunk stream
// adapter, construct it from the stored credential material, and never call the
// provider while building.
func TestChunkTransportBuilderBuildsS3FromStoredCredentials(t *testing.T) {
	settings := cloudstorage.S3Settings{Bucket: "pdrive-chunk-test", Region: "us-east-1", AddressingStyle: "path"}
	settingsJSON, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	sealed := sealChunkTestCredentials(t, "s3", 7, cloudstorage.S3CredentialPayload{
		Settings: settings,
		Credentials: cloudstorage.S3Credentials{
			AccessKeyID:     "AKIAIOSFODNN7EXAMPLE",
			SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		},
	})
	reader := &chunkConnectionReaderFake{connection: ChunkConnection{
		ID: 7, UserID: 42, Provider: "s3", Status: "active",
		Settings: string(settingsJSON), EncryptedPayload: sealed,
		CredentialExpiresAt: &chunkTransportTestExpiry,
	}}
	builder := newChunkTransportTestBuilder(t, reader)

	transport, err := builder.Stream(context.Background(), 42, 7)
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	if reader.calls != 1 {
		t.Fatalf("Stream() loaded the connection %d times, want once", reader.calls)
	}
	if _, ok := transport.(*S3StreamTransport); !ok {
		t.Fatalf("Stream() transport = %T, want the S3 stream adapter", transport)
	}
	if transport.Kind() != TransportProxy {
		t.Fatalf("Stream() kind = %q, want proxy", transport.Kind())
	}
}

func TestChunkTransportBuilderBuildsGoogleFromStoredCredentials(t *testing.T) {
	sealed := sealChunkTestCredentials(t, "google", 7, cloudstorage.OAuthCredential{AccessToken: "ya29.chunkTransportAccessToken"})
	reader := &chunkConnectionReaderFake{connection: ChunkConnection{
		ID: 7, UserID: 42, Provider: "google", Status: "active",
		Settings: "{}", EncryptedPayload: sealed, CredentialExpiresAt: &chunkTransportTestExpiry,
	}}
	builder := newChunkTransportTestBuilder(t, reader)

	transport, err := builder.Stream(context.Background(), 42, 7)
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	if _, ok := transport.(*GoogleStreamTransport); !ok {
		t.Fatalf("Stream() transport = %T, want the Google stream adapter", transport)
	}
	if transport.Kind() != TransportProxy {
		t.Fatalf("Stream() kind = %q, want proxy", transport.Kind())
	}
}

func TestChunkTransportBuilderRejectsUnsupportedProvider(t *testing.T) {
	reader := &chunkConnectionReaderFake{connection: ChunkConnection{
		ID: 7, UserID: 42, Provider: "onedrive", Status: "active", Settings: "{}",
		CredentialExpiresAt: &chunkTransportTestExpiry,
	}}
	builder := newChunkTransportTestBuilder(t, reader)

	if _, err := builder.Stream(context.Background(), 42, 7); !errors.Is(err, ErrUnsupportedChunkProvider) {
		t.Fatalf("Stream() error = %v, want the unsupported-provider sentinel", err)
	}
}

// Missing, malformed, or mis-bound credential payloads are definitive errors:
// the builder must fail closed rather than return a transport that cannot write.
func TestChunkTransportBuilderRejectsUnreadableCredentials(t *testing.T) {
	otherSettings, err := json.Marshal(cloudstorage.S3Settings{Bucket: "other-bucket", Region: "us-east-1"})
	if err != nil {
		t.Fatalf("marshal other settings: %v", err)
	}
	cipher := chunkTransportTestCipher(t)
	mismatched, err := json.Marshal(cloudstorage.S3CredentialPayload{
		Settings:    cloudstorage.S3Settings{Bucket: "sealed-bucket", Region: "us-east-1"},
		Credentials: cloudstorage.S3Credentials{AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"},
	})
	if err != nil {
		t.Fatalf("marshal mismatched payload: %v", err)
	}
	tests := []struct {
		name     string
		provider string
		settings string
		sealed   func() []byte
	}{
		{name: "s3 missing payload", provider: "s3", settings: "{}"},
		{name: "s3 malformed payload", provider: "s3", settings: "{}", sealed: func() []byte {
			return sealChunkTestRaw(t, cipher, "s3", 7, []byte("not a credential payload"))
		}},
		{name: "s3 settings do not match the sealed destination", provider: "s3", settings: string(otherSettings), sealed: func() []byte {
			return sealChunkTestRaw(t, cipher, "s3", 7, mismatched)
		}},
		{name: "google missing payload", provider: "google", settings: "{}"},
		{name: "google malformed token", provider: "google", settings: "{}", sealed: func() []byte {
			return sealChunkTestRaw(t, cipher, "google", 7, []byte("{}"))
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			connection := ChunkConnection{
				ID: 7, UserID: 42, Provider: test.provider, Status: "active",
				Settings: test.settings, CredentialExpiresAt: &chunkTransportTestExpiry,
			}
			if test.sealed != nil {
				connection.EncryptedPayload = test.sealed()
			}
			reader := &chunkConnectionReaderFake{connection: connection}
			builder := newChunkTransportTestBuilder(t, reader)

			if _, err := builder.Stream(context.Background(), 42, 7); !errors.Is(err, cloudstorage.ErrReconnect) {
				t.Fatalf("Stream() error = %v, want the definitive reconnect sentinel", err)
			}
		})
	}
}

// Building constructs the provider client but must not touch the provider: the
// fake clients record every call and none may happen while building.
func TestChunkTransportBuilderBuildDoesNotCallTheProvider(t *testing.T) {
	t.Run("s3", func(t *testing.T) {
		client := &chunkS3StreamClientFake{}
		var constructorCalls int
		var gotConnectionID int64
		var gotEncrypted []byte
		reader := &chunkConnectionReaderFake{connection: ChunkConnection{
			ID: 7, UserID: 42, Provider: "s3", Status: "active", Settings: "settings",
			EncryptedPayload: []byte("sealed"), CredentialExpiresAt: &chunkTransportTestExpiry,
		}}
		builder := newChunkTransportTestBuilder(t, reader)
		builder.s3 = func(_ context.Context, connectionID int64, settings string, encrypted []byte) (S3StreamClient, error) {
			constructorCalls++
			gotConnectionID = connectionID
			gotEncrypted = encrypted

			return client, nil
		}

		transport, err := builder.Stream(context.Background(), 42, 7)
		if err != nil {
			t.Fatalf("Stream() error = %v", err)
		}
		if constructorCalls != 1 || gotConnectionID != 7 || string(gotEncrypted) != "sealed" {
			t.Fatalf("constructor calls = %d, connection = %d, payload = %q, want one call with the stored payload", constructorCalls, gotConnectionID, gotEncrypted)
		}
		if transport == nil || transport.Kind() != TransportProxy {
			t.Fatalf("Stream() transport = %#v, want a proxy transport", transport)
		}
		if client.calls != 0 {
			t.Fatalf("builder made %d provider calls, want none", client.calls)
		}
	})

	t.Run("google", func(t *testing.T) {
		client := &chunkGoogleStreamClientFake{}
		var constructorCalls int
		reader := &chunkConnectionReaderFake{connection: ChunkConnection{
			ID: 7, UserID: 42, Provider: "google", Status: "active", Settings: "{}",
			EncryptedPayload: []byte("sealed"), CredentialExpiresAt: &chunkTransportTestExpiry,
		}}
		builder := newChunkTransportTestBuilder(t, reader)
		builder.google = func(_ context.Context, connectionID int64, provider string, encrypted []byte) (GoogleStreamClient, error) {
			constructorCalls++

			return client, nil
		}

		transport, err := builder.Stream(context.Background(), 42, 7)
		if err != nil {
			t.Fatalf("Stream() error = %v", err)
		}
		if constructorCalls != 1 {
			t.Fatalf("constructor calls = %d, want one", constructorCalls)
		}
		if transport == nil || transport.Kind() != TransportProxy {
			t.Fatalf("Stream() transport = %#v, want a proxy transport", transport)
		}
		if client.calls != 0 {
			t.Fatalf("builder made %d provider calls, want none", client.calls)
		}
	})
}

func TestChunkTransportBuilderRejectsUnusableConnection(t *testing.T) {
	expired := chunkTransportTestNow.Add(-time.Hour)
	tests := []struct {
		name       string
		connection ChunkConnection
		readErr    error
		want       error
	}{
		{name: "reader failure", readErr: ErrConnectionNotFound, want: ErrConnectionNotFound},
		{name: "wrong owner", connection: ChunkConnection{ID: 7, UserID: 9, Provider: "s3", Status: "active"}, want: ErrConnectionNotFound},
		{name: "inactive", connection: ChunkConnection{ID: 7, UserID: 42, Provider: "s3", Status: "error"}, want: ErrConnectionInactive},
		{name: "expired credentials", connection: ChunkConnection{
			ID: 7, UserID: 42, Provider: "s3", Status: "active", CredentialExpiresAt: &expired,
		}, want: ErrCredentialsExpired},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reader := &chunkConnectionReaderFake{connection: test.connection, err: test.readErr}
			builder := newChunkTransportTestBuilder(t, reader)
			builder.now = func(context.Context) time.Time { return chunkTransportTestNow }

			if _, err := builder.Stream(context.Background(), 42, 7); !errors.Is(err, test.want) {
				t.Fatalf("Stream() error = %v, want %v", err, test.want)
			}
		})
	}
}

func chunkTransportTestCipher(t *testing.T) *cloudstorage.CredentialCipher {
	t.Helper()

	cipher, err := cloudstorage.NewCredentialCipher("base64:" + base64.StdEncoding.EncodeToString([]byte(chunkTransportTestKey)))
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	return cipher
}

func sealChunkTestCredentials(t *testing.T, provider string, connectionID int64, payload any) []byte {
	t.Helper()

	plaintext, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal credentials: %v", err)
	}

	return sealChunkTestRaw(t, chunkTransportTestCipher(t), provider, connectionID, plaintext)
}

func sealChunkTestRaw(t *testing.T, cipher *cloudstorage.CredentialCipher, provider string, connectionID int64, plaintext []byte) []byte {
	t.Helper()

	sealed, err := cipher.Seal(connectionID, provider, plaintext)
	if err != nil {
		t.Fatalf("Seal() error = %v", err)
	}

	return sealed
}

func newChunkTransportTestBuilder(t *testing.T, reader ChunkConnectionReader) *ChunkTransportBuilder {
	t.Helper()

	builder, err := NewChunkTransportBuilder(chunkTransportTestCipher(t), reader)
	if err != nil {
		t.Fatalf("NewChunkTransportBuilder() error = %v", err)
	}
	builder.now = func(context.Context) time.Time { return chunkTransportTestNow }

	return builder
}

type chunkConnectionReaderFake struct {
	connection ChunkConnection
	err        error
	calls      int
}

func (f *chunkConnectionReaderFake) OwnedConnection(context.Context, int64, int64) (ChunkConnection, error) {
	f.calls++

	return f.connection, f.err
}

// chunkS3StreamClientFake records every provider call so a test can prove none
// happened while building.
type chunkS3StreamClientFake struct{ calls int }

func (f *chunkS3StreamClientFake) BeginMultipartUpload(context.Context, string, string, map[string]string) (string, error) {
	f.calls++

	return "", nil
}

func (f *chunkS3StreamClientFake) PresignUploadPart(string, string, int, int64, time.Time, time.Duration) (string, error) {
	f.calls++

	return "", nil
}

func (f *chunkS3StreamClientFake) ListMultipartParts(context.Context, string, string) ([]cloudstorage.S3MultipartPart, error) {
	f.calls++

	return nil, nil
}

func (f *chunkS3StreamClientFake) CompleteMultipartUpload(context.Context, string, string, []cloudstorage.S3MultipartPart) (cloudstorage.S3MultipartResult, error) {
	f.calls++

	return cloudstorage.S3MultipartResult{}, nil
}

func (f *chunkS3StreamClientFake) AbortMultipartUpload(context.Context, string, string) error {
	f.calls++

	return nil
}

func (f *chunkS3StreamClientFake) HeadMultipartObject(context.Context, string) (cloudstorage.S3MultipartObject, error) {
	f.calls++

	return cloudstorage.S3MultipartObject{}, nil
}

func (f *chunkS3StreamClientFake) UploadMultipartPart(context.Context, string, string, int, int64, io.Reader, time.Time) (cloudstorage.S3MultipartPart, error) {
	f.calls++

	return cloudstorage.S3MultipartPart{}, nil
}

func (f *chunkS3StreamClientFake) PutEmptyUpload(context.Context, string, string, map[string]string) error {
	f.calls++

	return nil
}

type chunkGoogleStreamClientFake struct{ calls int }

func (f *chunkGoogleStreamClientFake) ResolveRoot(context.Context) (string, error) {
	f.calls++

	return "", nil
}

func (f *chunkGoogleStreamClientFake) BeginResumableUpload(context.Context, string, string, string, int64, string) (cloudstorage.GoogleResumableSession, error) {
	f.calls++

	return cloudstorage.GoogleResumableSession{}, nil
}

func (f *chunkGoogleStreamClientFake) UploadResumableChunk(context.Context, cloudstorage.GoogleResumableSession, int64, int64, []byte) (cloudstorage.GoogleChunkResult, error) {
	f.calls++

	return cloudstorage.GoogleChunkResult{}, nil
}

func (f *chunkGoogleStreamClientFake) ReadGoogleObject(context.Context, string) (cloudstorage.GoogleObject, error) {
	f.calls++

	return cloudstorage.GoogleObject{}, nil
}

func (f *chunkGoogleStreamClientFake) FindGoogleObjectByNonce(context.Context, string) (cloudstorage.GoogleObject, error) {
	f.calls++

	return cloudstorage.GoogleObject{}, nil
}

var (
	_ S3StreamClient        = (*chunkS3StreamClientFake)(nil)
	_ GoogleStreamClient    = (*chunkGoogleStreamClientFake)(nil)
	_ ChunkConnectionReader = (*chunkConnectionReaderFake)(nil)
)
