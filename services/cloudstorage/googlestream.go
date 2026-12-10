package cloudstorage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// GoogleStreamChunkBytes is the bounded buffer and non-final chunk size for
	// a proxied Google Drive resumable upload. Google requires every non-final
	// chunk to be a multiple of 256 KiB.
	GoogleStreamChunkBytes int64 = 256 << 10
	// GoogleUploadNonceProperty is the private appProperties key that carries
	// the reservation nonce. appProperties are visible only to this OAuth app.
	GoogleUploadNonceProperty = "pdrive-upload-nonce"

	googleStreamMaxMetadataBytes  = 64 << 10
	googleStreamMaxListBytes      = 1 << 20
	googleStreamMaxErrorBytes     = 32 << 10
	googleStreamMaxSessionURL     = 4096
	googleStreamMaxContentType    = 255
	googleStreamMaxUploadIDLength = 2048
	googleStreamMaxNonceLength    = 128
)

var (
	// ErrGoogleStreamInvalid is a local request that was rejected before any
	// provider call.
	ErrGoogleStreamInvalid = errors.New("invalid Google Drive stream upload")
	// ErrGoogleStreamAmbiguous means the provider may or may not have accepted a
	// request. It must never be retried or replaced by another write.
	ErrGoogleStreamAmbiguous = errors.New("Google Drive stream upload outcome is ambiguous")
	// ErrGoogleStreamRejected is a definitive provider rejection.
	ErrGoogleStreamRejected = errors.New("Google Drive stream upload was rejected")
	// ErrGoogleStreamRedirect means the provider answered with a redirect or a
	// 308 carrying a Location. Redirects are never followed.
	ErrGoogleStreamRedirect = errors.New("Google Drive stream upload returned an unexpected redirect")
	// ErrGoogleStreamSessionInvalid means the initiation response did not contain
	// a strictly valid Google resumable session URI.
	ErrGoogleStreamSessionInvalid = errors.New("Google Drive resumable session is invalid")
	// ErrGoogleSearchIncomplete means the nonce query could not prove a complete,
	// single-page search.
	ErrGoogleSearchIncomplete = errors.New("Google Drive nonce search was incomplete")
	// ErrGoogleNonceNotFound means no object carried the reservation nonce.
	ErrGoogleNonceNotFound = errors.New("Google Drive upload nonce was not found")
	// ErrGoogleNonceAmbiguous means more than one object carried the nonce.
	ErrGoogleNonceAmbiguous = errors.New("Google Drive upload nonce matched multiple objects")
	// ErrGoogleObjectNotFound means a file ID could not be read back.
	ErrGoogleObjectNotFound = errors.New("Google Drive object was not found")
	// ErrGoogleZeroByteUnsupported fails closed because the semantics of
	// completing an empty resumable session could not be established. No
	// metadata-only or legacy upload fallback is attempted.
	ErrGoogleZeroByteUnsupported = errors.New("Google Drive zero-byte resumable upload is not supported")

	googleStreamUploadIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	googleStreamNoncePattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	googleStreamRangePattern    = regexp.MustCompile(`^bytes=0-([0-9]{1,18})$`)
)

// GoogleStreamError preserves the provider status and outcome class without the
// resumable session URI or the response body.
type GoogleStreamError struct {
	Operation string
	Status    int
	Kind      error
}

func (e *GoogleStreamError) Error() string {
	parts := []string{"Google Drive " + e.Operation}
	if e.Status != 0 {
		parts = append(parts, "HTTP "+strconv.Itoa(e.Status))
	}
	if e.Kind != nil {
		parts = append(parts, e.Kind.Error())
	}
	return strings.Join(parts, ": ")
}

func (e *GoogleStreamError) Unwrap() error { return e.Kind }

// GoogleResumableSession is the opaque, secret upload session returned by the
// initiation call. Its fields stay unexported so callers cannot log or rewrite
// the session URI.
type GoogleResumableSession struct {
	endpoint    string
	uploadID    string
	total       int64
	contentType string
}

func (s GoogleResumableSession) String() string { return "Google Drive resumable upload session" }

func (s GoogleResumableSession) GoString() string { return s.String() }

// GoogleChunkResult reports the file created by the final chunk. FileID is
// empty for a non-final 308 resume response.
type GoogleChunkResult struct {
	FileID string
}

