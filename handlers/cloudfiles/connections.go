package cloudfiles

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/models"
	"app/services"
	"app/services/cloudstorage"
	"app/services/uploads"
)

type connectionRecord struct {
	ID                  int64
	UserID              int64
	Provider            string
	IdentityKey         string
	DisplayName         string
	Status              string
	Settings            string
	EncryptedPayload    []byte
	ExpiresAt           *time.Time
	UpdatedAt           time.Time
	CredentialUpdatedAt *time.Time
}

func (c connectionRecord) ownedBy(userID int64) bool { return c.UserID == userID }

// revision is an opaque digest of every persisted field that can affect an
// edit. It never contains raw credential material.
func (c connectionRecord) revision() string {
	state, err := json.Marshal(struct {
		ID                  int64      `json:"id"`
		UserID              int64      `json:"user_id"`
		Provider            string     `json:"provider"`
		IdentityKey         string     `json:"identity_key"`
		DisplayName         string     `json:"display_name"`
		Status              string     `json:"status"`
		Settings            string     `json:"settings"`
		EncryptedPayload    []byte     `json:"encrypted_payload"`
		ExpiresAt           *time.Time `json:"expires_at"`
		UpdatedAt           time.Time  `json:"updated_at"`
		CredentialUpdatedAt *time.Time `json:"credential_updated_at"`
	}{
		ID: c.ID, UserID: c.UserID, Provider: c.Provider, IdentityKey: c.IdentityKey,
		DisplayName: c.DisplayName, Status: c.Status, Settings: c.Settings,
		EncryptedPayload: c.EncryptedPayload, ExpiresAt: utcTimePointer(c.ExpiresAt),
		UpdatedAt: c.UpdatedAt.UTC(), CredentialUpdatedAt: utcTimePointer(c.CredentialUpdatedAt),
	})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(state)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func utcTimePointer(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	utc := value.UTC()
	return &utc
}

type connectionUpdate struct {
	Name             string
	ExpectedRevision string
	Settings         *string
	SealedPayload    []byte
	// RequireIdle makes the store reject the write while a live upload
	// reservation is pending. It is set for credential rotation and for
	// settings changes that could move or re-authorize a pinned transport.
	RequireIdle bool
}

func matchesExpectedState(current connectionRecord, update connectionUpdate) bool {
	return update.ExpectedRevision != "" && current.revision() == update.ExpectedRevision
}

type connectionUpdateRequest struct {
	Name           string
	AccessKey      *string
	SecretKey      *string
	DirectDownload *bool
	DirectUpload   *bool
	MaxUploadBytes *int64
	Revision       string
}

type connectionUpdatePlan struct {
	Name           string
	AccessKey      string
	SecretKey      string
	DirectDownload *bool
	DirectUpload   *bool
	MaxUploadBytes *int64
	Revision       string
	Rotate         bool
}

type connectionFieldError string

func (e connectionFieldError) Error() string { return string(e) }

var (
	errConnectionNotFound     = errors.New("cloud connection not found")
	errConnectionConflict     = errors.New("cloud connection changed")
	errConnectionInactive     = errors.New("cloud connection is not active")
	errConnectionUnreadable   = errors.New("cloud connection credentials are unreadable")
	errConnectionUnavailable  = errors.New("cloud credential encryption is not configured")
	errCredentialVerification = errors.New("cloud credentials were rejected")
)

type replacementVerifier interface {
	Verify(context.Context) error
}

type replacementVerifierFactory func(cloudstorage.S3Settings, cloudstorage.S3Credentials) (replacementVerifier, error)

type connectionStore interface {
	FindOwned(context.Context, int64, int64) (connectionRecord, error)
	Update(context.Context, int64, int64, connectionUpdate) (connection, error)
}

type connectionEditS3 struct {
	Endpoint             string `json:"endpoint"`
	Bucket               string `json:"bucket"`
	Region               string `json:"region"`
	AccessKeyID          string `json:"access_key_id"`
	TemporaryCredentials bool   `json:"temporary_credentials"`
	DirectDownload       bool   `json:"direct_download"`
	DirectUpload         bool   `json:"direct_upload"`
}

type connectionEditDetails struct {
	ID             int64             `json:"id"`
	DisplayName    string            `json:"display_name"`
	Provider       string            `json:"provider"`
	Revision       string            `json:"revision"`
	DetailStatus   string            `json:"detail_status,omitempty"`
	MaxUploadBytes int64             `json:"max_upload_bytes"`
	S3             *connectionEditS3 `json:"s3,omitempty"`
}

func Edit(r *web.Request) *web.Response {
	connectionID, ok := connectionPathID(r)
	if !ok {
		return web.Abort(http.StatusNotFound)
	}
	details, err := editConnectionDetails(r, dbConnectionStore{}, services.From(r).CloudCredentials, models.CurrentUser(r).ID, connectionID)
	if err != nil {
		return editFailure(err)
	}
	return web.JSON(map[string]any{"connection": details}).WithHeader("Cache-Control", "no-store")
}

func Update(r *web.Request) *web.Response {
	connectionID, ok := connectionPathID(r)
	if !ok {
		return web.Abort(http.StatusNotFound)
	}
	if !r.IsJSON() {
		return web.Abort(http.StatusUnsupportedMediaType)
	}
	fields, err := r.JSON[map[string]json.RawMessage]()
	if err != nil {
		return web.Abort(http.StatusBadRequest)
	}
	input, err := decodeConnectionUpdate(fields)
	if err != nil {
		return updateFailure(err)
	}
	ctx, cancel := s3OperationContext(r)
	defer cancel()
	summary, err := updateConnection(ctx, dbConnectionStore{}, newS3ReplacementVerifier, services.From(r).CloudCredentials, models.CurrentUser(r).ID, connectionID, input)
	if err != nil {
		return updateFailure(err)
	}
	return web.JSON(summary).WithHeader("Cache-Control", "no-store")
}

func connectionPathID(r *web.Request) (int64, bool) {
	id, err := r.PathInt("connection")
	return id, err == nil && id > 0
}

func decodeConnectionUpdate(fields map[string]json.RawMessage) (connectionUpdateRequest, error) {
	var input connectionUpdateRequest
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		switch field {
		case "name":
			if err := json.Unmarshal(fields[field], &input.Name); err != nil {
				return connectionUpdateRequest{}, connectionFieldError(field)
			}
		case "access_key":
			if err := json.Unmarshal(fields[field], &input.AccessKey); err != nil {
				return connectionUpdateRequest{}, connectionFieldError(field)
			}
		case "secret_key":
			if err := json.Unmarshal(fields[field], &input.SecretKey); err != nil {
				return connectionUpdateRequest{}, connectionFieldError(field)
			}
		case "direct_download":
			var value *bool
			if err := json.Unmarshal(fields[field], &value); err != nil || value == nil {
				return connectionUpdateRequest{}, connectionFieldError(field)
			}
			input.DirectDownload = value
		case "direct_upload":
			var value *bool
			if err := json.Unmarshal(fields[field], &value); err != nil || value == nil {
				return connectionUpdateRequest{}, connectionFieldError(field)
			}
			input.DirectUpload = value
		case "max_upload_bytes":
			var value *int64
			if err := json.Unmarshal(fields[field], &value); err != nil || value == nil {
				return connectionUpdateRequest{}, connectionFieldError(field)
			}
			input.MaxUploadBytes = value
		case "revision":
			if err := json.Unmarshal(fields[field], &input.Revision); err != nil {
				return connectionUpdateRequest{}, connectionFieldError(field)
			}
		default:
			return connectionUpdateRequest{}, connectionFieldError(field)
		}
	}
	return input, nil
}

