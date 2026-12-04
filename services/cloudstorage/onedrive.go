package cloudstorage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	onedriveBaseURL     = "https://graph.microsoft.com/v1.0/me/drive"
	onedriveMaxUpload   = 16 << 20
	onedriveMaxMetadata = 64 << 10
)

var (
	_                   Driver = (*OneDrive)(nil)
	onedriveBearerToken        = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
)

// OneDrive operates on the signed-in user's default drive in public-cloud
// Microsoft Graph v1.0. It does not obtain, verify or refresh OAuth tokens.
// Upload uses a single PUT, buffering at most 16 MiB to supply Content-Length;
// resumable uploads and cross-drive moves are not supported. New uploads
// rely on Graph honoring conflictBehavior=fail instead of replacing files.
type OneDrive struct {
	accessToken string
	client      http.Client
}

// NewOneDrive accepts a syntactically valid bearer token and reuses the given
// client's transport and timeout (or the HTTP defaults for a nil client).
func NewOneDrive(accessToken string, client *http.Client) (*OneDrive, error) {
	if !onedriveBearerToken.MatchString(accessToken) {
		return nil, errors.New("onedrive: invalid bearer token")
	}
	if client == nil {
		client = http.DefaultClient
	}
	return &OneDrive{accessToken: accessToken, client: http.Client{
		Transport:     client.Transport,
		Timeout:       client.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (d *OneDrive) Open(ctx context.Context, ref Ref) (io.ReadCloser, error) {
	path, err := onedriveItemPath(ref)
	if err != nil {
		return nil, err
	}
	res, err := d.onedriveRequest(ctx, http.MethodGet, path+"/content", "", nil)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusFound {
		location := res.Header.Get("Location")
		res.Body.Close()
		if !onedriveDownloadURLAllowed(location) {
			return nil, errors.New("onedrive: untrusted download URL")
		}
		// Graph supplies a preauthenticated URL. Follow it once without bearer credentials.
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
		if err != nil {
			return nil, errors.New("onedrive: invalid download URL")
		}
		res, err = d.onedriveDo(req)
		if err != nil {
			return nil, err
		}
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, onedriveStatusError(res.StatusCode)
	}
	return res.Body, nil
}

func (d *OneDrive) Upload(ctx context.Context, parent Ref, name string, content io.Reader) (Ref, error) {
	path, err := onedriveParentPath(parent)
	if err != nil {
		return "", err
	}
	if err := onedriveValidateName(name); err != nil {
		return "", err
	}
	if content == nil {
		return "", ErrInvalidTarget
	}
	data, err := io.ReadAll(io.LimitReader(content, onedriveMaxUpload+1))
	if err != nil {
		return "", fmt.Errorf("onedrive: read upload: %w", err)
	}
	if len(data) > onedriveMaxUpload {
		return "", fmt.Errorf("onedrive: upload exceeds the 16 MiB adapter limit: %w", ErrUnsupported)
	}
	return d.onedriveItem(ctx, http.MethodPut, path+":/"+url.PathEscape(name)+":/content?%40microsoft.graph.conflictBehavior=fail", "application/octet-stream", bytes.NewReader(data))
}

func (d *OneDrive) CreateFolder(ctx context.Context, parent Ref, name string) (Ref, error) {
	path, err := onedriveParentPath(parent)
	if err != nil {
		return "", err
	}
	if err := onedriveValidateName(name); err != nil {
		return "", err
	}
	return d.onedriveWriteItem(ctx, http.MethodPost, path+"/children", map[string]any{
		"name":                              name,
		"folder":                            struct{}{},
		"@microsoft.graph.conflictBehavior": "fail",
	})
}

func (d *OneDrive) Rename(ctx context.Context, ref Ref, name string) (Ref, error) {
	path, err := onedriveItemPath(ref)
	if err != nil {
		return "", err
	}
	if err := onedriveValidateName(name); err != nil {
		return "", err
	}
	return d.onedriveWriteItem(ctx, http.MethodPatch, path, map[string]any{"name": name})
}

func (d *OneDrive) Move(ctx context.Context, ref Ref, parent Ref, name string) (Ref, error) {
	path, err := onedriveItemPath(ref)
	if err != nil {
		return "", err
	}
	if err := onedriveValidateName(name); err != nil {
		return "", err
	}
	if parent == "" {
		// Graph requires the actual item ID here, not the literal "root" alias.
		parent, err = d.onedriveItem(ctx, http.MethodGet, "/root?$select=id", "", nil)
		if err != nil {
			return "", err
		}
	} else if _, err := onedriveItemPath(parent); err != nil {
		return "", err
	}
	return d.onedriveWriteItem(ctx, http.MethodPatch, path, map[string]any{
		"name":            name,
		"parentReference": map[string]Ref{"id": parent},
	})
}

func (*OneDrive) Delete(context.Context, Ref) error {
	// Ordinary Graph DELETE moves the item to the recycle bin, not a permanent purge.
	return ErrUnsupported
}

func onedriveItemPath(ref Ref) (string, error) {
	id := string(ref)
	if strings.TrimSpace(id) == "" || id == "." || id == ".." || !utf8.ValidString(id) || strings.ContainsAny(id, `/\:`) || strings.ContainsFunc(id, unicode.IsControl) {
		return "", ErrInvalidRef
	}
	return "/items/" + url.PathEscape(id), nil
}

func onedriveParentPath(parent Ref) (string, error) {
	if parent == "" {
		return "/root", nil
	}
	return onedriveItemPath(parent)
}

func onedriveValidateName(name string) error {
	if err := validateName(name); err != nil {
		return err
	}
	if strings.ContainsAny(name, `"*:<>?|`) {
		return ErrInvalidName
	}
	return nil
}

// Restrict preauthenticated downloads to the public OneDrive CDN and SharePoint
// Online. Sovereign clouds, other hosts and further redirects are not supported.
func onedriveDownloadURLAllowed(location string) bool {
	u, err := url.Parse(location)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return strings.HasSuffix(host, ".files.1drv.com") || strings.HasSuffix(host, ".storage.live.com") || strings.HasSuffix(host, ".sharepoint.com")
}

func (d *OneDrive) onedriveWriteItem(ctx context.Context, method, path string, body map[string]any) (Ref, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	return d.onedriveItem(ctx, method, path, "application/json", bytes.NewReader(data))
}

func (d *OneDrive) onedriveItem(ctx context.Context, method, path, contentType string, body io.Reader) (Ref, error) {
	res, err := d.onedriveRequest(ctx, method, path, contentType, body)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", onedriveStatusError(res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, onedriveMaxMetadata+1))
	if err != nil {
		return "", errors.New("onedrive: could not read Graph item response")
	}
	var item struct {
		ID Ref `json:"id"`
	}
	if len(data) > onedriveMaxMetadata || json.Unmarshal(data, &item) != nil {
		return "", errors.New("onedrive: invalid Graph item response")
	}
	if _, err := onedriveItemPath(item.ID); err != nil {
		return "", fmt.Errorf("onedrive: invalid Graph response item ID: %w", err)
	}
	return item.ID, nil
}

func (d *OneDrive) onedriveRequest(ctx context.Context, method, path, contentType string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, onedriveBaseURL+path, body)
	if err != nil {
		return nil, errors.New("onedrive: invalid Graph request")
	}
	req.Header.Set("Authorization", "Bearer "+d.accessToken)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return d.onedriveDo(req)
}

func (d *OneDrive) onedriveDo(req *http.Request) (*http.Response, error) {
	res, err := d.client.Do(req)
	if err == nil {
		return res, nil
	}
	// HTTP errors may contain the preauthenticated URL or a malformed Location.
	if errors.Is(err, context.Canceled) {
		return nil, fmt.Errorf("onedrive: request failed: %w", context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("onedrive: request failed: %w", context.DeadlineExceeded)
	}
	return nil, errors.New("onedrive: HTTP request failed")
}

func onedriveStatusError(status int) error {
	if status == http.StatusConflict {
		return fmt.Errorf("onedrive: HTTP %d: %w", status, ErrConflict)
	}
	return fmt.Errorf("onedrive: unexpected HTTP status %d", status)
}
