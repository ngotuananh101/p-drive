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
	"reflect"
	"strings"
	"testing"
)

const corsTestXMLNamespace = "http://s3.amazonaws.com/doc/2006-03-01/"

func corsTestClient(t *testing.T, transport s3HTTPTestRoundTrip) *S3Client {
	t.Helper()

	client := newTestS3HTTP(t, S3Settings{
		Bucket:   "documents",
		Endpoint: "https://storage.example",
	}, testS3HTTPCredentials)
	client.client.Transport = transport

	return client
}

func corsTestResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

const corsTestBucketXML = `<?xml version="1.0" encoding="UTF-8"?>
<CORSConfiguration xmlns="` + corsTestXMLNamespace + `">
  <CORSRule>
    <ID>web-app</ID>
    <AllowedOrigin>https://app.example</AllowedOrigin>
    <AllowedOrigin>https://admin.example</AllowedOrigin>
    <AllowedMethod>GET</AllowedMethod>
    <AllowedMethod>HEAD</AllowedMethod>
    <AllowedHeader>Authorization</AllowedHeader>
    <AllowedHeader>Content-Type</AllowedHeader>
    <ExposeHeader>ETag</ExposeHeader>
    <MaxAgeSeconds>3000</MaxAgeSeconds>
  </CORSRule>
  <CORSRule>
    <AllowedOrigin>https://app.example</AllowedOrigin>
    <AllowedMethod>PUT</AllowedMethod>
    <AllowedHeader>content-type</AllowedHeader>
  </CORSRule>
</CORSConfiguration>`

func corsTestRules() BucketCORS {
	maxAge := 3000

	return BucketCORS{Rules: []BucketCORSRule{
		{
			ID:             "web-app",
			AllowedOrigins: []string{"https://app.example", "https://admin.example"},
			AllowedMethods: []string{"GET", "HEAD"},
			AllowedHeaders: []string{"Authorization", "Content-Type"},
			ExposeHeaders:  []string{"ETag"},
			MaxAgeSeconds:  &maxAge,
		},
		{
			AllowedOrigins: []string{"https://app.example"},
			AllowedMethods: []string{"PUT"},
			AllowedHeaders: []string{"content-type"},
		},
	}}
}

func TestParseBucketCORSPreservesRuleOrderAndEveryField(t *testing.T) {
	configuration, err := ParseBucketCORS([]byte(corsTestBucketXML))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(configuration, corsTestRules()) {
		t.Fatalf("configuration = %+v, want %+v", configuration, corsTestRules())
	}
}

func TestBucketsWithoutCORSConfigurationReadAsNoRules(t *testing.T) {
	configuration, err := ParseBucketCORS([]byte(`<CORSConfiguration/>`))
	if err != nil {
		t.Fatal(err)
	}
	if len(configuration.Rules) != 0 {
		t.Fatalf("rules = %+v", configuration.Rules)
	}
}

func TestMarshalBucketCORSIsCanonicalAndRoundTrips(t *testing.T) {
	first, err := MarshalBucketCORS(corsTestRules())
	if err != nil {
		t.Fatal(err)
	}
	second, err := MarshalBucketCORS(corsTestRules())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("canonical serialization is not deterministic")
	}
	if !strings.Contains(string(first), `xmlns="`+corsTestXMLNamespace+`"`) {
		t.Fatalf("canonical serialization lost the S3 namespace: %s", first)
	}
	if strings.Contains(string(first), "<AllowedOrigin>*</AllowedOrigin>") {
		t.Fatalf("canonical serialization contains a wildcard origin: %s", first)
	}
	parsed, err := ParseBucketCORS(first)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(parsed, corsTestRules()) {
		t.Fatalf("round trip = %+v, want %+v", parsed, corsTestRules())
	}
}

