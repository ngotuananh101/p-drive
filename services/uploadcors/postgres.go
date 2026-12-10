package uploadcors

import (
	"context"
	"time"

	"go.laravel.com/db"

	"app/services/cloudstorage"
)

// PostgresStore resolves owned S3 connections and locks the same
// cloud_connections row every other connection mutation uses.
type PostgresStore struct {
	cipher *cloudstorage.CredentialCipher
}

func NewPostgresStore(cipher *cloudstorage.CredentialCipher) Store {
	return PostgresStore{cipher: cipher}
}

type connectionRow struct {
	ID               int64
	Provider         string
	Status           string
	Settings         string
	EncryptedPayload []byte
	ExpiresAt        *time.Time
}

const connectionCORSQuery = `select c.id,c.provider,c.status,c.settings::text as settings,
 coalesce(k.encrypted_payload,''::bytea) as encrypted_payload,k.expires_at
 from cloud_connections c left join cloud_credentials k on k.connection_id=c.id`

func (s PostgresStore) ResolveOwned(ctx context.Context, userID, connectionID int64) (Connection, error) {
	row, err := db.SelectOne[connectionRow](ctx, connectionCORSQuery+`
 where c.id=? and c.user_id=?`, connectionID, userID)
	if db.IsNotFound(err) {
		return Connection{}, ErrConnectionNotFound
	}
	if err != nil {
		return Connection{}, err
	}

	return s.resolve(row)
}

func (s PostgresStore) WithConnectionLock(ctx context.Context, userID, connectionID int64, fn func(context.Context, Connection) error) error {
	return db.Transaction(ctx, func(ctx context.Context) error {
		row, err := db.SelectOne[connectionRow](ctx, connectionCORSQuery+`
 where c.id=? and c.user_id=? for update of c`, connectionID, userID)
		if db.IsNotFound(err) {
			return ErrConnectionNotFound
		}
		if err != nil {
			return err
		}
		connection, err := s.resolve(row)
		if err != nil {
			return err
		}

		return fn(ctx, connection)
	})
}

func (s PostgresStore) resolve(row connectionRow) (Connection, error) {
	if row.Provider != "s3" {
		return Connection{}, ErrUnsupportedProvider
	}
	if row.Status != "active" || (row.ExpiresAt != nil && !row.ExpiresAt.After(time.Now())) {
		return Connection{}, ErrConnectionInactive
	}
	if s.cipher == nil {
		return Connection{}, ErrConnectionUnavailable
	}
	client, err := cloudstorage.ResolveS3(s.cipher, row.ID, row.Settings, row.EncryptedPayload)
	if err != nil {
		return Connection{}, ErrConnectionUnavailable
	}

	return Connection{Provider: row.Provider, Status: row.Status, Client: client}, nil
}
