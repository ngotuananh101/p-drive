package cloudstorage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	dropboxAPI        = "https://api.dropboxapi.com/2/files/"
	dropboxContentAPI = "https://content.dropboxapi.com/2/files/"
	dropboxJSONLimit  = 1 << 20
)

var dropboxBearer = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

// DropboxDriver operates in the token's default Dropbox root. References returned
// by this driver are stable file/folder IDs; rooted Dropbox paths are also accepted.
// ID-based writes resolve destination folders to paths before writing; concurrent
// provider-side renames can invalidate those paths. No team-member or namespace
// selection, token refresh, or upload sessions are provided.
type DropboxDriver struct {
	accessToken string
	client      *http.Client
}

var _ Driver = (*DropboxDriver)(nil)

// NewDropboxDriver accepts an existing token with files.content.read,
// files.content.write and files.metadata.read scopes.
// It uses client (or http.DefaultClient if nil) without mutating it or following redirects.
func NewDropboxDriver(accessToken string, client *http.Client) (*DropboxDriver, error) {
	if !dropboxBearer.MatchString(accessToken) {
		return nil, errors.New("dropbox: invalid access token")
	}
	if client == nil {
		client = http.DefaultClient
	}
	clientCopy := *client
	clientCopy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &DropboxDriver{accessToken: accessToken, client: &clientCopy}, nil
}