func TestParseBucketCORSRejectsLossyOrMalformedContent(t *testing.T) {
	tests := map[string]string{
		"unknown rule element":   `<CORSConfiguration xmlns="` + corsTestXMLNamespace + `"><CORSRule><AllowedOrigin>https://app.example</AllowedOrigin><AllowedMethod>GET</AllowedMethod><AllowedCustom>x</AllowedCustom></CORSRule></CORSConfiguration>`,
		"unknown root element":   `<CORSConfiguration xmlns="` + corsTestXMLNamespace + `"><Custom/></CORSConfiguration>`,
		"unknown attribute":      `<CORSConfiguration xmlns="` + corsTestXMLNamespace + `"><CORSRule custom="x"><AllowedOrigin>https://app.example</AllowedOrigin><AllowedMethod>GET</AllowedMethod></CORSRule></CORSConfiguration>`,
		"unknown root attribute": `<CORSConfiguration xmlns="` + corsTestXMLNamespace + `" custom="x"><CORSRule><AllowedOrigin>https://app.example</AllowedOrigin><AllowedMethod>GET</AllowedMethod></CORSRule></CORSConfiguration>`,
		"duplicate id":           `<CORSConfiguration><CORSRule><ID>a</ID><ID>b</ID><AllowedOrigin>https://app.example</AllowedOrigin><AllowedMethod>GET</AllowedMethod></CORSRule></CORSConfiguration>`,
		"duplicate max age":      `<CORSConfiguration><CORSRule><AllowedOrigin>https://app.example</AllowedOrigin><AllowedMethod>GET</AllowedMethod><MaxAgeSeconds>10</MaxAgeSeconds><MaxAgeSeconds>20</MaxAgeSeconds></CORSRule></CORSConfiguration>`,
		"empty origin":           `<CORSConfiguration><CORSRule><AllowedOrigin></AllowedOrigin><AllowedMethod>GET</AllowedMethod></CORSRule></CORSConfiguration>`,
		"empty method":           `<CORSConfiguration><CORSRule><AllowedOrigin>https://app.example</AllowedOrigin><AllowedMethod></AllowedMethod></CORSRule></CORSConfiguration>`,
		"missing method":         `<CORSConfiguration><CORSRule><AllowedOrigin>https://app.example</AllowedOrigin></CORSRule></CORSConfiguration>`,
		"missing origin":         `<CORSConfiguration><CORSRule><AllowedMethod>GET</AllowedMethod></CORSRule></CORSConfiguration>`,
		"negative max age":       `<CORSConfiguration><CORSRule><AllowedOrigin>https://app.example</AllowedOrigin><AllowedMethod>GET</AllowedMethod><MaxAgeSeconds>-1</MaxAgeSeconds></CORSRule></CORSConfiguration>`,
		"fractional max age":     `<CORSConfiguration><CORSRule><AllowedOrigin>https://app.example</AllowedOrigin><AllowedMethod>GET</AllowedMethod><MaxAgeSeconds>1.5</MaxAgeSeconds></CORSRule></CORSConfiguration>`,
		"nested element":         `<CORSConfiguration><CORSRule><AllowedOrigin><Inner>x</Inner></AllowedOrigin><AllowedMethod>GET</AllowedMethod></CORSRule></CORSConfiguration>`,
		"text between rules":     `<CORSConfiguration><CORSRule><AllowedOrigin>https://app.example</AllowedOrigin><AllowedMethod>GET</AllowedMethod></CORSRule>text</CORSConfiguration>`,
		"two documents":          `<CORSConfiguration><CORSRule><AllowedOrigin>https://app.example</AllowedOrigin><AllowedMethod>GET</AllowedMethod></CORSRule></CORSConfiguration><CORSConfiguration/>`,
		"malformed":              `<CORSConfiguration><CORSRule>`,
		"processing instruction": `<?xml-stylesheet href="x"?><CORSConfiguration/>`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseBucketCORS([]byte(body)); err == nil {
				t.Fatal("lossy or malformed configuration was accepted")
			}
		})
	}
}

func TestParseBucketCORSRejectsOversizedConfigurations(t *testing.T) {
	var rules strings.Builder
	rules.WriteString(`<CORSConfiguration>`)
	for range 101 {
		rules.WriteString(`<CORSRule><AllowedOrigin>https://app.example</AllowedOrigin><AllowedMethod>GET</AllowedMethod></CORSRule>`)
	}
	rules.WriteString(`</CORSConfiguration>`)
	if _, err := ParseBucketCORS([]byte(rules.String())); !errors.Is(err, ErrCORSInvalid) {
		t.Fatalf("oversized rule count error = %v", err)
	}
}

