package uploadcors

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"app/services/cloudstorage"
)

const (
	requiredMethod = "PUT"
	requiredHeader = "content-type"
)

// Proposal is the additive rule plus what the current rules already allow.
type Proposal struct {
	Rule           cloudstorage.BucketCORSRule
	Covered        bool
	WildcardOrigin bool
	Warnings       []string
}

// EvaluateRules decides whether a browser PUT for the exact origin is already
// allowed and, when it is not, what single rule to append. Existing rules are
// never modified and a wildcard origin is reported instead of relied on.
func EvaluateRules(rules []cloudstorage.BucketCORSRule, origin string) Proposal {
	proposal := Proposal{Rule: RequiredRule(origin)}
	for _, rule := range rules {
		if slices.Contains(rule.AllowedOrigins, "*") {
			proposal.WildcardOrigin = true
		}
		if ruleCoversBrowserPartPUT(rule, origin) {
			proposal.Covered = true
		}
	}
	if proposal.WildcardOrigin {
		proposal.Warnings = append(proposal.Warnings,
			"Bucket CORS allows a wildcard origin. Remove it and keep the exact pDrive origin.")
	}

	return proposal
}

func ruleCoversBrowserPartPUT(rule cloudstorage.BucketCORSRule, origin string) bool {
	if !slices.Contains(rule.AllowedOrigins, origin) || !slices.Contains(rule.AllowedMethods, requiredMethod) {
		return false
	}

	return slices.ContainsFunc(rule.AllowedHeaders, func(header string) bool {
		return header == "*" || strings.EqualFold(header, requiredHeader)
	})
}

// DigestRules binds a confirmation to the exact ordered provider rules.
func DigestRules(rules []cloudstorage.BucketCORSRule) (string, error) {
	body, err := cloudstorage.MarshalBucketCORS(cloudstorage.BucketCORS{Rules: rules})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)

	return hex.EncodeToString(sum[:]), nil
}
