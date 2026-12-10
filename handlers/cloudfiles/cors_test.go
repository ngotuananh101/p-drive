package cloudfiles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/session"
	"go.laravel.com/web"
	"go.laravel.com/webtest"

	"app/models"
	"app/services/cloudstorage"
	"app/services/uploadcors"
)

type corsTestBucket struct {
	identity string
	rules    cloudstorage.BucketCORS
	getErr   error
	putErr   error
	getFail  int

	getCalls int
	putCalls int

	transformAfterPut func(cloudstorage.BucketCORS) cloudstorage.BucketCORS
}

func (b *corsTestBucket) Identity() string { return b.identity }

func (b *corsTestBucket) GetBucketCORS(context.Context) (cloudstorage.BucketCORS, error) {
	b.getCalls++
	if b.getErr != nil {
		return cloudstorage.BucketCORS{}, b.getErr
	}
	if b.getFail > 0 && b.getCalls > b.getFail {
		return cloudstorage.BucketCORS{}, errors.New("readback failed")
	}

	return b.rules, nil
}

func (b *corsTestBucket) PutBucketCORS(_ context.Context, configuration cloudstorage.BucketCORS) error {
	b.putCalls++
	if b.putErr != nil {
		return b.putErr
	}
	b.rules = configuration
	if b.transformAfterPut != nil {
		b.rules = b.transformAfterPut(configuration)
	}

	return nil
}

type corsTestStore struct {
	connection   uploadcors.Connection
	resolveErr   error
	resolveCalls int
	lockCalls    int
}

func (s *corsTestStore) ResolveOwned(context.Context, int64, int64) (uploadcors.Connection, error) {
	s.resolveCalls++
	if s.resolveErr != nil {
		return uploadcors.Connection{}, s.resolveErr
	}

	return s.connection, nil
}

func (s *corsTestStore) WithConnectionLock(_ context.Context, _, _ int64, fn func(context.Context, uploadcors.Connection) error) error {
	s.lockCalls++

	return fn(context.Background(), s.connection)
}

func newCORSTestService(bucket *corsTestBucket) (*uploadcors.Service, *corsTestStore) {
	store := &corsTestStore{connection: uploadcors.Connection{Provider: "s3", Status: "active", Client: bucket}}

	return uploadcors.New(store, "https://pdrive.example", []byte("handler-test-key")), store
}

const corsTestOrigin = "https://pdrive.example"

func corsTestPath(connection string, action string) string {
	return "/clouds/" + connection + "/cors/" + action
}

type corsTestService struct {
	preview      uploadcors.Preview
	previewErr   error
	applyResult  uploadcors.ApplyResult
	applyErr     error
	previewCalls int
	applyCalls   int
}

func (s *corsTestService) Preview(context.Context, int64, int64) (uploadcors.Preview, error) {
	s.previewCalls++

	return s.preview, s.previewErr
}

func (s *corsTestService) Apply(context.Context, int64, int64, string) (uploadcors.ApplyResult, error) {
	s.applyCalls++

	return s.applyResult, s.applyErr
}

func newCORSHandlerStack(t *testing.T, service corsService, acting func() *models.User) *webtest.Client {
	t.Helper()

	cfg := config.Default()
	cfg.App.URL = "https://pdrive.example"
	cfg.Session.Encrypt = false
	cfg.Session.Cookie = "pdrive_cors_test_session"
	cfg.Session.Lifetime = time.Hour

	router := routing.New()
	group := router.JSON().Middleware(
		middleware.StartSession{Store: session.NewMemoryStore(time.Hour)},
		middleware.ValidateCSRFToken{},
		auth.Via(func(*web.Request) (*models.User, error) { return acting(), nil }),
	)
	group.Get("/token", func(r *web.Request) *web.Response {
		return web.Text(r.Session().Token())
	})
	group.Post("/clouds/{connection}/cors/preview", func(r *web.Request) *web.Response {
		return previewCORS(r, service)
	}).Middleware(auth.Authenticate{})
	group.Post("/clouds/{connection}/cors/apply", func(r *web.Request) *web.Response {
		return applyCORS(r, service)
	}).Middleware(auth.Authenticate{})

	handler, err := router.Handler()
	if err != nil {
		t.Fatal(err)
	}

	return webtest.New(t, &web.Kernel{Config: cfg, Handler: handler, Logger: slog.New(slog.DiscardHandler)})
}

func corsTestActing(userID int64) func() *models.User {
	return func() *models.User { return &models.User{ID: userID} }
}

