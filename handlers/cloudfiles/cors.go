package cloudfiles

import (
	"context"
	"errors"
	"net/http"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/web"

	"app/models"
	"app/services"
	"app/services/cloudstorage"
	"app/services/uploadcors"
)

type corsRuleView struct {
	ID             string   `json:"id,omitempty"`
	AllowedOrigins []string `json:"allowed_origins"`
	AllowedMethods []string `json:"allowed_methods"`
	AllowedHeaders []string `json:"allowed_headers,omitempty"`
	ExposeHeaders  []string `json:"expose_headers,omitempty"`
	MaxAgeSeconds  *int     `json:"max_age_seconds,omitempty"`
}

type corsProposalView struct {
	Action string       `json:"action"`
	Rule   corsRuleView `json:"rule"`
}

type corsPreviewView struct {
	Status             string            `json:"status"`
	Reason             string            `json:"reason,omitempty"`
	Origin             string            `json:"origin"`
	Destination        string            `json:"destination,omitempty"`
	Proposal           *corsProposalView `json:"proposal,omitempty"`
	Confirmation       string            `json:"confirmation,omitempty"`
	ExpiresAt          string            `json:"expires_at,omitempty"`
	ManualInstructions string            `json:"manual_instructions,omitempty"`
	Warnings           []string          `json:"warnings,omitempty"`
}

// corsPreviewWithRules adds the provider rule set only when it was read. JSON v2
// treats an empty array as empty for omitempty, so presence needs its own type.
type corsPreviewWithRules struct {
	corsPreviewView
	CurrentRules []corsRuleView `json:"current_rules"`
}

type corsApplyView struct {
	Status            string         `json:"status"`
	Origin            string         `json:"origin"`
	Destination       string         `json:"destination"`
	Attempted         bool           `json:"attempted"`
	Applied           bool           `json:"applied"`
	Verified          bool           `json:"verified"`
	AlreadyConfigured bool           `json:"already_configured"`
	Rules             []corsRuleView `json:"rules"`
}

// corsService is the narrow seam the handlers need; production passes the
// uploadcors service.
type corsService interface {
	Preview(context.Context, int64, int64) (uploadcors.Preview, error)
	Apply(context.Context, int64, int64, string) (uploadcors.ApplyResult, error)
}

// PreviewCORS reads the bucket CORS configuration and returns the additive rule
// plus a short-lived confirmation. It never writes to the provider.
func PreviewCORS(r *web.Request) *web.Response {
	service := services.From(r).UploadCORS
	if service == nil {
		return web.Fail(errors.New("cloud CORS service is not configured"))
	}

	return previewCORS(r, service)
}

func previewCORS(r *web.Request, service corsService) *web.Response {
	connectionID, ok := connectionPathID(r)
	if !ok {
		return web.Abort(http.StatusNotFound)
	}
	preview, err := service.Preview(r, models.CurrentUser(r).ID, connectionID)
	if err != nil {
		return corsPreviewFailure(err)
	}
	return web.JSON(corsPreviewResponse(preview))
}

// ApplyCORS applies only a confirmed preview, after reauthorizing and re-reading
// the provider rules under the connection lock.
func ApplyCORS(r *web.Request) *web.Response {
	service := services.From(r).UploadCORS
	if service == nil {
		return web.Fail(errors.New("cloud CORS service is not configured"))
	}

	return applyCORS(r, service)
}

func applyCORS(r *web.Request, service corsService) *web.Response {
	connectionID, ok := connectionPathID(r)
	if !ok {
		return web.Abort(http.StatusNotFound)
	}
	if !r.IsJSON() {
		return web.Abort(http.StatusUnsupportedMediaType)
	}
	input, err := r.JSON[struct {
		Confirmation string `json:"confirmation"`
	}]()
	if err != nil || input.Confirmation == "" {
		return web.Abort(http.StatusBadRequest)
	}
	result, err := service.Apply(r, models.CurrentUser(r).ID, connectionID, input.Confirmation)
	if err != nil {
		return corsApplyFailure(err, result, corsApplyAdvice(r, err))
	}

	return web.JSON(corsApplyResponse(result))
}

