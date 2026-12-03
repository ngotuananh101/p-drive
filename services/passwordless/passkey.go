package passwordless

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"app/models"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"go.laravel.com/db"
)

const (
	passkeyRegistrationChallenge = "passwordless.passkey_enrollment"
	passkeyLoginChallenge        = "passwordless.passkey_login"
	maxCredentialBody            = 128 << 10
)

type passkeyUser struct {
	owner       *models.User
	handle      []byte
	credentials []webauthn.Credential
}

func (u passkeyUser) WebAuthnID() []byte                         { return u.handle }
func (u passkeyUser) WebAuthnName() string                       { return u.owner.Email }
func (u passkeyUser) WebAuthnDisplayName() string                { return u.owner.Name }
func (u passkeyUser) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

type passkeyRecord struct {
	Credential string `db:"credential"`
	Version    int64  `db:"version"`
}

func newPasskey(cfg Config) (*webauthn.WebAuthn, error) {
	if cfg.PasskeyRPID == "" && len(cfg.PasskeyOrigins) == 0 {
		return nil, nil
	}
	if cfg.PasskeyRPID == "" || len(cfg.PasskeyOrigins) == 0 {
		return nil, fmt.Errorf("passkeys require an RP ID and origin")
	}
	for _, origin := range cfg.PasskeyOrigins {
		u, err := url.Parse(origin)
		if err != nil || !secureAbsoluteURL(origin) || u.Path != "" || u.RawQuery != "" || u.ForceQuery ||
			(u.Hostname() != cfg.PasskeyRPID && !strings.HasSuffix(u.Hostname(), "."+cfg.PasskeyRPID)) {
			return nil, fmt.Errorf("passkey origin must be a secure origin for the configured RP ID")
		}
	}
	if cfg.PasskeyRPName == "" {
		cfg.PasskeyRPName = "pDrive"
	}
	timeout := webauthn.TimeoutConfig{Timeout: challengeLifetime, TimeoutUVD: challengeLifetime}
	return webauthn.New(&webauthn.Config{
		RPID:                  cfg.PasskeyRPID,
		RPDisplayName:         cfg.PasskeyRPName,
		RPOrigins:             slices.Clone(cfg.PasskeyOrigins),
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			UserVerification:   protocol.VerificationRequired,
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: protocol.ResidentKeyRequired(),
		},
		Timeouts: webauthn.TimeoutsConfig{Login: timeout, Registration: timeout},
	})
}

func (s *Service) BeginPasskeyEnrollment(ctx context.Context, user *models.User) (*protocol.CredentialCreation, error) {
	if !s.PasskeyEnabled() {
		return nil, ErrUnavailable
	}
	owner, err := requireOwner(ctx, user)
	if err != nil {
		return nil, err
	}
	if _, err := challengeSession(ctx); err != nil {
		return nil, err
	}
	var randomHandle [32]byte
	rand.Read(randomHandle[:])
	_, err = db.Table("passwordless_passkey_users").InsertOrIgnore(ctx, db.Values{
		"user_id": owner.ID, "handle": base64.RawURLEncoding.EncodeToString(randomHandle[:]),
	})
	if err != nil {
		return nil, fmt.Errorf("store passkey user handle: %w", err)
	}
	handle, err := passkeyHandle(ctx, owner.ID)
	if err != nil {
		return nil, err
	}

	enrolled, err := db.Table("passwordless_passkeys").WhereEq("user_id", owner.ID).Get[passkeyRecord](ctx)
	if err != nil {
		return nil, fmt.Errorf("list registered passkeys: %w", err)
	}
	account := passkeyUser{owner: owner, handle: handle}
	for _, record := range enrolled {
		var credential webauthn.Credential
		if err := json.Unmarshal([]byte(record.Credential), &credential); err != nil {
			return nil, fmt.Errorf("decode registered passkey: %w", err)
		}
		account.credentials = append(account.credentials, credential)
	}
	excluded := webauthn.Credentials(account.credentials).CredentialDescriptors()
	options, state, err := s.passkey.BeginRegistration(account, webauthn.WithExclusions(excluded))
	if err != nil {
		return nil, fmt.Errorf("begin passkey enrollment: %w", err)
	}
	if err := beginChallenge(ctx, passkeyRegistrationChallenge, owner.ID, *state); err != nil {
		return nil, err
	}
	return options, nil
}