func corsTestUser(t *testing.T) func() *models.User {
	t.Helper()

	return corsTestActing(7)
}

func decodeCORSBody(t *testing.T, body string) map[string]any {
	t.Helper()

	var decoded map[string]any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		t.Fatalf("body is not JSON: %v: %s", err, body)
	}

	return decoded
}

func corsTestPreview(t *testing.T, client *webtest.Client) map[string]any {
	t.Helper()

	response := client.Post(corsTestPath("12", "preview"), nil)
	if response.Status != http.StatusOK {
		t.Fatalf("preview status = %d body = %s", response.Status, response.Body)
	}

	return decodeCORSBody(t, response.Body)
}

func corsTestSeedRules() []cloudstorage.BucketCORSRule {
	return []cloudstorage.BucketCORSRule{{
		AllowedOrigins: []string{"https://existing.example"},
		AllowedMethods: []string{"GET", "HEAD"},
		AllowedHeaders: []string{"Authorization"},
	}}
}

func newCORSTestBucket() *corsTestBucket {
	return &corsTestBucket{
		identity: "https://storage.example/documents",
		rules:    cloudstorage.BucketCORS{Rules: corsTestSeedRules()},
	}
}

func TestCORSPreviewHandlerRejectsGuestsAndUnknownConnections(t *testing.T) {
	service, _ := newCORSTestService(newCORSTestBucket())
	guest := newCORSHandlerStack(t, service, func() *models.User { return nil })
	if response := guest.Post(corsTestPath("12", "preview"), nil); response.Status != http.StatusUnauthorized {
		t.Fatalf("guest status = %d", response.Status)
	}

	authed := newCORSHandlerStack(t, service, corsTestUser(t))
	for _, connection := range []string{"0", "abc"} {
		if response := authed.Post(corsTestPath(connection, "preview"), nil); response.Status != http.StatusNotFound {
			t.Fatalf("connection %q status = %d", connection, response.Status)
		}
	}
}

func TestCORSPreviewHandlerReturnsTheProposalWithoutWriting(t *testing.T) {
	bucket := newCORSTestBucket()
	service, store := newCORSTestService(bucket)
	client := newCORSHandlerStack(t, service, corsTestUser(t))

	body := corsTestPreview(t, client)

	if body["status"] != "ready" || body["origin"] != corsTestOrigin {
		t.Fatalf("body = %v", body)
	}
	if body["destination"] != bucket.identity {
		t.Fatalf("destination = %v", body["destination"])
	}
	if body["confirmation"] == "" || body["confirmation"] == nil {
		t.Fatalf("confirmation missing: %v", body)
	}
	proposal, ok := body["proposal"].(map[string]any)
	if !ok || proposal["action"] != "append" {
		t.Fatalf("proposal = %v", body["proposal"])
	}
	rule, ok := proposal["rule"].(map[string]any)
	if !ok {
		t.Fatalf("rule = %v", proposal["rule"])
	}
	if methods, _ := rule["allowed_methods"].([]any); len(methods) != 1 || methods[0] != "PUT" {
		t.Fatalf("rule methods = %v", rule["allowed_methods"])
	}
	if headers, _ := rule["allowed_headers"].([]any); len(headers) != 1 || headers[0] != "content-type" {
		t.Fatalf("rule headers = %v", rule["allowed_headers"])
	}
	if _, ok := rule["expose_headers"]; ok {
		t.Fatal("proposal exposed ETag although completion uses the server listing")
	}
	if origin, _ := rule["allowed_origins"].([]any); len(origin) != 1 || origin[0] != corsTestOrigin {
		t.Fatalf("rule origins = %v", rule["allowed_origins"])
	}
	if store.resolveCalls != 1 || store.lockCalls != 0 {
		t.Fatalf("calls = resolve %d / lock %d", store.resolveCalls, store.lockCalls)
	}
	if bucket.putCalls != 0 {
		t.Fatalf("preview wrote %d times", bucket.putCalls)
	}
	if _, ok := body["manual_instructions"]; ok {
		t.Fatal("ready preview carried manual instructions")
	}
}

