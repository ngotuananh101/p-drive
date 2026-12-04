package passwordless

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-webauthn/webauthn/protocol"
	"go.laravel.com/session"
	"golang.org/x/oauth2"
)

func TestTOTPMatchesPublishedVectorsAndClockWindow(t *testing.T) {
	key := []byte("12345678901234567890")
	for _, v := range []struct {
		unix int64
		code string
	}{
		{59, "287082"}, {1111111109, "081804"}, {1111111111, "050471"}, {1234567890, "005924"},
		{2000000000, "279037"}, {20000000000, "353130"},
	} {
		matched, ok := totpStep(key, v.code, time.Unix(v.unix, 0))
		if !ok || matched != v.unix/totpPeriod {
			t.Errorf("%d: matched %d, %v", v.unix, matched, ok)
		}
	}
	for _, tt := range []struct {
		now  int64
		code string
		want bool
	}{
		{29, "287082", true}, {60, "287082", true}, {90, "287082", false}, {59, " 287082", false}, {59, "abcdef", false},
	} {
		if _, got := totpStep(key, tt.code, time.Unix(tt.now, 0)); got != tt.want {
			t.Errorf("%d: %q accepted = %v, want %v", tt.now, tt.code, got, tt.want)
		}
	}
}

func TestGoogleUsesLoginCallbackAndS256(t *testing.T) {
	callback := "https://drive.example/auth/google/callback"
	google, err := newGoogle(Config{GoogleClientID: "app", GoogleClientSecret: "secret", GoogleRedirectURL: callback})
	if err != nil {
		t.Fatal(err)
	}
	raw := google.login.AuthCodeURL("state", oidc.Nonce("nonce"), oauth2.S256ChallengeOption(oauth2.GenerateVerifier()))
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != "accounts.google.com" || q.Get("scope") != "openid email" || q.Get("state") != "state" ||
		q.Get("nonce") != "nonce" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("redirect_uri") != callback {
		t.Errorf("unexpected Google authorization request: %s", raw)
	}
}

func TestGoogleTokenVerificationRejectsWrongSignatureIssuerAudienceExpiryAndNonce(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	google := googleOIDC{verifier: oidc.NewVerifier(googleIssuer, &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&key.PublicKey}}, &oidc.Config{
		ClientID: "client", SupportedSigningAlgs: []string{oidc.RS256}, Now: func() time.Time { return now },
	})}
	for _, tt := range []struct {
		name, claim string
		value       any
		invalid     bool
	}{
		{name: "valid"}, {"wrong issuer", "iss", "https://other.example", true}, {"wrong audience", "aud", "other", true},
		{"expired", "exp", now.Add(-time.Hour).Unix(), true}, {"wrong nonce", "nonce", "other", true}, {"no subject", "sub", "", true},
		{name: "invalid signature", invalid: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			claims := map[string]any{"iss": googleIssuer, "aud": "client", "sub": "stable-subject", "exp": now.Add(time.Hour).Unix(), "nonce": "nonce", "email": "owner@example.com", "email_verified": true}
			if tt.claim != "" {
				claims[tt.claim] = tt.value
			}
			payload, err := json.Marshal(claims)
			if err != nil {
				t.Fatal(err)
			}
			encode := base64.RawURLEncoding.EncodeToString
			message := encode([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encode(payload)
			hash := sha256.Sum256([]byte(message))
			signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
			if err != nil {
				t.Fatal(err)
			}
			if tt.name == "invalid signature" {
				signature[0] ^= 1
			}
			identity, got, err := google.verifiedIdentity(t.Context(), message+"."+encode(signature), "", "nonce")
			if tt.invalid {
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("invalid identity result: %v", err)
				}
			} else if err != nil || identity.Subject != "stable-subject" || !got.EmailVerified {
				t.Fatalf("valid identity was rejected: %v", err)
			}
		})
	}
}

func TestGoogleClaimsRequireVerifiedGoogleManagedOwnerEmail(t *testing.T) {
	for _, tt := range []struct {
		name                              string
		audience                          []string
		party, email, owner, hostedDomain string
		verified, accepted                bool
	}{
		{"Gmail", []string{"client"}, "", "OWNER@gmail.com", "owner@gmail.com", "", true, true},
		{"Workspace", []string{"client"}, "", "owner@example.org", "owner@example.org", "example.org", true, true},
		{"third-party mailbox", []string{"client"}, "", "owner@example.org", "owner@example.org", "", true, false},
		{"unverified", []string{"client"}, "", "owner@gmail.com", "owner@gmail.com", "", false, false},
		{"wrong email", []string{"client"}, "", "other@gmail.com", "owner@gmail.com", "", true, false},
		{"wrong audience", []string{"other"}, "", "owner@gmail.com", "owner@gmail.com", "", true, false},
		{"multiple audiences", []string{"client", "other"}, "client", "owner@gmail.com", "owner@gmail.com", "", true, false},
		{"wrong party", []string{"client"}, "other", "owner@gmail.com", "owner@gmail.com", "", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			claims := googleClaims{Email: tt.email, EmailVerified: tt.verified, AuthorizedParty: tt.party, HostedDomain: tt.hostedDomain}
			if got := claims.matches("client", tt.owner, tt.audience); got != tt.accepted {
				t.Errorf("accepted = %v, want %v", got, tt.accepted)
			}
		})
	}
}

func TestPasskeyOptionsRequireUserVerificationAndDiscoverability(t *testing.T) {
	svc, err := New(Config{PasskeyRPID: "drive.example", PasskeyOrigins: []string{"https://drive.example"}})
	if err != nil {
		t.Fatal(err)
	}
	options, data, err := svc.passkey.BeginDiscoverableLogin()
	if err != nil {
		t.Fatal(err)
	}
	if data.UserVerification != protocol.VerificationRequired || options.Response.UserVerification != protocol.VerificationRequired || len(data.UserID) != 0 || len(options.Response.AllowedCredentials) != 0 {
		t.Fatal("passkey login must discover a credential and require user verification")
	}
	if got := svc.passkey.Config.AuthenticatorSelection; got.UserVerification != protocol.VerificationRequired || got.ResidentKey != protocol.ResidentKeyRequirementRequired {
		t.Fatal("passkey enrollment must require verification and a resident key")
	}
	for _, origin := range []string{"http://drive.example", "https://other.example", "https://drive.example/path"} {
		if _, err := New(Config{PasskeyRPID: "drive.example", PasskeyOrigins: []string{origin}}); err == nil {
			t.Errorf("accepted invalid origin %q", origin)
		}
	}
}

func TestChallengeIdentityBindsBrowserAndPurpose(t *testing.T) {
	first := session.New("", nil)
	second := session.New("", nil)
	restored := session.New(first.ID(), first.Encode())
	id := challengeID(first, googleLoginChallenge, "token")
	if id != challengeID(restored, googleLoginChallenge, "token") {
		t.Fatal("challenge identity did not survive session reload")
	}
	if id == challengeID(second, googleLoginChallenge, "token") || id == challengeID(first, passkeyLoginChallenge, "token") || id == challengeID(first, googleLoginChallenge, "other") {
		t.Fatal("challenge identity reused across browser, purpose or token")
	}
	if _, err := challengeSession(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing session: %v", err)
	}
}

func TestPasskeyResponseSizeLimit(t *testing.T) {
	if _, err := readCredential(strings.NewReader(strings.Repeat("x", maxCredentialBody+1))); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized response: %v", err)
	}
}
