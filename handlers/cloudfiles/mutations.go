package cloudfiles

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/models"
	"app/services"
	"app/services/cloudstorage"
	"app/services/uploads"
)

type fileInput struct {
	Name     string      `json:"name"`
	ParentID *int64      `json:"parent_id"`
	File     *web.Upload `json:"file"`
}

type cloudMutation func(context.Context, *cloudstorage.Files, int64, fileInput) (int64, error)

func Upload(r *web.Request) *web.Response { return mutate(r, http.StatusCreated, createItem(false)) }
func CreateFolder(r *web.Request) *web.Response {
	return mutate(r, http.StatusCreated, createItem(true))
}
func Rename(r *web.Request) *web.Response { return changeItem(r, false) }
func Move(r *web.Request) *web.Response {
	if !r.IsJSON() {
		return web.Abort(http.StatusUnsupportedMediaType)
	}
	input, err := r.JSON[struct {
		Parent json.RawMessage `json:"parent_id"`
	}]()
	if err != nil {
		return web.Fail(err)
	}
	if len(input.Parent) == 0 {
		return web.Invalid("parent_id", "Specify a folder ID or null for root.")
	}
	return changeItem(r, true)
}

var errCloudInactive = errors.New("cloud connection not active")
var errProviderMutation = errors.New("provider mutation failed")
var errMissingFile = errors.New("file is required")

func mutate(r *web.Request, status int, apply cloudMutation) *web.Response {
	connectionID, err := r.PathInt("connection")
	if err != nil || connectionID <= 0 {
		return web.Abort(http.StatusNotFound)
	}
	input, err := r.Bind[fileInput]()
	if err != nil {
		return web.Fail(err)
	}
	if input.ParentID != nil && *input.ParentID <= 0 {
		return web.Invalid("parent_id", "Select a valid folder.")
	}
	userID := models.CurrentUser(r).ID
	ctx, cancel := context.WithTimeout(r, time.Minute)
	defer cancel()
	itemID, err := db.TransactionValue(ctx, func(ctx context.Context) (int64, error) {
		// Lock before opening credentials and hold through the index write. This
		// serializes writes on a connection and prevents deletion mid-operation.
		account, err := db.SelectOne[contentItem](ctx, `select c.provider,c.status,c.settings::text as settings,coalesce(k.encrypted_payload,''::bytea) as encrypted_payload,k.expires_at
   from cloud_connections c left join cloud_credentials k on k.connection_id=c.id
   where c.id=? and c.user_id=? for update of c`, connectionID, userID)
		if err != nil {
			return 0, err
		}
		if account.Status != "active" {
			return 0, errCloudInactive
		}
		// Proxy and direct uploads reserve their destination separately and must
		// never enter this generic mutation path; the reservation is their guard.
		if err := guardPendingUpload(ctx, connectionID); err != nil {
			return 0, err
		}
		files, err := cloudstorage.ResolveFiles(services.From(r).CloudCredentials, connectionID, account.Provider, account.Settings, account.EncryptedPayload, account.ExpiresAt)
		if err != nil {
			return 0, err
		}
		return apply(ctx, files, connectionID, input)
	})
	if err != nil {
		return mutationFailure(err)
	}
	return web.JSON(map[string]int64{"id": itemID}).WithStatus(status)
}

func mutationFailure(err error) *web.Response {
	switch {
	case errors.Is(err, uploads.ErrUploadPending):
		return pendingUploadFailure()
	case errors.Is(err, errMissingFile):
		return web.Invalid("file", "Choose a file to upload.")
	case errors.Is(err, cloudstorage.ErrInvalidName):
		return web.Invalid("name", "Enter a valid file name.")
	case errors.Is(err, cloudstorage.ErrInvalidTarget):
		return web.Invalid("parent_id", "Select a valid destination folder.")
	case errors.Is(err, cloudstorage.ErrS3Partial), errors.Is(err, cloudstorage.ErrS3CopySize):
		return s3MutationFailure(err)
	case errors.Is(err, cloudstorage.ErrConflict), errors.Is(err, errCloudInactive):
		return web.Abort(http.StatusConflict)
	case errors.Is(err, cloudstorage.ErrReconnect), errors.Is(err, cloudstorage.ErrUnsupported), errors.Is(err, errProviderMutation):
		return contentFailure(err)
	default:
		return web.Fail(err)
	}
}

