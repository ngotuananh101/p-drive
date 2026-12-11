package cloudfiles

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"app/models"
	"app/services"
	"app/services/cloudstorage"
	"app/services/uploads"
	"go.laravel.com/db"
	"go.laravel.com/web"
)

type trashEntry struct {
	ID                int64      `json:"id"`
	OriginalName      string     `json:"name"`
	OriginalParentID  *int64     `json:"-"`
	OriginalParentRef *string    `json:"-"`
	TrashRef          string     `json:"-"`
	State             string     `json:"state"`
	Folder            bool       `json:"folder"`
	PurgeAfter        *time.Time `json:"purge_after"`
}

func s3MutationFailure(err error) *web.Response {
	code, status := "provider_failure", http.StatusBadGateway
	switch {
	case errors.Is(err, cloudstorage.ErrS3Partial):
		code, status = "partial", http.StatusBadGateway
	case errors.Is(err, cloudstorage.ErrS3Versions):
		code, status = "versions_unverified", http.StatusBadGateway
	case errors.Is(err, cloudstorage.ErrS3Protected):
		code, status = "delete_denied", http.StatusForbidden
	case errors.Is(err, cloudstorage.ErrS3CopySize):
		code, status = "copy_size", http.StatusUnprocessableEntity
	// A pending reservation waits until after the existing provider failures so
	// a joined partial state is never reported as a harmless retry.
	case errors.Is(err, uploads.ErrUploadPending):
		code, status = "uploads_pending", http.StatusConflict
	case errors.Is(err, cloudstorage.ErrConflict):
		code, status = "conflict", http.StatusConflict
	case errors.Is(err, cloudstorage.ErrInvalidName), errors.Is(err, cloudstorage.ErrInvalidRef), errors.Is(err, cloudstorage.ErrInvalidTarget):
		code, status = "invalid_target", http.StatusUnprocessableEntity
	case errors.Is(err, cloudstorage.ErrReconnect), errors.Is(err, errCloudInactive):
		code, status = "inactive", http.StatusConflict
	case db.IsNotFound(err):
		code, status = "not_found", http.StatusNotFound
	}
	return web.JSON(map[string]string{"code": code}).WithStatus(status)
}

// trashCheckpointFailure keeps a reservation that appeared between TrashFile's
// checkpoints retryable while reporting a failed lookup through the handler's
// existing mutation failure mapping. The caller has already undone its own
// moving checkpoint either way.
func trashCheckpointFailure(err error) *web.Response {
	if errors.Is(err, uploads.ErrUploadPending) {
		return pendingUploadFailure()
	}
	return s3MutationFailure(err)
}

func lockS3(r *web.Request, ctx context.Context, id int64) (*cloudstorage.S3Client, error) {
	account, err := db.SelectOne[contentItem](ctx, `select c.status,c.settings::text as settings,coalesce(k.encrypted_payload,''::bytea) as encrypted_payload,k.expires_at
 from cloud_connections c left join cloud_credentials k on k.connection_id=c.id where c.id=? and c.user_id=? and c.provider='s3' for update of c`, id, models.CurrentUser(r).ID)
	if err != nil {
		return nil, err
	}
	if account.Status != "active" || (account.ExpiresAt != nil && !account.ExpiresAt.After(time.Now())) {
		return nil, errCloudInactive
	}
	return cloudstorage.ResolveS3(services.From(r).CloudCredentials, id, account.Settings, account.EncryptedPayload)
}

func permanentInput(r *web.Request) (int64, int64, bool) {
	c, e := r.PathInt("connection")
	i, f := r.PathInt("item")
	return c, i, e == nil && f == nil && c > 0 && i > 0
}

