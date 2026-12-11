package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"app/services"
	"app/services/cloudstorage"
	"app/services/uploads"
	"go.laravel.com/date"
	"go.laravel.com/db"
)

var errOperationChanged = errors.New("folder operation changed")

// A queued operation pins the destination it was planned against. The transfer
// preferences (direct_download and max_upload_bytes) and direct_upload gate
// future transports but cannot redirect work that is already queued, so they are
// the only settings excluded from the snapshot comparison; every other setting,
// including ones added later, must still match. The row is locked before the
// destination, reservation, and credential checks, and credentials are resolved
// from the current row rather than the snapshot.
const folderOperationAccountQuery = `select c.settings::text as settings,k.encrypted_payload,k.expires_at
   from cloud_connections c join cloud_credentials k on c.id=k.connection_id
   where c.id=? and c.provider='s3' and c.status='active'
     and c.settings - 'direct_download'::text - 'max_upload_bytes'::text - 'direct_upload'::text = ?::jsonb - 'direct_download'::text - 'max_upload_bytes'::text - 'direct_upload'::text
   for update of c`

func folderOperationAccountArgs(connectionID int64, queuedSettings string) []any {
	return []any{connectionID, queuedSettings}
}

// RunS3FolderOperation claims a single durable database job. A crashed job is
// marked partial, not replayed: remote side effects may already have happened.
func RunS3FolderOperation(ctx context.Context) (bool, error) {
	if _, err := db.Exec(ctx, "update cloud_folder_operations set state='partial',error_code='partial',updated_at=now() where state='running' and updated_at<now()-interval '50 minutes'"); err != nil {
		return false, err
	}
	op, err := db.SelectOne[struct {
		ID, ConnectionID                                            int64
		ItemID, TrashID, DestinationParentID                        *int64
		Action, Name, SourceRef, DestinationRef, ConnectionSettings string
	}](ctx, `update cloud_folder_operations set state='running',updated_at=now() where id=(
  select id from cloud_folder_operations where state='queued' order by id limit 1 for update skip locked
 ) returning id,connection_id,item_id,trash_id,destination_parent_id,action,name,source_ref,destination_ref,connection_settings::text as connection_settings`)
	if db.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	timeout, cancel := context.WithTimeout(ctx, 40*time.Minute)
	defer cancel()
	remoteDone := false
	_, runErr := db.TransactionValue(timeout, func(tx context.Context) (int, error) {
		account, err := db.SelectOne[struct {
			Settings         string
			EncryptedPayload []byte
			ExpiresAt        *time.Time
		}](tx, folderOperationAccountQuery, folderOperationAccountArgs(op.ConnectionID, op.ConnectionSettings)...)
		if err != nil {
			return 0, err
		}
		// The enqueue-time guard and this worker guard share the parent-row lock,
		// so an operation queued before reservations shipped cannot race one.
		if err := guardFolderOperationUpload(tx, op.ConnectionID); err != nil {
			return 0, err
		}
		if account.ExpiresAt != nil && !account.ExpiresAt.After(time.Now()) {
			return 0, cloudstorage.ErrReconnect
		}
		// Resolve the sealed credentials against the locked current settings; the
		// queued snapshot only guards the destination.
		client, err := cloudstorage.ResolveS3(services.From(tx).CloudCredentials, op.ConnectionID, account.Settings, account.EncryptedPayload)
		if err != nil {
			return 0, err
		}
		if op.ItemID != nil {
			actual, err := db.SelectOne[string](tx, "select provider_ref from cloud_items where id=? and connection_id=? and kind='folder'", *op.ItemID, op.ConnectionID)
			if err != nil || actual != op.SourceRef {
				return 0, errOperationChanged
			}
		}
		if op.Action == "restore" {
			valid, err := db.SelectOne[bool](tx, "select exists(select 1 from cloud_trash_entries where id=? and connection_id=? and trash_ref=? and state='trashed' and purge_after>now())", op.TrashID, op.ConnectionID, op.SourceRef)
			if err != nil || !valid {
				return 0, errOperationChanged
			}
		}
		if op.Action == "move" || op.Action == "restore" {
			var parent cloudstorage.Ref
			if op.DestinationParentID != nil {
				ref, err := db.SelectOne[string](tx, "select provider_ref from cloud_items where connection_id=? and id=? and kind='folder'", op.ConnectionID, *op.DestinationParentID)
				if err != nil {
					return 0, err
				}
				parent = cloudstorage.Ref(ref)
			}
			var destination cloudstorage.Ref
			if op.Action == "move" {
				destination, err = cloudstorage.MoveTreeDestination(cloudstorage.Ref(op.SourceRef), parent, op.Name)
			} else {
				destination, err = cloudstorage.RestoreTreeDestination(cloudstorage.Ref(op.SourceRef), parent, op.Name)
			}
			if err != nil || string(destination) != op.DestinationRef {
				return 0, errOperationChanged
			}
		}
		var last time.Time
		progress := func(phase string, n, total int) error {
			if n > 0 && n < total && time.Since(last) < time.Second {
				return nil
			}
			last = time.Now()
			updated, err := db.Exec(timeout, "update cloud_folder_operations set phase=?,completed=?,total=?,updated_at=now() where id=? and state='running'", phase, n, total, op.ID)
			if err != nil {
				return err
			}
			count, err := updated.RowsAffected()
			if err != nil {
				return err
			}
			if count != 1 {
				return errOperationChanged
			}
			return nil
		}
		switch op.Action {
		case "move", "trash", "restore":
			err = client.TransferTree(tx, cloudstorage.Ref(op.SourceRef), cloudstorage.Ref(op.DestinationRef), progress)
		case "permanent":
			err = client.DeleteTreePermanently(tx, cloudstorage.Ref(op.SourceRef), progress)
		default:
			return 0, errOperationChanged
		}
		if err != nil {
			return 0, err
		}
		remoteDone = true
		if op.Action == "move" || op.Action == "trash" || op.Action == "permanent" {
			// Remove stale local IDs as one SQL statement; live browsing rebuilds the index from cloud storage.
			if _, err = db.Exec(tx, "delete from cloud_items where connection_id=? and left(provider_ref,char_length(?::text))=?", op.ConnectionID, op.SourceRef, op.SourceRef); err != nil {
				return 0, err
			}
		}
		if op.Action == "trash" {
			if _, err = db.Exec(tx, "update cloud_trash_entries set state='trashed',trashed_at=now(),purge_after=now()+interval '7 days',updated_at=now() where id=? and connection_id=?", op.TrashID, op.ConnectionID); err != nil {
				return 0, err
			}
		}
		if op.Action == "restore" {
			if _, err = db.Exec(tx, "delete from cloud_trash_entries where id=? and connection_id=?", op.TrashID, op.ConnectionID); err != nil {
				return 0, err
			}
		}
		return 0, nil
	})
	finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	state, code := "done", ""
	if runErr != nil {
		state, code = "failed", folderError(runErr)
		if remoteDone || errors.Is(runErr, cloudstorage.ErrS3Partial) || errors.Is(runErr, context.DeadlineExceeded) || errors.Is(runErr, context.Canceled) {
			state, code = "partial", "partial"
		}
	}
	_, err = db.TransactionValue(finish, func(tx context.Context) (int, error) {
		if op.Action == "trash" && state != "done" {
			if state == "partial" {
				_, err = db.Exec(tx, "update cloud_trash_entries set state='failed',last_error_code='partial',updated_at=now() where id=? and state='moving'", op.TrashID)
			} else {
				_, err = db.Exec(tx, "delete from cloud_trash_entries where id=? and state='moving'", op.TrashID)
			}
			if err != nil {
				return 0, err
			}
		}
		_, err = db.Exec(tx, "update cloud_folder_operations set state=?,error_code=nullif(?,''),updated_at=now() where id=? and state='running'", state, code, op.ID)
		return 0, err
	})
	return true, err
}

