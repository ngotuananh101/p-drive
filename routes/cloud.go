package routes

import (
	"net/http"

	"go.laravel.com/auth"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"app/handlers/cloudfiles"
	"app/services/uploads"
)

// uploadTransports is the integration seam for the concrete provider adapters.
// It stays nil in this slice. Reserve and cancel still mount when the chunk
// intake is enabled; only parts, finalize, and the raw body need a transport.
var uploadTransports cloudfiles.UploadTransportProvider

// chunkIngress is the integration seam for the durable chunk reservation
// resolver and private spool. It stays nil in this slice, so the chunk route is
// not mounted until those are wired.
var chunkIngress *cloudfiles.ChunkIngress

// chunkFinish is the integration seam for the durable chunk intake store and
// reservation reader. It stays nil in this slice, so the finish and status
// routes are not mounted until those are wired.
var chunkFinish *cloudfiles.ChunkFinish

// UseChunkIngress enables the inactive chunk ingress route. Integration must
// call it before routes are registered.
func UseChunkIngress(ingress *cloudfiles.ChunkIngress) {
	chunkIngress = ingress
}

// UseChunkFinish enables the inactive chunk finish and status routes.
// Integration must call it before routes are registered.
func UseChunkFinish(finish *cloudfiles.ChunkFinish) {
	chunkFinish = finish
}

// UseUploadTransports enables the upload routes. Integration must call it before
// routes are registered.
func UseUploadTransports(provider cloudfiles.UploadTransportProvider) {
	uploadTransports = provider
}

func cloudRoutes(route *routing.Router) {
	clouds := route.JSON().Middleware(auth.Authenticate{}, middleware.CacheHeaders{NoStore: true})
	clouds.Get("/clouds", cloudfiles.Index).Name("clouds.index")
	clouds.Get("/clouds/{connection}/edit", cloudfiles.Edit).Name("clouds.edit")
	clouds.Patch("/clouds/{connection}", cloudfiles.Update).Name("clouds.update")
	clouds.Delete("/clouds/{connection}", cloudfiles.Destroy).Name("clouds.destroy")
	clouds.Post("/clouds/s3", cloudfiles.ConnectS3).Name("clouds.s3.connect")
	clouds.Post("/clouds/{connection}/browse", cloudfiles.BrowseS3).Name("clouds.s3.browse")
	clouds.Post("/clouds/{connection}/cors/preview", cloudfiles.PreviewCORS).Name("clouds.cors.preview")
	clouds.Post("/clouds/{connection}/cors/apply", cloudfiles.ApplyCORS).Name("clouds.cors.apply")
	clouds.Get("/clouds/{connection}/items", cloudfiles.IndexItems).Name("clouds.items.index")
	clouds.Get("/clouds/{connection}/items/{item}/download", cloudfiles.Download).Name("clouds.items.download")
	clouds.Get("/clouds/{connection}/items/{item}/preview", cloudfiles.Preview).Name("clouds.items.preview")
	clouds.Get("/clouds/{connection}/items/{item}/preview-content", cloudfiles.PreviewContent).Name("clouds.items.preview-content")
	clouds.Post("/clouds/{connection}/items/folders", cloudfiles.CreateFolder).Name("clouds.items.folders")
	clouds.Patch("/clouds/{connection}/items/{item}/name", cloudfiles.Rename).Name("clouds.items.name")
	clouds.Patch("/clouds/{connection}/items/{item}/parent", cloudfiles.Move).Name("clouds.items.parent")
	clouds.Post("/clouds/{connection}/items/{item}/trash", cloudfiles.TrashFile).Name("clouds.items.trash")
	clouds.Delete("/clouds/{connection}/items/{item}", cloudfiles.PermanentlyDeleteFile).Name("clouds.items.destroy")
	clouds.Get("/clouds/{connection}/trash", cloudfiles.ListTrash).Name("clouds.trash.index")
	clouds.Post("/clouds/{connection}/trash/{item}/restore", cloudfiles.RestoreTrash).Name("clouds.trash.restore")
	clouds.Post("/clouds/{connection}/folders/{item}/operations", cloudfiles.QueueFolderOperation).Name("clouds.folders.operations")
	clouds.Get("/clouds/{connection}/folder-operations", cloudfiles.FolderOperationStatus).Name("clouds.folder-operations.index")
	clouds.Post("/clouds/{connection}/trash/{item}/restore-tree", cloudfiles.QueueFolderRestore).Name("clouds.trash.restore-tree")
	registerLegacyUploadRoute(clouds)
	registerUploadRoutes(clouds)
	registerChunkIngress(clouds)
	registerChunkFinish(clouds)
}

