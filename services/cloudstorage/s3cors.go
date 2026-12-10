package cloudstorage

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Bucket CORS is a replace-all bucket resource. pDrive only ever appends an
// exact-origin rule for browser part uploads, so every existing rule and its
// order must survive a read/serialize round trip unchanged.
const (
	s3CORSXMLNamespace    = "http://s3.amazonaws.com/doc/2006-03-01/"
	s3CORSMaxResponseSize = 1 << 20
	s3CORSMaxErrorSize    = 64 << 10
	// MaxCORSRules is the provider limit for one bucket CORS configuration.
	MaxCORSRules        = 100
	s3CORSMaxValues     = 100
	s3CORSMaxValueBytes = 2048
	s3CORSMaxIDBytes    = 1024
	s3CORSMaxAgeSeconds = 1<<31 - 1
)

var (
	ErrCORSInvalid     = errors.New("invalid S3 bucket CORS configuration")
	ErrCORSLossy       = errors.New("S3 bucket CORS configuration cannot be round-tripped")
	ErrCORSUnsupported = errors.New("S3 provider does not support bucket CORS")
	ErrCORSDenied      = errors.New("S3 provider denied bucket CORS access")
	ErrCORSProvider    = errors.New("S3 bucket CORS request failed")
)

// S3CORSError preserves the provider's operation, status, and error code while
// deliberately omitting the response body.
type S3CORSError struct {
	Operation string
	Status    int
	Code      string
	Kind      error
}

func (e *S3CORSError) Error() string {
	parts := []string{"S3 " + e.Operation + " bucket CORS"}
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

func (e *S3CORSError) Unwrap() error { return e.Kind }

// BucketCORSRule mirrors one CORSRule. Unknown elements are rejected instead of
// dropped so an apply can never silently discard provider configuration.
type BucketCORSRule struct {
	ID             string
	AllowedOrigins []string
	AllowedMethods []string
	AllowedHeaders []string
	ExposeHeaders  []string
	MaxAgeSeconds  *int
}

// BucketCORS is the ordered CORS configuration of one bucket.
type BucketCORS struct {
	Rules []BucketCORSRule
}

type corsConfigurationDocument struct {
	XMLName xml.Name           `xml:"http://s3.amazonaws.com/doc/2006-03-01/ CORSConfiguration"`
	Rules   []corsRuleDocument `xml:"CORSRule"`
}

type corsRuleDocument struct {
	XMLName        xml.Name `xml:"CORSRule"`
	ID             string   `xml:"ID,omitempty"`
	AllowedOrigins []string `xml:"AllowedOrigin"`
	AllowedMethods []string `xml:"AllowedMethod"`
	AllowedHeaders []string `xml:"AllowedHeader,omitempty"`
	ExposeHeaders  []string `xml:"ExposeHeader,omitempty"`
	MaxAgeSeconds  *int     `xml:"MaxAgeSeconds,omitempty"`
}

// ParseBucketCORS reads a GetBucketCors response and proves it survives the
// canonical serialization unchanged. Unknown content is rejected, never dropped.
func ParseBucketCORS(data []byte) (BucketCORS, error) {
	configuration, err := parseBucketCORS(data)
	if err != nil {
		return BucketCORS{}, err
	}

	return verifyCORSRoundTrip(configuration)
}

// MarshalBucketCORS serializes the whole configuration for a replace-all write.
func MarshalBucketCORS(configuration BucketCORS) ([]byte, error) {
	if err := validateCORSRules(configuration.Rules); err != nil {
		return nil, err
	}
	document := corsConfigurationDocument{Rules: make([]corsRuleDocument, 0, len(configuration.Rules))}
	for _, rule := range configuration.Rules {
		document.Rules = append(document.Rules, corsRuleDocumentFrom(rule))
	}

	return marshalCORSXML(document)
}

// MarshalCORSRule serializes one rule for operator-facing instructions.
func MarshalCORSRule(rule BucketCORSRule) ([]byte, error) {
	if err := validateCORSRule(rule); err != nil {
		return nil, err
	}
	document := corsRuleDocumentFrom(rule)

	return xml.Marshal(document)
}

func parseBucketCORS(data []byte) (BucketCORS, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	var configuration BucketCORS
	var rule *corsRuleBuilder
	phase := 0 // 0 before the root, 1 inside it, 2 inside a rule, 3 after it
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return BucketCORS{}, fmt.Errorf("%w: malformed XML", ErrCORSInvalid)
		}
		switch value := token.(type) {
		case xml.StartElement:
			switch phase {
			case 0:
				if value.Name.Local != "CORSConfiguration" || !corsNamespaceOK(value.Name.Space) {
					return BucketCORS{}, fmt.Errorf("%w: unexpected root element", ErrCORSLossy)
				}
				if !corsRootAttributesOK(value.Attr) {
					return BucketCORS{}, fmt.Errorf("%w: unexpected root attributes", ErrCORSLossy)
				}
				phase = 1
			case 1:
				if value.Name.Local != "CORSRule" || !corsNamespaceOK(value.Name.Space) {
					return BucketCORS{}, fmt.Errorf("%w: unexpected rule element", ErrCORSLossy)
				}
				if len(configuration.Rules) >= MaxCORSRules {
					return BucketCORS{}, fmt.Errorf("%w: too many rules", ErrCORSInvalid)
				}
				if len(value.Attr) != 0 {
					return BucketCORS{}, fmt.Errorf("%w: unexpected rule attributes", ErrCORSLossy)
				}
				rule = &corsRuleBuilder{}
				phase = 2
			case 2:
				if len(value.Attr) != 0 {
					return BucketCORS{}, fmt.Errorf("%w: unexpected field attributes", ErrCORSLossy)
				}
				if err := rule.setField(decoder, value.Name); err != nil {
					return BucketCORS{}, err
				}
			default:
				return BucketCORS{}, fmt.Errorf("%w: unexpected element after the root", ErrCORSInvalid)
			}
		case xml.EndElement:
			switch phase {
			case 1:
				if value.Name.Local != "CORSConfiguration" {
					return BucketCORS{}, fmt.Errorf("%w: unexpected closing element", ErrCORSInvalid)
				}
				phase = 3
			case 2:
				if value.Name.Local != "CORSRule" {
					return BucketCORS{}, fmt.Errorf("%w: unexpected closing element", ErrCORSInvalid)
				}
				built, err := rule.build()
				if err != nil {
					return BucketCORS{}, err
				}
				configuration.Rules = append(configuration.Rules, built)
				rule = nil
				phase = 1
			default:
				return BucketCORS{}, fmt.Errorf("%w: unexpected closing element", ErrCORSInvalid)
			}
		case xml.CharData:
			if strings.TrimSpace(string(value)) != "" {
				return BucketCORS{}, fmt.Errorf("%w: unexpected text", ErrCORSLossy)
			}
		case xml.Comment:
		case xml.ProcInst:
			if value.Target != "xml" || phase != 0 {
				return BucketCORS{}, fmt.Errorf("%w: unsupported XML construct", ErrCORSLossy)
			}
		case xml.Directive:
			return BucketCORS{}, fmt.Errorf("%w: unsupported XML construct", ErrCORSLossy)
		}
	}
	if phase != 3 {
		return BucketCORS{}, fmt.Errorf("%w: incomplete configuration", ErrCORSInvalid)
	}

	return configuration, nil
}