func validateConnectionUpdate(input connectionUpdateRequest) (connectionUpdatePlan, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 100 || strings.ContainsFunc(name, unicode.IsControl) {
		return connectionUpdatePlan{}, connectionFieldError("name")
	}
	revision := strings.TrimSpace(input.Revision)
	if revision == "" || len(revision) > 128 {
		return connectionUpdatePlan{}, connectionFieldError("revision")
	}
	if input.MaxUploadBytes != nil && (*input.MaxUploadBytes < 0 || *input.MaxUploadBytes > cloudstorage.MaxUploadObjectBytes) {
		return connectionUpdatePlan{}, connectionFieldError("max_upload_bytes")
	}
	accessKey, secretKey := "", ""
	if input.AccessKey != nil {
		accessKey = strings.TrimSpace(*input.AccessKey)
	}
	if input.SecretKey != nil {
		secretKey = *input.SecretKey
	}
	accessMissing := accessKey == ""
	secretMissing := strings.TrimSpace(secretKey) == ""
	switch {
	case accessMissing && secretMissing:
		return connectionUpdatePlan{Name: name, DirectDownload: input.DirectDownload, DirectUpload: input.DirectUpload, MaxUploadBytes: input.MaxUploadBytes, Revision: revision}, nil
	case accessMissing:
		return connectionUpdatePlan{}, connectionFieldError("access_key")
	case secretMissing:
		return connectionUpdatePlan{}, connectionFieldError("secret_key")
	default:
		return connectionUpdatePlan{Name: name, AccessKey: accessKey, SecretKey: secretKey, DirectDownload: input.DirectDownload, DirectUpload: input.DirectUpload, MaxUploadBytes: input.MaxUploadBytes, Revision: revision, Rotate: true}, nil
	}
}

