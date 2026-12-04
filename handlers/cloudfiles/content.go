package cloudfiles

import (
	"errors"
	"io"
	"io/fs"
	"net/http"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/models"
	"app/services"
	"app/services/cloudstorage"
)

type contentItem struct {
	ID               int64
	ConnectionID     int64
	Kind             string
	Name             string
	ProviderRef      string
	Provider         string
	Status           string
	Settings         string
	EncryptedPayload []byte
	ExpiresAt        *time.Time
}

func Download(r *web.Request) *web.Response { return content(r, false) }
func Preview(r *web.Request) *web.Response  { return content(r, true) }

func content(r *web.Request, preview bool) *web.Response {
	connectionID, err := r.PathInt("connection")
	if err != nil || connectionID <= 0 {
		return web.Abort(http.StatusNotFound)
	}
	itemID, err := r.PathInt("item")
	if err != nil || itemID <= 0 {
		return web.Abort(http.StatusNotFound)
	}
	row, err := db.SelectOne[contentItem](r, `select i.id, i.connection_id, i.kind, i.name, i.provider_ref, c.provider, c.status, c.settings::text as settings,
  coalesce(k.encrypted_payload, ''::bytea) as encrypted_payload, k.expires_at
  from cloud_items i join cloud_connections c on c.id=i.connection_id
  left join cloud_credentials k on k.connection_id=c.id
  where i.id=? and i.connection_id=? and c.user_id=? and i.kind='file'`, itemID, connectionID, models.CurrentUser(r).ID)
	if err != nil {
		return web.Fail(err)
	}
	if row.Status != "active" {
		return web.Abortf(http.StatusConflict, "Cloud connection is not active")
	}
	files, err := cloudstorage.ResolveFiles(services.From(r).CloudCredentials, row.ConnectionID, row.Provider, row.Settings, row.EncryptedPayload, row.ExpiresAt)
	if err != nil {
		return contentFailure(err)
	}
	target := cloudstorage.Item{ID: row.ID, ConnectionID: row.ConnectionID, Ref: cloudstorage.Ref(row.ProviderRef), Name: row.Name}
	var res *web.Response
	if preview {
		stream, contentType, err := files.Preview(r, target)
		if err != nil {
			return contentFailure(err)
		}
		res = web.Stream(func(w io.Writer) error {
			defer stream.Close()
			_, err := io.Copy(w, stream)
			return err
		}).WithHeader("Content-Type", contentType).WithHeader("Content-Security-Policy", "sandbox; default-src 'none'")
	} else {
		stream, err := files.Open(r, target)
		if err != nil {
			return contentFailure(err)
		}
		res = web.Attachment(row.Name, stream).WithHeader("Content-Type", "application/octet-stream")
	}
	return res.WithHeader("X-Content-Type-Options", "nosniff").WithHeader("Cache-Control", "no-store")
}

func contentFailure(err error) *web.Response {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return web.Abort(http.StatusNotFound)
	case errors.Is(err, cloudstorage.ErrReconnect):
		return web.Abortf(http.StatusConflict, "Cloud connection requires authorization")
	case errors.Is(err, cloudstorage.ErrUnsupported):
		return web.Abortf(http.StatusNotImplemented, "Operation not supported by this cloud connection")
	default:
		return web.Abortf(http.StatusBadGateway, "Cloud provider did not complete the request")
	}
}