func TestCORSPreviewHandlerReturnsManualGuidanceWithoutConfirming(t *testing.T) {
	bucket := newCORSTestBucket()
	bucket.getErr = &cloudstorage.S3CORSError{Operation: "get", Status: 403, Code: "AccessDenied", Kind: cloudstorage.ErrCORSDenied}
	service, _ := newCORSTestService(bucket)
	client := newCORSHandlerStack(t, service, corsTestUser(t))

	body := corsTestPreview(t, client)

	if body["status"] != "manual" || body["reason"] != "provider_denied" {
		t.Fatalf("body = %v", body)
	}
	if body["confirmation"] != nil {
		t.Fatalf("manual preview issued a confirmation: %v", body["confirmation"])
	}
	if body["manual_instructions"] == "" || body["manual_instructions"] == nil {
		t.Fatal("manual preview carries no instructions")
	}
}

func TestCORSPreviewHandlerWarnsAboutWildcardOrigins(t *testing.T) {
	bucket := newCORSTestBucket()
	bucket.rules = cloudstorage.BucketCORS{Rules: []cloudstorage.BucketCORSRule{{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "PUT"},
	}}}
	service, _ := newCORSTestService(bucket)
	client := newCORSHandlerStack(t, service, corsTestUser(t))

	body := corsTestPreview(t, client)

	if body["status"] != "manual" || body["reason"] != "wildcard_origin" {
		t.Fatalf("body = %v", body)
	}
	if body["confirmation"] != nil {
		t.Fatal("a wildcard origin produced a confirmation")
	}
}

func TestCORSPreviewHandlerMapsFailuresToStableErrors(t *testing.T) {
	t.Run("origin untrusted", func(t *testing.T) {
		bucket := newCORSTestBucket()
		store := &corsTestStore{connection: uploadcors.Connection{Provider: "s3", Status: "active", Client: bucket}}
		service := uploadcors.New(store, "http://localhost:8000", []byte("key"))
		client := newCORSHandlerStack(t, service, corsTestUser(t))
		response := client.Post(corsTestPath("12", "preview"), nil)
		if response.Status != http.StatusUnprocessableEntity || decodeCORSBody(t, response.Body)["code"] != "origin_untrusted" {
			t.Fatalf("status = %d body = %s", response.Status, response.Body)
		}
	})

	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"not found", uploadcors.ErrConnectionNotFound, http.StatusNotFound, ""},
		{"inactive", uploadcors.ErrConnectionInactive, http.StatusConflict, "inactive"},
		{"unsupported provider", uploadcors.ErrUnsupportedProvider, http.StatusUnprocessableEntity, "unsupported_provider"},
		{"unavailable", uploadcors.ErrConnectionUnavailable, http.StatusServiceUnavailable, "unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bucket := newCORSTestBucket()
			store := &corsTestStore{connection: uploadcors.Connection{Provider: "s3", Status: "active", Client: bucket}, resolveErr: tt.err}
			service := uploadcors.New(store, "https://pdrive.example", []byte("key"))
			client := newCORSHandlerStack(t, service, corsTestUser(t))
			response := client.Post(corsTestPath("12", "preview"), nil)
			if response.Status != tt.status {
				t.Fatalf("status = %d body = %s", response.Status, response.Body)
			}
			if tt.code != "" && decodeCORSBody(t, response.Body)["code"] != tt.code {
				t.Fatalf("body = %s", response.Body)
			}
		})
	}

	t.Run("provider failure", func(t *testing.T) {
		bucket := newCORSTestBucket()
		bucket.getErr = &cloudstorage.S3CORSError{Operation: "get", Status: 500, Kind: cloudstorage.ErrCORSProvider}
		service, _ := newCORSTestService(bucket)
		client := newCORSHandlerStack(t, service, corsTestUser(t))
		response := client.Post(corsTestPath("12", "preview"), nil)
		if response.Status != http.StatusBadGateway || decodeCORSBody(t, response.Body)["code"] != "provider_failure" {
			t.Fatalf("status = %d body = %s", response.Status, response.Body)
		}
	})
}

func TestCORSApplyHandlerRequiresAJSONConfirmation(t *testing.T) {
	bucket := newCORSTestBucket()
	service, _ := newCORSTestService(bucket)
	client := newCORSHandlerStack(t, service, corsTestUser(t))

	if response := client.Post(corsTestPath("12", "apply"), nil); response.Status != http.StatusUnsupportedMediaType {
		t.Fatalf("form status = %d body = %s", response.Status, response.Body)
	}
	for _, response := range []*webtest.Response{
		client.PostJSON(corsTestPath("12", "apply"), map[string]string{}),
		client.PostJSON(corsTestPath("12", "apply"), map[string]string{"confirmation": ""}),
	} {
		if response.Status != http.StatusBadRequest {
			t.Fatalf("status = %d body = %s", response.Status, response.Body)
		}
	}
	if bucket.putCalls != 0 {
		t.Fatal("missing confirmation reached the provider")
	}
}

