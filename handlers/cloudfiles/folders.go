package cloudfiles

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"app/models"
	"app/services/cloudstorage"
	"go.laravel.com/db"
	"go.laravel.com/web"
)

type folderOperationInput struct {
	Action   string          `json:"action"`
	Name     string          `json:"name"`
	ParentID json.RawMessage `json:"parent_id"`
}

type folderItem struct {
	Name, ProviderRef string
	ParentID          *int64
}

type folderOperation struct {
	ID        int64   `json:"id"`
	Name      string  `json:"name"`
	Action    string  `json:"action"`
	State     string  `json:"state"`
	Phase     string  `json:"phase"`
	Completed int     `json:"completed"`
	Total     int     `json:"total"`
	ErrorCode *string `json:"error_code"`
}

func QueueFolderOperation(r *web.Request) *web.Response { return queueFolderOperation(r, false) }
func QueueFolderRestore(r *web.Request) *web.Response   { return queueFolderOperation(r, true) }

func queueFolderOperation(r *web.Request, restoring bool) *web.Response {
	connectionID, itemID, ok := permanentInput(r)
	if !ok {
		return web.Abort(http.StatusNotFound)
	}
	if !r.IsJSON() {
		return web.Abort(http.StatusUnsupportedMediaType)
	}
	input, err := r.JSON[folderOperationInput]()
	if err != nil {
		return web.Abort(http.StatusBadRequest)
	}
	if restoring {
		input.Action = "restore"
	} else if input.Action != "move" && input.Action != "rename" && input.Action != "trash" && input.Action != "permanent" {
		return web.Abort(http.StatusBadRequest)
	}
	var parentID *int64
	if input.Action == "move" && (len(input.ParentID) == 0 || json.Unmarshal(input.ParentID, &parentID) != nil || (parentID != nil && *parentID <= 0)) {
		return web.Abort(http.StatusBadRequest)
	}
	id, err := db.TransactionValue(r, func(ctx context.Context) (int64, error) {
		if _, err := lockS3(r, ctx, connectionID); err != nil {
			return 0, err
		}
		if err := guardPendingUpload(ctx, connectionID); err != nil {
			return 0, err
		}
		settings, err := db.SelectOne[string](ctx, "select settings::text from cloud_connections where id=?", connectionID)
		if err != nil {
			return 0, err
		}
		busy, err := db.SelectOne[bool](ctx, "select exists(select 1 from cloud_folder_operations where connection_id=? and state in ('queued','running'))", connectionID)
		if err != nil {
			return 0, err
		}
		if busy {
			return 0, cloudstorage.ErrConflict
		}
		var name, source, dest string
		var trashID, sourceID *int64
		if restoring {
			entry, err := db.SelectOne[trashEntry](ctx, `select id,original_name,original_parent_id,original_parent_ref,trash_ref,state,purge_after from cloud_trash_entries
    where connection_id=? and id=? and right(trash_ref,1)='/' and state='trashed' and purge_after>now()`, connectionID, itemID)
			if err != nil {
				return 0, err
			}
			parentID = entry.OriginalParentID
			parent, err := targetFolder(ctx, connectionID, parentID)
			if err != nil {
				return 0, err
			}
			if entry.OriginalParentRef == nil || string(parent.Ref) != *entry.OriginalParentRef {
				return 0, cloudstorage.ErrInvalidTarget
			}
			name = input.Name
			if name == "" {
				name = entry.OriginalName
			}
			source = entry.TrashRef
			target, err := cloudstorage.RestoreTreeDestination(cloudstorage.Ref(source), parent.Ref, name)
			if err != nil {
				return 0, err
			}
			dest = string(target)
			trashID = &entry.ID
		} else {
			row, err := db.SelectOne[folderItem](ctx, "select name,provider_ref,parent_id from cloud_items where connection_id=? and id=? and kind='folder'", connectionID, itemID)
			if err != nil {
				return 0, err
			}
			source, name, sourceID = row.ProviderRef, row.Name, &itemID
			if !strings.HasSuffix(source, "/") {
				return 0, cloudstorage.ErrInvalidRef
			}
			switch input.Action {
			case "move", "rename":
				if input.Action == "rename" {
					plan, err := planFolderRename(row, input)
					if err != nil {
						return 0, err
					}
					name, parentID, input.Action = plan.Name, plan.ParentID, plan.Action
				}
				parent, err := targetFolder(ctx, connectionID, parentID)
				if err != nil {
					return 0, err
				}
				prefix, err := cloudstorage.MoveTreeDestination(cloudstorage.Ref(source), parent.Ref, name)
				if err != nil {
					return 0, err
				}
				dest = string(prefix)
			case "trash":
				parent, err := targetFolder(ctx, connectionID, row.ParentID)
				if err != nil {
					return 0, err
				}
				var nonce [16]byte
				rand.Read(nonce[:])
				dest = ".pdrive-trash/" + hex.EncodeToString(nonce[:]) + "/"
				entry, err := db.SelectOne[int64](ctx, `insert into cloud_trash_entries(connection_id,item_id,original_parent_id,original_parent_ref,original_name,trash_ref,state,created_at,updated_at)
     values (?,?,?,?,?,?,'moving',now(),now()) returning id`, connectionID, itemID, row.ParentID, string(parent.Ref), name, dest)
				if err != nil {
					return 0, err
				}
				trashID = &entry
			case "permanent":
				if input.Name != name {
					return 0, cloudstorage.ErrConflict
				}
			}
		}
		return db.SelectOne[int64](ctx, `insert into cloud_folder_operations(connection_id,connection_settings,item_id,trash_id,destination_parent_id,action,name,source_ref,destination_ref)
   values (?,?::jsonb,?,?,?,?,?,?,?) returning id`, connectionID, settings, sourceID, trashID, parentID, input.Action, name, source, dest)
	})
	if err != nil {
		return s3MutationFailure(err)
	}
	return web.JSON(map[string]int64{"id": id}).WithStatus(http.StatusAccepted)
}

type folderRenamePlan struct {
	Action   string
	Name     string
	ParentID *int64
}

func planFolderRename(row folderItem, input folderOperationInput) (folderRenamePlan, error) {
	if strings.TrimSpace(input.Name) == "" {
		return folderRenamePlan{}, cloudstorage.ErrInvalidName
	}
	return folderRenamePlan{Action: "move", Name: input.Name, ParentID: row.ParentID}, nil
}

func FolderOperationStatus(r *web.Request) *web.Response {
	id, err := r.PathInt("connection")
	if err != nil || id <= 0 {
		return web.Abort(http.StatusNotFound)
	}
	if _, err = db.SelectOne[int64](r, "select id from cloud_connections where id=? and user_id=? and provider='s3'", id, models.CurrentUser(r).ID); err != nil {
		if db.IsNotFound(err) {
			return web.Abort(http.StatusNotFound)
		}
		return web.Fail(err)
	}
	rows, err := db.Select[folderOperation](r, `select id,name,action,state,phase,completed,total,error_code from cloud_folder_operations where connection_id=? order by id desc limit 10`, id)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return web.Abort(http.StatusRequestTimeout)
		}
		return web.Fail(err)
	}
	return web.JSON(map[string]any{"operations": rows})
}