func TestGetBucketCORSReadsTheBucketCORSResource(t *testing.T) {
	var captured *http.Request
	client := corsTestClient(t, func(req *http.Request) (*http.Response, error) {
		captured = req
		return corsTestResponse(http.StatusOK, corsTestBucketXML), nil
	})

	configuration, err := client.GetBucketCORS(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(configuration, corsTestRules()) {
		t.Fatalf("configuration = %+v", configuration)
	}
	if captured.Method != http.MethodGet || captured.URL.Path != "/" || !captured.URL.Query().Has("cors") {
		t.Fatalf("request = %s %s?%s", captured.Method, captured.URL.Path, captured.URL.RawQuery)
	}
	if captured.Header.Get("Authorization") == "" || captured.Header.Get("X-Amz-Content-Sha256") == "" {
		t.Fatal("bucket CORS request is not SigV4 signed")
	}
}

func TestGetBucketCORSTreatsMissingConfigurationAsNoRules(t *testing.T) {
	client := corsTestClient(t, func(*http.Request) (*http.Response, error) {
		return corsTestResponse(http.StatusNotFound, `<Error><Code>NoSuchCORSConfiguration</Code><Message>The CORS configuration does not exist</Message></Error>`), nil
	})

	configuration, err := client.GetBucketCORS(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(configuration.Rules) != 0 {
		t.Fatalf("rules = %+v", configuration.Rules)
	}
}

func TestGetBucketCORSClassifiesProviderFailures(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		kind   error
	}{
		{"missing bucket", http.StatusNotFound, `<Error><Code>NoSuchBucket</Code></Error>`, ErrCORSProvider},
		{"denied", http.StatusForbidden, `<Error><Code>AccessDenied</Code></Error>`, ErrCORSDenied},
		{"not implemented", http.StatusNotImplemented, `<Error><Code>NotImplemented</Code></Error>`, ErrCORSUnsupported},
		{"provider failure", http.StatusInternalServerError, `<Error><Code>InternalError</Code></Error>`, ErrCORSProvider},
		{"unreadable configuration", http.StatusOK, `<CORSConfiguration><CORSRule><Unknown/></CORSRule></CORSConfiguration>`, ErrCORSLossy},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := corsTestClient(t, func(*http.Request) (*http.Response, error) {
				return corsTestResponse(tt.status, tt.body), nil
			})

			_, err := client.GetBucketCORS(t.Context())
			if !errors.Is(err, tt.kind) {
				t.Fatalf("GetBucketCORS() error = %v, want %v", err, tt.kind)
			}
			var providerErr *S3CORSError
			if !errors.As(err, &providerErr) || providerErr.Operation != "get" {
				t.Fatalf("error does not preserve the operation: %v", err)
			}
		})
	}
}

func TestGetBucketCORSRejectsOversizedResponses(t *testing.T) {
	client := corsTestClient(t, func(*http.Request) (*http.Response, error) {
		return corsTestResponse(http.StatusOK, strings.Repeat(" ", (1<<20)+1)), nil
	})
	if _, err := client.GetBucketCORS(t.Context()); !errors.Is(err, ErrCORSLossy) {
		t.Fatalf("oversized response error = %v, want ErrCORSLossy so preview falls back to manual guidance", err)
	}
}

