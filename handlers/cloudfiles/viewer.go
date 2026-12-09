package cloudfiles

import (
	"net/http"

	"go.laravel.com/db"
	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"app/models"
)

type viewerFile struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"-"`
}

func Viewer(r *web.Request) *web.Response {
	connectionID, itemID, ok := contentIDs(r)
	if !ok {
		return web.Abort(http.StatusNotFound)
	}
	file, err := db.SelectOne[viewerFile](r, `select i.id, i.name, c.status
  from cloud_items i join cloud_connections c on c.id=i.connection_id
  where i.id=? and i.connection_id=? and c.user_id=? and i.kind='file'`, itemID, connectionID, models.CurrentUser(r).ID)
	if err != nil {
		return web.Fail(err)
	}
	if file.Status != "active" {
		return web.Abortf(http.StatusConflict, "Cloud connection is not active")
	}
	return inertia.Render("CloudFileViewer", inertia.Props{
		"connection": connectionID,
		"file":       file,
	}).WithHeader("Cache-Control", "no-store")
}