// GoogleObject is the metadata read back from Drive. HasSize distinguishes a
// missing provider size from a real zero.
type GoogleObject struct {
	ID          string
	Name        string
	ParentIDs   []string
	SizeBytes   int64
	HasSize     bool
	ContentType string
	Nonce       string
}

// GoogleStreamClient performs the provider-side Google Drive resumable create
// flow. It creates only new files: it never updates an existing file. Google
// permits duplicate sibling names, so name uniqueness is not atomic and must not
// be promised by this adapter.
type GoogleStreamClient struct {
	client *http.Client
	token  string
}

func NewGoogleStreamClient(client *http.Client, accessToken string) (*GoogleStreamClient, error) {
	driver, err := NewGoogleDriver(client, accessToken)
	if err != nil {
		return nil, err
	}
	return &GoogleStreamClient{client: driver.client, token: driver.token}, nil
}

// ResolveRoot reads the concrete My Drive root ID. Google rejects the "root"
// alias in file parents, so the alias is never sent as a parent.
func (c *GoogleStreamClient) ResolveRoot(ctx context.Context) (string, error) {
	query := url.Values{"fields": {"id"}}
	response, err := c.do(ctx, "resolve root", http.MethodGet, googleFilesURL+"/root?"+query.Encode(), c.authorizedHeaders(), nil)
	if err != nil {
		return "", err
	}
	if response.StatusCode != http.StatusOK {
		googleStreamDrain(response)
		return "", googleStreamStatusError("resolve root", response.StatusCode)
	}
	data, err := googleStreamReadResponse("resolve root", response, googleStreamMaxMetadataBytes)
	if err != nil {
		return "", err
	}
	var file googleStreamFile
	if json.Unmarshal(data, &file) != nil || !ValidGoogleFileID(file.ID) {
		return "", fmt.Errorf("%w: root metadata is invalid", ErrGoogleStreamAmbiguous)
	}
	return file.ID, nil
}

// BeginResumableUpload initiates one create-only resumable session. It sends the
// exact name, parent, size, content type, and private nonce metadata. Google
// always creates a new file and permits duplicate sibling names, so same-name
// uniqueness is not atomic and is never promised here. The returned session URI
// is validated strictly and never included in an error.
func (c *GoogleStreamClient) BeginResumableUpload(ctx context.Context, parentID, name, contentType string, sizeBytes int64, nonce string) (GoogleResumableSession, error) {
	if !ValidGoogleFileID(parentID) {
		return GoogleResumableSession{}, fmt.Errorf("%w: parent folder ID is invalid", ErrGoogleStreamInvalid)
	}
	if err := ValidateUploadName(name); err != nil {
		return GoogleResumableSession{}, fmt.Errorf("%w: file name is invalid", ErrGoogleStreamInvalid)
	}
	if err := googleStreamValidateContentType(contentType); err != nil {
		return GoogleResumableSession{}, err
	}
	if !ValidGoogleNonce(nonce) {
		return GoogleResumableSession{}, fmt.Errorf("%w: upload nonce is invalid", ErrGoogleStreamInvalid)
	}
	if sizeBytes == 0 {
		return GoogleResumableSession{}, ErrGoogleZeroByteUnsupported
	}
	if sizeBytes < 0 || sizeBytes > MaxUploadObjectBytes {
		return GoogleResumableSession{}, fmt.Errorf("%w: upload size is outside the provider limit", ErrGoogleStreamInvalid)
	}
	metadata, err := json.Marshal(googleStreamMetadata{
		Name:     name,
		Parents:  []string{parentID},
		MIMEType: contentType,
		AppProperties: map[string]string{
			GoogleUploadNonceProperty: nonce,
		},
	})
	if err != nil {
		return GoogleResumableSession{}, fmt.Errorf("%w: upload metadata could not be encoded", ErrGoogleStreamInvalid)
	}
	query := url.Values{
		"uploadType": {"resumable"},
		"fields":     {"id,name,parents,size,mimeType,appProperties"},
	}
	headers := make(http.Header)
	headers.Set("Authorization", "Bearer "+c.token)
	headers.Set("Content-Type", "application/json; charset=UTF-8")
	headers.Set("X-Upload-Content-Type", contentType)
	headers.Set("X-Upload-Content-Length", strconv.FormatInt(sizeBytes, 10))
	response, err := c.do(ctx, "initiate upload", http.MethodPost, googleUploadURL+"?"+query.Encode(), headers, metadata)
	if err != nil {
		return GoogleResumableSession{}, err
	}
	locations := response.Header.Values("Location")
	googleStreamDrain(response)
	if response.StatusCode != http.StatusOK {
		return GoogleResumableSession{}, googleStreamStatusError("initiate upload", response.StatusCode)
	}
	if len(locations) != 1 {
		return GoogleResumableSession{}, fmt.Errorf("%w: initiation returned no single session URI", ErrGoogleStreamSessionInvalid)
	}
	return googleStreamParseSession(strings.TrimSpace(locations[0]), sizeBytes, contentType)
}

