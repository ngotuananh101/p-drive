package cloudstorage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
)

const (
	googleFilesURL   = "https://www.googleapis.com/drive/v3/files"
	googleUploadURL  = "https://www.googleapis.com/upload/drive/v3/files"
	googleFolderMIME = "application/vnd.google-apps.folder"
	googleRoot       = Ref("root")
)

var (
	googleIDPattern           = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	googleTokenPattern        = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
	_                  Driver = (*GoogleDriver)(nil)
)

// GoogleDriver uses Drive API v3 against the authenticated account's My Drive.
// Shared drives and resource-key links are not supported. Open downloads binary
// files only; native Google Workspace documents require an explicit export type
// that Driver cannot express. Sibling names need not be unique in Google Drive.
type GoogleDriver struct {
	client *http.Client
	token  string
}

// NewGoogleDriver binds a supplied client and bearer access token to one account.
// Callers must supply a fresh token when it expires. Redirects are not followed.
func NewGoogleDriver(client *http.Client, accessToken string) (*GoogleDriver, error) {
	if client == nil || !googleTokenPattern.MatchString(accessToken) {
		return nil, errors.New("Google Drive requires an HTTP client and a valid bearer access token")
	}
	isolated := *client
	isolated.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &GoogleDriver{client: &isolated, token: accessToken}, nil
}

func (d *GoogleDriver) Open(ctx context.Context, ref Ref) (io.ReadCloser, error) {
	endpoint, err := googleFileURL(ref)
	if err != nil {
		return nil, err
	}
	return d.request(ctx, "open", http.MethodGet, endpoint+"?alt=media", "", nil)
}

// Upload creates a binary file using a streaming, non-resumable multipart upload.
func (d *GoogleDriver) Upload(ctx context.Context, parent Ref, name string, content io.Reader) (Ref, error) {
	parent, err := googleParent(parent)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(name) == "" || content == nil {
		return "", errors.New("Google Drive upload requires a name and content reader")
	}

	var framing bytes.Buffer
	writer := multipart.NewWriter(&framing)
	metadata, err := writer.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/json; charset=UTF-8"}})
	if err != nil {
		return "", err
	}
	if err := json.NewEncoder(metadata).Encode(googleFile{Name: name, Parents: []Ref{parent}}); err != nil {
		return "", err
	}
	if _, err := writer.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/octet-stream"}}); err != nil {
		return "", err
	}
	// Splice the reader between MIME framing bytes without buffering media or starting a producer goroutine.
	mediaOffset := framing.Len()
	if err := writer.Close(); err != nil {
		return "", err
	}
	body := io.MultiReader(bytes.NewReader(framing.Bytes()[:mediaOffset]), content, bytes.NewReader(framing.Bytes()[mediaOffset:]))
	contentType := mime.FormatMediaType("multipart/related", map[string]string{"boundary": writer.Boundary()})
	return d.writeFile(ctx, "upload", http.MethodPost, googleUploadURL+"?fields=id&uploadType=multipart", contentType, body)
}

func (d *GoogleDriver) CreateFolder(ctx context.Context, parent Ref, name string) (Ref, error) {
	parent, err := googleParent(parent)
	if err != nil {
		return "", err
	}
	return d.writeMetadata(ctx, "create folder", http.MethodPost, googleFilesURL+"?fields=id", googleFile{
		Name: name, MIMEType: googleFolderMIME, Parents: []Ref{parent},
	})
}

func (d *GoogleDriver) Rename(ctx context.Context, ref Ref, name string) (Ref, error) {
	endpoint, err := googleFileURL(ref)
	if err != nil {
		return "", err
	}
	return d.writeMetadata(ctx, "rename", http.MethodPatch, endpoint+"?fields=id", googleFile{Name: name})
}

func (d *GoogleDriver) Move(ctx context.Context, ref Ref, parent Ref, name string) (Ref, error) {
	endpoint, err := googleFileURL(ref)
	if err != nil {
		return "", err
	}
	parent, err = googleParent(parent)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(name) == "" {
		return "", errors.New("Google Drive move requires a name")
	}
	if parent == googleRoot {
		// The parents field contains concrete IDs rather than the root alias.
		root, err := d.readFile(ctx, "resolve root", googleFilesURL+"/root?fields=id")
		if err != nil {
			return "", err
		}
		if _, err := googleFileURL(root.ID); err != nil {
			return "", fmt.Errorf("Google Drive resolve root returned an invalid ID: %w", err)
		}
		parent = root.ID
	}
	current, err := d.readFile(ctx, "read parents", endpoint+"?fields=parents")
	if err != nil {
		return "", err
	}
	if len(current.Parents) > 1 {
		return "", fmt.Errorf("Google Drive move with multiple source parents: %w", ErrUnsupported)
	}

	query := url.Values{"fields": {"id"}}
	if len(current.Parents) == 0 {
		query.Set("addParents", string(parent))
	} else if current.Parents[0] != parent {
		if _, err := googleFileURL(current.Parents[0]); err != nil {
			return "", fmt.Errorf("Google Drive move received an invalid source parent: %w", err)
		}
		query.Set("removeParents", string(current.Parents[0]))
		query.Set("addParents", string(parent))
	}
	return d.writeMetadata(ctx, "move", http.MethodPatch, endpoint+"?"+query.Encode(), googleFile{Name: name})
}