func PermanentlyDeleteFile(r *web.Request) *web.Response {
	id, item, ok := permanentInput(r)
	if !ok {
		return web.Abort(http.StatusNotFound)
	}
	if !r.IsJSON() {
		return web.Abort(http.StatusUnsupportedMediaType)
	}
	confirm, err := r.JSON[struct {
		Name string `json:"name"`
	}]()
	if err != nil || confirm.Name == "" {
		return web.Abort(http.StatusBadRequest)
	}
	ctx, cancel := context.WithTimeout(r, 2*time.Minute)
	defer cancel()
	changed := false
	_, err = db.TransactionValue(ctx, func(ctx context.Context) (int64, error) {
		client, err := lockS3(r, ctx, id)
		if err != nil {
			return 0, err
		}
		if err := guardPendingUpload(ctx, id); err != nil {
			return 0, err
		}
		source, err := db.SelectOne[struct{ Name, ProviderRef string }](ctx, "select name,provider_ref from cloud_items where connection_id=? and id=? and kind='file'", id, item)
		if err != nil {
			return 0, err
		}
		if source.Name != confirm.Name {
			return 0, cloudstorage.ErrConflict
		}
		if err = client.DeletePermanently(ctx, cloudstorage.Ref(source.ProviderRef)); err != nil {
			return 0, err
		}
		changed = true
		return db.SelectOne[int64](ctx, "delete from cloud_items where connection_id=? and id=? returning id", id, item)
	})
	if err != nil {
		if changed {
			err = errors.Join(cloudstorage.ErrS3Partial, err)
		}
		return s3MutationFailure(err)
	}
	return web.JSON(map[string]int64{"id": item})
}

func TrashFile(r *web.Request) *web.Response {
	id, item, ok := permanentInput(r)
	if !ok {
		return web.Abort(http.StatusNotFound)
	}
	ctx, cancel := context.WithTimeout(r, time.Minute)
	defer cancel()
	type trashSource struct {
		Name        string
		ProviderRef string
		ParentID    *int64
	}
	type checkpoint struct {
		ID     int64
		Key    string
		Source string
	}
	cp, err := db.TransactionValue(ctx, func(ctx context.Context) (checkpoint, error) {
		if _, err := lockS3(r, ctx, id); err != nil {
			return checkpoint{}, err
		}
		if err := guardPendingUpload(ctx, id); err != nil {
			return checkpoint{}, err
		}
		src, err := db.SelectOne[trashSource](ctx, "select name,provider_ref,parent_id from cloud_items where connection_id=? and id=? and kind='file'", id, item)
		if err != nil {
			return checkpoint{}, err
		}
		exists, err := db.SelectOne[bool](ctx, "select exists(select 1 from cloud_trash_entries where connection_id=? and item_id=? and state in ('moving','failed'))", id, item)
		if err != nil {
			return checkpoint{}, err
		}
		if exists {
			return checkpoint{}, cloudstorage.ErrS3Partial
		}
		parent, err := targetFolder(ctx, id, src.ParentID)
		if err != nil {
			return checkpoint{}, err
		}
		var nonce [16]byte
		rand.Read(nonce[:])
		key := ".pdrive-trash/" + hex.EncodeToString(nonce[:])
		entry, err := db.SelectOne[int64](ctx, `insert into cloud_trash_entries (connection_id,item_id,original_parent_id,original_parent_ref,original_name,trash_ref,state,created_at,updated_at)
   values (?,?,?,?,?,?,'moving',now(),now()) returning id`, id, item, src.ParentID, string(parent.Ref), src.Name, key)
		return checkpoint{entry, key, src.ProviderRef}, err
	})
	if err != nil {
		return s3MutationFailure(err)
	}
	type outcome struct{ providerErr, checkpointErr error }
	latest, err := db.TransactionValue(ctx, func(ctx context.Context) (outcome, error) {
		client, err := lockS3(r, ctx, id)
		if err != nil {
			return outcome{}, err
		}
		// A reservation can be created between the checkpoint and this
		// transaction, so re-check before the provider move and undo the
		// checkpoint instead of leaving a file that can never be trashed.
		if guardErr := guardPendingUpload(ctx, id); guardErr != nil {
			if _, cleanupErr := db.Exec(ctx, "delete from cloud_trash_entries where connection_id=? and id=? and state='moving'", id, cp.ID); cleanupErr != nil {
				return outcome{}, errors.Join(guardErr, cleanupErr)
			}
			return outcome{checkpointErr: guardErr}, nil
		}
		source, err := db.SelectOne[string](ctx, "select provider_ref from cloud_items where connection_id=? and id=? and kind='file'", id, item)
		if err != nil || source != cp.Source {
			return outcome{}, cloudstorage.ErrConflict
		}
		remoteErr := client.TrashFile(ctx, cloudstorage.Ref(source), cloudstorage.Ref(cp.Key))
		if remoteErr != nil {
			if !errors.Is(remoteErr, cloudstorage.ErrS3Partial) {
				_, err = db.Exec(ctx, "delete from cloud_trash_entries where connection_id=? and id=? and state='moving'", id, cp.ID)
			} else {
				_, err = db.Exec(ctx, "update cloud_trash_entries set state='failed',last_error_code='partial',updated_at=now() where connection_id=? and id=?", id, cp.ID)
			}
			return outcome{providerErr: remoteErr}, err
		}
		if _, err = db.Exec(ctx, "delete from cloud_items where connection_id=? and id=?", id, item); err != nil {
			return outcome{}, err
		}
		_, err = db.Exec(ctx, "update cloud_trash_entries set state='trashed',trashed_at=now(),purge_after=now()+interval '7 days',updated_at=now() where connection_id=? and id=?", id, cp.ID)
		return outcome{}, err
	})
	if err != nil {
		return s3MutationFailure(errors.Join(cloudstorage.ErrS3Partial, err))
	}
	if latest.checkpointErr != nil {
		return trashCheckpointFailure(latest.checkpointErr)
	}
	if latest.providerErr != nil {
		return s3MutationFailure(latest.providerErr)
	}
	return web.JSON(map[string]int64{"id": cp.ID})
}

