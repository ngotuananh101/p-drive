package uploadcors

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"app/services/cloudstorage"
)

var serviceNow = time.Date(2026, 12, 10, 8, 30, 0, 0, time.UTC)

type fakeBucket struct {
	identity string

	rules   cloudstorage.BucketCORS
	getErr  error
	putErr  error
	getFail int

	getCalls  int
	putCalls  int
	putBodies []cloudstorage.BucketCORS

	transformAfterPut func(cloudstorage.BucketCORS) cloudstorage.BucketCORS
}

func newFakeBucket(rules ...cloudstorage.BucketCORSRule) *fakeBucket {
	return &fakeBucket{
		identity: "https://storage.example/documents",
		rules:    cloudstorage.BucketCORS{Rules: rules},
	}
}

func (b *fakeBucket) Identity() string { return b.identity }

func (b *fakeBucket) GetBucketCORS(context.Context) (cloudstorage.BucketCORS, error) {
	b.getCalls++
	if b.getErr != nil {
		return cloudstorage.BucketCORS{}, b.getErr
	}
	if b.getFail > 0 && b.getCalls > b.getFail {
		return cloudstorage.BucketCORS{}, errors.New("readback transport failure")
	}

	return cloneConfiguration(b.rules), nil
}

func (b *fakeBucket) PutBucketCORS(_ context.Context, configuration cloudstorage.BucketCORS) error {
	b.putCalls++
	b.putBodies = append(b.putBodies, cloneConfiguration(configuration))
	if b.putErr != nil {
		return b.putErr
	}
	b.rules = cloneConfiguration(configuration)
	if b.transformAfterPut != nil {
		b.rules = cloneConfiguration(b.transformAfterPut(cloneConfiguration(configuration)))
	}

	return nil
}

type fakeStore struct {
	connection Connection
	resolveErr error
	lockErr    error
	commitErr  error

	resolveCalls int
	lockCalls    int
	locked       bool
}

func newFakeStore(bucket *fakeBucket) *fakeStore {
	return &fakeStore{connection: Connection{Provider: "s3", Status: "active", Client: bucket}}
}

func (s *fakeStore) ResolveOwned(context.Context, int64, int64) (Connection, error) {
	s.resolveCalls++
	if s.resolveErr != nil {
		return Connection{}, s.resolveErr
	}

	return s.connection, nil
}

func (s *fakeStore) WithConnectionLock(_ context.Context, _, _ int64, fn func(context.Context, Connection) error) error {
	s.lockCalls++
	if s.lockErr != nil {
		return s.lockErr
	}
	s.locked = true
	defer func() { s.locked = false }()
	if err := fn(context.Background(), s.connection); err != nil {
		return err
	}

	return s.commitErr
}

func newTestService(store Store) *Service {
	service := New(store, "https://pdrive.example", confirmationKey)
	service.now = func() time.Time { return serviceNow }

	return service
}

func cloneConfiguration(configuration cloudstorage.BucketCORS) cloudstorage.BucketCORS {
	clone := cloudstorage.BucketCORS{}
	for _, rule := range configuration.Rules {
		copied := rule
		copied.AllowedOrigins = append([]string(nil), rule.AllowedOrigins...)
		copied.AllowedMethods = append([]string(nil), rule.AllowedMethods...)
		copied.AllowedHeaders = append([]string(nil), rule.AllowedHeaders...)
		copied.ExposeHeaders = append([]string(nil), rule.ExposeHeaders...)
		if rule.MaxAgeSeconds != nil {
			age := *rule.MaxAgeSeconds
			copied.MaxAgeSeconds = &age
		}
		clone.Rules = append(clone.Rules, copied)
	}

	return clone
}

func existingRules() []cloudstorage.BucketCORSRule {
	maxAge := 3000

	return []cloudstorage.BucketCORSRule{
		{
			ID:             "existing",
			AllowedOrigins: []string{"https://existing.example"},
			AllowedMethods: []string{"GET", "HEAD"},
			AllowedHeaders: []string{"Authorization"},
			ExposeHeaders:  []string{"ETag"},
			MaxAgeSeconds:  &maxAge,
		},
	}
}

