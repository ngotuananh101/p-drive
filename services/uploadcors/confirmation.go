package uploadcors

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

const (
	// ConfirmationTTL keeps the approval to one bucket change short-lived.
	ConfirmationTTL = 5 * time.Minute

	confirmationVersion  = 1
	maxConfirmationBytes = 4096
)

type confirmation struct {
	UserID       int64
	ConnectionID int64
	Origin       string
	Destination  string
	RulesDigest  string
	IssuedAt     time.Time
	ExpiresAt    time.Time
}

type confirmationClaims struct {
	Version      int    `json:"v"`
	UserID       int64  `json:"u"`
	ConnectionID int64  `json:"c"`
	Origin       string `json:"o"`
	Destination  string `json:"d"`
	RulesDigest  string `json:"r"`
	IssuedAt     int64  `json:"i"`
	ExpiresAt    int64  `json:"e"`
}

func signConfirmation(key []byte, claims confirmation) (string, error) {
	if len(key) == 0 {
		return "", ErrConfirmationUnavailable
	}
	if claims.UserID <= 0 || claims.ConnectionID <= 0 || claims.Origin == "" ||
		claims.Destination == "" || claims.RulesDigest == "" ||
		claims.IssuedAt.IsZero() || !claims.ExpiresAt.After(claims.IssuedAt) {
		return "", ErrConfirmationInvalid
	}
	payload, err := json.Marshal(confirmationClaims{
		Version:      confirmationVersion,
		UserID:       claims.UserID,
		ConnectionID: claims.ConnectionID,
		Origin:       claims.Origin,
		Destination:  claims.Destination,
		RulesDigest:  claims.RulesDigest,
		IssuedAt:     claims.IssuedAt.UTC().Unix(),
		ExpiresAt:    claims.ExpiresAt.UTC().Unix(),
	})
	if err != nil {
		return "", ErrConfirmationInvalid
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)

	return base64.RawURLEncoding.EncodeToString(payload) + "." +
		base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func verifyConfirmation(key []byte, token string, now time.Time) (confirmation, error) {
	if len(key) == 0 {
		return confirmation{}, ErrConfirmationUnavailable
	}
	if token == "" || len(token) > maxConfirmationBytes {
		return confirmation{}, ErrConfirmationInvalid
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return confirmation{}, ErrConfirmationInvalid
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || len(payload) == 0 {
		return confirmation{}, ErrConfirmationInvalid
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(signature) != sha256.Size {
		return confirmation{}, ErrConfirmationInvalid
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	if !hmac.Equal(mac.Sum(nil), signature) {
		return confirmation{}, ErrConfirmationInvalid
	}
	var claims confirmationClaims
	if json.Unmarshal(payload, &claims) != nil || claims.Version != confirmationVersion ||
		claims.UserID <= 0 || claims.ConnectionID <= 0 || claims.Origin == "" ||
		claims.Destination == "" || claims.RulesDigest == "" || claims.ExpiresAt <= claims.IssuedAt {
		return confirmation{}, ErrConfirmationInvalid
	}
	verified := confirmation{
		UserID:       claims.UserID,
		ConnectionID: claims.ConnectionID,
		Origin:       claims.Origin,
		Destination:  claims.Destination,
		RulesDigest:  claims.RulesDigest,
		IssuedAt:     time.Unix(claims.IssuedAt, 0).UTC(),
		ExpiresAt:    time.Unix(claims.ExpiresAt, 0).UTC(),
	}
	if !now.Before(verified.ExpiresAt) {
		return confirmation{}, ErrConfirmationExpired
	}
	if now.Before(verified.IssuedAt) {
		return confirmation{}, ErrConfirmationInvalid
	}

	return verified, nil
}
