package uploads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"

	"app/services/cloudstorage"
)

// ErrUnsupportedChunkProvider reports a connection whose provider has no chunk
// stream transport. It is definitive: retrying the same connection cannot
// change the answer, so chunk bytes must not be accepted for it.
var ErrUnsupportedChunkProvider = errors.New("chunk uploads are unsupported for this provider")

// ChunkConnection is the owned connection and its current stored credential
// material, which is all a chunk stream transport needs. It never leaves the
// builder.
type ChunkConnection struct {
	ID                  int64
	UserID              int64
	Provider            string
	Status              string
	Settings            string
	EncryptedPayload    []byte
	CredentialExpiresAt *time.Time
}

// ChunkConnectionReader loads the owned connection for the chunk transfer
// worker. Production reads the database; tests inject a fake and never touch a
// database. It returns the current stored credential payload rather than the
// intake snapshot: the snapshot pins the destination, credentials are always
// resolved from the current row.
type ChunkConnectionReader interface {
	OwnedConnection(ctx context.Context, userID, connectionID int64) (ChunkConnection, error)
}

// ChunkTransportBuilder implements ChunkStreamTransportBuilder for the chunk
// transfer worker. It selects the existing provider stream adapter by the
// connection's provider and constructs its client from the stored credential
// payload: S3 through ResolveS3 and Google Drive through the sealed OAuth
// token. Every other provider is a definitive unsupported-provider error.
//
// Building performs no provider I/O. The client constructors are fields so
// tests can supply provider clients that record calls and prove that building
// only constructs them. The returned transport is written only by the worker.
type ChunkTransportBuilder struct {
	cipher      *cloudstorage.CredentialCipher
	connections ChunkConnectionReader
	s3          func(ctx context.Context, connectionID int64, settings string, encrypted []byte) (S3StreamClient, error)
	google      func(ctx context.Context, connectionID int64, provider string, encrypted []byte) (GoogleStreamClient, error)
	now         func(context.Context) time.Time
}

var _ ChunkStreamTransportBuilder = (*ChunkTransportBuilder)(nil)

// NewChunkTransportBuilder returns the production transport builder. The cipher
// is the same cloud credential cipher the legacy proxy path uses; opening a
// connection's credential payload is the only credential work it performs.
func NewChunkTransportBuilder(cipher *cloudstorage.CredentialCipher, connections ChunkConnectionReader) (*ChunkTransportBuilder, error) {
	if cipher == nil {
		return nil, errors.New("chunk transport builder requires the cloud credential cipher")
	}
	if connections == nil {
		return nil, errors.New("chunk transport builder requires a chunk connection reader")
	}
	builder := &ChunkTransportBuilder{cipher: cipher, connections: connections, now: date.Now}
	builder.s3 = func(_ context.Context, connectionID int64, settings string, encrypted []byte) (S3StreamClient, error) {
		return cloudstorage.ResolveS3(cipher, connectionID, settings, encrypted)
	}
	builder.google = func(_ context.Context, connectionID int64, provider string, encrypted []byte) (GoogleStreamClient, error) {
		return chunkGoogleStreamClient(cipher, connectionID, provider, encrypted)
	}

	return builder, nil
}