func previewForTest(t *testing.T, service *Service) Preview {
	t.Helper()

	preview, err := service.Preview(context.Background(), 7, 12)
	if err != nil {
		t.Fatal(err)
	}

	return preview
}

func TestPreviewReadsCurrentRulesAndIssuesAShortLivedConfirmation(t *testing.T) {
	bucket := newFakeBucket(existingRules()...)
	store := newFakeStore(bucket)
	service := newTestService(store)

	preview := previewForTest(t, service)

	if preview.Status != StatusReady {
		t.Fatalf("status = %q", preview.Status)
	}
	if preview.Origin != proposalOrigin || preview.Destination != bucket.identity {
		t.Fatalf("binding = %q %q", preview.Origin, preview.Destination)
	}
	if !reflect.DeepEqual(preview.CurrentRules, existingRules()) {
		t.Fatalf("current rules = %+v", preview.CurrentRules)
	}
	if preview.ProposalRule == nil || !reflect.DeepEqual(*preview.ProposalRule, RequiredRule(proposalOrigin)) {
		t.Fatalf("proposal rule = %+v", preview.ProposalRule)
	}
	if preview.Confirmation == "" {
		t.Fatal("no confirmation")
	}
	if !preview.ExpiresAt.Equal(serviceNow.Add(ConfirmationTTL)) {
		t.Fatalf("expiry = %v", preview.ExpiresAt)
	}
	if bucket.putCalls != 0 {
		t.Fatalf("preview wrote to the provider %d times", bucket.putCalls)
	}
	if store.resolveCalls != 1 || store.lockCalls != 0 {
		t.Fatalf("lock use = resolve %d / lock %d", store.resolveCalls, store.lockCalls)
	}
	claims, err := verifyConfirmation(confirmationKey, preview.Confirmation, serviceNow)
	if err != nil {
		t.Fatal(err)
	}
	if claims.UserID != 7 || claims.ConnectionID != 12 || claims.Origin != proposalOrigin ||
		claims.Destination != bucket.identity || claims.RulesDigest == "" {
		t.Fatalf("claims = %+v", claims)
	}
}

func TestPreviewDoesNotIssueAConfirmationWhenAlreadyCovered(t *testing.T) {
	covered := append(existingRules(), cloudstorage.BucketCORSRule{
		AllowedOrigins: []string{proposalOrigin},
		AllowedMethods: []string{"GET", "PUT"},
		AllowedHeaders: []string{"Content-Type"},
	})
	bucket := newFakeBucket(covered...)
	service := newTestService(newFakeStore(bucket))

	preview := previewForTest(t, service)

	if preview.Status != StatusAlreadyConfigured {
		t.Fatalf("status = %q", preview.Status)
	}
	if preview.Confirmation != "" || !preview.ExpiresAt.IsZero() || preview.ProposalRule != nil {
		t.Fatalf("preview = %+v", preview)
	}
	if bucket.putCalls != 0 || bucket.getCalls != 1 {
		t.Fatalf("provider calls = get %d / put %d", bucket.getCalls, bucket.putCalls)
	}
}

func TestPreviewRefusesToRelyOnAWildcardOrigin(t *testing.T) {
	bucket := newFakeBucket(cloudstorage.BucketCORSRule{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "PUT"},
		AllowedHeaders: []string{"*"},
	})
	service := newTestService(newFakeStore(bucket))

	preview := previewForTest(t, service)

	if preview.Status != StatusManual || preview.Reason != ReasonWildcardOrigin {
		t.Fatalf("preview = %+v", preview)
	}
	if preview.Confirmation != "" {
		t.Fatal("a wildcard origin produced a confirmation")
	}
	if preview.ManualInstructions == "" {
		t.Fatal("no manual guidance")
	}
	if bucket.putCalls != 0 {
		t.Fatalf("provider wrote %d times", bucket.putCalls)
	}
}

