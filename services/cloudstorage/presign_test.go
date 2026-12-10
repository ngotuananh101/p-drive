package cloudstorage

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

var presignTestCredentials = S3Credentials{
	AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
}

func TestPresignGetMatchesAWSQuerySignatureExample(t *testing.T) {
	client := newTestS3HTTP(t, S3Settings{Bucket: "examplebucket", Endpoint: "https://s3.amazonaws.com"}, presignTestCredentials)
	now := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	got, err := client.presignGet("test.txt", "", now, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	const want = "https://examplebucket.s3.amazonaws.com/test.txt?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=AKIAIOSFODNN7EXAMPLE%2F20130524%2Fus-east-1%2Fs3%2Faws4_request&X-Amz-Date=20130524T000000Z&X-Amz-Expires=86400&X-Amz-SignedHeaders=host&X-Amz-Signature=aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404"
	if got != want {
		t.Fatalf("presigned GET:\n got %s\nwant %s", got, want)
	}
}

func TestPresignGetSignsExactKeyAndStoredAddressingStyle(t *testing.T) {
	const key = "folder/a b+é~().txt#?%"
	cases := []struct {
		name          string
		endpoint      string
		addressing    string
		host          string
		escapedPath   string
		expectedStyle string
	}{
		{
			name: "virtual", endpoint: "https://storage.example", addressing: "virtual",
			host: "documents.storage.example", escapedPath: "/folder/a%20b%2B%C3%A9~%28%29.txt%23%3F%25", expectedStyle: "virtual",
		},
		{
			name: "path with port", endpoint: "https://minio.example.com:9000", addressing: "path",
			host: "minio.example.com:9000", escapedPath: "/documents/folder/a%20b%2B%C3%A9~%28%29.txt%23%3F%25", expectedStyle: "path",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestS3HTTP(t, S3Settings{Bucket: "documents", Endpoint: tc.endpoint, AddressingStyle: tc.addressing}, presignTestCredentials)
			now := time.Date(2026, 12, 9, 8, 30, 0, 0, time.UTC)
			disposition := `attachment; filename="a b.pdf"`
			raw, err := client.PresignGet(key, "a b.pdf", now, 600*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			link, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			if link.Scheme != "https" || link.Host != tc.host || link.EscapedPath() != tc.escapedPath {
				t.Fatalf("url = %s, want host %s path %s", raw, tc.host, tc.escapedPath)
			}
			query := link.Query()
			if got := query.Get("X-Amz-Algorithm"); got != "AWS4-HMAC-SHA256" {
				t.Fatalf("algorithm = %q", got)
			}
			if got := query.Get("X-Amz-Credential"); got != "AKIAIOSFODNN7EXAMPLE/20261209/us-east-1/s3/aws4_request" {
				t.Fatalf("credential = %q", got)
			}
			if got := query.Get("X-Amz-Date"); got != "20261209T083000Z" {
				t.Fatalf("date = %q", got)
			}
			if got := query.Get("X-Amz-Expires"); got != "600" {
				t.Fatalf("expires = %q", got)
			}
			if got := query.Get("X-Amz-SignedHeaders"); got != "host" {
				t.Fatalf("signed headers = %q", got)
			}
			if got := query.Get("response-content-disposition"); got != disposition {
				t.Fatalf("disposition = %q, want %q", got, disposition)
			}
			if strings.Contains(raw, presignTestCredentials.SecretAccessKey) {
				t.Fatal("secret access key appeared in the presigned URL")
			}
			assertPresignedSignature(t, raw, presignTestCredentials, "us-east-1")
		})
	}
}

func TestPresignGetSignsSessionTokenWhenPresent(t *testing.T) {
	credentials := presignTestCredentials
	credentials.SessionToken = "temporary-token"
	client := newTestS3HTTP(t, S3Settings{Bucket: "documents", Endpoint: "https://storage.example"}, credentials)
	raw, err := client.PresignGet("file.txt", "file.txt", time.Date(2026, 12, 9, 8, 30, 0, 0, time.UTC), 600*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	query, err := url.ParseQuery(strings.SplitN(raw, "?", 2)[1])
	if err != nil {
		t.Fatal(err)
	}
	if got := query.Get("X-Amz-Security-Token"); got != "temporary-token" {
		t.Fatalf("security token = %q", got)
	}
	assertPresignedSignature(t, raw, credentials, "us-east-1")
}

func TestPresignGetRejectsInvalidLifetimeAndKeys(t *testing.T) {
	client := newTestS3HTTP(t, S3Settings{Bucket: "documents", Endpoint: "https://storage.example"}, presignTestCredentials)
	now := time.Date(2026, 12, 9, 8, 30, 0, 0, time.UTC)
	for name, lifetime := range map[string]time.Duration{
		"zero": 0, "negative": -time.Second, "sub-second": 999 * time.Millisecond, "over seven days": 7*24*time.Hour + time.Second,
	} {
		t.Run("lifetime/"+name, func(t *testing.T) {
			if got, err := client.PresignGet("file.txt", "file.txt", now, lifetime); err == nil || got != "" {
				t.Fatalf("PresignGet = %q, %v", got, err)
			}
		})
	}
	for name, key := range map[string]string{
		"empty": "", "folder": "folder/", "traversal": "../secret", "absolute": "/secret", "backslash": `folder\file.txt`,
	} {
		t.Run("key/"+name, func(t *testing.T) {
			if got, err := client.PresignGet(key, "file.txt", now, 600*time.Second); !errors.Is(err, ErrInvalidRef) || got != "" {
				t.Fatalf("PresignGet = %q, %v, want ErrInvalidRef", got, err)
			}
		})
	}
}

func TestS3AttachmentDispositionIsSafe(t *testing.T) {
	for name, tc := range map[string]struct{ filename, want string }{
		"ascii":    {"report.pdf", `attachment; filename=report.pdf`},
		"spaces":   {"quarterly report.pdf", `attachment; filename="quarterly report.pdf"`},
		"unicode":  {"naïve.pdf", `attachment; filename*=utf-8''na%C3%AFve.pdf`},
		"quotes":   {`a"b.txt`, `attachment; filename="a\"b.txt"`},
		"controls": {"bad\r\nname.pdf", `attachment; filename=badname.pdf`},
		"blank":    {"   ", `attachment; filename=download`},
		"empty":    {"", `attachment; filename=download`},
	} {
		t.Run(name, func(t *testing.T) {
			got := s3AttachmentDisposition(tc.filename)
			if got != tc.want {
				t.Fatalf("disposition = %q, want %q", got, tc.want)
			}
			if strings.ContainsAny(got, "\r\n") {
				t.Fatalf("disposition contains a line break: %q", got)
			}
		})
	}
}

func TestPresignDownloadRequiresExplicitOptIn(t *testing.T) {
	cipher := newTestCredentialCipher(t, 7)
	expiresAt := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	now := expiresAt.Add(-time.Minute)
	settings := S3Settings{Bucket: "documents", Endpoint: "https://storage.example", Region: "us-east-1", AddressingStyle: "virtual"}
	legacyJSON, _ := json.Marshal(S3Settings{Bucket: settings.Bucket, Endpoint: settings.Endpoint, Region: settings.Region, AddressingStyle: settings.AddressingStyle})
	for name, settingsJSON := range map[string]string{
		"legacy omitted": string(legacyJSON),
		"explicit false": settingsJSONWithDirectDownload(t, settings, false),
		"malformed":      "{",
	} {
		t.Run(name, func(t *testing.T) {
			location, direct, err := PresignDownload(cipher, 5, settingsJSON, nil, &expiresAt, "file.txt", "file.txt", now)
			if err != nil || direct || location != "" {
				t.Fatalf("PresignDownload = %q, %t, %v, want untouched proxy path", location, direct, err)
			}
		})
	}
}

func TestPresignDownloadProducesShortLivedSignedLink(t *testing.T) {
	cipher := newTestCredentialCipher(t, 7)
	expiresAt := time.Date(2026, 12, 9, 23, 0, 0, 0, time.UTC)
	now := expiresAt.Add(-time.Hour)
	settings := S3Settings{Bucket: "documents", Endpoint: "https://storage.example", Region: "eu-west-2", AddressingStyle: "path", DirectDownload: true}
	settingsJSON := settingsJSONWithDirectDownload(t, settings, true)
	sealed := sealedS3Payload(t, cipher, 5, settings, presignTestCredentials)

	location, direct, err := PresignDownload(cipher, 5, settingsJSON, sealed, &expiresAt, "folder/report.pdf", "report.pdf", now)
	if err != nil || !direct {
		t.Fatalf("PresignDownload = %q, %t, %v", location, direct, err)
	}
	link, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	if link.Host != "storage.example" || link.EscapedPath() != "/documents/folder/report.pdf" {
		t.Fatalf("presigned location = %s", location)
	}
	query := link.Query()
	if got := query.Get("X-Amz-Expires"); got != "600" {
		t.Fatalf("expires = %q, want 600", got)
	}
	if got := query.Get("response-content-disposition"); got != `attachment; filename=report.pdf` {
		t.Fatalf("disposition = %q", got)
	}
	assertPresignedSignature(t, location, presignTestCredentials, "eu-west-2")
}

func TestPresignDownloadStopsAtCredentialExpiry(t *testing.T) {
	cipher := newTestCredentialCipher(t, 7)
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	settings := S3Settings{Bucket: "documents", Endpoint: "https://storage.example", Region: "us-east-1", DirectDownload: true}
	settingsJSON := settingsJSONWithDirectDownload(t, settings, true)
	sealed := sealedS3Payload(t, cipher, 5, settings, presignTestCredentials)

	expiresAt := now.Add(42*time.Second + 900*time.Millisecond)
	location, direct, err := PresignDownload(cipher, 5, settingsJSON, sealed, &expiresAt, "file.txt", "file.txt", now)
	if err != nil || !direct {
		t.Fatalf("PresignDownload = %q, %t, %v", location, direct, err)
	}
	link, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	if got := link.Query().Get("X-Amz-Expires"); got != "42" {
		t.Fatalf("expires = %q, want 42 (floored to the credential expiry)", got)
	}
	assertPresignedSignature(t, location, presignTestCredentials, "us-east-1")

	for name, expiresAt := range map[string]time.Time{
		"expired":         now.Add(-time.Second),
		"less than a sec": now.Add(500 * time.Millisecond),
	} {
		t.Run(name, func(t *testing.T) {
			location, direct, err := PresignDownload(cipher, 5, settingsJSON, sealed, &expiresAt, "file.txt", "file.txt", now)
			if !errors.Is(err, ErrReconnect) || !direct || location != "" {
				t.Fatalf("PresignDownload = %q, %t, %v, want ErrReconnect", location, direct, err)
			}
		})
	}
}

func TestPresignDownloadRejectsSettingsPayloadMismatch(t *testing.T) {
	cipher := newTestCredentialCipher(t, 7)
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	settings := S3Settings{Bucket: "documents", Endpoint: "https://storage.example", Region: "us-east-1", DirectDownload: true}
	settingsJSON := settingsJSONWithDirectDownload(t, settings, true)
	sealed := sealedS3Payload(t, cipher, 5, S3Settings{Bucket: settings.Bucket, Endpoint: settings.Endpoint, Region: settings.Region}, presignTestCredentials)

	location, direct, err := PresignDownload(cipher, 5, settingsJSON, sealed, nil, "file.txt", "file.txt", now)
	if !errors.Is(err, ErrReconnect) || !direct || location != "" {
		t.Fatalf("PresignDownload = %q, %t, %v, want ErrReconnect", location, direct, err)
	}
}

func settingsJSONWithDirectDownload(t *testing.T, settings S3Settings, enabled bool) string {
	t.Helper()
	settings.DirectDownload = enabled
	data, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func sealedS3Payload(t *testing.T, cipher *CredentialCipher, connectionID int64, settings S3Settings, credentials S3Credentials) []byte {
	t.Helper()
	payload, err := json.Marshal(S3CredentialPayload{Settings: settings, Credentials: credentials})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := cipher.Seal(connectionID, "s3", payload)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// assertPresignedSignature re-derives the SigV4 query signature independently
// so a mistake in the canonical request, query, or path fails loudly.
func assertPresignedSignature(t *testing.T, raw string, credentials S3Credentials, region string) {
	t.Helper()
	link, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	query := link.Query()
	signature := query.Get("X-Amz-Signature")
	if signature == "" {
		t.Fatal("presigned URL has no signature")
	}
	query.Del("X-Amz-Signature")
	names := make([]string, 0, len(query))
	for name := range query {
		names = append(names, name)
	}
	slices.Sort(names)
	canonicalPairs := make([]string, 0, len(names))
	for _, name := range names {
		values := slices.Clone(query[name])
		slices.Sort(values)
		for _, value := range values {
			canonicalPairs = append(canonicalPairs, testSigV4Escape(name)+"="+testSigV4Escape(value))
		}
	}
	canonicalRequest := strings.Join([]string{
		"GET", link.EscapedPath(), strings.Join(canonicalPairs, "&"),
		"host:" + link.Host + "\n", "host", "UNSIGNED-PAYLOAD",
	}, "\n")
	stamp := query.Get("X-Amz-Date")
	scope := stamp[:8] + "/" + region + "/s3/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + testSHA256(canonicalRequest)
	key := testHMAC([]byte("AWS4"+credentials.SecretAccessKey), stamp[:8])
	for _, part := range []string{region, "s3", "aws4_request"} {
		key = testHMAC(key, part)
	}
	if want := testHex(testHMAC(key, toSign)); signature != want {
		t.Fatalf("signature = %q, want %q (canonical request %q)", signature, want, canonicalRequest)
	}
}

func testSigV4Escape(value string) string {
	var escaped strings.Builder
	for _, b := range []byte(value) {
		if b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-' || b == '.' || b == '_' || b == '~' {
			escaped.WriteByte(b)
		} else {
			escaped.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{b})))
		}
	}
	return escaped.String()
}

func testSHA256(value string) string {
	sum := sha256.Sum256([]byte(value))
	return testHex(sum[:])
}

func testHMAC(key []byte, value string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(value))
	return mac.Sum(nil)
}

func testHex(value []byte) string { return hex.EncodeToString(value) }
