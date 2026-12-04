package routes

import (
	"go.laravel.com/auth"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"app/handlers/authsessions"
	"app/handlers/profile"
)

func authRoutes(route *routing.Router) {
	route.Get("/login", authsessions.Create).Name("login").Middleware(auth.RedirectIfAuthenticated{})

	route.Prefix("/auth").Group(func(route *routing.Router) {
		route.Get("/session", authsessions.Show)
		route.Post("/email/request", authsessions.RequestEmail).Middleware(middleware.ThrottlePerMinute(4))
		route.Post("/email/verify", authsessions.VerifyEmail).Middleware(middleware.ThrottlePerMinute(10))
		route.Post("/totp/verify", authsessions.VerifyTOTP).Middleware(middleware.ThrottlePerMinute(10))
		route.Post("/google/start", authsessions.BeginGoogle).Middleware(middleware.ThrottlePerMinute(10))
		route.Get("/google/callback", authsessions.FinishGoogle).Middleware(middleware.ThrottlePerMinute(10))
		route.Post("/passkey/start", authsessions.BeginPasskey).Middleware(middleware.ThrottlePerMinute(10))
		route.Post("/passkey/finish", authsessions.FinishPasskey).Middleware(middleware.ThrottlePerMinute(10)).Limits(web.Limits{Body: 64 << 10})
		route.Middleware(auth.Authenticate{}).Group(func(route *routing.Router) {
			route.Delete("/session", authsessions.Destroy)
			route.JSON().Patch("/settings/profile", profile.Update)
			route.Post("/settings/totp/start", authsessions.BeginTOTP).Middleware(middleware.ThrottlePerMinute(5))
			route.Post("/settings/totp/confirm", authsessions.ConfirmTOTP).Middleware(middleware.ThrottlePerMinute(10))
			route.Post("/settings/passkey/start", authsessions.BeginPasskeyEnrollment).Middleware(middleware.ThrottlePerMinute(5))
			route.Post("/settings/passkey/finish", authsessions.FinishPasskeyEnrollment).Middleware(middleware.ThrottlePerMinute(10)).Limits(web.Limits{Body: 64 << 10})
		})
	})
}