func TestPreviewWarnsAboutWildcardsEvenWhenTheExactRuleIsCovered(t *testing.T) {
	bucket := newFakeBucket(
		cloudstorage.BucketCORSRule{
			AllowedOrigins: []string{proposalOrigin},
			AllowedMethods: []string{"PUT"},
			AllowedHeaders: []string{"content-type"},
		},
		cloudstorage.BucketCORSRule{
			AllowedOrigins: []string{"*"},
			AllowedMethods: []string{"GET"},
		},
	)
	service := newTestService(newFakeStore(bucket))

	preview := previewForTest(t, service)

	if preview.Status != StatusAlreadyConfigured {
		t.Fatalf("status = %q", preview.Status)
	}
	if len(preview.Warnings) == 0 {
		t.Fatal("wildcard origin produced no warning")
	}
}

func TestPreviewFallsBackToManualInstructionsWhenTheProviderCannotBeReadOrApplied(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		reason string
	}{
		{"denied", &cloudstorage.S3CORSError{Operation: "get", Status: 403, Code: "AccessDenied", Kind: cloudstorage.ErrCORSDenied}, ReasonProviderDenied},
		{"unsupported", &cloudstorage.S3CORSError{Operation: "get", Status: 501, Code: "NotImplemented", Kind: cloudstorage.ErrCORSUnsupported}, ReasonProviderUnsupported},
		{"lossy", fmt.Errorf("%w: unknown element", cloudstorage.ErrCORSLossy), ReasonNotRoundTrippable},
		{"invalid", fmt.Errorf("%w: no rules", cloudstorage.ErrCORSInvalid), ReasonNotRoundTrippable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bucket := newFakeBucket()
			bucket.getErr = tt.err
			service := newTestService(newFakeStore(bucket))

			preview := previewForTest(t, service)

			if preview.Status != StatusManual || preview.Reason != tt.reason {
				t.Fatalf("preview = %+v", preview)
			}
			if preview.Confirmation != "" {
				t.Fatal("manual fallback produced a confirmation")
			}
			if preview.ManualInstructions == "" {
				t.Fatal("manual fallback produced no instructions")
			}
			if bucket.putCalls != 0 {
				t.Fatalf("provider wrote %d times", bucket.putCalls)
			}
		})
	}
}

func TestPreviewPropagatesProviderAndConnectionFailures(t *testing.T) {
	t.Run("provider failure", func(t *testing.T) {
		bucket := newFakeBucket()
		bucket.getErr = &cloudstorage.S3CORSError{Operation: "get", Status: 500, Kind: cloudstorage.ErrCORSProvider}
		service := newTestService(newFakeStore(bucket))
		if _, err := service.Preview(context.Background(), 7, 12); err == nil {
			t.Fatal("provider failure was treated as a preview")
		}
	})

	for _, tt := range []struct {
		name string
		err  error
	}{
		{"not found", ErrConnectionNotFound},
		{"inactive", ErrConnectionInactive},
		{"unsupported provider", ErrUnsupportedProvider},
		{"unavailable", ErrConnectionUnavailable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bucket := newFakeBucket()
			store := newFakeStore(bucket)
			store.resolveErr = tt.err
			service := newTestService(store)
			if _, err := service.Preview(context.Background(), 7, 12); !errors.Is(err, tt.err) {
				t.Fatalf("error = %v", err)
			}
			if bucket.getCalls != 0 {
				t.Fatal("provider was called after the connection failed")
			}
		})
	}
}

func TestPreviewRejectsAnUntrustedOriginBeforeAnyProviderCall(t *testing.T) {
	bucket := newFakeBucket()
	store := newFakeStore(bucket)
	service := New(store, "http://localhost:8000", confirmationKey)
	if _, err := service.Preview(context.Background(), 7, 12); !errors.Is(err, ErrOriginUntrusted) {
		t.Fatalf("error = %v", err)
	}
	if store.resolveCalls != 0 || bucket.getCalls != 0 {
		t.Fatal("an untrusted origin still reached the provider")
	}
}