func updateConnection(ctx context.Context, store connectionStore, verifierFor replacementVerifierFactory, cipher *cloudstorage.CredentialCipher, userID, connectionID int64, input connectionUpdateRequest) (connection, error) {
	stored, err := store.FindOwned(ctx, connectionID, userID)
	if err != nil {
		return connection{}, err
	}
	if !stored.ownedBy(userID) {
		return connection{}, errConnectionNotFound
	}
	plan, err := validateConnectionUpdate(input)
	if err != nil {
		return connection{}, err
	}
	// A dialog opened against an older revision must not reach the provider.
	if plan.Revision != stored.revision() {
		return connection{}, errConnectionConflict
	}
	if !plan.Rotate && plan.DirectDownload == nil && plan.DirectUpload == nil && plan.MaxUploadBytes == nil {
		return store.Update(ctx, connectionID, userID, connectionUpdate{Name: plan.Name, ExpectedRevision: plan.Revision})
	}
	if stored.Provider != "s3" {
		switch {
		case plan.Rotate:
			return connection{}, connectionFieldError("credentials")
		case plan.DirectDownload != nil:
			return connection{}, connectionFieldError("direct_download")
		case plan.DirectUpload != nil:
			return connection{}, connectionFieldError("direct_upload")
		}
		settingsJSON, err := cloudstorage.SetUploadLimit(stored.Settings, *plan.MaxUploadBytes)
		if err != nil {
			return connection{}, connectionFieldError("max_upload_bytes")
		}
		update := connectionUpdate{Name: plan.Name, ExpectedRevision: plan.Revision, Settings: &settingsJSON}
		update.RequireIdle = connectionWriteRequiresIdle(stored.Settings, update, false)
		return store.Update(ctx, connectionID, userID, update)
	}
	// Never rotate credentials while a disconnect (or any non-active state) is
	// in progress; name-only edits and the download setting remain available.
	if plan.Rotate && stored.Status != "active" {
		return connection{}, errConnectionInactive
	}
	if cipher == nil {
		return connection{}, errConnectionUnavailable
	}
	settings, _, temporary, err := cloudstorage.ResolveS3Details(cipher, connectionID, stored.Settings, stored.EncryptedPayload)
	if err != nil {
		return connection{}, errConnectionUnreadable
	}
	edit := cloudstorage.S3Edit{DirectDownload: plan.DirectDownload, DirectUpload: plan.DirectUpload, MaxUploadBytes: plan.MaxUploadBytes}
	if plan.Rotate {
		// The edit API only accepts a permanent access-key pair; rotating a
		// temporary session-token credential would silently discard that token.
		if temporary || stored.ExpiresAt != nil {
			return connection{}, connectionFieldError("credentials")
		}
		credentials := cloudstorage.S3Credentials{AccessKeyID: plan.AccessKey, SecretAccessKey: plan.SecretKey}
		verifier, err := verifierFor(settings, credentials)
		if err != nil {
			var inputErr cloudstorage.S3InputError
			if errors.As(err, &inputErr) {
				return connection{}, connectionFieldError(credentialField(string(inputErr)))
			}
			return connection{}, errConnectionUnreadable
		}
		if err := verifier.Verify(ctx); err != nil {
			return connection{}, errCredentialVerification
		}
		edit.Credentials = &credentials
	}
	settingsJSON, sealed, err := cloudstorage.EditS3Destination(cipher, connectionID, stored.Settings, stored.EncryptedPayload, edit)
	if err != nil {
		return connection{}, errConnectionUnreadable
	}
	update := connectionUpdate{Name: plan.Name, ExpectedRevision: plan.Revision, SealedPayload: sealed}
	if plan.DirectDownload != nil || plan.DirectUpload != nil || plan.MaxUploadBytes != nil {
		update.Settings = &settingsJSON
	}
	// The transfer preferences are safe to change during an upload: they never
	// redirect the pinned transport, and each provider call re-resolves the
	// current sealed settings. Any other settings change or credential rotation
	// waits until no reservation is pending.
	update.RequireIdle = connectionWriteRequiresIdle(stored.Settings, update, plan.Rotate)
	// The store rechecks this revision under a row lock, so a write racing the
	// provider verification still fails instead of persisting stale secrets.
	return store.Update(ctx, connectionID, userID, update)
}

