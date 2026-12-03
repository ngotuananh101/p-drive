package authsessions

import (
	"errors"
	"net/http"
	"strings"

	"go.laravel.com/web"

	"app/models"
	"app/services"
	"app/services/passwordless"
)

func BeginTOTP(r *web.Request) *web.Response {
	if !fresh(r) {
		return reauthenticationRequired()
	}
	enrollment, err := services.From(r).Passwordless.BeginTOTP(r, models.CurrentUser(r))
	if err != nil {
		return factorFailure(err)
	}
	return jsonResponse(enrollment)
}

func ConfirmTOTP(r *web.Request) *web.Response {
	if !fresh(r) {
		return reauthenticationRequired()
	}
	form, err := r.Validate[codeInput]()
	if err != nil {
		return web.Fail(err)
	}
	if err = services.From(r).Passwordless.ConfirmTOTP(r, models.CurrentUser(r), form.Code); err != nil {
		return factorFailure(err)
	}
	return jsonResponse(map[string]string{"status": "enrolled"})
}

func BeginGoogle(r *web.Request) *web.Response { return beginGoogle(r, nil) }

func BeginGoogleLink(r *web.Request) *web.Response {
	if !fresh(r) {
		return reauthenticationRequired()
	}
	return beginGoogle(r, models.CurrentUser(r))
}

func beginGoogle(r *web.Request, owner *models.User) *web.Response {
	url, err := services.From(r).Passwordless.BeginGoogle(r, owner)
	if err != nil {
		return factorFailure(err)
	}
	return jsonResponse(map[string]string{"url": url})
}

type googleCallback struct {
	State string `json:"state"`
	Code  string `json:"code"`
}

func FinishGoogle(r *web.Request) *web.Response { return finishGoogle(r, nil) }

func FinishGoogleLink(r *web.Request) *web.Response {
	if !fresh(r) {
		return reauthenticationRequired()
	}
	return finishGoogle(r, models.CurrentUser(r))
}

func finishGoogle(r *web.Request, owner *models.User) *web.Response {
	query, err := r.Query[googleCallback]()
	if err != nil || query.State == "" || query.Code == "" {
		return invalid()
	}
	user, err := services.From(r).Passwordless.FinishGoogle(r, owner, query.State, query.Code)
	if err != nil {
		return factorFailure(err)
	}
	if owner != nil {
		return jsonResponse(map[string]string{"status": "linked"}).WithHeader("Referrer-Policy", "no-referrer")
	}
	return afterPrimary(r, user).WithHeader("Referrer-Policy", "no-referrer")
}

func BeginPasskey(r *web.Request) *web.Response {
	options, err := services.From(r).Passwordless.BeginPasskeyLogin(r)
	if err != nil {
		return factorFailure(err)
	}
	return jsonResponse(options)
}

func FinishPasskey(r *web.Request) *web.Response {
	user, err := services.From(r).Passwordless.FinishPasskeyLogin(r, r.Body)
	if err != nil {
		return factorFailure(err)
	}
	return signIn(r, user)
}

func BeginPasskeyEnrollment(r *web.Request) *web.Response {
	if !fresh(r) {
		return reauthenticationRequired()
	}
	options, err := services.From(r).Passwordless.BeginPasskeyEnrollment(r, models.CurrentUser(r))
	if err != nil {
		return factorFailure(err)
	}
	return jsonResponse(options)
}

type passkeyLabel struct {
	Label string `json:"label"`
}

func FinishPasskeyEnrollment(r *web.Request) *web.Response {
	if !fresh(r) {
		return reauthenticationRequired()
	}
	query, err := r.Query[passkeyLabel]()
	if err != nil {
		return web.Fail(err)
	}
	label := strings.TrimSpace(query.Label)
	if label == "" {
		label = "Passkey"
	}
	if len(label) > 80 {
		return errorResponse("invalid_passkey_label", http.StatusUnprocessableEntity)
	}
	if err := services.From(r).Passwordless.FinishPasskeyEnrollment(r, models.CurrentUser(r), label, r.Body); err != nil {
		return factorFailure(err)
	}
	return jsonResponse(map[string]string{"status": "enrolled"}).WithStatus(http.StatusCreated)
}

func factorFailure(err error) *web.Response {
	switch {
	case errors.Is(err, passwordless.ErrInvalid), errors.Is(err, passwordless.ErrEnrollmentRequired):
		return invalid()
	case errors.Is(err, passwordless.ErrUnavailable):
		return errorResponse("method_unavailable", http.StatusServiceUnavailable)
	case errors.Is(err, passwordless.ErrAlreadyEnrolled):
		return errorResponse("already_enrolled", http.StatusConflict)
	default:
		return web.Fail(err)
	}
}

func reauthenticationRequired() *web.Response {
	return errorResponse("recent_login_required", http.StatusForbidden)
}