func TestCORSApplyHandlerRejectsInvalidAndStaleConfirmations(t *testing.T) {
	bucket := newCORSTestBucket()
	service, _ := newCORSTestService(bucket)
	client := newCORSHandlerStack(t, service, corsTestUser(t))

	invalid := client.PostJSON(corsTestPath("12", "apply"), map[string]string{"confirmation": "garbage"})
	if invalid.Status != http.StatusUnprocessableEntity || decodeCORSBody(t, invalid.Body)["code"] != "confirmation_invalid" {
		t.Fatalf("invalid status = %d body = %s", invalid.Status, invalid.Body)
	}
	if bucket.getCalls != 0 || bucket.putCalls != 0 {
		t.Fatal("an invalid confirmation reached the provider")
	}

	preview := corsTestPreview(t, client)
	bucket.rules = cloudstorage.BucketCORS{Rules: append(corsTestSeedRules(), cloudstorage.BucketCORSRule{
		AllowedOrigins: []string{"https://external.example"},
		AllowedMethods: []string{"GET"},
	})}
	stale := client.PostJSON(corsTestPath("12", "apply"), map[string]string{"confirmation": preview["confirmation"].(string)})
	if stale.Status != http.StatusConflict || decodeCORSBody(t, stale.Body)["code"] != "cors_stale" {
		t.Fatalf("stale status = %d body = %s", stale.Status, stale.Body)
	}
	if bucket.putCalls != 0 {
		t.Fatal("a stale confirmation wrote to the provider")
	}
}

func TestCORSApplyHandlerAppliesAndVerifiesTheConfirmedRule(t *testing.T) {
	bucket := newCORSTestBucket()
	service, store := newCORSTestService(bucket)
	client := newCORSHandlerStack(t, service, corsTestUser(t))
	preview := corsTestPreview(t, client)

	response := client.PostJSON(corsTestPath("12", "apply"), map[string]string{"confirmation": preview["confirmation"].(string)})
	if response.Status != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	body := decodeCORSBody(t, response.Body)
	if body["status"] != "applied" || body["applied"] != true || body["verified"] != true {
		t.Fatalf("body = %v", body)
	}
	rules, ok := body["rules"].([]any)
	if !ok || len(rules) != len(corsTestSeedRules())+1 {
		t.Fatalf("rules = %v", body["rules"])
	}
	if store.lockCalls != 1 || bucket.putCalls != 1 {
		t.Fatalf("calls = lock %d / put %d", store.lockCalls, bucket.putCalls)
	}
	for _, raw := range rules {
		rule := raw.(map[string]any)
		origins, _ := rule["allowed_origins"].([]any)
		for _, origin := range origins {
			if origin == "*" {
				t.Fatal("apply wrote a wildcard origin")
			}
		}
	}
}

func TestCORSApplyHandlerReportsReadbackProblemsHonestly(t *testing.T) {
	t.Run("mismatch", func(t *testing.T) {
		bucket := newCORSTestBucket()
		service, _ := newCORSTestService(bucket)
		client := newCORSHandlerStack(t, service, corsTestUser(t))
		preview := corsTestPreview(t, client)
		bucket.transformAfterPut = func(cloudstorage.BucketCORS) cloudstorage.BucketCORS {
			return cloudstorage.BucketCORS{Rules: corsTestSeedRules()}
		}

		response := client.PostJSON(corsTestPath("12", "apply"), map[string]string{"confirmation": preview["confirmation"].(string)})

		if response.Status != http.StatusBadGateway {
			t.Fatalf("status = %d body = %s", response.Status, response.Body)
		}
		body := decodeCORSBody(t, response.Body)
		if body["code"] != "cors_readback_mismatch" || body["applied"] != true {
			t.Fatalf("body = %v", body)
		}
		if body["verified"] != false {
			t.Fatalf("verified = %v, want an explicit false", body["verified"])
		}
	})

	t.Run("readback failure", func(t *testing.T) {
		bucket := newCORSTestBucket()
		bucket.getFail = 2
		service, _ := newCORSTestService(bucket)
		client := newCORSHandlerStack(t, service, corsTestUser(t))
		preview := corsTestPreview(t, client)

		response := client.PostJSON(corsTestPath("12", "apply"), map[string]string{"confirmation": preview["confirmation"].(string)})

		if response.Status != http.StatusBadGateway {
			t.Fatalf("status = %d body = %s", response.Status, response.Body)
		}
		body := decodeCORSBody(t, response.Body)
		if body["code"] != "cors_readback_failed" || body["applied"] != true {
			t.Fatalf("body = %v", body)
		}
		if body["verified"] != false {
			t.Fatalf("verified = %v, want an explicit false", body["verified"])
		}
	})
}