// UploadResumableChunk sends exactly one 256 KiB-aligned chunk with an exact
// Content-Range. A non-final 308 is accepted only when its Range proves the
// bytes were received. A final 200 or 201 returns the new file ID. Redirects,
// retries, and final 308 responses are fail-closed.
func (c *GoogleStreamClient) UploadResumableChunk(ctx context.Context, session GoogleResumableSession, start, total int64, chunk []byte) (GoogleChunkResult, error) {
	if err := googleStreamValidateChunk(session, start, total, chunk); err != nil {
		return GoogleChunkResult{}, err
	}
	length := int64(len(chunk))
	final := start+length == total
	headers := make(http.Header)
	headers.Set("Content-Type", session.contentType)
	headers.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, total))
	response, err := c.do(ctx, "upload chunk", http.MethodPut, session.endpoint, headers, chunk)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			// The PUT may have reached the provider before cancellation. Preserve
			// both the context cause and the ambiguity; never replay the write.
			return GoogleChunkResult{}, &GoogleStreamError{Operation: "upload chunk", Kind: errors.Join(ErrGoogleStreamAmbiguous, err)}
		}
		return GoogleChunkResult{}, err
	}
	switch response.StatusCode {
	case http.StatusPermanentRedirect:
		locations := response.Header.Values("Location")
		googleStreamDrain(response)
		if len(locations) > 0 {
			return GoogleChunkResult{}, &GoogleStreamError{Operation: "upload chunk", Status: response.StatusCode, Kind: ErrGoogleStreamRedirect}
		}
		if final {
			return GoogleChunkResult{}, fmt.Errorf("%w: the final chunk did not complete the session", ErrGoogleStreamAmbiguous)
		}
		end, ok := googleStreamResumeEnd(response.Header.Values("Range"))
		if !ok || end != start+length-1 {
			return GoogleChunkResult{}, fmt.Errorf("%w: the resume Range does not match the sent chunk", ErrGoogleStreamAmbiguous)
		}
		return GoogleChunkResult{}, nil
	case http.StatusOK, http.StatusCreated:
		if !final {
			googleStreamDrain(response)
			return GoogleChunkResult{}, fmt.Errorf("%w: the session completed before the final chunk", ErrGoogleStreamAmbiguous)
		}
		data, err := googleStreamReadResponse("complete upload", response, googleStreamMaxMetadataBytes)
		if err != nil {
			return GoogleChunkResult{}, err
		}
		var completed struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(data, &completed) != nil || !ValidGoogleFileID(completed.ID) {
			return GoogleChunkResult{}, fmt.Errorf("%w: the completion response has no valid file ID", ErrGoogleStreamAmbiguous)
		}
		return GoogleChunkResult{FileID: completed.ID}, nil
	default:
		googleStreamDrain(response)
		return GoogleChunkResult{}, googleStreamStatusError("upload chunk", response.StatusCode)
	}
}

