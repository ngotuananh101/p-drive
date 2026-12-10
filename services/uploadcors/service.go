package uploadcors

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"app/services/cloudstorage"
)

const (
	StatusReady             = "ready"
	StatusAlreadyConfigured = "already_configured"
	StatusManual            = "manual"

	ReasonProviderDenied      = "provider_denied"
	ReasonProviderUnsupported = "provider_unsupported"
	ReasonNotRoundTrippable   = "not_round_trippable"
	ReasonWildcardOrigin      = "wildcard_origin"
	ReasonRuleLimit           = "rule_limit"
)

// Preview is the read-only result of the CORS action. No provider write happens
// while producing it.
type Preview struct {
	Status             string
	Reason             string
	Origin             string
	Destination        string
	CurrentRules       []cloudstorage.BucketCORSRule
	ProposalRule       *cloudstorage.BucketCORSRule
	Confirmation       string
	ExpiresAt          time.Time
	ManualInstructions string
	Warnings           []string
}

// ApplyResult reports exactly what happened, including a write whose readback
// could not be verified.
type ApplyResult struct {
	Origin            string
	Destination       string
	Attempted         bool
	Applied           bool
	Verified          bool
	AlreadyConfigured bool
	Rules             []cloudstorage.BucketCORSRule
}

// Service previews and applies the additive bucket CORS rule. The confirmation
// key is the application key, so tokens survive a rolling restart only while the
// configured key is unchanged.
type Service struct {
	store  Store
	appURL string
	key    []byte
	now    func() time.Time
}

func New(store Store, appURL string, key []byte) *Service {
	return &Service{store: store, appURL: appURL, key: slices.Clone(key), now: time.Now}
}

func (s *Service) origin() (string, error) {
	return AppOrigin(s.appURL)
}

// Preview reads the current provider rules and returns either the single rule to
// append plus a short-lived confirmation, or manual guidance. It never writes.
func (s *Service) Preview(ctx context.Context, userID, connectionID int64) (Preview, error) {
	origin, err := s.origin()
	if err != nil {
		return Preview{}, err
	}
	if len(s.key) == 0 {
		return Preview{}, ErrConfirmationUnavailable
	}
	connection, err := s.store.ResolveOwned(ctx, userID, connectionID)
	if err != nil {
		return Preview{}, err
	}
	if connection.Client == nil {
		return Preview{}, ErrConnectionUnavailable
	}
	preview := Preview{Origin: origin, Destination: connection.Client.Identity()}
	configuration, err := connection.Client.GetBucketCORS(ctx)
	switch {
	case err == nil:
	case errors.Is(err, cloudstorage.ErrCORSDenied):
		return manualPreview(preview, ReasonProviderDenied), nil
	case errors.Is(err, cloudstorage.ErrCORSUnsupported):
		return manualPreview(preview, ReasonProviderUnsupported), nil
	case errors.Is(err, cloudstorage.ErrCORSLossy), errors.Is(err, cloudstorage.ErrCORSInvalid):
		return manualPreview(preview, ReasonNotRoundTrippable), nil
	default:
		return Preview{}, err
	}
	proposal := EvaluateRules(configuration.Rules, origin)
	preview.CurrentRules = normalizedRules(configuration.Rules)
	preview.Warnings = proposal.Warnings
	switch {
	case proposal.Covered:
		preview.Status = StatusAlreadyConfigured
		return preview, nil
	case len(configuration.Rules) >= cloudstorage.MaxCORSRules:
		preview.Status = StatusManual
		preview.Reason = ReasonRuleLimit
		preview.ManualInstructions = RuleLimitInstructions(origin)
		return preview, nil
	case proposal.WildcardOrigin:
		preview.Status = StatusManual
		preview.Reason = ReasonWildcardOrigin
		preview.ManualInstructions = ManualInstructions(origin)
		return preview, nil
	}
	digest, err := DigestRules(configuration.Rules)
	if err != nil {
		return Preview{}, err
	}
	now := s.now().UTC()
	expires := now.Add(ConfirmationTTL)
	token, err := signConfirmation(s.key, confirmation{
		UserID:       userID,
		ConnectionID: connectionID,
		Origin:       origin,
		Destination:  preview.Destination,
		RulesDigest:  digest,
		IssuedAt:     now,
		ExpiresAt:    expires,
	})
	if err != nil {
		return Preview{}, err
	}
	rule := proposal.Rule
	preview.Status = StatusReady
	preview.ProposalRule = &rule
	preview.Confirmation = token
	preview.ExpiresAt = expires

	return preview, nil
}

