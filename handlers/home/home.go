package home

import (
	"go.laravel.com/inertia"
	"go.laravel.com/web"
)

func Show(*web.Request) *web.Response {
	return inertia.Render("Home").WithHeader("Cache-Control", "no-store")
}