// ReadGoogleObject reads the exact metadata that proves the file is the
// reserved parent/name/id/size/type/nonce object. A missing size is reported as
// HasSize false rather than being invented.
func (c *GoogleStreamClient) ReadGoogleObject(ctx context.Context, id string) (GoogleObject, error) {
	if !ValidGoogleFileID(id) {
		return GoogleObject{}, fmt.Errorf("%w: object ID is invalid", ErrGoogleStreamInvalid)
	}
	query := url.Values{"fields": {"id,name,parents,size,mimeType,appProperties"}}
	response, err := c.do(ctx, "read object", http.MethodGet, googleFilesURL+"/"+id+"?"+query.Encode(), c.authorizedHeaders(), nil)
	if err != nil {
		return GoogleObject{}, err
	}
	if response.StatusCode == http.StatusNotFound {
		googleStreamDrain(response)
		return GoogleObject{}, ErrGoogleObjectNotFound
	}
	if response.StatusCode != http.StatusOK {
		googleStreamDrain(response)
		return GoogleObject{}, googleStreamStatusError("read object", response.StatusCode)
	}
	data, err := googleStreamReadResponse("read object", response, googleStreamMaxMetadataBytes)
	if err != nil {
		return GoogleObject{}, err
	}
	var file googleStreamFile
	if json.Unmarshal(data, &file) != nil || !ValidGoogleFileID(file.ID) || file.ID != id {
		return GoogleObject{}, fmt.Errorf("%w: object metadata is invalid", ErrGoogleStreamAmbiguous)
	}
	size, hasSize, err := file.sizeBytes()
	if err != nil {
		return GoogleObject{}, fmt.Errorf("%w: object size is invalid", ErrGoogleStreamAmbiguous)
	}
	return GoogleObject{
		ID:          file.ID,
		Name:        file.Name,
		ParentIDs:   file.Parents,
		SizeBytes:   size,
		HasSize:     hasSize,
		ContentType: file.MIMEType,
		Nonce:       file.AppProperties[GoogleUploadNonceProperty],
	}, nil
}

// FindGoogleObjectByNonce reconciles an ambiguous completion. It requires a
// complete, single-page query and exactly one nonce match, then reads that
// object back. Any incomplete search, zero matches, or multiple matches fails
// closed instead of guessing.
func (c *GoogleStreamClient) FindGoogleObjectByNonce(ctx context.Context, nonce string) (GoogleObject, error) {
	if !ValidGoogleNonce(nonce) {
		return GoogleObject{}, fmt.Errorf("%w: upload nonce is invalid", ErrGoogleStreamInvalid)
	}
	queryText := "appProperties has { key='" + GoogleUploadNonceProperty + "' and value='" + nonce + "' }"
	query := url.Values{
		"q":        {queryText},
		"fields":   {"files(id,name,parents,size,mimeType,appProperties),nextPageToken,incompleteSearch"},
		"pageSize": {"100"},
	}
	response, err := c.do(ctx, "find upload by nonce", http.MethodGet, googleFilesURL+"?"+query.Encode(), c.authorizedHeaders(), nil)
	if err != nil {
		return GoogleObject{}, err
	}
	if response.StatusCode != http.StatusOK {
		googleStreamDrain(response)
		return GoogleObject{}, googleStreamStatusError("find upload by nonce", response.StatusCode)
	}
	data, err := googleStreamReadResponse("find upload by nonce", response, googleStreamMaxListBytes)
	if err != nil {
		return GoogleObject{}, err
	}
	var listed googleStreamFileList
	if json.Unmarshal(data, &listed) != nil {
		return GoogleObject{}, fmt.Errorf("%w: the nonce search response is malformed", ErrGoogleStreamAmbiguous)
	}
	if listed.IncompleteSearch || listed.NextPageToken != "" {
		return GoogleObject{}, ErrGoogleSearchIncomplete
	}
	if len(listed.Files) == 0 {
		return GoogleObject{}, ErrGoogleNonceNotFound
	}
	if len(listed.Files) > 1 {
		return GoogleObject{}, ErrGoogleNonceAmbiguous
	}
	if !ValidGoogleFileID(listed.Files[0].ID) {
		return GoogleObject{}, fmt.Errorf("%w: the nonce search returned an invalid file ID", ErrGoogleStreamAmbiguous)
	}
	object, err := c.ReadGoogleObject(ctx, listed.Files[0].ID)
	if err != nil {
		if errors.Is(err, ErrGoogleObjectNotFound) {
			return GoogleObject{}, fmt.Errorf("%w: the nonce search result disappeared", ErrGoogleStreamAmbiguous)
		}
		return GoogleObject{}, err
	}
	return object, nil
}