func (s *Service) FinishPasskeyEnrollment(ctx context.Context, user *models.User, label string, body io.Reader) error {
	if !s.PasskeyEnabled() {
		return ErrUnavailable
	}
	owner, err := requireOwner(ctx, user)
	if err != nil {
		return err
	}
	label = strings.TrimSpace(label)
	if label == "" || !utf8.ValidString(label) || utf8.RuneCountInString(label) > 100 || strings.ContainsRune(label, 0) {
		return ErrInvalid
	}

	state, err := consumeChallenge[webauthn.SessionData](ctx, passkeyRegistrationChallenge, owner.ID, nil)
	if err != nil {
		return err
	}
	data, err := readCredential(body)
	if err != nil {
		return err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(data)
	if err != nil {
		return ErrInvalid
	}
	handle, err := passkeyHandle(ctx, owner.ID)
	if err != nil {
		return err
	}
	credential, err := s.passkey.CreateCredential(passkeyUser{owner: owner, handle: handle}, state, parsed)
	if err != nil {
		return ErrInvalid
	}
	serialized, err := json.Marshal(credential)
	if err != nil {
		return fmt.Errorf("encode registered passkey: %w", err)
	}

	inserted, err := db.Table("passwordless_passkeys").InsertOrIgnore(ctx, db.Values{
		"credential_id": digest(credential.ID), "user_id": owner.ID, "label": label, "credential": string(serialized), "version": int64(0),
	})
	if err != nil {
		return fmt.Errorf("store registered passkey: %w", err)
	}
	if inserted != 1 {
		return ErrAlreadyEnrolled
	}
	return nil
}

func (s *Service) BeginPasskeyLogin(ctx context.Context) (*protocol.CredentialAssertion, error) {
	if !s.PasskeyEnabled() {
		return nil, ErrUnavailable
	}
	options, state, err := s.passkey.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, fmt.Errorf("begin passkey login: %w", err)
	}
	if err := beginChallenge(ctx, passkeyLoginChallenge, 0, *state); err != nil {
		return nil, err
	}
	return options, nil
}

func (s *Service) FinishPasskeyLogin(ctx context.Context, body io.Reader) (*models.User, error) {
	if !s.PasskeyEnabled() {
		return nil, ErrUnavailable
	}
	state, err := consumeChallenge[webauthn.SessionData](ctx, passkeyLoginChallenge, 0, nil)
	if err != nil {
		return nil, err
	}
	data, err := readCredential(body)
	if err != nil {
		return nil, err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(data)
	if err != nil || len(parsed.Response.UserHandle) == 0 {
		return nil, ErrInvalid
	}
	owner, err := models.Owner(ctx)
	if err != nil {
		return nil, err
	}
	if owner == nil {
		return nil, ErrInvalid
	}

	query := db.Table("passwordless_passkeys").WhereEq("user_id", owner.ID).WhereEq("credential_id", digest(parsed.RawID))
	record, err := query.First[passkeyRecord](ctx)
	if db.IsNotFound(err) {
		return nil, ErrInvalid
	}
	if err != nil {
		return nil, fmt.Errorf("read registered passkey: %w", err)
	}
	handle, err := passkeyHandle(ctx, owner.ID)
	if err != nil {
		return nil, err
	}
	var stored webauthn.Credential
	if err := json.Unmarshal([]byte(record.Credential), &stored); err != nil {
		return nil, fmt.Errorf("decode registered passkey: %w", err)
	}
	lookup := func(rawID, userHandle []byte) (webauthn.User, error) {
		if !bytes.Equal(stored.ID, rawID) || !bytes.Equal(handle, userHandle) {
			return nil, ErrInvalid
		}
		return passkeyUser{owner: owner, handle: handle, credentials: []webauthn.Credential{stored}}, nil
	}
	_, credential, err := s.passkey.ValidatePasskeyLogin(lookup, state, parsed)
	if err != nil || credential.Authenticator.CloneWarning {
		return nil, ErrInvalid
	}
	serialized, err := json.Marshal(credential)
	if err != nil {
		return nil, fmt.Errorf("encode verified passkey: %w", err)
	}
	updated, err := query.WhereEq("version", record.Version).Update(ctx, db.Values{
		"credential": string(serialized), "version": record.Version + 1,
	})
	if err != nil {
		return nil, fmt.Errorf("update verified passkey: %w", err)
	}
	if updated != 1 {
		return nil, ErrInvalid
	}
	return owner, nil
}

func passkeyHandle(ctx context.Context, userID int64) ([]byte, error) {
	encoded, err := db.Table("passwordless_passkey_users").WhereEq("user_id", userID).Value[string](ctx, "handle")
	if err != nil {
		return nil, fmt.Errorf("lookup passkey user handle: %w", err)
	}
	handle, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(handle) != 32 {
		return nil, fmt.Errorf("malformed stored passkey user handle")
	}
	return handle, nil
}

func readCredential(body io.Reader) ([]byte, error) {
	if body == nil {
		return nil, ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(body, maxCredentialBody+1))
	if err != nil || len(data) > maxCredentialBody {
		return nil, ErrInvalid
	}
	return data, nil
}