type corsRuleBuilder struct {
	rule       BucketCORSRule
	idSeen     bool
	maxAgeSeen bool
}

func (b *corsRuleBuilder) setField(decoder *xml.Decoder, name xml.Name) error {
	if !corsNamespaceOK(name.Space) {
		return fmt.Errorf("%w: unexpected field namespace", ErrCORSLossy)
	}
	var text strings.Builder
	for {
		token, err := decoder.Token()
		if err != nil {
			return fmt.Errorf("%w: malformed field", ErrCORSInvalid)
		}
		switch value := token.(type) {
		case xml.CharData:
			if text.Len()+len(value) > s3CORSMaxValueBytes {
				return fmt.Errorf("%w: field value is too long", ErrCORSInvalid)
			}
			text.Write(value)
		case xml.Comment:
		case xml.EndElement:
			if value.Name.Local != name.Local {
				return fmt.Errorf("%w: unexpected closing element", ErrCORSInvalid)
			}

			return b.setValue(name.Local, strings.TrimSpace(text.String()))
		default:
			return fmt.Errorf("%w: unexpected content in a field", ErrCORSLossy)
		}
	}
}

func (b *corsRuleBuilder) setValue(name, value string) error {
	switch name {
	case "ID":
		if b.idSeen {
			return fmt.Errorf("%w: duplicate ID", ErrCORSLossy)
		}
		if value == "" || len(value) > s3CORSMaxIDBytes || !corsTextValueOK(value) {
			return fmt.Errorf("%w: invalid ID", ErrCORSInvalid)
		}
		b.idSeen = true
		b.rule.ID = value
	case "AllowedOrigin":
		if len(b.rule.AllowedOrigins) >= s3CORSMaxValues || value == "" || !corsTextValueOK(value) {
			return fmt.Errorf("%w: invalid AllowedOrigin", ErrCORSInvalid)
		}
		b.rule.AllowedOrigins = append(b.rule.AllowedOrigins, value)
	case "AllowedMethod":
		if len(b.rule.AllowedMethods) >= s3CORSMaxValues || value == "" || !corsMethodOK(value) {
			return fmt.Errorf("%w: invalid AllowedMethod", ErrCORSInvalid)
		}
		b.rule.AllowedMethods = append(b.rule.AllowedMethods, value)
	case "AllowedHeader":
		if len(b.rule.AllowedHeaders) >= s3CORSMaxValues || value == "" || !corsTextValueOK(value) {
			return fmt.Errorf("%w: invalid AllowedHeader", ErrCORSInvalid)
		}
		b.rule.AllowedHeaders = append(b.rule.AllowedHeaders, value)
	case "ExposeHeader":
		if len(b.rule.ExposeHeaders) >= s3CORSMaxValues || value == "" || !corsTextValueOK(value) {
			return fmt.Errorf("%w: invalid ExposeHeader", ErrCORSInvalid)
		}
		b.rule.ExposeHeaders = append(b.rule.ExposeHeaders, value)
	case "MaxAgeSeconds":
		if b.maxAgeSeen {
			return fmt.Errorf("%w: duplicate MaxAgeSeconds", ErrCORSLossy)
		}
		seconds, err := strconv.Atoi(value)
		if err != nil || seconds < 0 || seconds > s3CORSMaxAgeSeconds {
			return fmt.Errorf("%w: invalid MaxAgeSeconds", ErrCORSInvalid)
		}
		b.maxAgeSeen = true
		b.rule.MaxAgeSeconds = &seconds
	default:
		return fmt.Errorf("%w: unknown rule field %q", ErrCORSLossy, name)
	}

	return nil
}

