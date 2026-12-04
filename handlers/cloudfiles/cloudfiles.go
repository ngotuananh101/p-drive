package cloudfiles

import (
	"net/http"
	"strconv"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/models"
)

const pageSize = 100

type connection struct {
	ID          int64  `json:"id"`
	Provider    string `json:"provider"`
	DisplayName string `json:"display_name"`
	Status      string `json:"status"`
}

type item struct {
	ID               int64      `json:"id"`
	ParentID         *int64     `json:"parent_id"`
	Kind             string     `json:"kind"`
	Name             string     `json:"name"`
	MIMEType         *string    `json:"mime_type" db:"mime_type"`
	SizeBytes        *int64     `json:"size_bytes"`
	RemoteModifiedAt *time.Time `json:"remote_modified_at"`
	IndexedAt        time.Time  `json:"indexed_at"`
}

type pageQuery struct {
	After string `json:"after"`
}

type itemsQuery struct {
	After  string `json:"after"`
	Parent string `json:"parent"`
}

func Index(r *web.Request) *web.Response {
	params, err := r.Query[pageQuery]()
	if err != nil {
		return web.Fail(err)
	}
	after, ok := optionalID(params.After)
	if !ok {
		return web.Abortf(http.StatusBadRequest, "after must be a positive integer")
	}

	user := models.CurrentUser(r)
	connections, err := db.Table("cloud_connections").
		WhereEq("user_id", user.ID).
		WhereGt("id", after).
		Select("id", "provider", "display_name", "status").
		OrderBy("id").Limit(pageSize + 1).Get[connection](r)
	if err != nil {
		return web.Fail(err)
	}

	var nextAfter *int64
	if len(connections) > pageSize {
		connections = connections[:pageSize]
		nextAfter = &connections[pageSize-1].ID
	}
	return web.JSON(map[string]any{"connections": connections, "next_after": nextAfter})
}

func IndexItems(r *web.Request) *web.Response {
	connectionID, err := r.PathInt("connection")
	if err != nil || connectionID <= 0 {
		return web.Abort(http.StatusNotFound)
	}
	params, err := r.Query[itemsQuery]()
	if err != nil {
		return web.Fail(err)
	}
	parent, ok := optionalID(params.Parent)
	if !ok {
		return web.Abortf(http.StatusBadRequest, "parent must be a positive integer")
	}
	after, ok := optionalID(params.After)
	if !ok {
		return web.Abortf(http.StatusBadRequest, "after must be a positive integer")
	}

	user := models.CurrentUser(r)
	owned, err := db.Table("cloud_connections").WhereEq("id", connectionID).WhereEq("user_id", user.ID).Exists(r)
	if err != nil {
		return web.Fail(err)
	}
	if !owned {
		return web.Abort(http.StatusNotFound)
	}

	query := db.Table("cloud_items as item").
		Join("cloud_connections as connection", "connection.id", "=", "item.connection_id").
		WhereEq("item.connection_id", connectionID).
		WhereEq("connection.user_id", user.ID)
	if parent == 0 {
		query = query.WhereNull("item.parent_id")
	} else {
		folder, err := query.WhereEq("item.id", parent).WhereEq("item.kind", "folder").Exists(r)
		if err != nil {
			return web.Fail(err)
		}
		if !folder {
			return web.Abort(http.StatusNotFound)
		}
		query = query.WhereEq("item.parent_id", parent)
	}

	items, err := query.WhereGt("item.id", after).
		Select("item.id", "item.parent_id", "item.kind", "item.name", "item.mime_type", "item.size_bytes", "item.remote_modified_at", "item.indexed_at").
		OrderBy("item.id").Limit(pageSize + 1).Get[item](r)
	if err != nil {
		return web.Fail(err)
	}

	var nextAfter *int64
	if len(items) > pageSize {
		items = items[:pageSize]
		nextAfter = &items[pageSize-1].ID
	}
	return web.JSON(map[string]any{"items": items, "next_after": nextAfter})
}

func optionalID(value string) (int64, bool) {
	if value == "" {
		return 0, true
	}
	id, err := strconv.ParseInt(value, 10, 64)
	return id, err == nil && id > 0
}
