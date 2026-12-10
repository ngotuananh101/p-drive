package cloudstorage

import (
	"context"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// S3 multipart limits and the conditional-completion policy. A part URL is
// never allowed to outlive the requirement ceiling, whatever the caller asks
// for.
const (
	MaxMultipartParts                 = 10000
	MaxMultipartUploadIDBytes         = 2048
	MaxMultipartPartBytes       int64 = 5 << 30
	MaxMultipartPartURLLifetime       = 600 * time.Second
	s3MultipartPageSize               = 1000
	s3MultipartMaxResponseBytes       = 1 << 20
	s3MultipartMaxErrorBytes          = 64 << 10
	s3MultipartMaxETagBytes           = 1024
	s3MultipartMaxMetadataBytes       = 1024
	s3MultipartMaxMetadataKeys        = 8
)

// S3 multipart outcome classes. A transport must never retry an ambiguous
// completion: the object may already exist.
var (
	ErrMultipartInvalid        = errors.New("invalid S3 multipart request")
	ErrMultipartAmbiguous      = errors.New("S3 multipart outcome is ambiguous")
	ErrMultipartRejected       = errors.New("S3 multipart request was rejected")
	ErrConditionalUnsupported  = errors.New("S3 provider does not support conditional completion")
	ErrMultipartObjectNotFound = errors.New("S3 multipart object was not found")
)

// S3MultipartError preserves the provider's status and error code without the
// response body. Unwrap returns the outcome class.
type S3MultipartError struct {
	Operation string
	Status    int
	Code      string
	Kind      error
}

func (e *S3MultipartError) Error() string {
	parts := []string{"S3 " + e.Operation}
	if e.Status != 0 {
		parts = append(parts, "HTTP "+strconv.Itoa(e.Status))
	}
	if e.Code != "" {
		parts = append(parts, e.Code)
	}
	if e.Kind != nil {
		parts = append(parts, e.Kind.Error())
	}
	return strings.Join(parts, ": ")
}

func (e *S3MultipartError) Unwrap() error { return e.Kind }

// S3MultipartPart is one provider-listed part, in part-number order.
type S3MultipartPart struct {
	Number    int
	SizeBytes int64
	ETag      string
}

// S3MultipartResult is the provider's completion response. No-clobber success is
// verified with a HEAD before the object is indexed.
type S3MultipartResult struct {
	ETag string
}

// S3MultipartObject is the HEAD view of a completed object.
type S3MultipartObject struct {
	Key         string
	SizeBytes   int64
	ContentType string
	Nonce       string
	ETag        string
}

type s3InitiateMultipartResult struct {
	XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
	UploadID string   `xml:"UploadId"`
}

type s3ListPartsResult struct {
	XMLName              xml.Name `xml:"ListPartsResult"`
	IsTruncated          bool     `xml:"IsTruncated"`
	NextPartNumberMarker int      `xml:"NextPartNumberMarker"`
	Parts                []struct {
		Number int    `xml:"PartNumber"`
		ETag   string `xml:"ETag"`
		Size   int64  `xml:"Size"`
	} `xml:"Part"`
}

type s3CompleteMultipartRequest struct {
	XMLName xml.Name             `xml:"CompleteMultipartUpload"`
	Parts   []s3CompletePartBody `xml:"Part"`
}

type s3CompletePartBody struct {
	Number int    `xml:"PartNumber"`
	ETag   string `xml:"ETag"`
}

type s3CompleteMultipartEnvelope struct {
	XMLName xml.Name
	ETag    string `xml:"ETag"`
	Code    string `xml:"Code"`
}

// BeginMultipartUpload creates one app-owned multipart session. The object is
// not visible until the conditional completion succeeds; the nonce and
// reservation metadata travel with the session so they can be read back from
// the final object.
func (c *S3Client) BeginMultipartUpload(ctx context.Context, key, contentType string, metadata map[string]string) (string, error) {
	if err := s3MultipartKey(key); err != nil {
		return "", err
	}
	if err := s3MultipartContentType(contentType); err != nil {
		return "", err
	}
	headers, err := s3MultipartMetadata(metadata)
	if err != nil {
		return "", err
	}
	headers.Set("Content-Type", contentType)
	res, err := c.request(ctx, http.MethodPost, key, url.Values{"uploads": {""}}, headers, nil)
	if err != nil {
		return "", fmt.Errorf("%w: initiate request failed", ErrMultipartAmbiguous)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", s3MultipartHTTPError("initiate", res)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, s3MultipartMaxResponseBytes+1))
	if err != nil || len(data) > s3MultipartMaxResponseBytes {
		return "", fmt.Errorf("%w: initiate response is unreadable", ErrMultipartInvalid)
	}
	var result s3InitiateMultipartResult
	if err := xml.Unmarshal(data, &result); err != nil ||
		(result.XMLName.Space != "" && result.XMLName.Space != s3ListNamespace) ||
		result.UploadID == "" || len(result.UploadID) > MaxMultipartUploadIDBytes ||
		!utf8.ValidString(result.UploadID) || strings.ContainsFunc(result.UploadID, unicode.IsControl) {
		return "", fmt.Errorf("%w: initiate response is invalid", ErrMultipartInvalid)
	}
	return result.UploadID, nil
}

// PresignUploadPart returns a PUT URL for exactly one part. partNumber and
// uploadId are signed query parameters; the exact part length is a signed
// content-length header. The browser supplies content-length from the Blob it
// uploads, so a different body size fails the signature rather than being
// silently accepted.
func (c *S3Client) PresignUploadPart(key, uploadID string, partNumber int, contentLength int64, now time.Time, lifetime time.Duration) (string, error) {
	if err := s3MultipartKey(key); err != nil {
		return "", err
	}
	if err := s3MultipartUploadID(uploadID); err != nil {
		return "", err
	}
	if partNumber < 1 || partNumber > MaxMultipartParts {
		return "", fmt.Errorf("%w: part number is out of range", ErrMultipartInvalid)
	}
	if contentLength < 1 || contentLength > MaxMultipartPartBytes {
		return "", fmt.Errorf("%w: part length is out of range", ErrMultipartInvalid)
	}
	seconds := int64(lifetime / time.Second)
	if lifetime <= 0 || lifetime > MaxMultipartPartURLLifetime || seconds < 1 {
		return "", fmt.Errorf("%w: part URL lifetime is out of range", ErrMultipartInvalid)
	}
	stamp := now.UTC().Format("20060102T150405Z")
	scope := c.scope(stamp)
	query := url.Values{
		"X-Amz-Algorithm":     {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential":    {c.credentials.AccessKeyID + "/" + scope},
		"X-Amz-Date":          {stamp},
		"X-Amz-Expires":       {strconv.FormatInt(seconds, 10)},
		"X-Amz-SignedHeaders": {"content-length;host"},
		"partNumber":          {strconv.Itoa(partNumber)},
		"uploadId":            {uploadID},
	}
	if c.credentials.SessionToken != "" {
		query.Set("X-Amz-Security-Token", c.credentials.SessionToken)
	}
	canonicalQuery := s3CanonicalQuery(query)
	path := "/" + key
	if c.settings.AddressingStyle == "path" {
		path = "/" + c.settings.Bucket + path
	}
	escapedPath := s3URIEncode(path, true)
	canonicalHeaders := "content-length:" + strconv.FormatInt(contentLength, 10) + "\n" +
		"host:" + c.host + "\n"
	signedHeaders := "content-length;host"
	canonicalRequest := strings.Join([]string{
		http.MethodPut, escapedPath, canonicalQuery, canonicalHeaders, signedHeaders, "UNSIGNED-PAYLOAD",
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

// ListMultipartParts reads the authoritative part list, following the
// provider's pagination. Part sizes and ETags are validated before they can
// reach a completion request.
func (c *S3Client) ListMultipartParts(ctx context.Context, key, uploadID string) ([]S3MultipartPart, error) {
	if err := s3MultipartKey(key); err != nil {
		return nil, err
	}
	if err := s3MultipartUploadID(uploadID); err != nil {
		return nil, err
	}
	parts := make([]S3MultipartPart, 0, s3MultipartPageSize)
	marker := 0
	for page := 0; page <= MaxMultipartParts/s3MultipartPageSize; page++ {
		query := url.Values{
			"uploadId":  {uploadID},
			"max-parts": {strconv.Itoa(s3MultipartPageSize)},
		}
		if marker > 0 {
			query.Set("part-number-marker", strconv.Itoa(marker))
		}
		res, err := c.request(ctx, http.MethodGet, key, query, nil, nil)
		if err != nil {
			return nil, fmt.Errorf("%w: list request failed", ErrMultipartAmbiguous)
		}
		if res.StatusCode != http.StatusOK {
			err := s3MultipartHTTPError("list parts", res)
			res.Body.Close()
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, s3MultipartMaxResponseBytes+1))
		res.Body.Close()
		if err != nil || len(data) > s3MultipartMaxResponseBytes {
			return nil, fmt.Errorf("%w: list response is unreadable", ErrMultipartAmbiguous)
		}
		var result s3ListPartsResult
		if err := xml.Unmarshal(data, &result); err != nil ||
			(result.XMLName.Space != "" && result.XMLName.Space != s3ListNamespace) {
			return nil, fmt.Errorf("%w: list response is invalid", ErrMultipartInvalid)
		}
		for _, part := range result.Parts {
			etag := strings.TrimSpace(part.ETag)
			if part.Number < 1 || part.Number > MaxMultipartParts || part.Size < 1 ||
				part.Size > MaxMultipartPartBytes || etag == "" || len(etag) > s3MultipartMaxETagBytes ||
				!utf8.ValidString(etag) || strings.ContainsFunc(etag, unicode.IsControl) {
				return nil, fmt.Errorf("%w: provider part is invalid", ErrMultipartInvalid)
			}
			parts = append(parts, S3MultipartPart{Number: part.Number, SizeBytes: part.Size, ETag: etag})
			if len(parts) > MaxMultipartParts {
				return nil, fmt.Errorf("%w: provider listed too many parts", ErrMultipartInvalid)
			}
		}
		if !result.IsTruncated {
			return parts, nil
		}
		next := result.NextPartNumberMarker
		if next <= marker || next < 1 || next > MaxMultipartParts {
			return nil, fmt.Errorf("%w: list pagination is invalid", ErrMultipartInvalid)
		}
		marker = next
	}
	return nil, fmt.Errorf("%w: list pagination did not finish", ErrMultipartInvalid)
}

// CompleteMultipartUpload sends the exact part list with a conditional
// no-clobber header. It never falls back to unconditional completion. A 200
// response can still carry an embedded error, so the body is always parsed.
func (c *S3Client) CompleteMultipartUpload(ctx context.Context, key, uploadID string, parts []S3MultipartPart) (S3MultipartResult, error) {
	if err := s3MultipartKey(key); err != nil {
		return S3MultipartResult{}, err
	}
	if err := s3MultipartUploadID(uploadID); err != nil {
		return S3MultipartResult{}, err
	}
	if len(parts) < 1 || len(parts) > MaxMultipartParts {
		return S3MultipartResult{}, fmt.Errorf("%w: part list is out of range", ErrMultipartInvalid)
	}
	request := s3CompleteMultipartRequest{Parts: make([]s3CompletePartBody, len(parts))}
	for index, part := range parts {
		etag := strings.TrimSpace(part.ETag)
		if part.Number != index+1 || part.SizeBytes < 1 || part.SizeBytes > MaxMultipartPartBytes ||
			etag == "" || len(etag) > s3MultipartMaxETagBytes ||
			!utf8.ValidString(etag) || strings.ContainsFunc(etag, unicode.IsControl) {
			return S3MultipartResult{}, fmt.Errorf("%w: part list is invalid", ErrMultipartInvalid)
		}
		request.Parts[index] = s3CompletePartBody{Number: part.Number, ETag: etag}
	}
	body, err := xml.Marshal(request)
	if err != nil {
		return S3MultipartResult{}, fmt.Errorf("%w: completion body is invalid", ErrMultipartInvalid)
	}
	headers := http.Header{"If-None-Match": {"*"}}
	headers.Set("Content-Type", "application/xml")
	res, err := c.request(ctx, http.MethodPost, key, url.Values{"uploadId": {uploadID}}, headers, body)
	if err != nil {
		return S3MultipartResult{}, fmt.Errorf("%w: completion request failed", ErrMultipartAmbiguous)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		data, err := io.ReadAll(io.LimitReader(res.Body, s3MultipartMaxResponseBytes+1))
		if err != nil || len(data) > s3MultipartMaxResponseBytes {
			return S3MultipartResult{}, fmt.Errorf("%w: completion response is unreadable", ErrMultipartAmbiguous)
		}
		var result s3CompleteMultipartEnvelope
		if err := xml.Unmarshal(data, &result); err != nil {
			return S3MultipartResult{}, fmt.Errorf("%w: completion response is invalid", ErrMultipartAmbiguous)
		}
		switch result.XMLName.Local {
		case "Error":
			code := ""
			if s3MultipartSafeValue(result.Code, 64) {
				code = result.Code
			}
			// A 200 with an embedded error means the provider received the
			// completion and may already have processed it. Classify
			// conservatively: only an explicit conditional-write rejection or
			// no-clobber loss is definitive; every other embedded error is
			// ambiguous and must be reconciled with HEAD, never retried.
			kind := ErrMultipartAmbiguous
			switch code {
			case "NotImplemented":
				kind = ErrConditionalUnsupported
			case "PreconditionFailed":
				kind = ErrConflict
			}
			return S3MultipartResult{}, &S3MultipartError{Operation: "complete", Status: http.StatusOK, Code: code, Kind: kind}
		case "CompleteMultipartUploadResult":
			return S3MultipartResult{ETag: strings.TrimSpace(result.ETag)}, nil
		default:
			return S3MultipartResult{}, fmt.Errorf("%w: completion response is unrecognized", ErrMultipartAmbiguous)
		}
	case http.StatusPreconditionFailed:
		return S3MultipartResult{}, s3MultipartHTTPError("complete", res)
	case http.StatusNotFound:
		// NoSuchUpload after a completion only proves the session is gone: it
		// may have completed and been removed. Treat it as ambiguous so the
		// transport reconciles with HEAD instead of reporting a rejection.
		err := s3MultipartHTTPError("complete", res)
		var multipartErr *S3MultipartError
		if errors.As(err, &multipartErr) {
			return S3MultipartResult{}, &S3MultipartError{Operation: multipartErr.Operation, Status: multipartErr.Status, Code: multipartErr.Code, Kind: ErrMultipartAmbiguous}
		}
		return S3MultipartResult{}, fmt.Errorf("%w: completion session is missing", ErrMultipartAmbiguous)
	case http.StatusConflict:
		return S3MultipartResult{}, s3MultipartHTTPError("complete", res)
	default:
		return S3MultipartResult{}, s3MultipartHTTPError("complete", res)
	}
}

// AbortMultipartUpload abandons an incomplete app-owned session. A missing
// session is not an error: abort never deletes a completed object.
func (c *S3Client) AbortMultipartUpload(ctx context.Context, key, uploadID string) error {
	if err := s3MultipartKey(key); err != nil {
		return err
	}
	if err := s3MultipartUploadID(uploadID); err != nil {
		return err
	}
	res, err := c.request(ctx, http.MethodDelete, key, url.Values{"uploadId": {uploadID}}, nil, nil)
	if err != nil {
		return fmt.Errorf("%w: abort request failed", ErrMultipartAmbiguous)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusNoContent, http.StatusOK, http.StatusNotFound:
		return nil
	default:
		return s3MultipartHTTPError("abort", res)
	}
}

// HeadMultipartObject reads back the completed object. Size is required; the
// nonce may be empty when a provider dropped it, so callers compare it against
// the reservation instead of treating absence as success.
func (c *S3Client) HeadMultipartObject(ctx context.Context, key string) (S3MultipartObject, error) {
	if err := s3MultipartKey(key); err != nil {
		return S3MultipartObject{}, err
	}
	res, err := c.request(ctx, http.MethodHead, key, nil, nil, nil)
	if err != nil {
		return S3MultipartObject{}, fmt.Errorf("%w: HEAD request failed", ErrMultipartAmbiguous)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		size := strings.TrimSpace(res.Header.Get("Content-Length"))
		if size == "" {
			if res.ContentLength <= 0 {
				return S3MultipartObject{}, fmt.Errorf("%w: HEAD size is invalid", ErrMultipartInvalid)
			}
			size = strconv.FormatInt(res.ContentLength, 10)
		}
		parsed, err := strconv.ParseInt(size, 10, 64)
		if err != nil || parsed < 0 {
			return S3MultipartObject{}, fmt.Errorf("%w: HEAD size is invalid", ErrMultipartInvalid)
		}
		return S3MultipartObject{
			Key:         key,
			SizeBytes:   parsed,
			ContentType: res.Header.Get("Content-Type"),
			Nonce:       res.Header.Get("X-Amz-Meta-Pdrive-Upload-Nonce"),
			ETag:        res.Header.Get("ETag"),
		}, nil
	case http.StatusNotFound:
		return S3MultipartObject{}, &S3MultipartError{Operation: "HEAD", Status: res.StatusCode, Kind: ErrMultipartObjectNotFound}
	default:
		return S3MultipartObject{}, s3MultipartHTTPError("HEAD", res)
	}
}

func s3MultipartKey(key string) error {
	if !s3RemoteValidKey(key) || strings.HasSuffix(key, "/") {
		return fmt.Errorf("%w: object key is invalid", ErrMultipartInvalid)
	}
	return nil
}

func s3MultipartUploadID(uploadID string) error {
	if uploadID == "" || len(uploadID) > MaxMultipartUploadIDBytes ||
		!utf8.ValidString(uploadID) || strings.ContainsFunc(uploadID, unicode.IsControl) {
		return fmt.Errorf("%w: upload ID is invalid", ErrMultipartInvalid)
	}
	return nil
}

func s3MultipartContentType(contentType string) error {
	if contentType == "" || len(contentType) > 255 || !utf8.ValidString(contentType) ||
		strings.ContainsFunc(contentType, unicode.IsControl) {
		return fmt.Errorf("%w: content type is invalid", ErrMultipartInvalid)
	}
	return nil
}

func s3MultipartMetadata(metadata map[string]string) (http.Header, error) {
	if len(metadata) > s3MultipartMaxMetadataKeys {
		return nil, fmt.Errorf("%w: too many metadata entries", ErrMultipartInvalid)
	}
	headers := make(http.Header, len(metadata))
	for key, value := range metadata {
		if key == "" || len(key) > 64 || strings.ContainsFunc(key, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-')
		}) {
			return nil, fmt.Errorf("%w: metadata key is invalid", ErrMultipartInvalid)
		}
		if value == "" || len(value) > s3MultipartMaxMetadataBytes ||
			!utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
			return nil, fmt.Errorf("%w: metadata value is invalid", ErrMultipartInvalid)
		}
		headers.Set("X-Amz-Meta-"+key, value)
	}
	return headers, nil
}

// s3MultipartHTTPError classifies a non-2xx provider response. A 412 is the
// definitive no-clobber conflict, 409 and 5xx leave the outcome unknown, and
// other 4xx responses are definitive rejections.
func s3MultipartHTTPError(operation string, res *http.Response) error {
	code := ""
	if res.Body != nil {
		data, _ := io.ReadAll(io.LimitReader(res.Body, s3MultipartMaxErrorBytes))
		var result struct {
			Code string `xml:"Code"`
		}
		if xml.Unmarshal(data, &result) == nil && s3MultipartSafeValue(result.Code, 64) {
			code = result.Code
		}
	}
	kind := ErrMultipartRejected
	switch {
	case res.StatusCode == http.StatusPreconditionFailed:
		kind = ErrConflict
	case res.StatusCode == http.StatusNotImplemented || code == "NotImplemented":
		kind = ErrConditionalUnsupported
	case res.StatusCode == http.StatusConflict || res.StatusCode >= 500:
		kind = ErrMultipartAmbiguous
	}
	return &S3MultipartError{Operation: operation, Status: res.StatusCode, Code: code, Kind: kind}
}

func s3MultipartSafeValue(value string, max int) bool {
	if value == "" || len(value) > max || !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}