func (d *DropboxDriver) Open(ctx context.Context, ref Ref) (io.ReadCloser, error) {
	if !dropboxValidRef(ref) {
		return nil, ErrInvalidRef
	}
	resp, err := d.dropboxRequest(ctx, "download", true, dropboxPathArg{Path: string(ref)}, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// Upload streams a single, non-overwriting request. Dropbox limits this route
// to 150 MB; larger uploads require upload sessions, which are not supported here.
func (d *DropboxDriver) Upload(ctx context.Context, parent Ref, name string, content io.Reader) (Ref, error) {
	if content == nil {
		return "", errors.New("dropbox upload: missing content")
	}
	path, err := d.dropboxDestination(ctx, parent, name)
	if err != nil {
		return "", err
	}
	arg := struct {
		Path           string `json:"path"`
		Mode           string `json:"mode"`
		Autorename     bool   `json:"autorename"`
		StrictConflict bool   `json:"strict_conflict"`
	}{Path: path, Mode: "add", StrictConflict: true}
	// The upload borrows the reader; net/http closes request bodies it owns.
	if _, ok := content.(io.ReadCloser); ok {
		content = io.NopCloser(content)
	}
	var file dropboxMetadata
	if err := d.dropboxJSON(ctx, "upload", true, arg, content, &file); err != nil {
		return "", err
	}
	return file.dropboxID()
}

func (d *DropboxDriver) CreateFolder(ctx context.Context, parent Ref, name string) (Ref, error) {
	path, err := d.dropboxDestination(ctx, parent, name)
	if err != nil {
		return "", err
	}
	arg := struct {
		Path       string `json:"path"`
		Autorename bool   `json:"autorename"`
	}{Path: path}
	var result dropboxMetadataResult
	if err := d.dropboxJSON(ctx, "create_folder_v2", false, arg, nil, &result); err != nil {
		return "", err
	}
	return result.Metadata.dropboxID()
}

func (d *DropboxDriver) Rename(ctx context.Context, ref Ref, name string) (Ref, error) {
	if !dropboxValidRef(ref) || !dropboxValidName(name) {
		return "", ErrInvalidRef
	}
	// A rename needs the current pathname; an ID alone cannot identify its parent.
	metadata, err := d.dropboxGetMetadata(ctx, ref)
	if err != nil {
		return "", err
	}
	path, err := metadata.dropboxPath()
	if err != nil {
		return "", err
	}
	id, err := metadata.dropboxID()
	if err != nil {
		return "", err
	}
	return d.dropboxMove(ctx, id, path[:strings.LastIndexByte(path, '/')+1]+name)
}

func (d *DropboxDriver) Move(ctx context.Context, ref Ref, parent Ref, name string) (Ref, error) {
	if !dropboxValidRef(ref) {
		return "", ErrInvalidRef
	}
	path, err := d.dropboxDestination(ctx, parent, name)
	if err != nil {
		return "", err
	}
	return d.dropboxMove(ctx, ref, path)
}

func (d *DropboxDriver) Delete(context.Context, Ref) error {
	// Dropbox's regular delete route is recoverable, not a permanent purge.
	return ErrUnsupported
}

type dropboxMetadata struct {
	Tag         string `json:".tag"`
	ID          Ref    `json:"id"`
	PathDisplay string `json:"path_display"`
	PathLower   string `json:"path_lower"`
}

type dropboxMetadataResult struct {
	Metadata dropboxMetadata `json:"metadata"`
}

type dropboxPathArg struct {
	Path string `json:"path"`
}

func (d *DropboxDriver) dropboxGetMetadata(ctx context.Context, ref Ref) (dropboxMetadata, error) {
	var metadata dropboxMetadata
	err := d.dropboxJSON(ctx, "get_metadata", false, dropboxPathArg{Path: string(ref)}, nil, &metadata)
	return metadata, err
}

func (d *DropboxDriver) dropboxDestination(ctx context.Context, parent Ref, name string) (string, error) {
	if !dropboxValidName(name) {
		return "", ErrInvalidRef
	}
	if parent == "" {
		return "/" + name, nil
	}
	if !dropboxValidRef(parent) {
		return "", ErrInvalidRef
	}
	if strings.HasPrefix(string(parent), "/") {
		return string(parent) + "/" + name, nil
	}
	// Dropbox writes need a destination pathname even when the parent is a folder ID.
	folder, err := d.dropboxGetMetadata(ctx, parent)
	if err != nil {
		return "", err
	}
	if folder.Tag != "folder" {
		return "", ErrInvalidRef
	}
	path, err := folder.dropboxPath()
	if err != nil {
		return "", err
	}
	return path + "/" + name, nil
}

func (d *DropboxDriver) dropboxMove(ctx context.Context, ref Ref, destination string) (Ref, error) {
	arg := struct {
		FromPath   Ref    `json:"from_path"`
		ToPath     string `json:"to_path"`
		Autorename bool   `json:"autorename"`
	}{FromPath: ref, ToPath: destination}
	var result dropboxMetadataResult
	if err := d.dropboxJSON(ctx, "move_v2", false, arg, nil, &result); err != nil {
		return "", err
	}
	return result.Metadata.dropboxID()
}

func (m dropboxMetadata) dropboxID() (Ref, error) {
	if !strings.HasPrefix(string(m.ID), "id:") || !dropboxValidRef(m.ID) {
		return "", errors.New("dropbox: response omitted a valid item ID")
	}
	return m.ID, nil
}

func (m dropboxMetadata) dropboxPath() (string, error) {
	path := m.PathDisplay
	if path == "" {
		path = m.PathLower
	}
	if !strings.HasPrefix(path, "/") || !dropboxValidRef(Ref(path)) {
		return "", errors.New("dropbox: response omitted a usable item path")
	}
	return path, nil
}

func dropboxValidRef(ref Ref) bool {
	if id, ok := strings.CutPrefix(string(ref), "id:"); ok {
		return dropboxValidName(id) && strings.IndexFunc(id, unicode.IsSpace) == -1
	}
	path, ok := strings.CutPrefix(string(ref), "/")
	if !ok {
		return false
	}
	for _, segment := range strings.Split(path, "/") {
		if !dropboxValidName(segment) {
			return false
		}
	}
	return true
}

func dropboxValidName(name string) bool {
	return name != "" && name != "." && name != ".." && utf8.ValidString(name) &&
		!strings.ContainsAny(name, "/\\") && strings.IndexFunc(name, unicode.IsControl) == -1
}

func (d *DropboxDriver) dropboxJSON(ctx context.Context, route string, contentRoute bool, arg any, body io.Reader, result any) error {
	resp, err := d.dropboxRequest(ctx, route, contentRoute, arg, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, dropboxJSONLimit+1))
	if err != nil {
		return fmt.Errorf("dropbox %s: read response: %w", route, err)
	}
	if len(data) > dropboxJSONLimit {
		return fmt.Errorf("dropbox %s: response exceeds metadata limit", route)
	}
	if err := json.Unmarshal(data, result); err != nil {
		return fmt.Errorf("dropbox %s: invalid metadata response", route)
	}
	return nil
}

func (d *DropboxDriver) dropboxRequest(ctx context.Context, route string, contentRoute bool, arg any, body io.Reader) (*http.Response, error) {
	data, err := json.Marshal(arg)
	if err != nil {
		return nil, fmt.Errorf("dropbox %s: encode request: %w", route, err)
	}
	url := dropboxAPI + route
	if contentRoute {
		url = dropboxContentAPI + route
	} else {
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		return nil, fmt.Errorf("dropbox %s: build request: %w", route, err)
	}
	req.Header.Set("Authorization", "Bearer "+d.accessToken)
	if contentRoute {
		req.Header.Set("Dropbox-API-Arg", dropboxASCIIJSON(data))
		if body != nil {
			req.Header.Set("Content-Type", "application/octet-stream")
		}
	} else {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("dropbox %s: %w", route, err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		defer resp.Body.Close()
		return nil, dropboxResponseError(route, resp)
	}
	return resp, nil
}

func dropboxASCIIJSON(data []byte) string {
	// The content API requires ASCII JSON in Dropbox-API-Arg, also for Unicode paths.
	var result strings.Builder
	for _, r := range string(data) {
		switch {
		case r < 0x7f:
			result.WriteByte(byte(r))
		case r <= 0xffff:
			fmt.Fprintf(&result, `\u%04x`, r)
		default:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&result, `\u%04x\u%04x`, high, low)
		}
	}
	return result.String()
}

func dropboxResponseError(route string, resp *http.Response) error {
	statusErr := fmt.Sprintf("dropbox %s: HTTP %d", route, resp.StatusCode)
	if resp.StatusCode == http.StatusConflict {
		var result struct {
			Summary string `json:"error_summary"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, dropboxJSONLimit)).Decode(&result) == nil {
			category, rest, _ := strings.Cut(result.Summary, "/")
			switch category {
			case "path", "path_lookup", "path_write", "from_lookup", "to", "from_write":
				reason, _, _ := strings.Cut(rest, "/")
				switch reason {
				case "conflict":
					return fmt.Errorf("%s: %w", statusErr, ErrConflict)
				case "not_found", "not_file", "not_folder", "malformed_path":
					return fmt.Errorf("%s: %w", statusErr, ErrInvalidRef)
				}
			}
		}
	}
	return errors.New(statusErr)
}
