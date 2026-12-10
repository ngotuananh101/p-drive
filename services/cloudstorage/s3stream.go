package cloudstorage

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// UploadMultipartPart streams exactly contentLength bytes from body as one part
// of an app-owned multipart session. It signs a short-lived PUT URL for the
// pinned destination, sends the body without buffering or replaying it, and
// returns the provider's ETag for the part. A transport that fails to consume
// the declared length is an ambiguous outcome; a definitive provider rejection
// is preserved in the returned error class. The presigned URL is never included
// in a returned error.
func (c *S3Client) UploadMultipartPart(ctx context.Context, key, uploadID string, partNumber int, contentLength int64, body io.Reader, now time.Time) (S3MultipartPart, error) {
	if err := s3MultipartKey(key); err != nil {
		return S3MultipartPart{}, err
	}
	if err := s3MultipartUploadID(uploadID); err != nil {
		return S3MultipartPart{}, err
	}
	if partNumber < 1 || partNumber > MaxMultipartParts {
		return S3MultipartPart{}, fmt.Errorf("%w: part number is out of range", ErrMultipartInvalid)
	}
	if contentLength < 1 || contentLength > MaxMultipartPartBytes {
		return S3MultipartPart{}, fmt.Errorf("%w: part length is out of range", ErrMultipartInvalid)
	}
	if body == nil {
		return S3MultipartPart{}, fmt.Errorf("%w: part body is required", ErrMultipartInvalid)
	}
	location, err := c.PresignUploadPart(key, uploadID, partNumber, contentLength, now, MaxMultipartPartURLLifetime)
	if err != nil {
		return S3MultipartPart{}, err
	}
	// The signed URL comes from this client, but never send a request to a
	// destination other than the pinned HTTPS endpoint.
	target, err := url.Parse(location)
	if err != nil || target.Scheme != "https" || target.Host != c.host {
		return S3MultipartPart{}, fmt.Errorf("%w: signed part URL is not the pinned destination", ErrMultipartInvalid)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, location, body)
	if err != nil {
		return S3MultipartPart{}, fmt.Errorf("%w: part request is invalid", ErrMultipartInvalid)
	}
	// The signed content-length header must match the exact body length. The
	// request is deliberately not replayable: no GetBody, no redirects.
	request.ContentLength = contentLength
	request.GetBody = nil
	request.Header = make(http.Header)

	response, err := c.client.Do(request)
	if err != nil {
		// The request is side-effecting: cancellation or a timeout may leave the
		// provider with a partially written part. Keep that ambiguity and its
		// cause instead of reporting a definitive cancellation.
		return S3MultipartPart{}, s3StreamInterruptedRequest(ctx, err, "part upload")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return S3MultipartPart{}, s3StreamHTTPError("upload part", response)
	}
	etag := strings.TrimSpace(response.Header.Get("ETag"))
	if etag == "" || len(etag) > s3MultipartMaxETagBytes || !utf8.ValidString(etag) || strings.ContainsFunc(etag, unicode.IsControl) {
		return S3MultipartPart{}, fmt.Errorf("%w: part response has no valid ETag", ErrMultipartAmbiguous)
	}
	return S3MultipartPart{Number: partNumber, SizeBytes: contentLength, ETag: etag}, nil
}

// PutEmptyUpload conditionally creates an empty object with the exact content
// type and upload metadata. It never falls back to an unconditional write: a
// provider without conditional PUT support is reported as unsupported.
func (c *S3Client) PutEmptyUpload(ctx context.Context, key, contentType string, metadata map[string]string) error {
	if err := s3MultipartKey(key); err != nil {
		return err
	}
	if err := s3MultipartContentType(contentType); err != nil {
		return err
	}
	headers, err := s3MultipartMetadata(metadata)
	if err != nil {
		return err
	}
	headers.Set("Content-Type", contentType)
	headers.Set("If-None-Match", "*")
	response, err := c.request(ctx, http.MethodPut, key, nil, headers, nil)
	if err != nil {
		return s3StreamInterruptedRequest(ctx, err, "empty upload")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return s3StreamHTTPError("empty upload", response)
	}
	return nil
}

// s3StreamInterruptedRequest classifies an interrupted side-effecting request.
// The request may already have reached the provider, so the outcome stays
// ambiguous while the context cause is preserved. The transport error is never
// surfaced because it embeds the presigned URL.
func s3StreamInterruptedRequest(ctx context.Context, err error, operation string) error {
	ambiguous := fmt.Errorf("%w: %s request failed", ErrMultipartAmbiguous, operation)
	cause := ctx.Err()
	if cause == nil {
		switch {
		case errors.Is(err, context.Canceled):
			cause = context.Canceled
		case errors.Is(err, context.DeadlineExceeded):
			cause = context.DeadlineExceeded
		}
	}
	if cause != nil {
		return errors.Join(ambiguous, cause)
	}
	return ambiguous
}

// s3StreamHTTPError classifies a failed stream request. A 409 or 412 is a
// definitive conditional-write conflict, an unsupported conditional write is
// preserved as such, a 5xx leaves the outcome ambiguous, and other 4xx
// responses are definitive rejections.
func s3StreamHTTPError(operation string, response *http.Response) error {
	code := ""
	if response.Body != nil {
		data, _ := io.ReadAll(io.LimitReader(response.Body, s3MultipartMaxErrorBytes))
		var result struct {
			Code string `xml:"Code"`
		}
		if xml.Unmarshal(data, &result) == nil && s3MultipartSafeValue(result.Code, 64) {
			code = result.Code
		}
	}
	kind := ErrMultipartRejected
	switch {
	case response.StatusCode == http.StatusConflict || response.StatusCode == http.StatusPreconditionFailed:
		kind = ErrConflict
	case response.StatusCode == http.StatusNotImplemented || code == "NotImplemented":
		kind = ErrConditionalUnsupported
	case response.StatusCode >= 500:
		kind = ErrMultipartAmbiguous
	}
	return &S3MultipartError{Operation: operation, Status: response.StatusCode, Code: code, Kind: kind}
}
