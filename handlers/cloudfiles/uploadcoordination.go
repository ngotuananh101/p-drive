package cloudfiles

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/web"

	"app/services/uploads"
)

// uploadReservationLookup reports whether a live upload reservation exists for
// one connection at the supplied application clock.
type uploadReservationLookup func(context.Context, int64, time.Time) (bool, error)

// guardPendingUpload blocks a connection-scoped write while an upload
// reservation is pending. The caller must invoke it inside the transaction that
// already holds the cloud_connections row lock, before any provider write or
// local cascade, so the check and the mutation are atomic with Reserve. A failed
// or pending check fails closed. BrowseS3 is intentionally exempt: it only
// reads and rebuilds the index, and a later upload reconciliation owns any
// provider_ref it indexed first.
func guardPendingUpload(ctx context.Context, connectionID int64) error {
	return guardPendingUploadWith(ctx, connectionID, uploads.PendingReservationExists, date.Now)
}

func guardPendingUploadWith(ctx context.Context, connectionID int64, lookup uploadReservationLookup, now func(context.Context) time.Time) error {
	at := now(ctx).UTC()
	pending, err := lookup(ctx, connectionID, at)
	if err != nil {
		return fmt.Errorf("check pending upload reservation: %w", err)
	}
	if pending {
		return uploads.ErrUploadPending
	}

	return nil
}

// pendingUploadFailure is the stable, provider- and database-free contract for
// a write blocked by a live upload reservation.
func pendingUploadFailure() *web.Response {
	return safeFailure("uploads_pending", http.StatusConflict)
}

// settingsWithoutTransferPreferences canonicalizes connection settings after
// removing the transfer preferences, so two settings objects that only differ
// in download or upload-limit policy compare equal. A legacy row may omit
// direct_upload while an edit serializes its disabled zero value, so the absent
// and explicit-false forms are the same disabled setting; an enabled flag stays
// in the comparison because toggling it can redirect a transport. Every other
// key, including ones added later, stays in the comparison.
func settingsWithoutTransferPreferences(settings string) (string, error) {
	values := map[string]json.RawMessage{}
	if strings.TrimSpace(settings) != "" {
		if err := json.Unmarshal([]byte(settings), &values); err != nil {
			return "", err
		}
	}
	delete(values, "direct_download")
	delete(values, "max_upload_bytes")
	if raw, ok := values["direct_upload"]; ok {
		var enabled bool
		if err := json.Unmarshal(raw, &enabled); err != nil {
			return "", err
		}
		if !enabled {
			delete(values, "direct_upload")
		}
	}
	neutral, err := json.Marshal(values)
	if err != nil {
		return "", err
	}

	return string(neutral), nil
}

// onlyTransferPreferencesChanged reports whether next settings differ from the
// stored ones only by the transfer preferences. An unreadable settings object
// cannot prove the destination stayed put.
func onlyTransferPreferencesChanged(stored, next string) (bool, error) {
	storedNeutral, err := settingsWithoutTransferPreferences(stored)
	if err != nil {
		return false, err
	}
	nextNeutral, err := settingsWithoutTransferPreferences(next)
	if err != nil {
		return false, err
	}

	return storedNeutral == nextNeutral, nil
}

// connectionWriteRequiresIdle reports whether a connection edit must run only
// while no upload reservation is pending. Credential rotation and any settings
// change beyond the transfer preferences could redirect or re-authorize a
// pinned transport, while a display-name-only edit cannot. An incomparable
// settings payload fails closed.
func connectionWriteRequiresIdle(storedSettings string, update connectionUpdate, rotate bool) bool {
	if rotate {
		return true
	}
	if update.Settings == nil {
		return false
	}
	onlyTransfer, err := onlyTransferPreferencesChanged(storedSettings, *update.Settings)
	if err != nil {
		return true
	}

	return !onlyTransfer
}