// ValidGoogleFileID reports whether id is a concrete Drive file/folder ID. The
// "root" alias is not a concrete parent ID.
func ValidGoogleFileID(id string) bool {
	return id != string(googleRoot) && googleIDPattern.MatchString(id)
}

// ValidGoogleParentRef reports whether ref is a valid reservation parent ref.
// The empty string is the connection root and is resolved to a concrete ID.
func ValidGoogleParentRef(ref string) bool {
	return ref == "" || ValidGoogleFileID(ref)
}

// ValidGoogleNonce reports whether nonce is safe for a private appProperties
// value and the query syntax. Reservation nonces are hex.
func ValidGoogleNonce(nonce string) bool {
	return len(nonce) <= googleStreamMaxNonceLength && googleStreamNoncePattern.MatchString(nonce)
}

func googleStreamValidateContentType(contentType string) error {
	if contentType == "" || len(contentType) > googleStreamMaxContentType || !utf8.ValidString(contentType) ||
		strings.ContainsFunc(contentType, unicode.IsControl) {
		return fmt.Errorf("%w: content type is invalid", ErrGoogleStreamInvalid)
	}
	if _, _, err := mime.ParseMediaType(contentType); err != nil {
		return fmt.Errorf("%w: content type is invalid", ErrGoogleStreamInvalid)
	}
	return nil
}

// googleStreamParseSession accepts only the Google resumable origin/path and a
// single unpadded base64url upload_id token. Any other token spelling fails
// closed rather than being probed or normalized.
func googleStreamParseSession(raw string, total int64, contentType string) (GoogleResumableSession, error) {
	if raw == "" || len(raw) > googleStreamMaxSessionURL {
		return GoogleResumableSession{}, fmt.Errorf("%w: session URI is missing or too long", ErrGoogleStreamSessionInvalid)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return GoogleResumableSession{}, fmt.Errorf("%w: session URI is malformed", ErrGoogleStreamSessionInvalid)
	}
	if parsed.Scheme != "https" || parsed.Opaque != "" || parsed.User != nil ||
		!strings.EqualFold(parsed.Hostname(), "www.googleapis.com") || parsed.Port() != "" ||
		parsed.EscapedPath() != "/upload/drive/v3/files" || parsed.Fragment != "" || parsed.RawFragment != "" {
		return GoogleResumableSession{}, fmt.Errorf("%w: session URI is not the Google resumable endpoint", ErrGoogleStreamSessionInvalid)
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil || len(query) != 2 {
		return GoogleResumableSession{}, fmt.Errorf("%w: session URI query is invalid", ErrGoogleStreamSessionInvalid)
	}
	if values := query["uploadType"]; len(values) != 1 || values[0] != "resumable" {
		return GoogleResumableSession{}, fmt.Errorf("%w: session URI upload type is invalid", ErrGoogleStreamSessionInvalid)
	}
	values := query["upload_id"]
	if len(values) != 1 || len(values[0]) > googleStreamMaxUploadIDLength || !googleStreamUploadIDPattern.MatchString(values[0]) {
		return GoogleResumableSession{}, fmt.Errorf("%w: session URI upload token is invalid", ErrGoogleStreamSessionInvalid)
	}
	return GoogleResumableSession{endpoint: raw, uploadID: values[0], total: total, contentType: contentType}, nil
}

func googleStreamValidateChunk(session GoogleResumableSession, start, total int64, chunk []byte) error {
	parsed, err := googleStreamParseSession(session.endpoint, session.total, session.contentType)
	if err != nil || parsed.uploadID != session.uploadID {
		return fmt.Errorf("%w: session does not match its initiation", ErrGoogleStreamSessionInvalid)
	}
	if err := googleStreamValidateContentType(session.contentType); err != nil {
		return err
	}
	if total != session.total || total <= 0 || total > MaxUploadObjectBytes {
		return fmt.Errorf("%w: chunk total does not match the session", ErrGoogleStreamInvalid)
	}
	length := int64(len(chunk))
	if length == 0 || length > GoogleStreamChunkBytes {
		return fmt.Errorf("%w: chunk length is outside the bounded range", ErrGoogleStreamInvalid)
	}
	if start < 0 || start%GoogleStreamChunkBytes != 0 || start >= total || start+length > total {
		return fmt.Errorf("%w: chunk range is outside the session", ErrGoogleStreamInvalid)
	}
	if start+length < total && length != GoogleStreamChunkBytes {
		return fmt.Errorf("%w: a non-final chunk must be exactly 256 KiB", ErrGoogleStreamInvalid)
	}
	return nil
}

// googleStreamResumeEnd assumes Drive's resume form: one Range header shaped
// exactly "bytes=0-<last>", no other unit, list, or whitespace spelling.
func googleStreamResumeEnd(values []string) (int64, bool) {
	if len(values) != 1 {
		return 0, false
	}
	match := googleStreamRangePattern.FindStringSubmatch(values[0])
	if match == nil {
		return 0, false
	}
	end, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		return 0, false
	}
	return end, true
}