func TestPutBucketCORSSendsTheWholeConfigurationWithIntegrityHeaders(t *testing.T) {
	want := corsTestRules()
	want.Rules = append(want.Rules, BucketCORSRule{
		AllowedOrigins: []string{"https://pdrive.example"},
		AllowedMethods: []string{"PUT"},
		AllowedHeaders: []string{"content-type"},
	})
	var captured *http.Request
	var capturedBody []byte
	client := corsTestClient(t, func(req *http.Request) (*http.Response, error) {
		captured = req
		capturedBody, _ = io.ReadAll(req.Body)
		return corsTestResponse(http.StatusOK, ""), nil
	})

	if err := client.PutBucketCORS(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	if captured.Method != http.MethodPut || captured.URL.Path != "/" || !captured.URL.Query().Has("cors") {
		t.Fatalf("request = %s %s?%s", captured.Method, captured.URL.Path, captured.URL.RawQuery)
	}
	if !strings.HasSuffix(captured.URL.RawQuery, "cors=") && !strings.Contains(captured.URL.RawQuery, "cors=") {
		t.Fatalf("query = %q", captured.URL.RawQuery)
	}
	canonical, err := MarshalBucketCORS(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(capturedBody, canonical) {
		t.Fatalf("body = %s, want %s", capturedBody, canonical)
	}
	sum := md5.Sum(canonical)
	if got := captured.Header.Get("Content-MD5"); got != base64.StdEncoding.EncodeToString(sum[:]) {
		t.Fatalf("Content-MD5 = %q", got)
	}
	if got := captured.Header.Get("Content-Type"); got != "application/xml" {
		t.Fatalf("Content-Type = %q", got)
	}
	if captured.Header.Get("Authorization") == "" || captured.Header.Get("X-Amz-Content-Sha256") == "" {
		t.Fatal("bucket CORS write is not SigV4 signed")
	}
	if captured.Header.Get("X-Amz-Content-Sha256") == "UNSIGNED-PAYLOAD" {
		t.Fatal("bucket CORS write used an unsigned payload")
	}
}

func TestPutBucketCORSClassifiesProviderFailuresWithoutOtherBucketCalls(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		kind   error
	}{
		{"denied", http.StatusForbidden, `<Error><Code>AccessDenied</Code></Error>`, ErrCORSDenied},
		{"unsupported", http.StatusNotImplemented, `<Error><Code>NotImplemented</Code></Error>`, ErrCORSUnsupported},
		{"rejected", http.StatusBadRequest, `<Error><Code>MalformedXML</Code></Error>`, ErrCORSProvider},
		{"provider failure", http.StatusServiceUnavailable, `<Error><Code>ServiceUnavailable</Code></Error>`, ErrCORSProvider},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var methods []string
			var queries []string
			client := corsTestClient(t, func(req *http.Request) (*http.Response, error) {
				methods = append(methods, req.Method)
				queries = append(queries, req.URL.RawQuery)
				return corsTestResponse(tt.status, tt.body), nil
			})

			err := client.PutBucketCORS(t.Context(), corsTestRules())
			if !errors.Is(err, tt.kind) {
				t.Fatalf("PutBucketCORS() error = %v, want %v", err, tt.kind)
			}
			var providerErr *S3CORSError
			if !errors.As(err, &providerErr) || providerErr.Operation != "put" {
				t.Fatalf("error does not preserve the operation: %v", err)
			}
			if len(methods) != 1 || methods[0] != http.MethodPut {
				t.Fatalf("provider calls = %v", methods)
			}
			for _, query := range queries {
				if !strings.Contains(query, "cors") {
					t.Fatalf("unexpected bucket resource: %q", query)
				}
				for _, forbidden := range []string{"acl", "policy", "publicAccessBlock", "cors?cors"} {
					if strings.Contains(query, forbidden) {
						t.Fatalf("bucket CORS touched an unrelated resource: %q", query)
					}
				}
			}
		})
	}
}

func TestPutBucketCORSRefusesAnEmptyReplaceAll(t *testing.T) {
	client := corsTestClient(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("provider was called for an empty configuration")
		return nil, errors.New("unreachable")
	})
	if err := client.PutBucketCORS(context.Background(), BucketCORS{}); !errors.Is(err, ErrCORSInvalid) {
		t.Fatalf("PutBucketCORS() error = %v", err)
	}
}

func TestBucketCORSCanonicalXMLHasNoWildcardsOrUnrelatedResources(t *testing.T) {
	body, err := MarshalBucketCORS(BucketCORS{Rules: []BucketCORSRule{{
		AllowedOrigins: []string{"https://pdrive.example"},
		AllowedMethods: []string{"PUT"},
		AllowedHeaders: []string{"content-type"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		XMLName xml.Name
		Rules   []struct {
			Origins []string `xml:"AllowedOrigin"`
			Methods []string `xml:"AllowedMethod"`
			Headers []string `xml:"AllowedHeader"`
			Expose  []string `xml:"ExposeHeader"`
			MaxAge  *int     `xml:"MaxAgeSeconds"`
		} `xml:"CORSRule"`
	}
	if err := xml.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Rules) != 1 {
		t.Fatalf("rules = %+v", document.Rules)
	}
	rule := document.Rules[0]
	if !reflect.DeepEqual(rule.Origins, []string{"https://pdrive.example"}) ||
		!reflect.DeepEqual(rule.Methods, []string{"PUT"}) ||
		!reflect.DeepEqual(rule.Headers, []string{"content-type"}) ||
		rule.Expose != nil || rule.MaxAge != nil {
		t.Fatalf("rule = %+v", rule)
	}
	if strings.Contains(string(body), "*") {
		t.Fatalf("canonical configuration contains a wildcard: %s", body)
	}
	if strings.Contains(strings.ToLower(string(body)), "acl") {
		t.Fatalf("canonical configuration mentions ACLs: %s", body)
	}
}

func TestBucketCORSErrorDoesNotLeakProviderBodies(t *testing.T) {
	client := corsTestClient(t, func(*http.Request) (*http.Response, error) {
		return corsTestResponse(http.StatusForbidden, `<Error><Code>AccessDenied</Code><Message>account 123 secret</Message></Error>`), nil
	})
	_, err := client.GetBucketCORS(t.Context())
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "<") {
		t.Fatalf("error leaked the provider body: %v", err)
	}
}
