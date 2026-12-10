package cloudstorage

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	// directDownloadLifetime bounds a presigned download link; stored credential
	// expiry can shorten it further.
	directDownloadLifetime = 600 * time.Second
	maxPresignLifetime     = 7 * 24 * time.Hour
)

// PresignDownload returns a short-lived GET link when the connection opted into
// direct downloads; ok reports whether the download must leave the proxy path.
func PresignDownload(cipher *CredentialCipher, connectionID int64, settings string, encrypted []byte, expiresAt *time.Time, key Ref, filename string, now time.Time) (string, bool, error) {
	enabled := false
	var configuration S3Settings
	if json.Unmarshal([]byte(settings), &configuration) == nil {
		enabled = configuration.DirectDownload
	}
	if !enabled {
		return "", false, nil
	}
	if expiresAt != nil && expiresAt.Sub(now) < time.Second {
		return "", true, ErrReconnect
	}
	client, err := ResolveS3(cipher, connectionID, settings, encrypted)
	if err != nil {
		return "", true, err
	}
	lifetime := directDownloadLifetime
	if expiresAt != nil {
		lifetime = min(lifetime, expiresAt.Sub(now))
	}
	location, err := client.PresignGet(string(key), filename, now, lifetime)
	if err != nil {
		return "", true, err
	}
	return location, true, nil
}

// PresignGet signs a GET link for exactly key. The returned link carries the
// response disposition, so a browser cannot change either while it is valid.
func (c *S3Client) PresignGet(key, filename string, now time.Time, lifetime time.Duration) (string, error) {
	return c.presignGet(key, s3AttachmentDisposition(filename), now, lifetime)
}

func (c *S3Client) presignGet(key, disposition string, now time.Time, lifetime time.Duration) (string, error) {
	if !s3RemoteValidKey(key) || strings.HasSuffix(key, "/") {
		return "", fmt.Errorf("presign S3 key: %w", ErrInvalidRef)
	}
	seconds := int64(lifetime / time.Second)
	if seconds < 1 || lifetime > maxPresignLifetime {
		return "", errors.New("S3 presign lifetime is out of range")
	}
	stamp := now.UTC().Format("20060102T150405Z")
	scope := c.scope(stamp)
	query := url.Values{
		"X-Amz-Algorithm":     {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential":    {c.credentials.AccessKeyID + "/" + scope},
		"X-Amz-Date":          {stamp},
		"X-Amz-Expires":       {strconv.FormatInt(seconds, 10)},
		"X-Amz-SignedHeaders": {"host"},
	}
	if c.credentials.SessionToken != "" {
		query.Set("X-Amz-Security-Token", c.credentials.SessionToken)
	}
	if disposition != "" {
		query.Set("response-content-disposition", disposition)
	}
	canonicalQuery := s3CanonicalQuery(query)
	path := "/" + key
	if c.settings.AddressingStyle == "path" {
		path = "/" + c.settings.Bucket + path
	}
	escapedPath := s3URIEncode(path, true)
	canonicalRequest := strings.Join([]string{
		http.MethodGet, escapedPath, canonicalQuery,
		"host:" + c.host + "\n", "host", "UNSIGNED-PAYLOAD",
	}, "\n")
	toSign := "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + s3SHA256([]byte(canonicalRequest))
	signature := hex.EncodeToString(s3HMAC(c.signingKey(stamp[:8]), toSign))
	link := url.URL{
		Scheme:   "https",
		Host:     c.host,
		Path:     path,
		RawPath:  escapedPath,
		RawQuery: canonicalQuery + "&X-Amz-Signature=" + signature,
	}
	return link.String(), nil
}

func (c *S3Client) scope(stamp string) string {
	return stamp[:8] + "/" + c.settings.Region + "/s3/aws4_request"
}

func (c *S3Client) signingKey(date string) []byte {
	key := s3HMAC([]byte("AWS4"+c.credentials.SecretAccessKey), date)
	for _, component := range []string{c.settings.Region, "s3", "aws4_request"} {
		key = s3HMAC(key, component)
	}
	return key
}

// s3AttachmentDisposition builds a header-safe attachment disposition. Control
// characters are removed and non-ASCII names use RFC 6266's filename* form.
func s3AttachmentDisposition(name string) string {
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	if strings.TrimSpace(clean) == "" {
		clean = "download"
	}
	return mime.FormatMediaType("attachment", map[string]string{"filename": clean})
}