func corsPreviewResponse(preview uploadcors.Preview) any {
	response := corsPreviewView{
		Status:             preview.Status,
		Reason:             preview.Reason,
		Origin:             preview.Origin,
		Destination:        preview.Destination,
		Confirmation:       preview.Confirmation,
		ManualInstructions: preview.ManualInstructions,
		Warnings:           preview.Warnings,
	}
	if preview.ProposalRule != nil {
		response.Proposal = &corsProposalView{Action: "append", Rule: corsRuleViewOf(*preview.ProposalRule)}
	}
	if !preview.ExpiresAt.IsZero() {
		response.ExpiresAt = preview.ExpiresAt.UTC().Format(time.RFC3339)
	}
	if preview.CurrentRules != nil {
		return corsPreviewWithRules{corsPreviewView: response, CurrentRules: corsRuleViews(preview.CurrentRules)}
	}

	return response
}

func corsApplyResponse(result uploadcors.ApplyResult) corsApplyView {
	status := "applied"
	if result.AlreadyConfigured {
		status = "unchanged"
	}

	return corsApplyView{
		Status:            status,
		Origin:            result.Origin,
		Destination:       result.Destination,
		Attempted:         result.Attempted,
		Applied:           result.Applied,
		Verified:          result.Verified,
		AlreadyConfigured: result.AlreadyConfigured,
		Rules:             corsRuleViews(result.Rules),
	}
}

func corsRuleViews(rules []cloudstorage.BucketCORSRule) []corsRuleView {
	views := make([]corsRuleView, 0, len(rules))
	for _, rule := range rules {
		views = append(views, corsRuleViewOf(rule))
	}

	return views
}

func corsRuleViewOf(rule cloudstorage.BucketCORSRule) corsRuleView {
	view := corsRuleView{
		ID:             rule.ID,
		AllowedOrigins: rule.AllowedOrigins,
		AllowedMethods: rule.AllowedMethods,
		AllowedHeaders: rule.AllowedHeaders,
		ExposeHeaders:  rule.ExposeHeaders,
	}
	if rule.MaxAgeSeconds != nil {
		age := *rule.MaxAgeSeconds
		view.MaxAgeSeconds = &age
	}

	return view
}

func corsPreviewFailure(err error) *web.Response {
	switch {
	case errors.Is(err, uploadcors.ErrOriginUntrusted):
		return corsFailure("origin_untrusted", http.StatusUnprocessableEntity, "")
	case errors.Is(err, uploadcors.ErrConfirmationUnavailable):
		return corsFailure("unavailable", http.StatusServiceUnavailable, "")
	case errors.Is(err, uploadcors.ErrConnectionNotFound):
		return web.Abort(http.StatusNotFound)
	case errors.Is(err, uploadcors.ErrConnectionInactive):
		return corsFailure("inactive", http.StatusConflict, "")
	case errors.Is(err, uploadcors.ErrUnsupportedProvider):
		return corsFailure("unsupported_provider", http.StatusUnprocessableEntity, "")
	case errors.Is(err, uploadcors.ErrConnectionUnavailable):
		return corsFailure("unavailable", http.StatusServiceUnavailable, "")
	}
	var providerError *cloudstorage.S3CORSError
	if errors.As(err, &providerError) || errors.Is(err, cloudstorage.ErrCORSProvider) {
		return corsFailure("provider_failure", http.StatusBadGateway, "")
	}

	return web.Fail(err)
}