// Delete permanently deletes an item. Callers must only use it for trash purge.
func (d *GoogleDriver) Delete(ctx context.Context, ref Ref) error {
	endpoint, err := googleFileURL(ref)
	if err != nil {
		return err
	}
	body, err := d.request(ctx, "delete", http.MethodDelete, endpoint, "", nil)
	if err != nil {
		return err
	}
	return body.Close()
}

type googleFile struct {
	ID       Ref    `json:"id,omitempty"`
	Name     string `json:"name,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
	Parents  []Ref  `json:"parents,omitempty"`
}

func googleFileURL(ref Ref) (string, error) {
	if ref == googleRoot || !googleIDPattern.MatchString(string(ref)) {
		return "", fmt.Errorf("Google Drive file ID: %w", ErrInvalidRef)
	}
	return googleFilesURL + "/" + string(ref), nil
}

func googleParent(ref Ref) (Ref, error) {
	if ref == "" {
		return googleRoot, nil
	}
	if !googleIDPattern.MatchString(string(ref)) {
		return "", fmt.Errorf("Google Drive parent ID: %w", ErrInvalidRef)
	}
	return ref, nil
}

func (d *GoogleDriver) readFile(ctx context.Context, operation, endpoint string) (googleFile, error) {
	return d.metadata(ctx, operation, http.MethodGet, endpoint, "", nil)
}

func (d *GoogleDriver) writeMetadata(ctx context.Context, operation, method, endpoint string, file googleFile) (Ref, error) {
	if strings.TrimSpace(file.Name) == "" {
		return "", fmt.Errorf("Google Drive %s requires a name", operation)
	}
	data, err := json.Marshal(file)
	if err != nil {
		return "", err
	}
	return d.writeFile(ctx, operation, method, endpoint, "application/json; charset=UTF-8", bytes.NewReader(data))
}

func (d *GoogleDriver) writeFile(ctx context.Context, operation, method, endpoint, contentType string, data io.Reader) (Ref, error) {
	file, err := d.metadata(ctx, operation, method, endpoint, contentType, data)
	if err != nil {
		return "", err
	}
	if _, err := googleFileURL(file.ID); err != nil {
		return "", fmt.Errorf("Google Drive %s returned an invalid ID: %w", operation, err)
	}
	return file.ID, nil
}

func (d *GoogleDriver) metadata(ctx context.Context, operation, method, endpoint, contentType string, data io.Reader) (googleFile, error) {
	var file googleFile
	body, err := d.request(ctx, operation, method, endpoint, contentType, data)
	if err != nil {
		return file, err
	}
	defer body.Close()
	if err := json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&file); err != nil {
		return file, fmt.Errorf("Google Drive %s returned malformed metadata: %w", operation, err)
	}
	return file, nil
}

func (d *GoogleDriver) request(ctx context.Context, operation, method, endpoint, contentType string, data io.Reader) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, data)
	if err != nil {
		return nil, fmt.Errorf("Google Drive %s: %w", operation, err)
	}
	req.Header.Set("Authorization", "Bearer "+d.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Google Drive %s: %w", operation, err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.Body, nil
	}
	defer resp.Body.Close()
	return nil, googleResponseError(operation, resp)
}

func googleResponseError(operation string, resp *http.Response) error {
	var cause error
	switch resp.StatusCode {
	case http.StatusNotFound:
		cause = ErrInvalidRef
	case http.StatusConflict:
		cause = ErrConflict
	case http.StatusForbidden:
		if operation == "open" {
			var failure struct {
				Error struct {
					Errors []struct {
						Reason string `json:"reason"`
					} `json:"errors"`
				} `json:"error"`
			}
			if json.NewDecoder(io.LimitReader(resp.Body, 32<<10)).Decode(&failure) == nil {
				for _, item := range failure.Error.Errors {
					if item.Reason == "fileNotDownloadable" {
						cause = ErrUnsupported
						break
					}
				}
			}
		}
	}
	if cause != nil {
		return fmt.Errorf("Google Drive %s failed (HTTP %d): %w", operation, resp.StatusCode, cause)
	}
	return fmt.Errorf("Google Drive %s failed (HTTP %d)", operation, resp.StatusCode)
}
