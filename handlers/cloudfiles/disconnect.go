package cloudfiles

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"app/models"
	"app/services/uploads"
	"go.laravel.com/db"
	"go.laravel.com/web"
)

type connectionDeleteRequest struct {
	Name string
}

type connectionDeleteState struct {
	ID                  int64  `json:"id"`
	DisplayName         string `json:"display_name"`
	HasTrash            bool   `json:"-"`
	HasActiveOperations bool   `json:"-"`
}

var (
	errConnectionNameMismatch      = errors.New("cloud connection name mismatch")
	errConnectionTrashPending      = errors.New("cloud connection has trash entries")
	errConnectionOperationsPending = errors.New("cloud connection has active folder operations")
)

// Destroy removes a connection and its local rows only. It never calls a
// provider API, so remote objects and grants are left untouched.
func Destroy(r *web.Request) *web.Response {
	connectionID, ok := connectionPathID(r)
	if !ok {
		return web.Abort(http.StatusNotFound)
	}
	if !r.IsJSON() {
		return web.Abort(http.StatusUnsupportedMediaType)
	}
	fields, err := r.JSON[map[string]json.RawMessage]()
	if err != nil {
		return web.Abort(http.StatusBadRequest)
	}
	input, err := decodeConnectionDelete(fields)
	if err != nil {
		return deleteFailure(err)
	}
	ctx, cancel := context.WithTimeout(r, 10*time.Second)
	defer cancel()
	if err := disconnectConnection(ctx, models.CurrentUser(r).ID, connectionID, input.Name); err != nil {
		return deleteFailure(err)
	}
	return web.JSON(map[string]int64{"id": connectionID}).WithHeader("Cache-Control", "no-store")
}

func decodeConnectionDelete(fields map[string]json.RawMessage) (connectionDeleteRequest, error) {
	var input connectionDeleteRequest
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		if field != "name" {
			return connectionDeleteRequest{}, connectionFieldError(field)
		}
		if err := json.Unmarshal(fields[field], &input.Name); err != nil {
			return connectionDeleteRequest{}, connectionFieldError(field)
		}
	}
	return input, nil
}

func disconnectConnection(ctx context.Context, userID, connectionID int64, confirmation string) error {
	return db.Transaction(ctx, func(ctx context.Context) error {
		target, err := lockConnectionForDelete(ctx, userID, connectionID)
		if err != nil {
			return err
		}
		// Deleting the connection cascades its reservations, so a live upload
		// must block the delete until it is completed, aborted, or expired.
		if err := guardPendingUpload(ctx, connectionID); err != nil {
			return err
		}
		if target.HasTrash, err = db.Table("cloud_trash_entries").WhereEq("connection_id", connectionID).Exists(ctx); err != nil {
			return err
		}
		if target.HasActiveOperations, err = db.Table("cloud_folder_operations").
			WhereEq("connection_id", connectionID).
			WhereIn("state", []string{"queued", "running"}).
			Exists(ctx); err != nil {
			return err
		}
		if err := validateConnectionDelete(target, confirmation); err != nil {
			return err
		}
		deleted, err := db.Table("cloud_connections").
			WhereEq("id", connectionID).
			WhereEq("user_id", userID).
			Delete(ctx)
		if err != nil {
			return err
		}
		if deleted != 1 {
			return errConnectionNotFound
		}
		return nil
	})
}

// NoWait keeps a long folder transfer from holding the HTTP request open. The
// parent-row lock is the same lock every remote S3 writer takes first.
func lockConnectionForDelete(ctx context.Context, userID, connectionID int64) (connectionDeleteState, error) {
	target, err := db.Table("cloud_connections").
		Select("id", "display_name").
		WhereEq("id", connectionID).
		WhereEq("user_id", userID).
		LockForUpdate().
		NoWait().
		First[connectionDeleteState](ctx)
	if db.IsNotFound(err) {
		return connectionDeleteState{}, errConnectionNotFound
	}
	if err != nil {
		return connectionDeleteState{}, err
	}
	return target, nil
}

func validateConnectionDelete(target connectionDeleteState, confirmation string) error {
	if strings.TrimSpace(confirmation) == "" {
		return connectionFieldError("name")
	}
	if confirmation != target.DisplayName {
		return errConnectionNameMismatch
	}
	if target.HasTrash {
		return errConnectionTrashPending
	}
	if target.HasActiveOperations {
		return errConnectionOperationsPending
	}
	return nil
}

func deleteFailure(err error) *web.Response {
	var fieldErr connectionFieldError
	switch {
	case errors.Is(err, errConnectionNotFound):
		return web.Abort(http.StatusNotFound)
	case errors.Is(err, errConnectionNameMismatch):
		return safeFailure("name_mismatch", http.StatusConflict)
	case errors.Is(err, errConnectionTrashPending):
		return safeFailure("trash_pending", http.StatusConflict)
	case errors.Is(err, errConnectionOperationsPending):
		return safeFailure("operations_pending", http.StatusConflict)
	case errors.Is(err, uploads.ErrUploadPending):
		return pendingUploadFailure()
	case db.FailureOf(err) == db.LockTimeout:
		return safeFailure("busy", http.StatusConflict)
	case errors.As(err, &fieldErr):
		return invalidField(string(fieldErr))
	default:
		return web.Fail(err)
	}
}