func TestCORSApplyHandlerMapsProviderRejectionsWithManualGuidance(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"denied", &cloudstorage.S3CORSError{Operation: "put", Status: 403, Code: "AccessDenied", Kind: cloudstorage.ErrCORSDenied}, http.StatusForbidden, "cors_denied"},
		{"unsupported", &cloudstorage.S3CORSError{Operation: "put", Status: 501, Code: "NotImplemented", Kind: cloudstorage.ErrCORSUnsupported}, http.StatusBadGateway, "cors_unsupported"},
		{"lossy", &cloudstorage.S3CORSError{Operation: "put", Status: 400, Kind: cloudstorage.ErrCORSProvider}, http.StatusBadGateway, "provider_failure"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bucket := newCORSTestBucket()
			service, _ := newCORSTestService(bucket)
			client := newCORSHandlerStack(t, service, corsTestUser(t))
			preview := corsTestPreview(t, client)
			bucket.putErr = tt.err

			response := client.PostJSON(corsTestPath("12", "apply"), map[string]string{"confirmation": preview["confirmation"].(string)})

			if response.Status != tt.status {
				t.Fatalf("status = %d body = %s", response.Status, response.Body)
			}
			body := decodeCORSBody(t, response.Body)
			if body["code"] != tt.code {
				t.Fatalf("body = %v", body)
			}
			if tt.code != "provider_failure" {
				if body["manual_instructions"] == nil || body["manual_instructions"] == "" {
					t.Fatalf("provider rejection has no manual guidance: %v", body)
				}
			}
		})
	}
}