// Stream returns the provider stream transport for one owned connection. It
// loads the connection, rejects any connection that is not the owner's active
// one with unexpired credentials, and builds the adapter without a provider
// call. A missing or malformed credential payload is a definitive error, not a
// panic.
func (b *ChunkTransportBuilder) Stream(ctx context.Context, userID, connectionID int64) (StreamTransport, error) {
	if b == nil || b.cipher == nil || b.connections == nil || b.s3 == nil || b.google == nil {
		return nil, errors.New("chunk transport builder is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	connection, err := b.connections.OwnedConnection(ctx, userID, connectionID)
	if err != nil {
		return nil, err
	}
	if connection.ID != connectionID || connection.UserID != userID {
		return nil, fmt.Errorf("%w: connection does not belong to the upload owner", ErrConnectionNotFound)
	}
	if connection.Status != "active" {
		return nil, ErrConnectionInactive
	}
	if expiresAt := connection.CredentialExpiresAt; expiresAt != nil && !expiresAt.After(b.clock(ctx)) {
		return nil, fmt.Errorf("%w: stored credentials expired at %v", ErrCredentialsExpired, expiresAt.UTC())
	}
	switch connection.Provider {
	case "s3":
		client, err := b.s3(ctx, connectionID, connection.Settings, connection.EncryptedPayload)
		if err != nil {
			return nil, err
		}
		if client == nil {
			return nil, errors.New("chunk transport builder built no s3 client")
		}

		return NewS3StreamTransport(client), nil
	case "google":
		client, err := b.google(ctx, connectionID, connection.Provider, connection.EncryptedPayload)
		if err != nil {
			return nil, err
		}
		if client == nil {
			return nil, errors.New("chunk transport builder built no google client")
		}

		return NewGoogleStreamTransport(client), nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedChunkProvider, connection.Provider)
	}
}

func (b *ChunkTransportBuilder) clock(ctx context.Context) time.Time {
	if b.now == nil {
		return date.Now(ctx)
	}

	return b.now(ctx)
}

// chunkGoogleStreamClient opens the sealed OAuth token and binds the existing
// Google stream client to it. OAuthCredential is the same token shape
// cloudstorage.ResolveOAuth reads for every OAuth connection.
func chunkGoogleStreamClient(cipher *cloudstorage.CredentialCipher, connectionID int64, provider string, encrypted []byte) (GoogleStreamClient, error) {
	if cipher == nil || len(encrypted) == 0 {
		return nil, cloudstorage.ErrReconnect
	}
	payload, err := cipher.Open(connectionID, provider, encrypted)
	if err != nil {
		return nil, cloudstorage.ErrReconnect
	}
	defer clear(payload)
	var token cloudstorage.OAuthCredential
	if json.Unmarshal(payload, &token) != nil || token.AccessToken == "" {
		return nil, cloudstorage.ErrReconnect
	}
	client, err := cloudstorage.NewGoogleStreamClient(&http.Client{}, token.AccessToken)
	if err != nil {
		return nil, cloudstorage.ErrReconnect
	}

	return client, nil
}

// PostgresChunkConnectionReader loads the owned connection and its current
// sealed credential payload. It stores no state and takes no lock: the chunk
// factory already validated the pinned destination under the connection lock.
type PostgresChunkConnectionReader struct{}

// NewPostgresChunkConnectionReader returns the production connection reader.
func NewPostgresChunkConnectionReader() ChunkConnectionReader {
	return PostgresChunkConnectionReader{}
}

var _ ChunkConnectionReader = PostgresChunkConnectionReader{}

const chunkConnectionQuery = `select c.id,c.user_id,c.provider,c.status,c.settings::text as settings,
 coalesce(k.encrypted_payload,''::bytea) as encrypted_payload,k.expires_at
 from cloud_connections c left join cloud_credentials k on k.connection_id=c.id
 where c.id=? and c.user_id=?`

type chunkConnectionRow struct {
	ID               int64
	UserID           int64
	Provider         string
	Status           string
	Settings         string
	EncryptedPayload []byte
	ExpiresAt        *time.Time
}

func (PostgresChunkConnectionReader) OwnedConnection(ctx context.Context, userID, connectionID int64) (ChunkConnection, error) {
	row, err := db.SelectOne[chunkConnectionRow](ctx, chunkConnectionQuery, connectionID, userID)
	if db.IsNotFound(err) {
		return ChunkConnection{}, ErrConnectionNotFound
	}
	if err != nil {
		return ChunkConnection{}, err
	}

	return ChunkConnection{
		ID:                  row.ID,
		UserID:              row.UserID,
		Provider:            row.Provider,
		Status:              row.Status,
		Settings:            row.Settings,
		EncryptedPayload:    row.EncryptedPayload,
		CredentialExpiresAt: row.ExpiresAt,
	}, nil
}
