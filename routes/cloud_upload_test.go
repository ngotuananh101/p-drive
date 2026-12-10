package routes

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"app/handlers/cloudfiles"
	"app/models"
	"app/services/uploads"
)

type unavailableUploadTransports struct{}

func (unavailableUploadTransports) Multipart(context.Context, int64, int64) (uploads.MultipartTransport, error) {
	return nil, errors.New("not wired")
}

func (unavailableUploadTransports) Stream(context.Context, int64, int64) (uploads.StreamTransport, error) {
	return nil, errors.New("not wired")
}

func TestUploadRoutesAreAbsentUntilTransportsAreWired(t *testing.T) {
	t.Cleanup(func() { UseUploadTransports(nil) })
	for _, tt := range []struct {
		name     string
		provider cloudfiles.UploadTransportProvider
		absent   bool
	}{
		{name: "no provider", absent: true},
		{name: "provider wired", provider: unavailableUploadTransports{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			UseUploadTransports(nil)
			if tt.provider != nil {
				UseUploadTransports(tt.provider)
			}
			router := routing.New()
			cloudRoutes(router)
			handler, err := router.Handler()
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{
				"/clouds/42/items/uploads/7/parts",
				"/clouds/42/items/uploads/7/finalize",
				"/clouds/42/items/uploads/7/content",
				"/clouds/42/items/uploads/7",
			} {
				request := httptest.NewRequest(http.MethodOptions, path, nil)
				recorder := httptest.NewRecorder()
				kernel := &web.Kernel{Config: config.Default(), Handler: handler}
				kernel.ServeHTTP(recorder, request)

				if tt.absent && recorder.Code != http.StatusNotFound {
					t.Fatalf("%s status = %d, want 404 when no transport is wired", path, recorder.Code)
				}
				if !tt.absent && recorder.Code == http.StatusNotFound {
					t.Fatalf("%s upload route was not registered with a transport provider", path)
				}
			}
		})
	}
}

func TestRawUploadRouteRunsTheGuardAfterAuthentication(t *testing.T) {
	t.Cleanup(func() { UseUploadTransports(nil) })
	UseUploadTransports(unavailableUploadTransports{})
	router := routing.New().Middleware(auth.Via(func(*web.Request) (*models.User, error) {
		return &models.User{ID: 5}, nil
	}))
	cloudRoutes(router)
	handler, err := router.Handler()
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/clouds/42/items/uploads/7/content", nil)
	request.Header.Set("Content-Type", "application/octet-stream")
	request.TransferEncoding = []string{"chunked"}
	recorder := httptest.NewRecorder()
	kernel := &web.Kernel{Config: config.Default(), Handler: handler}
	kernel.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusLengthRequired {
		t.Fatalf("status = %d body = %s, want the raw guard's 411", recorder.Code, recorder.Body)
	}
}
