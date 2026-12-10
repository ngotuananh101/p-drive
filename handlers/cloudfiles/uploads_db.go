package cloudfiles

import (
	"context"
	"io/fs"

	"go.laravel.com/db"

	"app/services/cloudstorage"
	"app/services/uploads"
)

// NewDBUploadReader returns the production upload policy, parent, and item
// reader. It never reads credential material.
func NewDBUploadReader() UploadReader { return dbUploadReader{} }

type dbUploadReader struct{}

func (dbUploadReader) UploadPolicy(ctx context.Context, userID, connectionID int64) (UploadPolicy, error) {
	row, err := db.SelectOne[struct {
		Provider string
		Status   string
		Settings string
	}](ctx, `select provider,status,settings::text as settings
   from cloud_connections where id=? and user_id=?`, connectionID, userID)
	if db.IsNotFound(err) {
		return UploadPolicy{}, errConnectionNotFound
	}
	if err != nil {
		return UploadPolicy{}, err
	}
	return UploadPolicy{
		Provider: row.Provider, Status: row.Status,
		DirectUpload:   cloudstorage.DirectUploadEnabled(row.Settings),
		MaxUploadBytes: cloudstorage.UploadLimit(row.Settings),
	}, nil
}

func (dbUploadReader) ParentRef(ctx context.Context, connectionID, parentID int64) (string, error) {
	ref, err := db.SelectOne[string](ctx, `select provider_ref from cloud_items
   where id=? and connection_id=? and kind='folder'`, parentID, connectionID)
	if db.IsNotFound(err) {
		return "", fs.ErrNotExist
	}
	return ref, err
}

func (dbUploadReader) UploadedItem(ctx context.Context, userID, connectionID, itemID int64) (item, error) {
	row, err := db.SelectOne[item](ctx, `select i.id,i.parent_id,i.kind,i.name,i.mime_type,i.size_bytes,i.remote_modified_at,i.indexed_at
   from cloud_items i join cloud_connections c on c.id=i.connection_id
   where i.id=? and i.connection_id=? and c.user_id=? and i.kind='file'`, itemID, connectionID, userID)
	if db.IsNotFound(err) {
		return item{}, fs.ErrNotExist
	}
	return row, err
}

// NewDBRawUploadResolver returns the production resolver for the raw proxy
// body guard. The guard runs after authentication and before the body is read.
func NewDBRawUploadResolver() RawUploadResolver { return dbRawUploadResolver{}.Resolve }

type dbRawUploadResolver struct{}

func (dbRawUploadResolver) Resolve(ctx context.Context, userID, connectionID int64) (RawUploadDestination, error) {
	row, err := db.SelectOne[struct {
		Provider string
		Status   string
		Settings string
	}](ctx, `select provider,status,settings::text as settings
   from cloud_connections where id=? and user_id=?`, connectionID, userID)
	if db.IsNotFound(err) {
		return RawUploadDestination{}, ErrRawUploadNotFound
	}
	if err != nil {
		return RawUploadDestination{}, err
	}
	if row.Status != "active" {
		return RawUploadDestination{}, ErrRawUploadInactive
	}
	return RawUploadDestination{Provider: row.Provider, Settings: row.Settings}, nil
}

// indexUploadedItemQuery reconciles a completed upload with a row that a
// concurrent Browse may already have indexed for the same provider reference.
const indexUploadedItemQuery = `insert into cloud_items (connection_id,parent_id,provider_ref,kind,name,size_bytes,mime_type)
   values (?,?,?,'file',?,?,?)
   on conflict (connection_id,kind,provider_ref)
   do update set parent_id=excluded.parent_id,name=excluded.name,size_bytes=excluded.size_bytes,mime_type=excluded.mime_type,indexed_at=now()
   returning id`

func indexUploadedItem(ctx context.Context, reservation uploads.Reservation, object uploads.ObjectMetadata) (int64, error) {
	ref := object.ProviderRef
	if ref == "" {
		ref = reservation.DestinationRef
	}
	return db.SelectOne[int64](ctx, indexUploadedItemQuery,
		reservation.ConnectionID, reservation.ParentID, ref,
		reservation.Name, reservation.SizeBytes, reservation.ContentType)
}