func TestCORSApplyHandlerRejectsGuests(t *testing.T) {
	bucket := newCORSTestBucket()
	service, _ := newCORSTestService(bucket)
	guest := newCORSHandlerStack(t, service, func() *models.User { return nil })

	response := guest.PostJSON(corsTestPath("12", "apply"), map[string]string{"confirmation": "anything"})
	if response.Status != http.StatusUnauthorized {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if bucket.getCalls != 0 || bucket.putCalls != 0 {
		t.Fatal("a guest reached the provider")
	}
}

func TestCORSHandlersAreCSRFProtected(t *testing.T) {
	bucket := newCORSTestBucket()
	service, _ := newCORSTestService(bucket)
	client := newCORSHandlerStack(t, service, corsTestUser(t))

	crossSite := client.WithHeader("Sec-Fetch-Site", "")
	if response := crossSite.Post(corsTestPath("12", "preview"), nil); response.Status != 419 {
		t.Fatalf("cross-site preview status = %d body = %s", response.Status, response.Body)
	}
	if bucket.getCalls != 0 {
		t.Fatal("a cross-site request reached the provider")
	}

	token := client.Get("/token").AssertOK().Body
	allowed := client.WithHeader("Sec-Fetch-Site", "").WithHeader("X-CSRF-TOKEN", token)
	if response := allowed.Post(corsTestPath("12", "preview"), nil); response.Status != http.StatusOK {
		t.Fatalf("token preview status = %d body = %s", response.Status, response.Body)
	}
}

func corsTestFullRules(count int) []cloudstorage.BucketCORSRule {
	rules := make([]cloudstorage.BucketCORSRule, 0, count)
	for index := 0; index < count; index++ {
		rules = append(rules, cloudstorage.BucketCORSRule{
			ID:             fmt.Sprintf("rule-%d", index),
			AllowedOrigins: []string{fmt.Sprintf("https://origin-%d.example", index)},
			AllowedMethods: []string{"GET"},
		})
	}

	return rules
}

func TestCORSPreviewHandlerReportsRuleLimitWithGuidance(t *testing.T) {
	bucket := newCORSTestBucket()
	bucket.rules = cloudstorage.BucketCORS{Rules: corsTestFullRules(cloudstorage.MaxCORSRules)}
	service, _ := newCORSTestService(bucket)
	client := newCORSHandlerStack(t, service, corsTestUser(t))

	body := corsTestPreview(t, client)

	if body["status"] != "manual" || body["reason"] != "rule_limit" {
		t.Fatalf("body = %v", body)
	}
	if body["confirmation"] != nil || body["proposal"] != nil {
		t.Fatalf("the rule limit produced a confirmation or proposal: %v", body)
	}
	if body["manual_instructions"] == nil || body["manual_instructions"] == "" {
		t.Fatal("the rule limit produced no guidance")
	}
	rules, ok := body["current_rules"].([]any)
	if !ok || len(rules) != cloudstorage.MaxCORSRules {
		t.Fatalf("current rules = %v", body["current_rules"])
	}
	if bucket.putCalls != 0 {
		t.Fatal("preview wrote at the rule limit")
	}
}

func TestCORSPreviewHandlerEmitsAnEmptyCurrentRuleArray(t *testing.T) {
	bucket := newCORSTestBucket()
	bucket.rules = cloudstorage.BucketCORS{}
	service, _ := newCORSTestService(bucket)
	client := newCORSHandlerStack(t, service, corsTestUser(t))

	body := corsTestPreview(t, client)

	rules, ok := body["current_rules"].([]any)
	if !ok {
		t.Fatalf("current_rules = %#v, want an explicit array", body["current_rules"])
	}
	if len(rules) != 0 {
		t.Fatalf("current rules = %v", rules)
	}
}

func TestCORSPreviewHandlerOmitsCurrentRulesWhenUnreadable(t *testing.T) {
	bucket := newCORSTestBucket()
	bucket.getErr = &cloudstorage.S3CORSError{Operation: "get", Status: 403, Code: "AccessDenied", Kind: cloudstorage.ErrCORSDenied}
	service, _ := newCORSTestService(bucket)
	client := newCORSHandlerStack(t, service, corsTestUser(t))

	body := corsTestPreview(t, client)

	if body["status"] != "manual" {
		t.Fatalf("body = %v", body)
	}
	if _, present := body["current_rules"]; present {
		t.Fatalf("unreadable rules were reported as known: %v", body)
	}
}

func TestCORSApplyHandlerRejectsAForeignConfirmation(t *testing.T) {
	bucket := newCORSTestBucket()
	service, store := newCORSTestService(bucket)
	client := newCORSHandlerStack(t, service, corsTestUser(t))
	preview := corsTestPreview(t, client)

	response := client.PostJSON(corsTestPath("13", "apply"), map[string]string{"confirmation": preview["confirmation"].(string)})

	if response.Status != http.StatusUnprocessableEntity || decodeCORSBody(t, response.Body)["code"] != "confirmation_invalid" {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if store.lockCalls != 0 || bucket.putCalls != 0 {
		t.Fatal("a foreign confirmation reached the lock or the provider")
	}
}

func TestCORSApplyHandlerMapsRuleLimitWithoutWriteEvidence(t *testing.T) {
	service := &corsTestService{applyErr: uploadcors.ErrRuleLimit}
	client := newCORSHandlerStack(t, service, corsTestUser(t))

	response := client.PostJSON(corsTestPath("12", "apply"), map[string]string{"confirmation": "token"})

	if response.Status != http.StatusConflict {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	body := decodeCORSBody(t, response.Body)
	if body["code"] != "cors_rule_limit" {
		t.Fatalf("body = %v", body)
	}
	if _, present := body["attempted"]; present {
		t.Fatalf("the rule limit reported a write attempt: %v", body)
	}
	if body["manual_instructions"] == nil || body["manual_instructions"] == "" {
		t.Fatalf("the rule limit produced no guidance: %v", body)
	}
}

func TestCORSApplyHandlerPreservesPartialWriteEvidence(t *testing.T) {
	service := &corsTestService{
		applyErr: errors.New("transaction commit failed"),
		applyResult: uploadcors.ApplyResult{
			Origin:      corsTestOrigin,
			Destination: "https://storage.example/documents",
			Attempted:   true,
			Applied:     true,
			Verified:    true,
		},
	}
	client := newCORSHandlerStack(t, service, corsTestUser(t))

	response := client.PostJSON(corsTestPath("12", "apply"), map[string]string{"confirmation": "token"})

	if response.Status != http.StatusInternalServerError {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	body := decodeCORSBody(t, response.Body)
	if body["code"] != "cors_apply_unconfirmed" {
		t.Fatalf("body = %v", body)
	}
	for _, field := range []string{"attempted", "applied", "verified"} {
		if body[field] != true {
			t.Fatalf("%s = %v, want the provider write evidence", field, body[field])
		}
	}
}