func (b *corsRuleBuilder) build() (BucketCORSRule, error) {
	if len(b.rule.AllowedOrigins) == 0 || len(b.rule.AllowedMethods) == 0 {
		return BucketCORSRule{}, fmt.Errorf("%w: a rule needs an origin and a method", ErrCORSInvalid)
	}

	return b.rule, nil
}

func verifyCORSRoundTrip(configuration BucketCORS) (BucketCORS, error) {
	body, err := MarshalBucketCORS(configuration)
	if err != nil {
		return BucketCORS{}, fmt.Errorf("%w: %v", ErrCORSLossy, err)
	}
	again, err := parseBucketCORS(body)
	if err != nil || !reflect.DeepEqual(configuration, again) {
		return BucketCORS{}, fmt.Errorf("%w: provider rules do not survive serialization", ErrCORSLossy)
	}

	return again, nil
}

func corsRuleDocumentFrom(rule BucketCORSRule) corsRuleDocument {
	return corsRuleDocument{
		ID:             rule.ID,
		AllowedOrigins: rule.AllowedOrigins,
		AllowedMethods: rule.AllowedMethods,
		AllowedHeaders: rule.AllowedHeaders,
		ExposeHeaders:  rule.ExposeHeaders,
		MaxAgeSeconds:  rule.MaxAgeSeconds,
	}
}

func marshalCORSXML(document corsConfigurationDocument) ([]byte, error) {
	body, err := xml.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot serialize", ErrCORSInvalid)
	}

	return body, nil
}

func corsRootAttributesOK(attributes []xml.Attr) bool {
	for _, attribute := range attributes {
		if attribute.Name.Local != "xmlns" || attribute.Name.Space != "" {
			return false
		}
		if attribute.Value != "" && attribute.Value != s3CORSXMLNamespace {
			return false
		}
	}

	return true
}

func corsNamespaceOK(space string) bool {
	return space == "" || space == s3CORSXMLNamespace
}

func corsTextValueOK(value string) bool {
	if len(value) > s3CORSMaxValueBytes || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}

	return true
}

func corsMethodOK(value string) bool {
	if !corsTextValueOK(value) {
		return false
	}
	for _, r := range value {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z') {
			return false
		}
	}

	return true
}

func validateCORSRules(rules []BucketCORSRule) error {
	if len(rules) > MaxCORSRules {
		return fmt.Errorf("%w: too many rules", ErrCORSInvalid)
	}
	for _, rule := range rules {
		if err := validateCORSRule(rule); err != nil {
			return err
		}
	}

	return nil
}

