package routes

import (
	"testing"

	"go.laravel.com/routing"

	"app/handlers/cloudfiles"
)

func TestLegacyUploadRouteFollowsTheChunkIntake(t *testing.T) {
	t.Cleanup(func() {
		UseChunkIngress(nil)
		UseChunkFinish(nil)
	})
	for _, tt := range []struct {
		name   string
		wire   func(t *testing.T)
		absent bool
	}{
		{name: "chunk intake disabled", absent: false},
		{name: "chunk ingress wired", wire: func(t *testing.T) { UseChunkIngress(newChunkRouteIngress(t)) }, absent: true},
		{
			name: "chunk finish wired",
			wire: func(*testing.T) {
				UseChunkFinish(cloudfiles.NewChunkFinish(inertChunkFinishStore{}, inertChunkReservations{}))
			},
			absent: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			UseChunkIngress(nil)
			UseChunkFinish(nil)
			if tt.wire != nil {
				tt.wire(t)
			}
			router := routing.New()
			cloudRoutes(router)

			mounted := false
			for _, route := range router.Routes() {
				if route.Name == "clouds.items.upload" {
					mounted = true
				}
			}
			if mounted == tt.absent {
				t.Fatalf("legacy upload route mounted = %t, want %t", mounted, !tt.absent)
			}
		})
	}
}
