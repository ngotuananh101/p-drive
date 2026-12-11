package routes

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"go.laravel.com/routing"

	"app/handlers/cloudfiles"
	"app/services/uploads"
)

type inertChunkFinishStore struct{}

func (inertChunkFinishStore) Load(context.Context, int64, int64, int64) (uploads.ChunkIntakeRecord, bool, error) {
	return uploads.ChunkIntakeRecord{}, false, nil
}

func (inertChunkFinishStore) Save(_ context.Context, record uploads.ChunkIntakeRecord) (uploads.ChunkIntakeRecord, error) {
	return record, nil
}

func TestChunkFinishRoutesStayUnmountedUntilWired(t *testing.T) {
	t.Cleanup(func() { UseChunkFinish(nil) })
	finish := cloudfiles.NewChunkFinish(inertChunkFinishStore{}, inertChunkReservations{})

	for _, tt := range []struct {
		name   string
		finish *cloudfiles.ChunkFinish
	}{
		{name: "no finish"},
		{name: "finish wired", finish: finish},
	} {
		t.Run(tt.name, func(t *testing.T) {
			UseChunkFinish(nil)
			if tt.finish != nil {
				UseChunkFinish(tt.finish)
			}
			router := routing.New()
			cloudRoutes(router)

			found := map[string][]string{}
			for _, route := range router.Routes() {
				if route.Name == "clouds.items.uploads.chunks.finish" || route.Name == "clouds.items.uploads.chunks.status" {
					found[route.Name] = route.Methods
				}
			}
			if tt.finish == nil {
				if len(found) != 0 {
					t.Fatalf("chunk finish routes mounted without the seam: %v", found)
				}

				return
			}
			if methods := found["clouds.items.uploads.chunks.finish"]; !slices.Equal(methods, []string{http.MethodPost}) {
				t.Fatalf("finish route methods = %v, want POST", methods)
			}
			if methods := found["clouds.items.uploads.chunks.status"]; !slices.Contains(methods, http.MethodGet) || slices.Contains(methods, http.MethodPost) {
				t.Fatalf("status route methods = %v, want GET", methods)
			}
		})
	}
}
