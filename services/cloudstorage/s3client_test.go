package cloudstorage

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

func newTestS3HTTP(t *testing.T, settings S3Settings, credentials S3Credentials) *S3Client {
	t.Helper()
	client, err := NewS3Client(settings, credentials)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

var testS3HTTPCredentials = S3Credentials{AccessKeyID: "test-key", SecretAccessKey: "test-secret", SessionToken: "test-session"}

type s3HTTPTestRoundTrip func(*http.Request) (*http.Response, error)

func (f s3HTTPTestRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestS3ClientCanonicalSettings(t *testing.T) {
	client := newTestS3HTTP(t, S3Settings{Bucket: " documents ", Region: " EU-WEST-2 "}, testS3HTTPCredentials)
	want := S3Settings{Bucket: "documents", Region: "eu-west-2", Endpoint: "https://s3.eu-west-2.amazonaws.com", AddressingStyle: "virtual"}
	if got := client.Settings(); got != want {
		t.Fatalf("settings = %+v, want %+v", got, want)
	}
	path := newTestS3HTTP(t, S3Settings{Bucket: "documents", Region: "eu-west-2", Endpoint: "HTTPS://S3.EU-WEST-2.AMAZONAWS.COM.:443/", AddressingStyle: " PATH "}, testS3HTTPCredentials)
	if path.Identity() != client.Identity() || client.host != "documents.s3.eu-west-2.amazonaws.com" || path.host != "s3.eu-west-2.amazonaws.com" {
		t.Fatalf("hosts = %s, %s; identities = %s, %s", client.host, path.host, client.Identity(), path.Identity())
	}
	china := newTestS3HTTP(t, S3Settings{Bucket: "documents.example", Region: "cn-north-1"}, testS3HTTPCredentials)
	if got := china.Settings(); got.Endpoint != "https://s3.cn-north-1.amazonaws.com.cn" || got.AddressingStyle != "path" {
		t.Fatalf("dotted bucket or China endpoint was not canonicalized: %+v", got)
	}
	transport := client.client.Transport.(*http.Transport)
	if transport.Proxy != nil || transport.TLSClientConfig.InsecureSkipVerify || transport.TLSClientConfig.ServerName != client.host || transport.DialContext == nil || client.client.Timeout <= 0 {
		t.Fatal("client does not enforce the hostname, TLS verification, timeout and direct pinned dialing")
	}
}

func TestS3ClientMinIOPort(t *testing.T) {
	for _, style := range []string{"path", "virtual"} {
		client := newTestS3HTTP(t, S3Settings{Bucket: "documents", Endpoint: "https://minio.example.com:9000", AddressingStyle: style}, testS3HTTPCredentials)
		host := "minio.example.com"
		if style == "virtual" {
			host = "documents." + host
		}
		transport := client.client.Transport.(*http.Transport)
		if client.host != host+":9000" || transport.TLSClientConfig.ServerName != host || client.Identity() != "https://minio.example.com:9000/documents" {
			t.Fatal("port must be used in authority and identity, but not TLS server name")
		}
	}
}

func TestS3ClientPublicPortsAndOptionalCertificateCheck(t *testing.T) {
	for _, endpoint := range []string{"https://storage.example:8443", "https://8.8.8.8:9443", "https://[2606:4700::1111]:65535"} {
		settings := S3Settings{Bucket: "documents", Endpoint: endpoint, AddressingStyle: "path", SkipTLSVerify: true}
		client := newTestS3HTTP(t, settings, testS3HTTPCredentials)
		if client.Settings().Endpoint != endpoint || !client.client.Transport.(*http.Transport).TLSClientConfig.InsecureSkipVerify {
			t.Fatalf("expected preserved endpoint and explicit certificate override: %s", endpoint)
		}
		settings.SkipTLSVerify = false
		if newTestS3HTTP(t, settings, testS3HTTPCredentials).client.Transport.(*http.Transport).TLSClientConfig.InsecureSkipVerify {
			t.Fatal("verification must be on by default")
		}
	}
}

func TestS3ClientRejectsInvalidEndpoints(t *testing.T) {
	for _, endpoint := range []string{
		"http://storage.example", "https://user:password@storage.example", "https://storage.example:65536", "https://storage.example:0", "https://storage.example:",
		"https://storage.example/path", "https://storage.example/%2F", "https://storage.example/?", "https://storage.example/#", "https://storage.example?token=secret",
		"https://10.0.0.1:8443", "https://127.0.0.1.", "https://[fd00::1]", "https://[::ffff:127.0.0.1]", "https://0177.0.0.01", "https://0x7f000001", "https://localhost",
	} {
		t.Run(endpoint, func(t *testing.T) {
			if _, err := NewS3Client(S3Settings{Bucket: "documents", Endpoint: endpoint}, testS3HTTPCredentials); err != S3InputError("endpoint") {
				t.Fatalf("NewS3Client = %v, want sanitized validation error", err)
			}
		})
	}
}

func TestS3ClientSigV4AWSGetObject(t *testing.T) {
	client := newTestS3HTTP(t, S3Settings{Bucket: "examplebucket", Endpoint: "https://s3.amazonaws.com"}, S3Credentials{
		AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
	})
	req, err := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=0-9")
	client.sign(req, nil, time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
	const want = "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if authorization := req.Header.Get("Authorization"); authorization != want {
		t.Fatalf("signing AWS GetObject example yielded %q, want %q", authorization, want)
	}
}

func TestS3ClientPreservesKeysQueriesAndConditions(t *testing.T) {
	client := newTestS3HTTP(t, S3Settings{Bucket: "documents", Endpoint: "https://storage.example", AddressingStyle: "path"}, testS3HTTPCredentials)
	calls := 0
	client.client.Transport = s3HTTPTestRoundTrip(func(req *http.Request) (*http.Response, error) {
		calls++
		if got, want := req.URL.EscapedPath(), "/documents/x//../%C3%A9%20%2B%25%3F%23%3A"; got != want {
			t.Errorf("escaped key = %q, want %q", got, want)
		}
		if got, want := req.URL.RawQuery, "a=&a=%20&a=%2B&a-=first&prefix=x%2F"; got != want {
			t.Errorf("query = %q, want %q", got, want)
		}
		if req.URL.Scheme != "https" || req.Host != "storage.example" || req.Header.Get("If-None-Match") != "*" || req.Header.Get("X-Amz-Security-Token") != "test-session" {
			t.Error("request did not carry the expected host, condition or session token")
		}
		if got := req.Header.Get("Authorization"); !strings.Contains(got, "SignedHeaders=host;if-none-match;x-amz-content-sha256;x-amz-date;x-amz-security-token,") {
			t.Errorf("conditional/session headers missing from signature: %s", got)
		}
		data, err := io.ReadAll(req.Body)
		if err != nil || string(data) != "payload" || req.Header.Get("X-Amz-Content-Sha256") != s3SHA256([]byte("payload")) {
			t.Error("did not send and hash the intended payload")
		}
		return &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: http.Header{"Location": {"https://other.example/private"}}, Body: http.NoBody}, nil
	})
	query := url.Values{"prefix": {"x/"}, "a-": {"first"}, "a": {"+", " ", ""}}
	headers := http.Header{"if-none-match": {"*"}, "HOST": {"other.example"}, "Authorization": {"ignored"}}
	resp, err := client.request(t.Context(), http.MethodPut, "x//../é +%?#:", query, headers, []byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect || calls != 1 || headers.Get("Authorization") != "ignored" {
		t.Fatalf("status = %d, calls = %d, or input headers mutated", resp.StatusCode, calls)
	}
}

func TestS3ClientReturnsMalformedRedirectWithoutFollowingIt(t *testing.T) {
	client := newTestS3HTTP(t, S3Settings{Bucket: "documents", Endpoint: "https://storage.example"}, testS3HTTPCredentials)
	calls := 0
	client.client.Transport = s3HTTPTestRoundTrip(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://["}}, Body: http.NoBody}, nil
	})
	resp, err := client.request(t.Context(), http.MethodGet, "key", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "https://[" || calls != 1 {
		t.Fatal("redirect unexpectedly processed or modified")
	}
}

func TestS3ClientSanitizesErrorsAndHonorsTimeout(t *testing.T) {
	client := newTestS3HTTP(t, S3Settings{Bucket: "documents", Endpoint: "https://storage.example"}, testS3HTTPCredentials)
	client.client.Transport = s3HTTPTestRoundTrip(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New(req.URL.String() + " " + req.Header.Get("Authorization") + " " + req.Header.Get("X-Amz-Security-Token"))
	})
	if _, err := client.request(t.Context(), http.MethodGet, "private-key", nil, nil, nil); err == nil || err.Error() != "s3: HTTPS request failed" {
		t.Fatalf("request error = %v, want sanitized error", err)
	}

	client.client.Timeout = 10 * time.Millisecond
	client.client.Transport = s3HTTPTestRoundTrip(func(req *http.Request) (*http.Response, error) {
		if _, ok := req.Context().Deadline(); !ok {
			return nil, errors.New("expected deadline")
		}
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	if _, err := client.request(t.Context(), http.MethodGet, "private-key", nil, nil, nil); err != context.DeadlineExceeded {
		t.Fatalf("request error = %v, want sanitized deadline error", err)
	}
}

type s3HTTPTestResolver func(context.Context, string, string) ([]netip.Addr, error)

func (f s3HTTPTestResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return f(ctx, network, host)
}

func TestS3ClientPinsResolvedAddressesAndRechecksOnDial(t *testing.T) {
	const host = "storage.example"
	lookupCalls, dialCalls := 0, 0
	resolver := s3HTTPTestResolver(func(ctx context.Context, network, name string) ([]netip.Addr, error) {
		if _, ok := ctx.Deadline(); !ok || network != "ip" || name != host+"." {
			t.Errorf("unexpected resolver arguments: %q %q", network, name)
		}
		lookupCalls++
		if lookupCalls == 2 {
			return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("::ffff:127.0.0.1")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("::ffff:8.8.8.8"), netip.MustParseAddr("2606:4700::1111")}, nil
	})
	dial := s3PinnedDial(host, "9000", resolver, func(_ context.Context, network, address string) (net.Conn, error) {
		dialCalls++
		if want := []string{"8.8.8.8:9000", "[2606:4700::1111]:9000"}[dialCalls-1]; network != "tcp" || address != want {
			t.Fatalf("dial = %q %q; want tcp %s", network, address, want)
		}
		return nil, errors.New("fake dial failure")
	})
	if _, err := dial(t.Context(), "tcp", host+":9000"); err == nil || dialCalls != 2 {
		t.Fatalf("first dial error = %v, dial calls = %d", err, dialCalls)
	}
	if _, err := dial(t.Context(), "tcp", host+":9000"); err == nil || dialCalls != 2 {
		t.Fatalf("mixed answers should fail closed: error = %v, dial calls = %d", err, dialCalls)
	}
	if _, err := dial(t.Context(), "tcp", host+":444"); err == nil || lookupCalls != 2 {
		t.Fatalf("wrong port should not look up hostname: error = %v, lookups = %d", err, lookupCalls)
	}
}

func TestS3ClientRejectsSpecialIPRanges(t *testing.T) {
	for _, ip := range []string{
		"0.1.2.3", "10.0.0.1", "100.64.0.1", "127.0.0.1", "169.254.169.254", "172.16.0.1", "192.168.1.1", "192.0.0.9", "192.0.2.1",
		"192.88.99.1", "198.18.0.1", "198.51.100.1", "203.0.113.1", "224.0.0.1", "240.0.0.1", "255.255.255.255", "::1", "::8.8.8.8",
		"::ffff:100.64.0.1", "64:ff9b::a00:1", "2001::1", "2001:2::1", "2001:db8::1", "2002::1", "3fff::1", "fc00::1", "fe80::1", "ff00::1", "2606:4700::1111%zone",
	} {
		if s3PublicIP(netip.MustParseAddr(ip)) {
			t.Errorf("%s incorrectly classified as public", ip)
		}
	}
	for _, ip := range []string{"8.8.8.8", "2606:4700::1111", "::ffff:8.8.8.8"} {
		if !s3PublicIP(netip.MustParseAddr(ip)) {
			t.Errorf("%s incorrectly classified as non-public", ip)
		}
	}
}