func manualPreview(preview Preview, reason string) Preview {
	preview.Status = StatusManual
	preview.Reason = reason
	preview.ManualInstructions = ManualInstructions(preview.Origin)

	return preview
}

// Apply accepts only a signed confirmation, reauthorizes and re-reads the
// connection under its row lock, re-reads the provider rules, rejects stale
// input, appends one rule, and verifies the readback. It never writes when the
// rule is already covered.
func (s *Service) Apply(ctx context.Context, userID, connectionID int64, token string) (ApplyResult, error) {
	origin, err := s.origin()
	if err != nil {
		return ApplyResult{}, err
	}
	if len(s.key) == 0 {
		return ApplyResult{}, ErrConfirmationUnavailable
	}
	claims, err := verifyConfirmation(s.key, token, s.now().UTC())
	if err != nil {
		return ApplyResult{}, err
	}
	if claims.UserID != userID || claims.ConnectionID != connectionID {
		return ApplyResult{}, ErrConfirmationInvalid
	}
	if claims.Origin != origin {
		return ApplyResult{}, ErrStale
	}
	var result ApplyResult
	err = s.store.WithConnectionLock(ctx, userID, connectionID, func(ctx context.Context, connection Connection) error {
		if connection.Client == nil {
			return ErrConnectionUnavailable
		}
		result.Origin = origin
		result.Destination = connection.Client.Identity()
		if result.Destination != claims.Destination {
			return ErrStale
		}
		configuration, err := connection.Client.GetBucketCORS(ctx)
		if err != nil {
			return err
		}
		digest, err := DigestRules(configuration.Rules)
		if err != nil {
			return err
		}
		if digest != claims.RulesDigest {
			return ErrStale
		}
		proposal := EvaluateRules(configuration.Rules, origin)
		if proposal.Covered {
			result.AlreadyConfigured = true
			result.Rules = configuration.Rules
			return nil
		}
		if len(configuration.Rules) >= cloudstorage.MaxCORSRules {
			return ErrRuleLimit
		}
		if proposal.WildcardOrigin {
			return ErrWildcardOrigin
		}
		proposed := cloudstorage.BucketCORS{Rules: append(cloneRules(configuration.Rules), proposal.Rule)}
		result.Attempted = true
		if err := connection.Client.PutBucketCORS(ctx, proposed); err != nil {
			return err
		}
		result.Applied = true
		readback, err := connection.Client.GetBucketCORS(ctx)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrReadbackFailed, err)
		}
		result.Rules = readback.Rules
		if !reflect.DeepEqual(readback, proposed) {
			result.Verified = false
			return ErrReadbackMismatch
		}
		result.Verified = true

		return nil
	})
	if err != nil {
		return result, err
	}

	return result, nil
}

// normalizedRules keeps an explicit empty set so a caller can tell "read, no
// rules" from "could not read".
func normalizedRules(rules []cloudstorage.BucketCORSRule) []cloudstorage.BucketCORSRule {
	cloned := cloneRules(rules)
	if cloned == nil {
		return []cloudstorage.BucketCORSRule{}
	}

	return cloned
}

func cloneRules(rules []cloudstorage.BucketCORSRule) []cloudstorage.BucketCORSRule {
	if len(rules) == 0 {
		return nil
	}
	clone := make([]cloudstorage.BucketCORSRule, 0, len(rules))
	for _, rule := range rules {
		copied := rule
		copied.AllowedOrigins = slices.Clone(rule.AllowedOrigins)
		copied.AllowedMethods = slices.Clone(rule.AllowedMethods)
		copied.AllowedHeaders = slices.Clone(rule.AllowedHeaders)
		copied.ExposeHeaders = slices.Clone(rule.ExposeHeaders)
		if rule.MaxAgeSeconds != nil {
			age := *rule.MaxAgeSeconds
			copied.MaxAgeSeconds = &age
		}
		clone = append(clone, copied)
	}

	return clone
}
