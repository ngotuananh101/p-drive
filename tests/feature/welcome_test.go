package feature_test

import (
	"testing"

	"app/models"
	"app/tests"
)

func TestLandingAndHomeAccess(t *testing.T) {
	client := tests.New(t)

	client.Get("/").AssertOK().AssertInertia("Welcome").AssertProp("signedIn", false)
	client.Get("/home").AssertRedirect("/login").AssertInertia("Auth/Login")

	owner := &models.User{ID: 1, Name: "Test owner", Email: "owner@example.test"}
	client.ActingAs(owner).Get("/").AssertOK().AssertInertia("Welcome").AssertProp("signedIn", true)
	client.ActingAs(owner).Get("/home").AssertOK().AssertInertia("Home").AssertProp("owner", map[string]string{"name": owner.Name})
	client.ActingAs(owner).WithoutRedirects().Get("/login").AssertRedirect("/home")
}
