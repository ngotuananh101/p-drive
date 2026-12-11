package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// TestLegacyWholeFileUploadRouteIsRetired pins the replacement: a proxy upload
// arrives as chunks under a reservation, so the old whole-file endpoint must not
// exist for any wiring.
func TestLegacyWholeFileUploadRouteIsRetired(t *testing.T) {
	router := routing.New()
	cloudRoutes(router)
	handler, err := router.Handler()
	if err != nil {
		t.Fatal(err)
	}
	kernel := &web.Kernel{Config: config.Default(), Handler: handler}

	legacy := httptest.NewRequest(http.MethodPost, "/clouds/42/items/upload", nil)
	legacyRecorder := httptest.NewRecorder()
	kernel.ServeHTTP(legacyRecorder, legacy)
	// The path now only matches unrelated item routes, so the legacy POST must
	// not be accepted: it is either unknown (404) or a method mismatch (405).
	if code := legacyRecorder.Code; code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Fatalf("legacy upload status = %d, want 404 or 405", code)
	}

	folder := httptest.NewRequest(http.MethodPost, "/clouds/42/items/folders", nil)
	folderRecorder := httptest.NewRecorder()
	kernel.ServeHTTP(folderRecorder, folder)
	if folderRecorder.Code == http.StatusNotFound {
		t.Fatal("folder creation route must stay mounted")
	}
}
