package home

import (
	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"app/models"
)

func Show(r *web.Request) *web.Response {
	owner := models.CurrentUser(r)
	return inertia.Render("Home", inertia.Props{"owner": map[string]string{"name": owner.Name}}).WithHeader("Cache-Control", "no-store")
}