func ListTrash(r *web.Request) *web.Response {
	id, err := r.PathInt("connection")
	if err != nil || id <= 0 {
		return web.Abort(http.StatusNotFound)
	}
	args, err := r.Query[pageQuery]()
	if err != nil {
		return web.Fail(err)
	}
	after, ok := optionalID(args.After)
	if !ok {
		return web.Abort(http.StatusBadRequest)
	}
	if _, err = db.SelectOne[int64](r, "select id from cloud_connections where id=? and user_id=? and provider='s3'", id, models.CurrentUser(r).ID); err != nil {
		return web.Fail(err)
	}
	entries, err := db.Select[trashEntry](r, `select t.id,t.original_name,t.state,t.purge_after,right(t.trash_ref,1)='/' as folder from cloud_trash_entries t join cloud_connections c on c.id=t.connection_id
  where t.connection_id=? and c.user_id=? and t.id>? and t.state in ('trashed','moving','failed') order by t.id limit 101`, id, models.CurrentUser(r).ID, after)
	if err != nil {
		return web.Fail(err)
	}
	var next *int64
	if len(entries) > 100 {
		entries = entries[:100]
		next = &entries[99].ID
	}
	return web.JSON(map[string]any{"items": entries, "next_after": next})
}

func RestoreTrash(r *web.Request) *web.Response {
	id, item, ok := permanentInput(r)
	if !ok {
		return web.Abort(http.StatusNotFound)
	}
	if !r.IsJSON() {
		return web.Abort(http.StatusUnsupportedMediaType)
	}
	input, err := r.JSON[struct {
		Name *string `json:"name"`
	}]()
	if err != nil {
		return web.Abort(http.StatusBadRequest)
	}
	ctx, cancel := context.WithTimeout(r, time.Minute)
	defer cancel()
	_, err = db.TransactionValue(ctx, func(ctx context.Context) (int64, error) {
		client, err := lockS3(r, ctx, id)
		if err != nil {
			return 0, err
		}
		if err := guardPendingUpload(ctx, id); err != nil {
			return 0, err
		}
		entry, err := db.SelectOne[trashEntry](ctx, "select id,original_name,original_parent_id,original_parent_ref,trash_ref,state,purge_after from cloud_trash_entries where connection_id=? and id=? and right(trash_ref,1)<>'/' and state in ('trashed','moving','failed')", id, item)
		if err != nil {
			return 0, err
		}
		if entry.PurgeAfter != nil && !entry.PurgeAfter.After(time.Now()) {
			return 0, cloudstorage.ErrInvalidTarget
		}
		parent, err := targetFolder(ctx, id, entry.OriginalParentID)
		if err != nil {
			return 0, err
		}
		if entry.OriginalParentRef != nil && string(parent.Ref) != *entry.OriginalParentRef {
			return 0, cloudstorage.ErrInvalidTarget
		}
		name := entry.OriginalName
		if input.Name != nil {
			name = *input.Name
		}
		if _, err = client.RestoreFile(ctx, cloudstorage.Ref(entry.TrashRef), parent.Ref, name); err != nil {
			return 0, err
		}
		return db.SelectOne[int64](ctx, "delete from cloud_trash_entries where connection_id=? and id=? returning id", id, item)
	})
	if err != nil {
		return s3MutationFailure(err)
	}
	return web.JSON(map[string]int64{"id": item})
}
