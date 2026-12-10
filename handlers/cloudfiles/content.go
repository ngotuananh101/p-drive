package cloudfiles

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/models"
	"app/services"
	"app/services/cloudstorage"
)

const previewLimit int64 = 16 << 20

var errPreviewTooLarge = errors.New("preview exceeds the size limit")

type contentItem struct {
	ID               int64
	ConnectionID     int64
	Kind             string
	Name             string
	MIMEType         *string `db:"mime_type"`
	SizeBytes        *int64  `db:"size_bytes"`
	ProviderRef      string
	Provider         string
	Status           string
	Settings         string
	EncryptedPayload []byte
	ExpiresAt        *time.Time
}

func Download(r *web.Request) *web.Response { return content(r, false) }
func Preview(r *web.Request) *web.Response  { return content(r, true) }

func PreviewContent(r *web.Request) *web.Response {
	connectionID, itemID, ok := contentIDs(r)
	if !ok {
		return web.Abort(http.StatusNotFound)
	}
	row, err := contentItemByID(r, connectionID, itemID)
	if err != nil {
		return web.Fail(err)
	}
	if row.Status != "active" {
		return web.Abortf(http.StatusConflict, "Cloud connection is not active")
	}
	files, err := cloudstorage.ResolveFiles(services.From(r).CloudCredentials, row.ConnectionID, row.Provider, row.Settings, row.EncryptedPayload, row.ExpiresAt)
	if err != nil {
		return contentFailure(err)
	}
	target := cloudstorage.Item{ID: row.ID, ConnectionID: row.ConnectionID, Ref: cloudstorage.Ref(row.ProviderRef), Name: row.Name}
	data, err := readAttachment(r, files, target, row.SizeBytes, previewLimit)
	if errors.Is(err, errPreviewTooLarge) {
		return web.Abort(http.StatusRequestEntityTooLarge)
	}
	if err != nil {
		return contentFailure(err)
	}
	return previewResponse(row.Name, previewMIME(row.Name, row.MIMEType), data)
}

func content(r *web.Request, preview bool) *web.Response {
	connectionID, itemID, ok := contentIDs(r)
	if !ok {
		return web.Abort(http.StatusNotFound)
	}
	row, err := contentItemByID(r, connectionID, itemID)
	if err != nil {
		return web.Fail(err)
	}
	if row.Status != "active" {
		return web.Abortf(http.StatusConflict, "Cloud connection is not active")
	}
	if !preview {
		redirect, direct, err := directDownload(row, services.From(r).CloudCredentials, date.Now(r))
		if err != nil {
			return contentFailure(err)
		}
		if direct {
			return redirect
		}
	}
	files, err := cloudstorage.ResolveFiles(services.From(r).CloudCredentials, row.ConnectionID, row.Provider, row.Settings, row.EncryptedPayload, row.ExpiresAt)
	if err != nil {
		return contentFailure(err)
	}
	target := cloudstorage.Item{ID: row.ID, ConnectionID: row.ConnectionID, Ref: cloudstorage.Ref(row.ProviderRef), Name: row.Name}
	var res *web.Response
	if preview {
		stream, contentType, err := files.Preview(r, target)
		if err != nil {
			return contentFailure(err)
		}
		res = web.Stream(func(w io.Writer) error {
			defer stream.Close()
			_, err := io.Copy(w, stream)
			return err
		}).WithHeader("Content-Type", contentType).WithHeader("Content-Security-Policy", "sandbox; default-src 'none'")
	} else {
		stream, err := files.Open(r, target)
		if err != nil {
			return contentFailure(err)
		}
		res = web.Attachment(row.Name, stream).WithHeader("Content-Type", "application/octet-stream")
	}
	return res.WithHeader("X-Content-Type-Options", "nosniff").WithHeader("Cache-Control", "no-store")
}