func corsApplyFailure(err error, result uploadcors.ApplyResult, advice string) *web.Response {
	var status int
	var code string
	switch {
	case errors.Is(err, uploadcors.ErrConfirmationInvalid):
		status, code = http.StatusUnprocessableEntity, "confirmation_invalid"
	case errors.Is(err, uploadcors.ErrConfirmationExpired):
		status, code = http.StatusConflict, "confirmation_expired"
	case errors.Is(err, uploadcors.ErrStale):
		status, code = http.StatusConflict, "cors_stale"
	case errors.Is(err, uploadcors.ErrRuleLimit):
		status, code = http.StatusConflict, "cors_rule_limit"
	case errors.Is(err, uploadcors.ErrWildcardOrigin):
		status, code = http.StatusConflict, "cors_wildcard_origin"
	case errors.Is(err, uploadcors.ErrOriginUntrusted):
		status, code = http.StatusUnprocessableEntity, "origin_untrusted"
	case errors.Is(err, uploadcors.ErrConfirmationUnavailable):
		status, code = http.StatusServiceUnavailable, "unavailable"
	case errors.Is(err, uploadcors.ErrConnectionNotFound):
		return web.Abort(http.StatusNotFound)
	case errors.Is(err, uploadcors.ErrConnectionInactive):
		status, code = http.StatusConflict, "inactive"
	case errors.Is(err, uploadcors.ErrUnsupportedProvider):
		status, code = http.StatusUnprocessableEntity, "unsupported_provider"
	case errors.Is(err, uploadcors.ErrConnectionUnavailable):
		status, code = http.StatusServiceUnavailable, "unavailable"
	case errors.Is(err, cloudstorage.ErrCORSDenied):
		status, code = http.StatusForbidden, "cors_denied"
	case errors.Is(err, cloudstorage.ErrCORSUnsupported):
		status, code = http.StatusBadGateway, "cors_unsupported"
	case errors.Is(err, cloudstorage.ErrCORSLossy), errors.Is(err, cloudstorage.ErrCORSInvalid):
		status, code = http.StatusBadGateway, "cors_not_round_trippable"
	case errors.Is(err, uploadcors.ErrReadbackMismatch):
		status, code = http.StatusBadGateway, "cors_readback_mismatch"
	case errors.Is(err, uploadcors.ErrReadbackFailed):
		status, code = http.StatusBadGateway, "cors_readback_failed"
	default:
		var providerError *cloudstorage.S3CORSError
		switch {
		case errors.As(err, &providerError), errors.Is(err, cloudstorage.ErrCORSProvider):
			status, code = http.StatusBadGateway, "provider_failure"
		case result.Attempted:
			return corsFailureWithResult("cors_apply_unconfirmed", http.StatusInternalServerError, "", result)
		default:
			return web.Fail(err)
		}
	}
	if advice != "" && corsManualCode(code) {
		return corsFailureWithResult(code, status, advice, result)
	}

	return corsFailureWithResult(code, status, "", result)
}

func corsManualCode(code string) bool {
	switch code {
	case "cors_denied", "cors_unsupported", "cors_not_round_trippable", "cors_wildcard_origin", "cors_rule_limit":
		return true
	}

	return false
}

func corsFailure(code string, status int, advice string) *web.Response {
	return corsFailureWithResult(code, status, advice, uploadcors.ApplyResult{})
}

func corsFailureWithResult(code string, status int, advice string, result uploadcors.ApplyResult) *web.Response {
	body := map[string]any{"code": code}
	if advice != "" {
		body["manual_instructions"] = advice
	}
	if result.Attempted {
		body["attempted"] = true
		body["applied"] = result.Applied
		body["verified"] = result.Verified
	}

	return web.JSON(body).WithStatus(status)
}

func corsApplyAdvice(r *web.Request, err error) string {
	origin, originErr := uploadcors.AppOrigin(config.From(r).App.URL)
	if originErr != nil {
		return ""
	}
	if errors.Is(err, uploadcors.ErrRuleLimit) {
		return uploadcors.RuleLimitInstructions(origin)
	}

	return uploadcors.ManualInstructions(origin)
}