func TestPreviewRequiresAConfirmationKeyBeforeAnyProviderCall(t *testing.T) {
	bucket := newFakeBucket()
	store := newFakeStore(bucket)
	service := New(store, "https://pdrive.example", nil)
	if _, err := service.Preview(context.Background(), 7, 12); !errors.Is(err, ErrConfirmationUnavailable) {
		t.Fatalf("error = %v", err)
	}
	if store.resolveCalls != 0 || bucket.getCalls != 0 {
		t.Fatal("a missing key still reached the provider")
	}
}

func TestApplyAppendsOneExactOriginRuleAndVerifiesReadback(t *testing.T) {
	bucket := newFakeBucket(existingRules()...)
	store := newFakeStore(bucket)
	service := newTestService(store)
	preview := previewForTest(t, service)

	result, err := service.Apply(context.Background(), 7, 12, preview.Confirmation)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Applied || !result.Verified || !result.Attempted || result.AlreadyConfigured {
		t.Fatalf("result = %+v", result)
	}
	if store.lockCalls != 1 {
		t.Fatalf("lock calls = %d", store.lockCalls)
	}
	if bucket.putCalls != 1 {
		t.Fatalf("put calls = %d", bucket.putCalls)
	}
	if bucket.getCalls != 3 {
		t.Fatalf("get calls = %d, want the preview, the locked re-read, and the readback", bucket.getCalls)
	}
	want := append(cloneConfiguration(cloudstorage.BucketCORS{Rules: existingRules()}).Rules, RequiredRule(proposalOrigin))
	if !reflect.DeepEqual(bucket.rules.Rules, want) {
		t.Fatalf("written rules = %+v, want %+v", bucket.rules.Rules, want)
	}
	if !reflect.DeepEqual(result.Rules, want) {
		t.Fatalf("result rules = %+v", result.Rules)
	}
	for _, rule := range bucket.rules.Rules {
		for _, origin := range rule.AllowedOrigins {
			if origin == "*" {
				t.Fatal("apply wrote a wildcard origin")
			}
		}
	}
	if store.locked {
		t.Fatal("the connection lock was not released")
	}
}

func TestApplyRejectsStaleRulesWithoutWriting(t *testing.T) {
	bucket := newFakeBucket(existingRules()...)
	service := newTestService(newFakeStore(bucket))
	preview := previewForTest(t, service)
	bucket.rules = cloneConfiguration(cloudstorage.BucketCORS{Rules: append(existingRules(), RequiredRule("https://external.example"))})

	_, err := service.Apply(context.Background(), 7, 12, preview.Confirmation)
	if !errors.Is(err, ErrStale) {
		t.Fatalf("error = %v", err)
	}
	if bucket.putCalls != 0 {
		t.Fatalf("stale confirmation wrote %d times", bucket.putCalls)
	}
}

func TestApplyRejectsBindingChangesWithoutWriting(t *testing.T) {
	t.Run("foreign owner", func(t *testing.T) {
		bucket := newFakeBucket(existingRules()...)
		service := newTestService(newFakeStore(bucket))
		preview := previewForTest(t, service)
		if _, err := service.Apply(context.Background(), 8, 12, preview.Confirmation); !errors.Is(err, ErrConfirmationInvalid) {
			t.Fatalf("error = %v", err)
		}
		if bucket.getCalls != 1 || bucket.putCalls != 0 {
			t.Fatalf("provider calls = get %d / put %d", bucket.getCalls, bucket.putCalls)
		}
	})

	t.Run("foreign connection", func(t *testing.T) {
		bucket := newFakeBucket(existingRules()...)
		store := newFakeStore(bucket)
		service := newTestService(store)
		preview := previewForTest(t, service)
		if _, err := service.Apply(context.Background(), 7, 99, preview.Confirmation); !errors.Is(err, ErrConfirmationInvalid) {
			t.Fatalf("error = %v", err)
		}
		if store.lockCalls != 0 || bucket.putCalls != 0 {
			t.Fatal("a mismatched connection reached the lock or the provider")
		}
	})

	t.Run("origin", func(t *testing.T) {
		bucket := newFakeBucket(existingRules()...)
		service := newTestService(newFakeStore(bucket))
		preview := previewForTest(t, service)
		service.appURL = "https://other.example"
		if _, err := service.Apply(context.Background(), 7, 12, preview.Confirmation); !errors.Is(err, ErrStale) {
			t.Fatalf("error = %v", err)
		}
		if bucket.putCalls != 0 {
			t.Fatal("a changed origin still wrote")
		}
	})

	t.Run("destination", func(t *testing.T) {
		bucket := newFakeBucket(existingRules()...)
		store := newFakeStore(bucket)
		service := newTestService(store)
		preview := previewForTest(t, service)
		store.connection.Client = &fakeBucket{identity: "https://storage.example/other", rules: bucket.rules}
		if _, err := service.Apply(context.Background(), 7, 12, preview.Confirmation); !errors.Is(err, ErrStale) {
			t.Fatalf("error = %v", err)
		}
		if bucket.putCalls != 0 {
			t.Fatal("a changed destination still wrote")
		}
	})
}

