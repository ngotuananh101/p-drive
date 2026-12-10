package uploadcors

import (
	"errors"
	"strings"
	"testing"
	"time"

	"app/services/cloudstorage"
)

var confirmationKey = []byte("test-confirmation-key")

func confirmationClaimsForTest() confirmation {
	issued := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)

	return confirmation{
		UserID:       7,
		ConnectionID: 12,
		Origin:       proposalOrigin,
		Destination:  "https://storage.example/documents",
		RulesDigest:  "digest-value",
		IssuedAt:     issued,
		ExpiresAt:    issued.Add(ConfirmationTTL),
	}
}

func TestConfirmationRoundTripsEveryBinding(t *testing.T) {
	claims := confirmationClaimsForTest()
	token, err := signConfirmation(confirmationKey, claims)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := verifyConfirmation(confirmationKey, token, claims.IssuedAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if verified != claims {
		t.Fatalf("verified = %+v, want %+v", verified, claims)
	}
	if strings.Contains(token, proposalOrigin) || strings.Contains(token, "digest-value") {
		t.Fatal("confirmation exposes its binding in plain text")
	}
}

func TestConfirmationRejectsTamperingAndOtherKeys(t *testing.T) {
	claims := confirmationClaimsForTest()
	token, err := signConfirmation(confirmationKey, claims)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []string{
		"",
		"not-a-token",
		token + "x",
		"a." + strings.SplitN(token, ".", 2)[1],
		strings.SplitN(token, ".", 2)[0] + ".bad",
	} {
		t.Run(candidate, func(t *testing.T) {
			if _, err := verifyConfirmation(confirmationKey, candidate, claims.IssuedAt); !errors.Is(err, ErrConfirmationInvalid) {
				t.Fatalf("verifyConfirmation(%q) error = %v", candidate, err)
			}
		})
	}
	if _, err := verifyConfirmation([]byte("other-key"), token, claims.IssuedAt); !errors.Is(err, ErrConfirmationInvalid) {
		t.Fatalf("other key error = %v", err)
	}
}

func TestConfirmationRejectsExpiredAndFutureTokens(t *testing.T) {
	claims := confirmationClaimsForTest()
	token, err := signConfirmation(confirmationKey, claims)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifyConfirmation(confirmationKey, token, claims.ExpiresAt); !errors.Is(err, ErrConfirmationExpired) {
		t.Fatalf("expired error = %v", err)
	}
	if _, err := verifyConfirmation(confirmationKey, token, claims.ExpiresAt.Add(time.Second)); !errors.Is(err, ErrConfirmationExpired) {
		t.Fatalf("expired error = %v", err)
	}
	if _, err := verifyConfirmation(confirmationKey, token, claims.IssuedAt.Add(-time.Second)); !errors.Is(err, ErrConfirmationInvalid) {
		t.Fatalf("not-yet-issued error = %v", err)
	}
}

func TestConfirmationRequiresAKeyAndCompleteClaims(t *testing.T) {
	if _, err := signConfirmation(nil, confirmationClaimsForTest()); !errors.Is(err, ErrConfirmationUnavailable) {
		t.Fatalf("missing key error = %v", err)
	}
	empty := confirmation{}
	if _, err := signConfirmation(confirmationKey, empty); !errors.Is(err, ErrConfirmationInvalid) {
		t.Fatalf("empty claims error = %v", err)
	}
}

func TestRulesDigestBindsTheExactProviderRules(t *testing.T) {
	rules := []cloudstorage.BucketCORSRule{{
		AllowedOrigins: []string{proposalOrigin},
		AllowedMethods: []string{"GET"},
	}}
	digest, err := DigestRules(rules)
	if err != nil {
		t.Fatal(err)
	}
	if len(digest) != 64 {
		t.Fatalf("digest = %q", digest)
	}
}
