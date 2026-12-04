package feature_test

import (
	"testing"

	"go.laravel.com/laraveltest"

	"app/tests"
)

func TestTheLoginPageRendersForGuests(t *testing.T) {
	client := tests.New(t, laraveltest.Env(map[string]string{
		"GOOGLE_CLIENT_ID": "", "GOOGLE_CLIENT_SECRET": "", "GOOGLE_REDIRECT_URL": "",
		"PASSKEY_RP_ID": "", "PASSKEY_ORIGINS": "",
	}))
	client.Get("/login").AssertOK().AssertInertia("Auth/Login").
		AssertProp("stage", "email").AssertProp("googleEnabled", false).
		AssertProp("passkeyEnabled", false).AssertProp("googleError", false)

	client.Get("/auth/google/callback?error=access_denied").AssertRedirect("/login").
		AssertInertia("Auth/Login").AssertProp("googleError", true)
	client.Get("/login").AssertInertia("Auth/Login").AssertProp("googleError", false)
}