func TestApplyRejectsInvalidOrExpiredConfirmationsBeforeAnyProviderCall(t *testing.T) {
	bucket := newFakeBucket(existingRules()...)
	store := newFakeStore(bucket)
	service := newTestService(store)
	preview := previewForTest(t, service)

	if _, err := service.Apply(context.Background(), 7, 12, "garbage"); !errors.Is(err, ErrConfirmationInvalid) {
		t.Fatalf("invalid error = %v", err)
	}
	service.now = func() time.Time { return serviceNow.Add(ConfirmationTTL) }
	if _, err := service.Apply(context.Background(), 7, 12, preview.Confirmation); !errors.Is(err, ErrConfirmationExpired) {
		t.Fatalf("expired error = %v", err)
	}
	if store.lockCalls != 0 || bucket.getCalls != 1 || bucket.putCalls != 0 {
		t.Fatalf("calls = lock %d / get %d / put %d", store.lockCalls, bucket.getCalls, bucket.putCalls)
	}
}

func TestApplyReplayAfterSuccessIsStaleAndNeverWritesAgain(t *testing.T) {
	bucket := newFakeBucket(existingRules()...)
	store := newFakeStore(bucket)
	service := newTestService(store)
	preview := previewForTest(t, service)
	if _, err := service.Apply(context.Background(), 7, 12, preview.Confirmation); err != nil {
		t.Fatal(err)
	}

	_, err := service.Apply(context.Background(), 7, 12, preview.Confirmation)
	if !errors.Is(err, ErrStale) {
		t.Fatalf("replay error = %v", err)
	}
	if bucket.putCalls != 1 {
		t.Fatalf("replay wrote again: %d writes", bucket.putCalls)
	}
}

func TestApplyRefusesToWriteWhenTheRulesAlreadyCoverTheOrigin(t *testing.T) {
	bucket := newFakeBucket(existingRules()...)
	service := newTestService(newFakeStore(bucket))
	digest, err := DigestRules(bucket.rules.Rules)
	if err != nil {
		t.Fatal(err)
	}
	token, err := signConfirmation(confirmationKey, confirmation{
		UserID:       7,
		ConnectionID: 12,
		Origin:       proposalOrigin,
		Destination:  bucket.identity,
		RulesDigest:  digest,
		IssuedAt:     serviceNow,
		ExpiresAt:    serviceNow.Add(ConfirmationTTL),
	})
	if err != nil {
		t.Fatal(err)
	}
	covered := append(cloneConfiguration(cloudstorage.BucketCORS{Rules: existingRules()}).Rules, RequiredRule(proposalOrigin))
	bucket.rules = cloudstorage.BucketCORS{Rules: covered}
	digest, err = DigestRules(bucket.rules.Rules)
	if err != nil {
		t.Fatal(err)
	}
	token, err = signConfirmation(confirmationKey, confirmation{
		UserID:       7,
		ConnectionID: 12,
		Origin:       proposalOrigin,
		Destination:  bucket.identity,
		RulesDigest:  digest,
		IssuedAt:     serviceNow,
		ExpiresAt:    serviceNow.Add(ConfirmationTTL),
	})
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.Apply(context.Background(), 7, 12, token)
	if err != nil {
		t.Fatal(err)
	}
	if result.Applied || !result.AlreadyConfigured {
		t.Fatalf("result = %+v", result)
	}
	if bucket.putCalls != 0 {
		t.Fatalf("covered rules were written %d times", bucket.putCalls)
	}
}

