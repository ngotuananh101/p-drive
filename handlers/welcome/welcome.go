package welcome

import (
	"go.laravel.com/auth"
	"go.laravel.com/inertia"
	"go.laravel.com/web"
)

func Show(r *web.Request) *web.Response {
	return inertia.Render("Welcome", inertia.Props{"signedIn": auth.Check(r)})
}