func providerMutationError(err error) error {
	if err == nil || errors.Is(err, cloudstorage.ErrInvalidName) || errors.Is(err, cloudstorage.ErrInvalidTarget) || errors.Is(err, cloudstorage.ErrConflict) || errors.Is(err, cloudstorage.ErrUnsupported) || errors.Is(err, cloudstorage.ErrS3Partial) || errors.Is(err, cloudstorage.ErrS3CopySize) {
		return err
	}
	return errProviderMutation
}

func createItem(folder bool) cloudMutation {
	return func(ctx context.Context, files *cloudstorage.Files, connectionID int64, input fileInput) (int64, error) {
		parent, err := targetFolder(ctx, connectionID, input.ParentID)
		if err != nil {
			return 0, err
		}
		kind := "folder"
		var ref cloudstorage.Ref
		var size *int64
		var mimeType *string
		if folder {
			ref, err = files.CreateFolder(ctx, parent, input.Name)
		} else {
			if input.File == nil {
				return 0, errMissingFile
			}
			kind = "file"
			if input.Name == "" {
				input.Name = input.File.Name
			}
			size = &input.File.Size
			mime := input.File.ContentType()
			mimeType = &mime
			stream, openErr := input.File.Open()
			if openErr != nil {
				return 0, openErr
			}
			defer stream.Close()
			ref, err = files.Upload(ctx, parent, input.Name, stream)
		}
		if err != nil {
			return 0, providerMutationError(err)
		}
		return db.SelectOne[int64](ctx, `insert into cloud_items (connection_id,parent_id,provider_ref,kind,name,size_bytes,mime_type)
   values (?,?,?,?,?,?,?) returning id`, connectionID, input.ParentID, string(ref), kind, input.Name, size, mimeType)
	}
}

func changeItem(r *web.Request, move bool) *web.Response {
	itemID, err := r.PathInt("item")
	if err != nil || itemID <= 0 {
		return web.Abort(http.StatusNotFound)
	}
	return mutate(r, http.StatusOK, func(ctx context.Context, files *cloudstorage.Files, connectionID int64, input fileInput) (int64, error) {
		row, err := db.SelectOne[struct {
			Name        string
			Kind        string
			ProviderRef string
			ParentID    *int64
		}](ctx, "select name,kind,provider_ref,parent_id from cloud_items where id=? and connection_id=?", itemID, connectionID)
		if err != nil {
			return 0, err
		}
		parentID := row.ParentID
		name := row.Name
		target := cloudstorage.Item{ID: itemID, ConnectionID: connectionID, Ref: cloudstorage.Ref(row.ProviderRef), Name: name, Folder: row.Kind == "folder"}
		var ref cloudstorage.Ref
		if move {
			parent, folderErr := targetFolder(ctx, connectionID, input.ParentID)
			if folderErr != nil {
				return 0, folderErr
			}
			if (parentID == nil && parent.ID == 0) || (parentID != nil && *parentID == parent.ID) {
				return itemID, nil
			}
			if target.Folder && parent.ID != 0 {
				cycle, cycleErr := db.SelectOne[bool](ctx, `with recursive ancestors as (
     select id,parent_id from cloud_items where connection_id=? and id=?
     union select i.id,i.parent_id from cloud_items i join ancestors a on a.parent_id=i.id where i.connection_id=?
    ) select exists(select 1 from ancestors where id=?)`, connectionID, parent.ID, connectionID, itemID)
				if cycleErr != nil {
					return 0, cycleErr
				}
				if cycle {
					return 0, cloudstorage.ErrInvalidTarget
				}
			}
			parentID = input.ParentID
			ref, err = files.Move(ctx, target, parent)
		} else {
			name = input.Name
			ref, err = files.Rename(ctx, target, name)
		}
		if err != nil {
			return 0, providerMutationError(err)
		}
		return db.SelectOne[int64](ctx, `update cloud_items set parent_id=?,provider_ref=?,name=?,indexed_at=now()
   where connection_id=? and id=? returning id`, parentID, string(ref), name, connectionID, itemID)
	})
}

func targetFolder(ctx context.Context, connectionID int64, parentID *int64) (cloudstorage.Folder, error) {
	root := cloudstorage.Folder{ConnectionID: connectionID}
	if parentID == nil {
		return root, nil
	}
	ref, err := db.SelectOne[string](ctx, "select provider_ref from cloud_items where id=? and connection_id=? and kind='folder'", *parentID, connectionID)
	if err != nil {
		return root, err
	}
	return cloudstorage.Folder{ID: *parentID, ConnectionID: connectionID, Ref: cloudstorage.Ref(ref)}, nil
}
