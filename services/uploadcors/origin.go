package uploadcors

import (
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"app/services/cloudstorage"
)

// AppOrigin returns the exact single browser origin pDrive is configured to
// use. Only APP_URL is trusted: request Host and Origin headers never become a
// CORS origin. The host must be a canonical DNS name or IP literal (IPv6 keeps
// its brackets), and a default :443 is dropped.
func AppOrigin(value string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Scheme != "https" || parsed.Opaque != "" || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Host == "" {
		return "", ErrOriginUntrusted
	}
	host, ok := canonicalOriginHost(strings.ToLower(parsed.Hostname()))
	if !ok {
		return "", ErrOriginUntrusted
	}
	port, ok := canonicalOriginPort(parsed.Port())
	if !ok {
		return "", ErrOriginUntrusted
	}
	origin := "https://" + host
	if port != "" {
		origin += ":" + port
	}

	return origin, nil
}

func canonicalOriginHost(host string) (string, bool) {
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(host) > 253 {
		return "", false
	}
	if strings.Contains(host, ":") {
		address, err := netip.ParseAddr(host)
		if err != nil || !address.Is6() || address.Zone() != "" {
			return "", false
		}

		return "[" + address.String() + "]", true
	}
	if address, err := netip.ParseAddr(host); err == nil {
		if !address.Is4() {
			return "", false
		}

		return address.String(), true
	}
	if digitsAndDotsOnly(host) {
		return "", false
	}
	for _, label := range strings.Split(host, ".") {
		if !dnsLabelOK(label) {
			return "", false
		}
	}

	return host, true
}

func canonicalOriginPort(port string) (string, bool) {
	if port == "" {
		return "", true
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return "", false
	}
	if number == 443 {
		return "", true
	}

	return strconv.Itoa(number), true
}

func digitsAndDotsOnly(host string) bool {
	for _, r := range host {
		if r != '.' && (r < '0' || r > '9') {
			return false
		}
	}

	return true
}

func dnsLabelOK(label string) bool {
	if len(label) == 0 || len(label) > 63 {
		return false
	}
	if !lowerAlphaNumeric(rune(label[0])) || !lowerAlphaNumeric(rune(label[len(label)-1])) {
		return false
	}
	for _, r := range label {
		if !lowerAlphaNumeric(r) && r != '-' {
			return false
		}
	}

	return true
}

func lowerAlphaNumeric(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= '0' && r <= '9'
}

// RequiredRule is the smallest additive rule a browser multipart part PUT needs:
// the exact app origin, PUT, and the blob content type. Content-Length and Host
// are browser-managed and forbidden to scripts, and no x-amz-* header travels in
// a request header, so no other header is required. ETag is not exposed because
// completion reads the provider's part listing server-side.
func RequiredRule(origin string) cloudstorage.BucketCORSRule {
	return cloudstorage.BucketCORSRule{
		AllowedOrigins: []string{origin},
		AllowedMethods: []string{"PUT"},
		AllowedHeaders: []string{"content-type"},
	}
}

// RuleLimitInstructions explains how to make room when the bucket already has
// the provider's maximum number of CORS rules.
func RuleLimitInstructions(origin string) string {
	rule, err := cloudstorage.MarshalCORSRule(RequiredRule(origin))
	if err != nil {
		rule = []byte("<CORSRule><!-- add the exact app origin, PUT, and content-type --></CORSRule>")
	}

	return fmt.Sprintf("pDrive cannot append the browser upload rule because the bucket CORS "+
		"configuration already has the maximum of %d rules. Review the existing rules and remove "+
		"or consolidate entries that are no longer needed, keeping every remaining rule and its order, "+
		"then run preview again. Do not use a wildcard origin. The rule pDrive needs is:\n%s",
		cloudstorage.MaxCORSRules, rule)
}

// ManualInstructions describes the rule an operator must add when pDrive cannot
// read or write the bucket CORS configuration itself.
func ManualInstructions(origin string) string {
	rule, err := cloudstorage.MarshalCORSRule(RequiredRule(origin))
	if err != nil {
		rule = []byte("<CORSRule><!-- add the exact app origin, PUT, and content-type --></CORSRule>")
	}

	return fmt.Sprintf("pDrive could not update the bucket CORS configuration automatically. "+
		"Add this rule to the bucket CORS configuration manually, keeping every existing rule and its order. "+
		"Do not use a wildcard origin:\n%s", rule)
}