func credentialField(field string) string {
	switch field {
	case "access_key_id":
		return "access_key"
	case "secret_access_key":
		return "secret_key"
	default:
		return "credentials"
	}
}

func editConnectionDetails(ctx context.Context, store connectionStore, cipher *cloudstorage.CredentialCipher, userID, connectionID int64) (connectionEditDetails, error) {
	stored, err := store.FindOwned(ctx, connectionID, userID)
	if err != nil {
		return connectionEditDetails{}, err
	}
	if !stored.ownedBy(userID) {
		return connectionEditDetails{}, errConnectionNotFound
	}
	details := connectionEditDetails{ID: stored.ID, DisplayName: stored.DisplayName, Provider: stored.Provider, Revision: stored.revision(), MaxUploadBytes: cloudstorage.UploadLimit(stored.Settings)}
	if stored.Provider != "s3" {
		return details, nil
	}
	if cipher == nil {
		details.DetailStatus = "unavailable"
		return details, nil
	}
	settings, accessKeyID, temporary, err := cloudstorage.ResolveS3Details(cipher, connectionID, stored.Settings, stored.EncryptedPayload)
	if err != nil {
		details.DetailStatus = "unreadable"
		return details, nil
	}
	details.MaxUploadBytes = settings.MaxUploadBytes
	details.S3 = &connectionEditS3{
		Endpoint:             settings.Endpoint,
		Bucket:               settings.Bucket,
		Region:               settings.Region,
		AccessKeyID:          accessKeyID,
		TemporaryCredentials: temporary || stored.ExpiresAt != nil,
		DirectDownload:       settings.DirectDownload,
		DirectUpload:         settings.DirectUpload,
	}
	return details, nil
}

type dbConnectionStore struct{}

func (dbConnectionStore) FindOwned(ctx context.Context, connectionID, userID int64) (connectionRecord, error) {
	return findOwnedConnection(ctx, connectionID, userID, false)
}

