package uploadcors

import (
	"errors"
	"strings"
	"testing"
)

func TestAppOriginRequiresATrustedExactHTTPSOrigin(t *testing.T) {
	valid := map[string]string{
		"https://pdrive.example":             "https://pdrive.example",
		"https://pdrive.example/":            "https://pdrive.example",
		"HTTPS://PDrive.Example":             "https://pdrive.example",
		"https://pdrive.example:443":         "https://pdrive.example",
		"https://pdrive.example:8443":        "https://pdrive.example:8443",
		"https://pdrive.example:0443/":       "https://pdrive.example",
		"https://pdrive.example/subpath/":    "https://pdrive.example",
		" https://pdrive.example ":           "https://pdrive.example",
		"https://pdrive.example.":            "https://pdrive.example",
		"https://192.0.2.10":                 "https://192.0.2.10",
		"https://192.0.2.10:8443/console":    "https://192.0.2.10:8443",
		"https://[2001:DB8::1]":              "https://[2001:db8::1]",
		"https://[2001:db8::1]:8443":         "https://[2001:db8::1]:8443",
		"https://[::1]:443/":                 "https://[::1]",
		"https://app.pdrive.example/console": "https://app.pdrive.example",
	}
	for input, want := range valid {
		t.Run("valid "+input, func(t *testing.T) {
			got, err := AppOrigin(input)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("AppOrigin(%q) = %q, want %q", input, got, want)
			}
		})
	}

	invalid := []string{
		"",
		"pdrive.example",
		"http://pdrive.example",
		"ftp://pdrive.example",
		"https://",
		"https://*.example",
		"https://app.*.example",
		"https://user:pass@pdrive.example",
		"https://pdrive.example?query=1",
		"https://pdrive.example#fragment",
		"https://pdrive.example\\backslash",
		"https://pdrive example",
		"https://-leading.example",
		"https://trailing-.example",
		"https://double..dot.example",
		"https://under_score.example",
		"https://pdrive.example:0",
		"https://pdrive.example:65536",
		"https://pdrive.example:port",
		"https://[2001:db8::1",
		"https://[2001:db8::1]:0",
		"https://[fe80::1%25eth0]",
		"https://999.1.1.1",
		"https://1.2.3.4.5",
		"https://256.0.0.1",
	}
	for _, input := range invalid {
		t.Run("invalid "+input, func(t *testing.T) {
			if got, err := AppOrigin(input); err == nil {
				t.Fatalf("AppOrigin(%q) = %q, want an error", input, got)
			} else if !errors.Is(err, ErrOriginUntrusted) {
				t.Fatalf("AppOrigin(%q) error = %v, want ErrOriginUntrusted", input, err)
			}
		})
	}
}

func TestManualInstructionsNameTheExactRuleAndAvoidWildcards(t *testing.T) {
	instructions := ManualInstructions("https://pdrive.example")
	for _, want := range []string{"https://pdrive.example", "PUT", "content-type", "CORSRule", "manually"} {
		if !strings.Contains(instructions, want) {
			t.Fatalf("instructions missing %q: %s", want, instructions)
		}
	}
	if strings.Contains(instructions, "*") {
		t.Fatalf("instructions contain a wildcard: %s", instructions)
	}
	if strings.Contains(strings.ToLower(instructions), "acl") {
		t.Fatalf("instructions mention ACLs: %s", instructions)
	}
}

func TestRuleLimitInstructionsExplainConsolidation(t *testing.T) {
	instructions := RuleLimitInstructions("https://pdrive.example")
	for _, want := range []string{"https://pdrive.example", "PUT", "content-type", "CORSRule", "100", "consolidate"} {
		if !strings.Contains(instructions, want) {
			t.Fatalf("instructions missing %q: %s", want, instructions)
		}
	}
	if strings.Contains(instructions, "*") {
		t.Fatalf("instructions contain a wildcard: %s", instructions)
	}
	if strings.Contains(strings.ToLower(instructions), "acl") {
		t.Fatalf("instructions mention ACLs: %s", instructions)
	}
}
