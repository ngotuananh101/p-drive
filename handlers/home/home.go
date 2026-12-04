package home

import (
	"net/http"
	"strconv"

	"go.laravel.com/db"
	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"app/models"
)

type folder struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	ParentID *int64 `json:"-"`
}

func RedirectLegacy(r *web.Request) *web.Response {
	path := legacyWorkspaceURL(r.PathValue("connection"), r.PathValue("folder"), r.URL.RawQuery)
	if path == "" {
		return web.Abort(http.StatusNotFound)
	}
	return web.Redirect(path).WithHeader("Cache-Control", "no-store")
}

func legacyWorkspaceURL(connection, folder, query string) string {
	path := "/c/new"
	if connection != "" {
		id, err := strconv.ParseInt(connection, 10, 64)
		if err != nil || id <= 0 {
			return ""
		}
		path = "/c/" + strconv.FormatInt(id, 10)
	}
	if folder != "" {
		id, err := strconv.ParseInt(folder, 10, 64)
		if err != nil || id <= 0 || connection == "" {
			return ""
		}
		path += "/folders/" + strconv.FormatInt(id, 10)
	}
	if query != "" {
		path += "?" + query
	}
	return path
}

func Show(r *web.Request) *web.Response {
	owner := models.CurrentUser(r)
	props := inertia.Props{"owner": map[string]string{"name": owner.Name}, "folders": []folder{}}
	if r.PathValue("connection") != "" {
		connection, err := r.PathInt("connection")
		if err != nil || connection <= 0 {
			return web.Abort(http.StatusNotFound)
		}
		if _, err := db.SelectOne[int64](r, "select id from cloud_connections where id=? and user_id=?", connection, owner.ID); err != nil {
			return web.Fail(err)
		}
		if r.PathValue("folder") != "" {
			id, err := r.PathInt("folder")
			if err != nil || id <= 0 {
				return web.Abort(http.StatusNotFound)
			}
			folders, err := db.Select[folder](r, `with recursive ancestors as (
     select id,name,parent_id,1 as depth from cloud_items where id=? and connection_id=? and kind='folder'
     union all
     select p.id,p.name,p.parent_id,a.depth+1 from cloud_items p join ancestors a on p.id=a.parent_id
     where p.connection_id=? and p.kind='folder' and a.depth<512
   ) select id,name,parent_id from ancestors order by depth desc`, id, connection, connection)
			if err != nil {
				return web.Fail(err)
			}
			if len(folders) == 0 || folders[0].ParentID != nil {
				return web.Abort(http.StatusNotFound)
			}
			props["folders"] = folders
		}
	}
	return inertia.Render("Home", props).WithHeader("Cache-Control", "no-store")
}
