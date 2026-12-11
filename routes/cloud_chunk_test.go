package routes

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"app/handlers/cloudfiles"
	"app/models"
	"app/services/uploads"
)

type inertChunkReservations struct{}

func (inertChunkReservations) ResolveChunk(context.Context, int64, int64, int64) (cloudfiles.ChunkReservation, error) {
	return cloudfiles.ChunkReservation{}, errors.New("not wired")
}

func newChunkRouteIngress(t *testing.T) *cloudfiles.ChunkIngress {
	t.Helper()

	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	spool, err := uploads.NewChunkSpool(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { spool.Close() })

	return cloudfiles.NewChunkIngress(spool, inertChunkReservations{})
}

func TestChunkIngressRouteStaysUnmountedUntilWired(t *testing.T) {
	t.Cleanup(func() { UseChunkIngress(nil) })
	ingress := newChunkRouteIngress(t)
	for _, tt := range []struct {
		name    string
		ingress *cloudfiles.ChunkIngress
		absent  bool
	}{
		{name: "no ingress", absent: true},
		{name: "ingress wired", ingress: ingress},
	} {
		t.Run(tt.name, func(t *testing.T) {
			UseChunkIngress(nil)
			if tt.ingress != nil {
				UseChunkIngress(tt.ingress)
			}
			router := routing.New()
			cloudRoutes(router)
			handler, err := router.Handler()
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodOptions, "/clouds/42/items/uploads/7/chunks/0", nil)
			recorder := httptest.NewRecorder()
			kernel := &web.Kernel{Config: config.Default(), Handler: handler}
			kernel.ServeHTTP(recorder, request)

			if tt.absent && recorder.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404 before the chunk ingress is wired", recorder.Code)
			}
			if !tt.absent && recorder.Code == http.StatusNotFound {
				t.Fatal("chunk route was not registered with a chunk ingress")
			}
			if !tt.absent {
				assertChunkRouteMetadata(t, router)
			}
		})
	}
}

func assertChunkRouteMetadata(t *testing.T, router *routing.Router) {
	t.Helper()

	for _, route := range router.Routes() {
		if route.Name != "clouds.items.uploads.chunks.store" {
			continue
		}
		if !route.Standard {
			t.Fatal("chunk route is not a standard route; the framework would parse its body")
		}
		if len(route.Methods) != 1 || route.Methods[0] != http.MethodPut {
			t.Fatalf("chunk route methods = %v, want PUT", route.Methods)
		}
		if !strings.Contains(strings.Join(route.Middleware, " "), "ChunkBodyLimit") {
			t.Fatalf("chunk route middleware = %v, want the post-auth body limit", route.Middleware)
		}

		return
	}
	t.Fatal("chunk route metadata was not registered")
}

func TestChunkIngressRouteRunsAuthenticationWhenWired(t *testing.T) {
	t.Cleanup(func() { UseChunkIngress(nil) })
	UseChunkIngress(newChunkRouteIngress(t))
	router := routing.New().Middleware(auth.Via(func(*web.Request) (*models.User, error) {
		return nil, nil
	}))
	cloudRoutes(router)
	handler, err := router.Handler()
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPut, "/clouds/42/items/uploads/7/chunks/0", nil)
	request.Header.Set("Content-Type", "application/octet-stream")
	recorder := httptest.NewRecorder()
	kernel := &web.Kernel{Config: config.Default(), Handler: handler}
	kernel.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d body = %s, want the inherited auth guard's 401", recorder.Code, recorder.Body)
	}
}

// TestChunkModeMountsReserveAndCancelWithoutUploadTransports keeps the chunk
// flow startable: reserve and cancel do not need a provider transport, while
// parts, finalize, and the raw body route still do.
func TestChunkModeMountsReserveAndCancelWithoutUploadTransports(t *testing.T) {
	t.Cleanup(func() {
		UseChunkFinish(nil)
		UseUploadTransports(nil)
	})
	for _, tt := range []struct {
		name  string
		chunk bool
	}{
		{name: "chunk intake enabled", chunk: true},
		{name: "chunk intake disabled"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			UseUploadTransports(nil)
			UseChunkFinish(nil)
			if tt.chunk {
				UseChunkFinish(cloudfiles.NewChunkFinish(inertChunkFinishStore{}, inertChunkReservations{}))
			}
			router := routing.New()
			cloudRoutes(router)

			found := map[string][]string{}
			for _, route := range router.Routes() {
				switch route.Name {
				case "clouds.items.uploads.store", "clouds.items.uploads.cancel",
					"clouds.items.uploads.parts", "clouds.items.uploads.finalize", "clouds.items.uploads.body":
					found[route.Name] = route.Methods
				}
			}

			chunkOnly := map[string]string{
				"clouds.items.uploads.store":  http.MethodPost,
				"clouds.items.uploads.cancel": http.MethodDelete,
			}
			for name, method := range chunkOnly {
				methods, mounted := found[name]
				if !tt.chunk {
					if mounted {
						t.Fatalf("%s mounted without the chunk intake: %v", name, methods)
					}

					continue
				}
				if !slices.Equal(methods, []string{method}) {
					t.Fatalf("%s methods = %v, want %s", name, methods, method)
				}
			}
			for _, name := range []string{"clouds.items.uploads.parts", "clouds.items.uploads.finalize", "clouds.items.uploads.body"} {
				if methods, mounted := found[name]; mounted {
					t.Fatalf("%s mounted without a provider transport: %v", name, methods)
				}
			}
		})
	}
}