func validateCORSRule(rule BucketCORSRule) error {
	if len(rule.AllowedOrigins) == 0 || len(rule.AllowedOrigins) > s3CORSMaxValues {
		return fmt.Errorf("%w: a rule needs origins", ErrCORSInvalid)
	}
	if len(rule.AllowedMethods) == 0 || len(rule.AllowedMethods) > s3CORSMaxValues {
		return fmt.Errorf("%w: a rule needs methods", ErrCORSInvalid)
	}
	if len(rule.AllowedHeaders) > s3CORSMaxValues || len(rule.ExposeHeaders) > s3CORSMaxValues {
		return fmt.Errorf("%w: too many header entries", ErrCORSInvalid)
	}
	if rule.ID != "" && (len(rule.ID) > s3CORSMaxIDBytes || !corsTextValueOK(rule.ID)) {
		return fmt.Errorf("%w: invalid ID", ErrCORSInvalid)
	}
	for _, value := range rule.AllowedOrigins {
		if value != "*" && (!corsOriginOK(value)) {
			return fmt.Errorf("%w: invalid origin", ErrCORSInvalid)
		}
	}
	for _, value := range rule.AllowedMethods {
		if !corsMethodOK(value) {
			return fmt.Errorf("%w: invalid method", ErrCORSInvalid)
		}
	}
	for _, values := range [][]string{rule.AllowedHeaders, rule.ExposeHeaders} {
		for _, value := range values {
			if value != "*" && !corsTextValueOK(value) {
				return fmt.Errorf("%w: invalid header", ErrCORSInvalid)
			}
		}
	}
	if rule.MaxAgeSeconds != nil && (*rule.MaxAgeSeconds < 0 || *rule.MaxAgeSeconds > s3CORSMaxAgeSeconds) {
		return fmt.Errorf("%w: invalid max age", ErrCORSInvalid)
	}

	return nil
}

func corsOriginOK(value string) bool {
	if !corsTextValueOK(value) {
		return false
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return false
	}

	return parsed.Scheme == "http" || parsed.Scheme == "https"
}

// GetBucketCORS reads the bucket CORS configuration. A missing configuration is
// an empty rule set, not an error; a configuration pDrive cannot preserve is
// rejected rather than silently rewritten.
func (c *S3Client) GetBucketCORS(ctx context.Context) (BucketCORS, error) {
	res, err := c.request(ctx, http.MethodGet, "", url.Values{"cors": {""}}, nil, nil)
	if err != nil {
		return BucketCORS{}, fmt.Errorf("%w: request failed", ErrCORSProvider)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		code := s3CORSErrorCode(res)
		if code == "NoSuchCORSConfiguration" {
			return BucketCORS{}, nil
		}
		return BucketCORS{}, &S3CORSError{Operation: "get", Status: res.StatusCode, Code: code, Kind: ErrCORSProvider}
	}
	if res.StatusCode != http.StatusOK {
		return BucketCORS{}, s3CORSHTTPError("get", res)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, s3CORSMaxResponseSize+1))
	if err != nil {
		return BucketCORS{}, &S3CORSError{Operation: "get", Status: res.StatusCode, Kind: ErrCORSProvider}
	}
	if len(data) > s3CORSMaxResponseSize {
		return BucketCORS{}, &S3CORSError{Operation: "get", Status: res.StatusCode, Kind: ErrCORSLossy}
	}
	configuration, err := ParseBucketCORS(data)
	if err != nil {
		return BucketCORS{}, &S3CORSError{Operation: "get", Status: res.StatusCode, Kind: err}
	}

	return configuration, nil
}

// PutBucketCORS replaces the whole bucket CORS configuration. An empty
// configuration is refused because a replace-all write must never clear rules as
// a side effect.
func (c *S3Client) PutBucketCORS(ctx context.Context, configuration BucketCORS) error {
	if len(configuration.Rules) == 0 {
		return fmt.Errorf("%w: refusing to replace a bucket configuration with no rules", ErrCORSInvalid)
	}
	body, err := MarshalBucketCORS(configuration)
	if err != nil {
		return err
	}
	sum := md5.Sum(body)
	headers := http.Header{}
	headers.Set("Content-Type", "application/xml")
	headers.Set("Content-MD5", base64.StdEncoding.EncodeToString(sum[:]))
	res, err := c.request(ctx, http.MethodPut, "", url.Values{"cors": {""}}, headers, body)
	if err != nil {
		return fmt.Errorf("%w: request failed", ErrCORSProvider)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusOK || res.StatusCode == http.StatusNoContent {
		return nil
	}

	return s3CORSHTTPError("put", res)
}

func s3CORSHTTPError(operation string, res *http.Response) error {
	code := s3CORSErrorCode(res)
	kind := ErrCORSProvider
	switch {
	case res.StatusCode == http.StatusForbidden:
		kind = ErrCORSDenied
	case res.StatusCode == http.StatusNotImplemented || code == "NotImplemented":
		kind = ErrCORSUnsupported
	}

	return &S3CORSError{Operation: operation, Status: res.StatusCode, Code: code, Kind: kind}
}

func s3CORSErrorCode(res *http.Response) string {
	if res.Body == nil {
		return ""
	}
	data, _ := io.ReadAll(io.LimitReader(res.Body, s3CORSMaxErrorSize))
	var result struct {
		Code string `xml:"Code"`
	}
	if xml.Unmarshal(data, &result) != nil {
		return ""
	}
	code := strings.TrimSpace(result.Code)
	if len(code) > 64 || !corsTextValueOK(code) {
		return ""
	}

	return code
}