func TestApplyReportsReadbackMismatchAndFailureHonestly(t *testing.T) {
	t.Run("mismatch", func(t *testing.T) {
		bucket := newFakeBucket(existingRules()...)
		bucket.transformAfterPut = func(cloudstorage.BucketCORS) cloudstorage.BucketCORS {
			return cloudstorage.BucketCORS{Rules: existingRules()}
		}
		service := newTestService(newFakeStore(bucket))
		preview := previewForTest(t, service)

		result, err := service.Apply(context.Background(), 7, 12, preview.Confirmation)
		if !errors.Is(err, ErrReadbackMismatch) {
			t.Fatalf("error = %v", err)
		}
		if !result.Attempted || !result.Applied || result.Verified {
			t.Fatalf("result = %+v", result)
		}
		if bucket.putCalls != 1 {
			t.Fatalf("put calls = %d", bucket.putCalls)
		}
	})

	t.Run("readback failure", func(t *testing.T) {
		bucket := newFakeBucket(existingRules()...)
		bucket.getFail = 2
		service := newTestService(newFakeStore(bucket))
		preview := previewForTest(t, service)

		result, err := service.Apply(context.Background(), 7, 12, preview.Confirmation)
		if !errors.Is(err, ErrReadbackFailed) {
			t.Fatalf("error = %v", err)
		}
		if !result.Attempted || !result.Applied || result.Verified {
			t.Fatalf("result = %+v", result)
		}
		if bucket.putCalls != 1 {
			t.Fatalf("put calls = %d", bucket.putCalls)
		}
	})
}

func TestApplyPropagatesProviderRejectionsAndStops(t *testing.T) {
	tests := []struct {
		name string
		err  error
		kind error
	}{
		{"denied", &cloudstorage.S3CORSError{Operation: "put", Status: 403, Kind: cloudstorage.ErrCORSDenied}, cloudstorage.ErrCORSDenied},
		{"unsupported", &cloudstorage.S3CORSError{Operation: "put", Status: 501, Kind: cloudstorage.ErrCORSUnsupported}, cloudstorage.ErrCORSUnsupported},
		{"unreadable", fmt.Errorf("%w: unknown element", cloudstorage.ErrCORSLossy), cloudstorage.ErrCORSLossy},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bucket := newFakeBucket(existingRules()...)
			service := newTestService(newFakeStore(bucket))
			preview := previewForTest(t, service)
			bucket.putErr = tt.err

			result, err := service.Apply(context.Background(), 7, 12, preview.Confirmation)
			if !errors.Is(err, tt.kind) {
				t.Fatalf("error = %v, want %v", err, tt.kind)
			}
			if result.Verified || result.Applied && !result.Attempted {
				t.Fatalf("result = %+v", result)
			}
			if bucket.putCalls != 1 {
				t.Fatalf("put calls = %d", bucket.putCalls)
			}
		})
	}
}

func TestApplyFailsClosedWithoutAConfirmationKeyOrTrustedOrigin(t *testing.T) {
	bucket := newFakeBucket(existingRules()...)
	store := newFakeStore(bucket)
	preview := previewForTest(t, newTestService(store))

	noKey := New(store, "https://pdrive.example", nil)
	noKey.now = func() time.Time { return serviceNow }
	if _, err := noKey.Apply(context.Background(), 7, 12, preview.Confirmation); !errors.Is(err, ErrConfirmationUnavailable) {
		t.Fatalf("missing key error = %v", err)
	}

	badOrigin := New(store, "http://localhost:8000", confirmationKey)
	badOrigin.now = func() time.Time { return serviceNow }
	if _, err := badOrigin.Apply(context.Background(), 7, 12, preview.Confirmation); !errors.Is(err, ErrOriginUntrusted) {
		t.Fatalf("bad origin error = %v", err)
	}
	if bucket.putCalls != 0 {
		t.Fatal("apply wrote without a usable key or origin")
	}
}