// directDownload returns a presigned provider redirect only when the connection
// opts in; direct false leaves the existing proxied download path in charge.
func directDownload(row contentItem, cipher *cloudstorage.CredentialCipher, now time.Time) (*web.Response, bool, error) {
	if row.Provider != "s3" {
		return nil, false, nil
	}
	location, direct, err := cloudstorage.PresignDownload(cipher, row.ConnectionID, row.Settings, row.EncryptedPayload, row.ExpiresAt, cloudstorage.Ref(row.ProviderRef), row.Name, now)
	if err != nil {
		return nil, true, err
	}
	if !direct {
		return nil, false, nil
	}
	return web.Redirect(location).
		WithHeader("Cache-Control", "no-store").
		WithHeader("Referrer-Policy", "no-referrer"), true, nil
}

func contentIDs(r *web.Request) (int64, int64, bool) {
	connectionID, err := r.PathInt("connection")
	if err != nil || connectionID <= 0 {
		return 0, 0, false
	}
	itemID, err := r.PathInt("item")
	if err != nil || itemID <= 0 {
		return 0, 0, false
	}
	return connectionID, itemID, true
}

func contentItemByID(r *web.Request, connectionID, itemID int64) (contentItem, error) {
	return db.SelectOne[contentItem](r, `select i.id, i.connection_id, i.kind, i.name, i.mime_type, i.size_bytes, i.provider_ref, c.provider, c.status, c.settings::text as settings,
  coalesce(k.encrypted_payload, ''::bytea) as encrypted_payload, k.expires_at
  from cloud_items i join cloud_connections c on c.id=i.connection_id
  left join cloud_credentials k on k.connection_id=c.id
  where i.id=? and i.connection_id=? and c.user_id=? and i.kind='file'`, itemID, connectionID, models.CurrentUser(r).ID)
}

func previewSizeExceeded(size *int64, limit int64) bool {
	return size != nil && *size > limit
}

func readPreview(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errPreviewTooLarge
	}
	return data, nil
}

func readAttachment(ctx context.Context, files *cloudstorage.Files, target cloudstorage.Item, size *int64, limit int64) ([]byte, error) {
	if previewSizeExceeded(size, limit) {
		return nil, errPreviewTooLarge
	}
	stream, err := files.Open(ctx, target)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	return readPreview(stream, limit)
}

func previewMIME(name string, hint *string) string {
	if mediaType, ok := specificMIME(hint); ok {
		return mediaType
	}
	if mediaType := extensionMIME(name); mediaType != "" {
		return mediaType
	}
	return "application/octet-stream"
}

func specificMIME(hint *string) (string, bool) {
	if hint == nil {
		return "", false
	}
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(*hint))
	if err != nil || mediaType == "" || isGenericMIME(mediaType) {
		return "", false
	}
	return mediaType, true
}

func extensionMIME(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if ext == ".xlsx" {
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	}
	mediaType, _, err := mime.ParseMediaType(mime.TypeByExtension(ext))
	if err != nil || mediaType == "" || isGenericMIME(mediaType) {
		return ""
	}
	return mediaType
}

func isGenericMIME(mediaType string) bool {
	return mediaType == "application/octet-stream" || mediaType == "binary/octet-stream"
}

func previewResponse(name, contentType string, data []byte) *web.Response {
	return web.Attachment(name, bytes.NewReader(data)).
		WithHeader("Content-Type", contentType).
		WithHeader("Content-Security-Policy", "sandbox; default-src 'none'").
		WithHeader("X-Content-Type-Options", "nosniff").
		WithHeader("Cache-Control", "no-store")
}

func contentFailure(err error) *web.Response {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return web.Abort(http.StatusNotFound)
	case errors.Is(err, cloudstorage.ErrReconnect):
		return web.Abortf(http.StatusConflict, "Cloud connection requires authorization")
	case errors.Is(err, cloudstorage.ErrUnsupported):
		return web.Abortf(http.StatusNotImplemented, "Operation not supported by this cloud connection")
	default:
		return web.Abortf(http.StatusBadGateway, "Cloud provider did not complete the request")
	}
}