func (c *GoogleStreamClient) authorizedHeaders() http.Header {
	headers := make(http.Header)
	headers.Set("Authorization", "Bearer "+c.token)
	return headers
}

func (c *GoogleStreamClient) do(ctx context.Context, operation, method, endpoint string, headers http.Header, body []byte) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, fmt.Errorf("%w: %s request is invalid", ErrGoogleStreamInvalid, operation)
	}
	// No request may be replayed automatically: an ambiguous write is never
	// retried by this client or by net/http's GetBody replay.
	request.GetBody = nil
	if headers != nil {
		request.Header = headers.Clone()
	}
	if body != nil {
		request.ContentLength = int64(len(body))
	}
	response, err := c.client.Do(request)
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			return nil, context.Canceled
		case errors.Is(err, context.DeadlineExceeded):
			return nil, context.DeadlineExceeded
		case ctx.Err() != nil:
			return nil, ctx.Err()
		default:
			return nil, &GoogleStreamError{Operation: operation, Kind: ErrGoogleStreamAmbiguous}
		}
	}
	return response, nil
}

func googleStreamReadResponse(operation string, response *http.Response, limit int64) ([]byte, error) {
	if response.Body == nil {
		return nil, fmt.Errorf("%w: %s response has no body", ErrGoogleStreamAmbiguous, operation)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	_ = response.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("%w: %s response could not be read", ErrGoogleStreamAmbiguous, operation)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: %s response is too large", ErrGoogleStreamAmbiguous, operation)
	}
	return data, nil
}

func googleStreamDrain(response *http.Response) {
	if response.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, googleStreamMaxErrorBytes))
	_ = response.Body.Close()
}

func googleStreamStatusError(operation string, status int) error {
	kind := ErrGoogleStreamRejected
	switch {
	case status >= 300 && status < 400:
		kind = ErrGoogleStreamRedirect
	case status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500:
		kind = ErrGoogleStreamAmbiguous
	}
	return &GoogleStreamError{Operation: operation, Status: status, Kind: kind}
}

type googleStreamMetadata struct {
	Name          string            `json:"name"`
	Parents       []string          `json:"parents"`
	MIMEType      string            `json:"mimeType"`
	AppProperties map[string]string `json:"appProperties"`
}

type googleStreamFile struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	MIMEType      string            `json:"mimeType"`
	Parents       []string          `json:"parents"`
	Size          json.RawMessage   `json:"size"`
	AppProperties map[string]string `json:"appProperties"`
}

type googleStreamFileList struct {
	Files            []googleStreamFile `json:"files"`
	NextPageToken    string             `json:"nextPageToken"`
	IncompleteSearch bool               `json:"incompleteSearch"`
}

func (f googleStreamFile) sizeBytes() (int64, bool, error) {
	if len(f.Size) == 0 || bytes.Equal(f.Size, []byte("null")) {
		return 0, false, nil
	}
	var text string
	if json.Unmarshal(f.Size, &text) == nil {
		size, err := strconv.ParseInt(text, 10, 64)
		if err != nil || size < 0 {
			return 0, false, errors.New("invalid Google Drive object size")
		}
		return size, true, nil
	}
	var number json.Number
	if json.Unmarshal(f.Size, &number) != nil {
		return 0, false, errors.New("invalid Google Drive object size")
	}
	size, err := strconv.ParseInt(number.String(), 10, 64)
	if err != nil || size < 0 {
		return 0, false, errors.New("invalid Google Drive object size")
	}
	return size, true, nil
}
