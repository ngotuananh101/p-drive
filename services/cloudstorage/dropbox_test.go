package cloudstorage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const dropboxTestToken = "sl.test_A-b~+/.="

type dropboxTestTransport func(*http.Request) (*http.Response, error)

func (f dropboxTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type dropboxTestBody struct {
	io.Reader
	closed bool
}

func (b *dropboxTestBody) Close() error {
	b.closed = true
	return nil
}

func dropboxTestDriver(t *testing.T, transport dropboxTestTransport) *DropboxDriver {
	t.Helper()
	d, err := NewDropboxDriver(dropboxTestToken, &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDropboxOperations(t *testing.T) {
	type call struct {
		route, args, payload, response string
		content                        bool
	}
	expected := []call{
		{route: "download", args: `{"path":"id:item"}`, response: "downloaded stream", content: true},
		{route: "upload", args: `{"path":"/h\u00e9\ud83e\udded.txt","mode":"add","autorename":false,"strict_conflict":true}`, payload: "upload stream", response: `{"id":"id:upload"}`, content: true},
		{route: "create_folder_v2", args: `{"path":"/Root","autorename":false}`, response: `{"metadata":{"id":"id:root",".tag":"folder"}}`},
		{route: "get_metadata", args: `{"path":"id:root"}`, response: `{"id":"id:root",".tag":"folder","path_display":"/Root","path_lower":"/root"}`},
		{route: "create_folder_v2", args: `{"path":"/Root/Child","autorename":false}`, response: `{"metadata":{"id":"id:child"}}`},
		{route: "get_metadata", args: `{"path":"/Root/Child/before"}`, response: `{"id":"id:item",".tag":"file","path_display":"/Root/Child/before"}`},
		{route: "move_v2", args: `{"from_path":"id:item","to_path":"/Root/Child/After","autorename":false}`, response: `{"metadata":{"id":"id:item"}}`},
		{route: "get_metadata", args: `{"path":"id:root"}`, response: `{"id":"id:root",".tag":"folder","path_display":"/Root"}`},
		{route: "move_v2", args: `{"from_path":"id:item","to_path":"/Root/Moved","autorename":false}`, response: `{"metadata":{"id":"id:item"}}`},
		{route: "move_v2", args: `{"from_path":"id:item","to_path":"/Moved","autorename":false}`, response: `{"metadata":{"id":"id:item"}}`},
	}
	var bodies []*dropboxTestBody
	d := dropboxTestDriver(t, func(req *http.Request) (*http.Response, error) {
		if len(bodies) >= len(expected) {
			t.Fatalf("unexpected request: %s", req.URL)
		}
		want := expected[len(bodies)]
		host := "api.dropboxapi.com"
		if want.content {
			host = "content.dropboxapi.com"
		}
		if req.Method != http.MethodPost || req.URL.String() != "https://"+host+"/2/files/"+want.route || req.Header.Get("Authorization") != "Bearer "+dropboxTestToken {
			t.Fatalf("unexpected request method, URL or auth: %s %s", req.Method, req.URL)
		}
		var body []byte
		if req.Body != nil {
			defer req.Body.Close()
			var err error
			body, err = io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
		}
		args := string(body)
		if want.content {
			args = req.Header.Get("Dropbox-API-Arg")
			for _, r := range args {
				if r >= 0x7f {
					t.Fatalf("content API argument is not ASCII: %q", args)
				}
			}
			if string(body) != want.payload {
				t.Errorf("payload = %q, want %q", body, want.payload)
			}
			if want.route == "upload" && req.Header.Get("Content-Type") != "application/octet-stream" {
				t.Errorf("upload content type = %q", req.Header.Get("Content-Type"))
			}
		} else if req.Header.Get("Content-Type") != "application/json" {
			t.Errorf("RPC content type = %q", req.Header.Get("Content-Type"))
		}
		var gotArgs, wantArgs any
		if json.Unmarshal([]byte(args), &gotArgs) != nil || json.Unmarshal([]byte(want.args), &wantArgs) != nil || !reflect.DeepEqual(gotArgs, wantArgs) {
			t.Errorf("%s args = %s, want %s", want.route, args, want.args)
		}
		response := &dropboxTestBody{Reader: strings.NewReader(want.response)}
		bodies = append(bodies, response)
		return &http.Response{StatusCode: http.StatusOK, Body: response}, nil
	})

	ctx := context.Background()
	stream, err := d.Open(ctx, "id:item")
	if err != nil {
		t.Fatal(err)
	}
	if bodies[0].closed {
		t.Fatal("Open closed the caller's stream")
	}
	data, err := io.ReadAll(stream)
	if err != nil || string(data) != "downloaded stream" {
		t.Errorf("Open body = %q, err = %v", data, err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}

	upload := &dropboxTestBody{Reader: strings.NewReader("upload stream")}
	checks := []struct {
		operation string
		want      Ref
		run       func() (Ref, error)
	}{
		{"upload", "id:upload", func() (Ref, error) { return d.Upload(ctx, "", "hé🧭.txt", upload) }},
		{"create root folder", "id:root", func() (Ref, error) { return d.CreateFolder(ctx, "", "Root") }},
		{"create nested folder", "id:child", func() (Ref, error) { return d.CreateFolder(ctx, "id:root", "Child") }},
		{"rename", "id:item", func() (Ref, error) { return d.Rename(ctx, "/Root/Child/before", "After") }},
		{"move into folder", "id:item", func() (Ref, error) { return d.Move(ctx, "id:item", "id:root", "Moved") }},
		{"move into root", "id:item", func() (Ref, error) { return d.Move(ctx, "id:item", "", "Moved") }},
	}
	for _, check := range checks {
		if got, err := check.run(); got != check.want || err != nil {
			t.Fatalf("%s = %q, %v; want %q", check.operation, got, err, check.want)
		}
	}
	if upload.closed {
		t.Error("Upload closed the caller's reader")
	}
	if len(bodies) != len(expected) {
		t.Errorf("made %d requests, want %d", len(bodies), len(expected))
	}
	for i, body := range bodies {
		if !body.closed {
			t.Errorf("response %d (%s) was not closed", i, expected[i].route)
		}
	}
}

func TestDropboxRejectsInvalidInputsWithoutRequests(t *testing.T) {
	for _, token := range []string{"", " padded-token", "a b", "test\r\nInjected: true", "Bearer token", "not=a=b", "tökén"} {
		if _, err := NewDropboxDriver(token, nil); err == nil || (token != "" && strings.Contains(err.Error(), token)) {
			t.Errorf("expected non-sensitive token validation error for %q; got %v", token, err)
		}
	}
	d := dropboxTestDriver(t, func(req *http.Request) (*http.Response, error) {
		t.Fatalf("unexpected request: %s", req.URL)
		return nil, nil
	})
	ctx := context.Background()
	for _, ref := range []Ref{"", "/", "id:", "relative", "https://other.invalid/a", "/dir//file", "/../file"} {
		if _, err := d.Open(ctx, ref); !errors.Is(err, ErrInvalidRef) {
			t.Errorf("Open(%q) error = %v, want ErrInvalidRef", ref, err)
		}
	}
	for _, name := range []string{"", ".", "..", "a/b", "a\\b", "a\r\nb"} {
		if _, err := d.CreateFolder(ctx, "id:parent", name); !errors.Is(err, ErrInvalidRef) {
			t.Errorf("CreateFolder(%q) error = %v, want ErrInvalidRef", name, err)
		}
	}
	if err := d.Delete(ctx, "id:item"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Delete error = %v, want ErrUnsupported", err)
	}
}

func TestDropboxBlocksRedirectsWithoutMutatingClient(t *testing.T) {
	// Go can forward a credential to subdomains; block the redirect altogether.
	for _, location := range []string{"https://attacker.invalid/file", "https://other.content.dropboxapi.com/file"} {
		t.Run(location, func(t *testing.T) {
			calls, redirectChecks := 0, 0
			body := &dropboxTestBody{Reader: strings.NewReader("redirect")}
			client := &http.Client{
				Transport: dropboxTestTransport(func(req *http.Request) (*http.Response, error) {
					calls++
					if calls != 1 {
						t.Fatalf("followed redirect to %s", req.URL)
					}
					return &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: http.Header{"Location": {location}}, Body: body}, nil
				}),
				CheckRedirect: func(*http.Request, []*http.Request) error {
					redirectChecks++
					return nil
				},
			}
			d, err := NewDropboxDriver(dropboxTestToken, client)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.Open(context.Background(), "id:item"); err == nil || !strings.Contains(err.Error(), "HTTP 307") {
				t.Errorf("Open redirect error = %v, want HTTP 307", err)
			}
			if calls != 1 || redirectChecks != 0 || !body.closed {
				t.Errorf("calls = %d, delegated redirects = %d, closed = %v", calls, redirectChecks, body.closed)
			}
			if err := client.CheckRedirect(nil, nil); err != nil || redirectChecks != 1 {
				t.Error("driver changed the injected client's redirect callback")
			}
		})
	}
}

func TestDropboxProviderErrors(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"destination conflict", http.StatusConflict, `{"error_summary":"path/conflict/folder/.."}`, ErrConflict},
		{"missing parent", http.StatusConflict, `{"error_summary":"path/not_found/.."}`, ErrInvalidRef},
		{"provider authentication error", http.StatusUnauthorized, dropboxTestToken, nil},
		{"malformed success", http.StatusOK, "invalid JSON", nil},
		{"missing ID", http.StatusOK, `{"metadata":{"path_display":"/Folder"}}`, nil},
		{"oversized metadata", http.StatusOK, `{"metadata":{"id":"id:item"}}` + strings.Repeat(" ", dropboxJSONLimit), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := &dropboxTestBody{Reader: strings.NewReader(tt.body)}
			d := dropboxTestDriver(t, func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tt.status, Body: body}, nil
			})
			if _, err := d.CreateFolder(context.Background(), "", "Folder"); err == nil || (tt.want != nil && !errors.Is(err, tt.want)) || strings.Contains(err.Error(), dropboxTestToken) {
				t.Errorf("CreateFolder error = %v, expected safe error (sentinel %v)", err, tt.want)
			}
			if !body.closed {
				t.Error("failed request did not close its body")
			}
		})
	}
}