func fullRuleSet(count int) []cloudstorage.BucketCORSRule {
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

func TestPreviewReportsRuleLimitAtTheProviderMaximum(t *testing.T) {
	bucket := newFakeBucket(fullRuleSet(cloudstorage.MaxCORSRules)...)
	service := newTestService(newFakeStore(bucket))

	preview := previewForTest(t, service)

	if preview.Status != StatusManual || preview.Reason != ReasonRuleLimit {
		t.Fatalf("preview = %+v", preview)
	}
	if preview.Confirmation != "" || preview.ProposalRule != nil {
		t.Fatal("the rule limit produced a confirmation or a proposal")
	}
	if len(preview.CurrentRules) != cloudstorage.MaxCORSRules {
		t.Fatalf("current rules = %d", len(preview.CurrentRules))
	}
	if !strings.Contains(preview.ManualInstructions, "consolidate") {
		t.Fatalf("instructions do not explain consolidation: %s", preview.ManualInstructions)
	}
	if bucket.putCalls != 0 {
		t.Fatalf("provider wrote %d times", bucket.putCalls)
	}
}

func TestPreviewStillProposesOneBelowTheProviderMaximum(t *testing.T) {
	bucket := newFakeBucket(fullRuleSet(cloudstorage.MaxCORSRules - 1)...)
	service := newTestService(newFakeStore(bucket))

	preview := previewForTest(t, service)

	if preview.Status != StatusReady || preview.Confirmation == "" {
		t.Fatalf("preview = %+v", preview)
	}
}

func TestApplyRefusesToAppendAtTheProviderMaximumWithoutAttempting(t *testing.T) {
	bucket := newFakeBucket(fullRuleSet(cloudstorage.MaxCORSRules)...)
	store := newFakeStore(bucket)
	service := newTestService(store)
	digest, err := DigestRules(bucket.rules.Rules)
	if err != nil {
		t.Fatal(err)
	}
	token, err := signConfirmation(confirmationKey, confirmation{
		UserID:       7,
		ConnectionID: 12,
		Origin:       proposalOrigin,
		Destination:  bucket.identity,
		RulesDigest:  digest,
		IssuedAt:     serviceNow,
		ExpiresAt:    serviceNow.Add(ConfirmationTTL),
	})
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.Apply(context.Background(), 7, 12, token)

	if !errors.Is(err, ErrRuleLimit) {
		t.Fatalf("error = %v, want ErrRuleLimit", err)
	}
	if result.Attempted || result.Applied || result.Verified {
		t.Fatalf("result = %+v, want no write evidence", result)
	}
	if bucket.putCalls != 0 {
		t.Fatalf("provider wrote %d times", bucket.putCalls)
	}
}

func TestPreviewEmitsAnEmptyCurrentRuleSetWhenTheBucketHasNone(t *testing.T) {
	bucket := newFakeBucket()
	service := newTestService(newFakeStore(bucket))

	preview := previewForTest(t, service)

	if preview.Status != StatusReady {
		t.Fatalf("preview = %+v", preview)
	}
	if preview.CurrentRules == nil || len(preview.CurrentRules) != 0 {
		t.Fatalf("current rules = %#v, want an explicit empty set", preview.CurrentRules)
	}
}

func TestApplyPreservesPartialWriteEvidenceWhenTheTransactionCommitFails(t *testing.T) {
	bucket := newFakeBucket(existingRules()...)
	store := newFakeStore(bucket)
	service := newTestService(store)
	preview := previewForTest(t, service)
	store.commitErr = errors.New("commit failed")

	result, err := service.Apply(context.Background(), 7, 12, preview.Confirmation)

	if err == nil || !strings.Contains(err.Error(), "commit failed") {
		t.Fatalf("error = %v", err)
	}
	if !result.Attempted || !result.Applied || !result.Verified {
		t.Fatalf("result = %+v, want the provider write evidence preserved", result)
	}
	if bucket.putCalls != 1 {
		t.Fatalf("put calls = %d", bucket.putCalls)
	}
}
