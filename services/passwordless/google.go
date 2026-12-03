package passwordless

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"app/models"

	"github.com/coreos/go-oidc/v3/oidc"
	"go.laravel.com/db"
	"go.laravel.com/session"
	"golang.org/x/oauth2"
)

const (
	googleIssuer         = "https://accounts.google.com"
	googleLoginChallenge = "passwordless.google_login"
	googleLinkChallenge  = "passwordless.google_link"
)

type googleOIDC struct {
	login    oauth2.Config
	link     oauth2.Config
	verifier *oidc.IDTokenVerifier
	client   *http.Client
}

type googleChallenge struct {
	State    string `json:"state"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
}

func newGoogle(cfg Config) (*googleOIDC, error) {
	if cfg.GoogleClientID == "" && cfg.GoogleClientSecret == "" && cfg.GoogleRedirectURL == "" && cfg.GoogleLinkRedirectURL == "" {
		return nil, nil
	}
	if cfg.GoogleClientID == "" || cfg.GoogleClientSecret == "" || !secureAbsoluteURL(cfg.GoogleRedirectURL) {
		return nil, fmt.Errorf("Google OIDC requires a client ID, client secret and secure absolute callback URL")
	}
	login := oauth2.Config{
		ClientID:     cfg.GoogleClientID,
		ClientSecret: cfg.GoogleClientSecret,
		RedirectURL:  cfg.GoogleRedirectURL,
		Scopes:       []string{oidc.ScopeOpenID, "email"},
		Endpoint: oauth2.Endpoint{
			AuthURL:   googleIssuer + "/o/oauth2/v2/auth",
			TokenURL:  "https://oauth2.googleapis.com/token",
			AuthStyle: oauth2.AuthStyleInParams,
		},
	}
	link := login
	if cfg.GoogleLinkRedirectURL != "" {
		if !secureAbsoluteURL(cfg.GoogleLinkRedirectURL) {
			return nil, fmt.Errorf("Google OIDC link callback must be a secure absolute URL")
		}
		link.RedirectURL = cfg.GoogleLinkRedirectURL
	}
	client := &http.Client{Timeout: 10 * time.Second}
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), client), "https://www.googleapis.com/oauth2/v3/certs")
	verifier := oidc.NewVerifier(googleIssuer, keys, &oidc.Config{ClientID: cfg.GoogleClientID, SupportedSigningAlgs: []string{oidc.RS256}})
	return &googleOIDC{login: login, link: link, verifier: verifier, client: client}, nil
}

func secureAbsoluteURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() != "" && u.User == nil && u.Fragment == "" &&
		(u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
}

func (s *Service) BeginGoogle(ctx context.Context, user *models.User) (string, error) {
	if !s.GoogleEnabled() {
		return "", ErrUnavailable
	}
	cfg, key, userID := &s.google.login, googleLoginChallenge, int64(0)
	if user != nil {
		owner, err := requireOwner(ctx, user)
		if err != nil {
			return "", err
		}
		cfg, key, userID = &s.google.link, googleLinkChallenge, owner.ID
	}
	c := googleChallenge{State: session.NewID(), Nonce: session.NewID(), Verifier: oauth2.GenerateVerifier()}
	if err := beginChallenge(ctx, key, userID, c); err != nil {
		return "", err
	}
	return cfg.AuthCodeURL(c.State, oidc.Nonce(c.Nonce), oauth2.S256ChallengeOption(c.Verifier)), nil
}

func (s *Service) FinishGoogle(ctx context.Context, user *models.User, state, code string) (*models.User, error) {
	if !s.GoogleEnabled() {
		return nil, ErrUnavailable
	}
	cfg, key, userID := &s.google.login, googleLoginChallenge, int64(0)
	if user != nil {
		owner, err := requireOwner(ctx, user)
		if err != nil {
			return nil, err
		}
		cfg, key, userID = &s.google.link, googleLinkChallenge, owner.ID
	}
	c, err := consumeChallenge(ctx, key, userID, func(c googleChallenge) bool {
		return state != "" && subtle.ConstantTimeCompare([]byte(state), []byte(c.State)) == 1
	})
	if err != nil {
		return nil, err
	}
	if code == "" {
		return nil, ErrInvalid
	}

	requestCtx := oidc.ClientContext(ctx, s.google.client)
	token, err := cfg.Exchange(requestCtx, code, oauth2.VerifierOption(c.Verifier))
	if err != nil {
		return nil, ErrInvalid
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok || raw == "" {
		return nil, ErrInvalid
	}
	idToken, claims, err := s.google.verifiedIdentity(requestCtx, raw, token.AccessToken, c.Nonce)
	if err != nil {
		return nil, err
	}

	owner, err := models.Owner(ctx)
	if err != nil {
		return nil, err
	}
	if userID != 0 && (owner == nil || owner.ID != userID) {
		return nil, ErrInvalid
	}
	if owner == nil || !claims.matches(cfg.ClientID, owner.Email, idToken.Audience) {
		return nil, ErrInvalid
	}
	if userID != 0 {
		added, err := db.Table("passwordless_google").InsertOrIgnore(ctx, db.Values{"user_id": userID, "subject": idToken.Subject})
		if err != nil {
			return nil, fmt.Errorf("store linked Google account: %w", err)
		}
		if added != 1 {
			return nil, ErrAlreadyEnrolled
		}
		return owner, nil
	}

	linked, err := db.Table("passwordless_google").WhereEq("user_id", owner.ID).WhereEq("subject", idToken.Subject).Exists(ctx)
	if err != nil {
		return nil, fmt.Errorf("lookup linked Google account: %w", err)
	}
	if !linked {
		return nil, ErrInvalid
	}
	return owner, nil
}

func (g *googleOIDC) verifiedIdentity(ctx context.Context, raw, accessToken, nonce string) (*oidc.IDToken, googleClaims, error) {
	idToken, err := g.verifier.Verify(ctx, raw)
	if err != nil || idToken.Subject == "" || len(idToken.Subject) > 255 || nonce == "" || subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(nonce)) != 1 {
		return nil, googleClaims{}, ErrInvalid
	}
	if idToken.AccessTokenHash != "" && idToken.VerifyAccessToken(accessToken) != nil {
		return nil, googleClaims{}, ErrInvalid
	}
	var claims googleClaims
	if err := idToken.Claims(&claims); err != nil {
		return nil, googleClaims{}, ErrInvalid
	}
	return idToken, claims, nil
}

type googleClaims struct {
	Email           string `json:"email"`
	EmailVerified   bool   `json:"email_verified"`
	AuthorizedParty string `json:"azp"`
}

func (c googleClaims) matches(clientID, ownerEmail string, audience []string) bool {
	return len(audience) == 1 && audience[0] == clientID && (c.AuthorizedParty == "" || c.AuthorizedParty == clientID) &&
		c.EmailVerified && c.Email != "" && strings.EqualFold(c.Email, ownerEmail)
}