func folderError(err error) string {
	switch {
	case errors.Is(err, cloudstorage.ErrS3Versions):
		return "versions_unverified"
	case errors.Is(err, cloudstorage.ErrS3Protected):
		return "delete_denied"
	case errors.Is(err, cloudstorage.ErrS3CopySize):
		return "copy_size"
	case errors.Is(err, cloudstorage.ErrS3TreeLimit):
		return "tree_limit"
	case errors.Is(err, uploads.ErrUploadPending):
		return "busy"
	case errors.Is(err, cloudstorage.ErrConflict), errors.Is(err, errOperationChanged):
		return "conflict"
	case errors.Is(err, cloudstorage.ErrInvalidRef), errors.Is(err, cloudstorage.ErrInvalidTarget):
		return "invalid_target"
	default:
		return "failure"
	}
}

// guardFolderOperationUpload stops a queued folder transfer from racing an
// active upload reservation. It runs under the connections parent-row lock and
// before the first provider call, so a blocked operation stops with zero side
// effects and is reported as busy rather than partial.
func guardFolderOperationUpload(ctx context.Context, connectionID int64) error {
	return guardFolderOperationUploadWith(ctx, connectionID, uploads.PendingReservationExists, date.Now)
}

func guardFolderOperationUploadWith(ctx context.Context, connectionID int64, lookup func(context.Context, int64, time.Time) (bool, error), now func(context.Context) time.Time) error {
	pending, err := lookup(ctx, connectionID, now(ctx).UTC())
	if err != nil {
		return fmt.Errorf("check pending upload reservation: %w", err)
	}
	if pending {
		return uploads.ErrUploadPending
	}

	return nil
}