func registerChunkFinish(clouds *routing.Router) {
	if chunkFinish == nil {
		return
	}
	clouds.Get("/clouds/{connection}/items/uploads/{upload}/chunks", chunkFinish.Status).
		Name("clouds.items.uploads.chunks.status")
	clouds.Post("/clouds/{connection}/items/uploads/{upload}/chunks/finish", chunkFinish.Finish).
		Limits(web.Limits{Body: 1 << 10}).
		Name("clouds.items.uploads.chunks.finish")
}

func registerChunkIngress(clouds *routing.Router) {
	if chunkIngress == nil {
		return
	}
	clouds.Handle(http.MethodPut+" /clouds/{connection}/items/uploads/{upload}/chunks/{index}", chunkIngress).
		Middleware(cloudfiles.ChunkBodyLimit{}).
		Timeout(0).
		Name("clouds.items.uploads.chunks.store")
}

// registerLegacyUploadRoute keeps the whole-file proxy upload only while the
// chunk intake is unwired. Once chunk intake is enabled the browser stages
// chunks and the retired route disappears.
func registerLegacyUploadRoute(clouds *routing.Router) {
	if chunkIngress != nil || chunkFinish != nil {
		return
	}
	clouds.Post("/clouds/{connection}/items/upload", cloudfiles.Upload).
		Limits(web.Limits{Uploads: 16 << 20}).
		Name("clouds.items.upload")
}

func registerUploadRoutes(clouds *routing.Router) {
	// Reserve and cancel are mounted whenever the chunk intake is enabled, even
	// without provider transports: a proxy reservation is staged locally and
	// transferred by the worker, so the browser can start chunking. Parts,
	// finalize, and the raw body still need a concrete provider transport.
	if chunkFinish == nil && uploadTransports == nil {
		return
	}
	handlers := cloudfiles.NewUploadHandlers(uploads.NewService(uploads.NewPostgresStore()), cloudfiles.NewDBUploadReader(), uploadTransports)
	if chunkFinish != nil {
		handlers.UseChunkIntake(uploads.NewPostgresChunkIntakeStore())
	}
	jsonLimit := web.Limits{Body: 16 << 10}
	clouds.Post("/clouds/{connection}/items/uploads", handlers.Reserve).Limits(jsonLimit).Name("clouds.items.uploads.store")
	clouds.Delete("/clouds/{connection}/items/uploads/{upload}", handlers.Cancel).Name("clouds.items.uploads.cancel")
	if uploadTransports == nil {
		return
	}
	clouds.Post("/clouds/{connection}/items/uploads/{upload}/parts", handlers.SignPart).Limits(jsonLimit).Name("clouds.items.uploads.parts")
	clouds.Post("/clouds/{connection}/items/uploads/{upload}/finalize", handlers.Finalize).Limits(web.Limits{Body: 16 << 20}).Name("clouds.items.uploads.finalize")
	clouds.Post("/clouds/{connection}/items/uploads/{upload}/content", handlers.Body).
		Middleware(cloudfiles.NewRawUploadGuard(cloudfiles.NewDBRawUploadResolver(), cloudfiles.DefaultRawUploadConcurrency)).
		Name("clouds.items.uploads.body")
}
