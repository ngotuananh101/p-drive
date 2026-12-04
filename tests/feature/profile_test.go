package feature_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"go.laravel.com/db"

	"app/database/factories"
	"app/tests"
)

const profileEndpoint = "/auth/settings/profile"

func TestProfileUpdateRequiresAuthentication(t *testing.T) {
	client := tests.New(t)
	client.Patch(profileEndpoint, nil).
		AssertUnauthorized().
		AssertHeaderContains("Content-Type", "application/json").
		AssertGuest()
}

func TestProfileUpdateChangesOnlyTheOwnersName(t *testing.T) {
	client := tests.New(t)
	owner := client.Create(factories.User)
	name := strings.Repeat("🌿", 100)

	client.ActingAs(&owner).PatchJSON(profileEndpoint, map[string]string{
		"name":  "\u2003" + name + "  ",
		"email": "changed@example.com",
	}).AssertOK().AssertJSONPath("name", name).AssertJSONCount("", 1)

	client.AssertDatabaseHas("users", db.Values{"id": owner.ID, "name": name, "email": owner.Email})
}

func TestProfileUpdateRejectsInvalidNames(t *testing.T) {
	for _, tc := range []struct {
		label string
		body  map[string]any
	}{
		{"missing", map[string]any{}},
		{"null", map[string]any{"name": nil}},
		{"only whitespace", map[string]any{"name": " \t\u2003"}},
		{"number", map[string]any{"name": 42}},
		{"too long", map[string]any{"name": strings.Repeat("🌿", 101)}},
		{"contains NUL", map[string]any{"name": "Name\x00"}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			client := tests.New(t)
			owner := client.Create(factories.User)
			originalName := owner.Name

			client.ActingAs(&owner).PatchJSON(profileEndpoint, tc.body).
				AssertStatus(http.StatusUnprocessableEntity).AssertInvalid("name")
			client.AssertDatabaseHas("users", db.Values{"id": owner.ID, "name": originalName})
		})
	}
}

func TestProfileUpdateRequiresJSON(t *testing.T) {
	client := tests.New(t)
	owner := client.Create(factories.User)
	client.ActingAs(&owner).Patch(profileEndpoint, url.Values{"name": {"Form name"}}).
		AssertStatus(http.StatusUnprocessableEntity).AssertInvalid("name")
}