// Update locks the parent connection row before rewriting credentials. Every
// credential writer must take that parent lock first so revision checks and
// credential writes serialize instead of racing a stale dialog.
func (dbConnectionStore) Update(ctx context.Context, connectionID, userID int64, update connectionUpdate) (connection, error) {
	return db.TransactionValue(ctx, func(ctx context.Context) (connection, error) {
		current, err := findOwnedConnection(ctx, connectionID, userID, true)
		if err != nil {
			return connection{}, err
		}
		if !matchesExpectedState(current, update) {
			return connection{}, errConnectionConflict
		}
		// The reservation check shares this transaction and row lock, so a
		// credential or destination write cannot slip past a concurrent Reserve.
		if update.RequireIdle {
			if err := guardPendingUpload(ctx, connectionID); err != nil {
				return connection{}, err
			}
		}
		if update.SealedPayload != nil {
			result, err := db.Exec(ctx, `update cloud_credentials set encrypted_payload=?, updated_at=now()
   where connection_id=? and encrypted_payload=?`, update.SealedPayload, connectionID, current.EncryptedPayload)
			if err != nil {
				return connection{}, err
			}
			changed, err := result.RowsAffected()
			if err != nil {
				return connection{}, err
			}
			if changed != 1 {
				return connection{}, errConnectionConflict
			}
		}
		query := `update cloud_connections set display_name=?, updated_at=now()`
		arguments := []any{update.Name}
		if update.Settings != nil {
			query += `, settings=?::jsonb`
			arguments = append(arguments, *update.Settings)
		}
		query += ` where id=? and user_id=?`
		arguments = append(arguments, connectionID, userID)
		result, err := db.Exec(ctx, query, arguments...)
		if err != nil {
			return connection{}, err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return connection{}, err
		}
		if changed != 1 {
			return connection{}, errConnectionConflict
		}
		return connection{ID: connectionID, Provider: current.Provider, DisplayName: update.Name, Status: current.Status}, nil
	})
}

func findOwnedConnection(ctx context.Context, connectionID, userID int64, lock bool) (connectionRecord, error) {
	query := `select c.id, c.user_id, c.provider, c.identity_key, c.display_name, c.status, c.settings::text as settings,
   coalesce(k.encrypted_payload, ''::bytea) as encrypted_payload, k.expires_at,
   coalesce(c.updated_at, c.created_at) as updated_at, k.updated_at as credential_updated_at
   from cloud_connections c left join cloud_credentials k on k.connection_id=c.id
   where c.id=? and c.user_id=?`
	if lock {
		query += " for update of c"
	}
	record, err := db.SelectOne[connectionRecord](ctx, query, connectionID, userID)
	if db.IsNotFound(err) {
		return connectionRecord{}, errConnectionNotFound
	}
	if err != nil {
		return connectionRecord{}, err
	}
	return record, nil
}

func newS3ReplacementVerifier(settings cloudstorage.S3Settings, credentials cloudstorage.S3Credentials) (replacementVerifier, error) {
	client, err := cloudstorage.NewS3Client(settings, credentials)
	if err != nil {
		return nil, err
	}
	return s3ReplacementVerifier{client: client}, nil
}

type s3ReplacementVerifier struct {
	client *cloudstorage.S3Client
}

func (v s3ReplacementVerifier) Verify(ctx context.Context) error {
	_, err := v.client.List(ctx, "", "")
	return err
}

func updateFailure(err error) *web.Response {
	var fieldErr connectionFieldError
	switch {
	case errors.Is(err, errConnectionNotFound):
		return web.Abort(http.StatusNotFound)
	case errors.Is(err, errConnectionConflict):
		return safeFailure("conflict", http.StatusConflict)
	case errors.Is(err, errConnectionInactive):
		return safeFailure("inactive", http.StatusConflict)
	case errors.Is(err, errConnectionUnreadable):
		return safeFailure("unreadable", http.StatusConflict)
	case errors.Is(err, errConnectionUnavailable):
		return safeFailure("unavailable", http.StatusServiceUnavailable)
	case errors.Is(err, errCredentialVerification):
		return invalidField("credentials")
	case errors.Is(err, uploads.ErrUploadPending):
		return pendingUploadFailure()
	case errors.As(err, &fieldErr):
		return invalidField(string(fieldErr))
	default:
		return web.Fail(err)
	}
}

func editFailure(err error) *web.Response {
	if errors.Is(err, errConnectionNotFound) {
		return web.Abort(http.StatusNotFound)
	}
	return web.Fail(err)
}

func invalidField(field string) *web.Response {
	return web.JSON(map[string]string{"field": field}).WithStatus(http.StatusUnprocessableEntity)
}

func safeFailure(code string, status int) *web.Response {
	return web.JSON(map[string]string{"code": code}).WithStatus(status)
}
