package uploadcors

import (
	"reflect"
	"testing"

	"app/services/cloudstorage"
)

const proposalOrigin = "https://pdrive.example"

func proposalRule(origin string, methods, headers []string) cloudstorage.BucketCORSRule {
	return cloudstorage.BucketCORSRule{
		AllowedOrigins: []string{origin},
		AllowedMethods: methods,
		AllowedHeaders: headers,
	}
}

func TestRequiredRuleIsTheMinimalBrowserPartRule(t *testing.T) {
	rule := RequiredRule(proposalOrigin)
	if !reflect.DeepEqual(rule.AllowedOrigins, []string{proposalOrigin}) {
		t.Fatalf("origins = %v", rule.AllowedOrigins)
	}
	if !reflect.DeepEqual(rule.AllowedMethods, []string{"PUT"}) {
		t.Fatalf("methods = %v", rule.AllowedMethods)
	}
	if !reflect.DeepEqual(rule.AllowedHeaders, []string{"content-type"}) {
		t.Fatalf("headers = %v", rule.AllowedHeaders)
	}
	if rule.ID != "" || rule.ExposeHeaders != nil || rule.MaxAgeSeconds != nil {
		t.Fatalf("rule is not minimal: %+v", rule)
	}
}

func TestEvaluateRulesDoesNotWriteWhenTheRequiredRuleIsAlreadyCovered(t *testing.T) {
	rules := []cloudstorage.BucketCORSRule{
		proposalRule("https://other.example", []string{"GET"}, nil),
		proposalRule(proposalOrigin, []string{"GET", "PUT"}, []string{"Content-Type"}),
	}

	proposal := EvaluateRules(rules, proposalOrigin)
	if !proposal.Covered {
		t.Fatal("an existing exact-origin rule with PUT and Content-Type was not recognized")
	}
	if proposal.WildcardOrigin {
		t.Fatal("wildcard origin reported for an exact rule")
	}
	if len(proposal.Warnings) != 0 {
		t.Fatalf("warnings = %v", proposal.Warnings)
	}
}

func TestEvaluateRulesRequiresOriginMethodAndHeaderCoverage(t *testing.T) {
	tests := map[string][]cloudstorage.BucketCORSRule{
		"missing origin":   {proposalRule("https://other.example", []string{"PUT"}, []string{"content-type"})},
		"missing method":   {proposalRule(proposalOrigin, []string{"GET"}, []string{"content-type"})},
		"missing header":   {proposalRule(proposalOrigin, []string{"PUT"}, nil)},
		"wrong method":     {proposalRule(proposalOrigin, []string{"POST"}, []string{"content-type"})},
		"different origin": {proposalRule("https://pdrive.example:8443", []string{"PUT"}, []string{"content-type"})},
	}
	for name, rules := range tests {
		t.Run(name, func(t *testing.T) {
			proposal := EvaluateRules(rules, proposalOrigin)
			if proposal.Covered {
				t.Fatalf("rules %+v were treated as covered", rules)
			}
			if proposal.WildcardOrigin {
				t.Fatal("wildcard origin reported")
			}
		})
	}
}

func TestEvaluateRulesAcceptsWildcardHeadersButNotWildcardOrigins(t *testing.T) {
	headers := EvaluateRules([]cloudstorage.BucketCORSRule{
		proposalRule(proposalOrigin, []string{"PUT"}, []string{"*"}),
	}, proposalOrigin)
	if !headers.Covered {
		t.Fatal("a wildcard allowed header was not treated as covering content-type")
	}

	origins := EvaluateRules([]cloudstorage.BucketCORSRule{
		proposalRule("*", []string{"PUT"}, []string{"content-type"}),
	}, proposalOrigin)
	if origins.Covered {
		t.Fatal("a wildcard origin was treated as covered")
	}
	if !origins.WildcardOrigin {
		t.Fatal("a wildcard origin was not reported")
	}
}

func TestEvaluateRulesWarnsWhenAnyRuleAllowsAWildcardOrigin(t *testing.T) {
	proposal := EvaluateRules([]cloudstorage.BucketCORSRule{
		proposalRule(proposalOrigin, []string{"PUT"}, []string{"content-type"}),
		proposalRule("*", []string{"GET"}, nil),
	}, proposalOrigin)
	if !proposal.Covered {
		t.Fatal("exact-origin coverage was not recognized")
	}
	if !proposal.WildcardOrigin {
		t.Fatal("wildcard origin was not reported")
	}
	if len(proposal.Warnings) == 0 {
		t.Fatal("wildcard origin produced no warning")
	}
}

func TestEvaluateRulesProposesOnlyTheExactOriginAndNeverMutatesExistingRules(t *testing.T) {
	rules := []cloudstorage.BucketCORSRule{
		proposalRule("https://other.example", []string{"GET"}, nil),
	}
	proposal := EvaluateRules(rules, proposalOrigin)
	if proposal.Covered || proposal.WildcardOrigin {
		t.Fatalf("proposal = %+v", proposal)
	}
	if proposal.Rule.AllowedOrigins[0] != proposalOrigin {
		t.Fatalf("proposed origin = %v", proposal.Rule.AllowedOrigins)
	}
	proposal.Rule.AllowedOrigins[0] = "https://changed.example"
	if rules[0].AllowedOrigins[0] != "https://other.example" {
		t.Fatal("proposal aliases existing provider state")
	}
}

func TestRulesDigestIsCanonicalAndSensitiveToOrderAndFields(t *testing.T) {
	first, err := DigestRules([]cloudstorage.BucketCORSRule{
		proposalRule("https://a.example", []string{"GET"}, nil),
		proposalRule("https://b.example", []string{"PUT"}, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	again, err := DigestRules([]cloudstorage.BucketCORSRule{
		proposalRule("https://a.example", []string{"GET"}, nil),
		proposalRule("https://b.example", []string{"PUT"}, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	if first != again {
		t.Fatal("digest is not deterministic")
	}

	reordered, err := DigestRules([]cloudstorage.BucketCORSRule{
		proposalRule("https://b.example", []string{"PUT"}, nil),
		proposalRule("https://a.example", []string{"GET"}, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	if first == reordered {
		t.Fatal("digest ignored rule order")
	}

	changed, err := DigestRules([]cloudstorage.BucketCORSRule{
		proposalRule("https://a.example", []string{"GET"}, nil),
		proposalRule("https://b.example", []string{"PUT"}, []string{"content-type"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if first == changed {
		t.Fatal("digest ignored a changed rule field")
	}

	empty, err := DigestRules(nil)
	if err != nil {
		t.Fatal(err)
	}
	if empty == "" {
		t.Fatal("empty digest")
	}
}

func TestInvalidRulesCannotProduceADigestOrAWrite(t *testing.T) {
	if _, err := DigestRules([]cloudstorage.BucketCORSRule{{AllowedOrigins: []string{"*"}}}); err == nil {
		t.Fatal("a rule without methods produced a digest")
	}
	if _, err := cloudstorage.MarshalCORSRule(cloudstorage.BucketCORSRule{}); err == nil {
		t.Fatal("an empty rule was marshaled")
	}
	if _, err := DigestRules([]cloudstorage.BucketCORSRule{
		proposalRule(proposalOrigin, []string{"PUT"}, nil),
		{AllowedOrigins: []string{proposalOrigin}},
	}); err == nil {
		t.Fatal("an invalid rule produced a digest")
	}
}
