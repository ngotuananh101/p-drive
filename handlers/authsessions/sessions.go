package authsessions

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/date"
	"go.laravel.com/inertia"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/actions"
	"app/models"
	"app/services"
	"app/services/passwordless"
)

const emailKey = "auth_email_code"
const pendingKey = "auth_pending_login"
const googleErrorKey = "auth_google_error"
const freshKey = "auth_authenticated_at"
const freshLifetime = 10 * time.Minute

type emailInput struct {
	Email string `json:"email"`
}

func (f *emailInput) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Email, rule.Required, rule.Max(254), rule.Email))
}

type codeInput struct {
	Code string `json:"code"`
}

func (f *codeInput) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Code, rule.Required, rule.Regex(`^[0-9]{6}$`)))
}

func Create(r *web.Request) *web.Response {
	svc := services.From(r).Passwordless
	stage := "email"
	if pending, _ := r.Session().Value[string](pendingKey); pending != "" {
		stage = "totp"
	}
	googleError, _ := r.Session().Value[bool](googleErrorKey)
	return inertia.Render("Auth/Login", inertia.Props{
		"googleEnabled":  svc.GoogleEnabled(),
		"passkeyEnabled": svc.PasskeyEnabled(),
		"stage":          stage,
		"googleError":    googleError,
	}).WithHeader("Cache-Control", "no-store")
}

func Show(r *web.Request) *web.Response {
	return jsonResponse(map[string]any{"user": models.CurrentUser(r), "google_enabled": services.From(r).Passwordless.GoogleEnabled(), "passkey_enabled": services.From(r).Passwordless.PasskeyEnabled()})
}

func RequestEmail(r *web.Request) *web.Response {
	form, err := r.Validate[emailInput]()
	if err != nil {
		return web.Fail(err)
	}
	cfg := config.From(r)
	if cfg.Mail.Mailer == "log" && cfg.App.Env != config.Testing {
		return errorResponse("email_delivery_unavailable", http.StatusServiceUnavailable)
	}
	token := actions.NewLoginToken()
	sent, err := actions.RequestEmailCode(r, strings.TrimSpace(form.Email), token)
	if err != nil {
		return web.Fail(err)
	}
	if sent {
		r.Session().Put(emailKey, token)
	}
	return jsonResponse(map[string]string{"status": "accepted"}).WithStatus(http.StatusAccepted)
}

func VerifyEmail(r *web.Request) *web.Response {
	form, err := r.Validate[codeInput]()
	if err != nil {
		return web.Fail(err)
	}
	token, _ := r.Session().Value[string](emailKey)
	owner, err := actions.VerifyEmailCode(r, token, form.Code)
	if err != nil {
		return web.Fail(err)
	}
	if owner == nil {
		return invalid()
	}
	r.Session().Forget(emailKey)
	return afterPrimary(r, owner)
}

func VerifyTOTP(r *web.Request) *web.Response {
	form, err := r.Validate[codeInput]()
	if err != nil {
		return web.Fail(err)
	}
	token, _ := r.Session().Value[string](pendingKey)
	svc := services.From(r).Passwordless
	owner, err := actions.CompletePendingLogin(r, token, func(ctx context.Context, owner *models.User) (bool, error) {
		err := svc.VerifyTOTP(ctx, owner, form.Code)
		if errors.Is(err, passwordless.ErrInvalid) || errors.Is(err, passwordless.ErrEnrollmentRequired) {
			return false, nil
		}
		return err == nil, err
	})
	if err != nil {
		return web.Fail(err)
	}
	if owner == nil {
		return invalid()
	}
	return signIn(r, owner)
}

func Destroy(r *web.Request) *web.Response {
	if err := auth.Logout(r); err != nil {
		return web.Fail(err)
	}
	return web.NoContent().WithHeader("Cache-Control", "no-store")
}

func afterPrimary(r *web.Request, owner *models.User) *web.Response {
	enabled, err := services.From(r).Passwordless.HasTOTP(r, owner)
	if err != nil {
		return web.Fail(err)
	}
	if !enabled {
		return signIn(r, owner)
	}
	pending, err := actions.BeginPendingLogin(r, owner)
	if err != nil {
		return web.Fail(err)
	}
	r.Session().Regenerate()
	r.Session().Put(pendingKey, pending)
	return jsonResponse(map[string]string{"status": "totp_required"}).WithStatus(http.StatusAccepted)
}

func signIn(r *web.Request, owner *models.User) *web.Response {
	if err := auth.Login(r, owner, false); err != nil {
		return web.Fail(err)
	}
	r.Session().Forget(emailKey, pendingKey)
	r.Session().Put(freshKey, date.Now(r).Unix())
	return jsonResponse(map[string]any{"status": "authenticated", "user": owner})
}

func fresh(r *web.Request) bool {
	stamp, ok := r.Session().Value[int64](freshKey)
	age := date.Now(r).Sub(time.Unix(stamp, 0))
	return ok && age >= 0 && age < freshLifetime
}

func jsonResponse(v any) *web.Response { return web.JSON(v).WithHeader("Cache-Control", "no-store") }
func errorResponse(message string, status int) *web.Response {
	return jsonResponse(map[string]string{"error": message}).WithStatus(status)
}
func invalid() *web.Response {
	return errorResponse("invalid_or_expired_credentials", http.StatusUnauthorized)
}
