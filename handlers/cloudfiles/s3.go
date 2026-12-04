package cloudfiles

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/models"
	"app/services"
	"app/services/cloudstorage"
)

type s3ConnectInput struct {
	DisplayName     string `json:"display_name"`
	Bucket          string `json:"bucket"`
	Region          string `json:"region"`
	Endpoint        string `json:"endpoint"`
	AddressingStyle string `json:"addressing_style"`
	SkipTLSVerify   bool   `json:"skip_tls_verify"`
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	SessionToken    string `json:"session_token"`
}

type s3BrowseInput struct {
	ParentID *int64 `json:"parent_id"`
	After    string `json:"after"`
}

func ConnectS3(r *web.Request) *web.Response {
	if !r.IsJSON() {
		return web.Abort(http.StatusUnsupportedMediaType)
	}
	input, err := r.JSON[s3ConnectInput]()
	if err != nil {
		return web.Abort(http.StatusBadRequest)
	}
	displayName := strings.TrimSpace(input.DisplayName)
	if displayName == "" || !utf8.ValidString(displayName) || utf8.RuneCountInString(displayName) > 100 || strings.ContainsFunc(displayName, unicode.IsControl) {
		return s3InvalidField("display_name")
	}
	cipher := services.From(r).CloudCredentials
	if cipher == nil {
		return web.Abortf(http.StatusServiceUnavailable, "Cloud credential encryption is not configured")
	}
	credentials := cloudstorage.S3Credentials{AccessKeyID: strings.TrimSpace(input.AccessKeyID), SecretAccessKey: input.SecretAccessKey, SessionToken: strings.TrimSpace(input.SessionToken)}
	client, err := cloudstorage.NewS3Client(cloudstorage.S3Settings{Bucket: input.Bucket, Region: input.Region, Endpoint: input.Endpoint, AddressingStyle: input.AddressingStyle, SkipTLSVerify: strings.TrimSpace(input.Endpoint) != "" && input.SkipTLSVerify}, credentials)
	if err != nil {
		if field, ok := err.(cloudstorage.S3InputError); ok {
			return s3InvalidField(string(field))
		}
		return web.Abort(http.StatusUnprocessableEntity)
	}
	userID := models.CurrentUser(r).ID
	identity := client.Identity()
	exists, err := db.Table("cloud_connections").WhereEq("user_id", userID).WhereEq("provider", "s3").WhereEq("identity_key", identity).Exists(r)
	if err != nil {
		return web.Fail(err)
	}
	if exists {
		return web.Abortf(http.StatusConflict, "Bucket already connected")
	}
	ctx, cancel := s3OperationContext(r)
	defer cancel()
	page, err := client.List(ctx, "", "")
	if err != nil {
		return web.Abortf(http.StatusBadGateway, "Cannot list this S3 bucket")
	}
	settings, err := json.Marshal(client.Settings())
	if err != nil {
		return web.Fail(err)
	}
	payload, err := json.Marshal(cloudstorage.S3CredentialPayload{Settings: client.Settings(), Credentials: credentials})
	if err != nil {
		return web.Fail(err)
	}
	defer clear(payload)
	id, err := db.TransactionValue(r, func(ctx context.Context) (int64, error) {
		id, err := db.SelectOne[int64](ctx, `insert into cloud_connections
   (user_id,provider,identity_key,display_name,settings,status,created_at,updated_at)
   values (?, 's3', ?, ?, ?::jsonb, 'active', now(), now()) returning id`, userID, identity, displayName, string(settings))
		if err != nil {
			return 0, err
		}
		sealed, err := cipher.Seal(id, "s3", payload)
		if err != nil {
			return 0, err
		}
		if _, err = db.Exec(ctx, `insert into cloud_credentials (connection_id,encrypted_payload) values (?,?)`, id, sealed); err != nil {
			return 0, err
		}
		if _, err = saveS3Page(ctx, id, nil, page); err != nil {
			return 0, err
		}
		return id, nil
	})
	if db.IsUniqueViolation(err) {
		return web.Abortf(http.StatusConflict, "Bucket already connected")
	}
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(connection{ID: id, Provider: "s3", DisplayName: displayName, Status: "active"}).WithStatus(http.StatusCreated)
}

func s3InvalidField(field string) *web.Response {
	return web.JSON(map[string]string{"field": field}).WithStatus(http.StatusUnprocessableEntity)
}

func BrowseS3(r *web.Request) *web.Response {
	connectionID, err := r.PathInt("connection")
	if err != nil || connectionID <= 0 {
		return web.Abort(http.StatusNotFound)
	}
	if !r.IsJSON() {
		return web.Abort(http.StatusUnsupportedMediaType)
	}
	input, err := r.JSON[s3BrowseInput]()
	if err != nil || (input.ParentID != nil && *input.ParentID <= 0) || len(input.After) > 8192 {
		return web.Abort(http.StatusBadRequest)
	}
	ctx, cancel := s3OperationContext(r)
	defer cancel()
	var page cloudstorage.S3Page
	items, err := db.TransactionValue(ctx, func(tx context.Context) ([]item, error) {
		client, err := lockS3(r, tx, connectionID)
		if err != nil {
			return nil, err
		}
		root, err := targetFolder(tx, connectionID, input.ParentID)
		if err != nil {
			return nil, err
		}
		page, err = client.List(tx, root.Ref, input.After)
		if err != nil {
			return nil, err
		}
		return saveS3Page(tx, connectionID, input.ParentID, page)
	})
	if err != nil {
		return s3MutationFailure(err)
	}
	var next *string
	if page.Next != "" {
		next = &page.Next
	}
	return web.JSON(map[string]any{"items": items, "next_after": next})
}

// Listing a page does not prove that unseen rows were removed from the bucket.
func saveS3Page(ctx context.Context, connectionID int64, parentID *int64, page cloudstorage.S3Page) ([]item, error) {
	items := make([]item, 0, len(page.Items))
	for _, remote := range page.Items {
		kind := "file"
		var size *int64
		if remote.Folder {
			kind = "folder"
		} else {
			size = &remote.Size
		}
		indexed, err := db.SelectOne[item](ctx, `insert into cloud_items (connection_id,parent_id,provider_ref,kind,name,size_bytes,remote_modified_at)
   values (?,?,?,?,?,?,?) on conflict (connection_id,kind,provider_ref)
   do update set parent_id=excluded.parent_id,name=excluded.name,size_bytes=excluded.size_bytes,remote_modified_at=excluded.remote_modified_at,indexed_at=now()
   returning id,parent_id,kind,name,mime_type,size_bytes,remote_modified_at,indexed_at`, connectionID, parentID, string(remote.Ref), kind, remote.Name, size, remote.Modified)
		if err != nil {
			return nil, err
		}
		items = append(items, indexed)
	}
	return items, nil
}

// Limit connection establishment and live listing, not download stream lifetime.
func s3OperationContext(r *web.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r, 12*time.Second)
}
