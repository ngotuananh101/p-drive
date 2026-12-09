package routes

import (
	"net/http"

	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"app/handlers/cloudfiles"
	"app/handlers/home"
	"app/handlers/welcome"
)

func Web(route *routing.Router, cfg *config.Config) {
	route.Get("/", welcome.Show).Name("welcome")
	route.Get("/home", home.Show).Name("home").Middleware(auth.Authenticate{})
	route.Get("/c/new", home.Show).Name("home.connect").Middleware(auth.Authenticate{})
	route.Get("/home/connect", home.RedirectLegacy).Middleware(auth.Authenticate{})
	route.Get("/c/{connection}", home.Show).Name("home.cloud").Middleware(auth.Authenticate{})
	route.Get("/home/clouds/{connection}", home.RedirectLegacy).Middleware(auth.Authenticate{})
	route.Get("/c/{connection}/folders/{folder}", home.Show).Name("home.folder").Middleware(auth.Authenticate{})
	route.Get("/c/{connection}/items/{item}/viewer", cloudfiles.Viewer).Name("clouds.items.viewer").Middleware(auth.Authenticate{})
	route.Get("/home/clouds/{connection}/folders/{folder}", home.RedirectLegacy).Middleware(auth.Authenticate{})
	authRoutes(route)
	cloudRoutes(route)

	route.Fallback(func(*web.Request) *web.Response {
		return web.Abort(http.StatusNotFound)
	})
}
