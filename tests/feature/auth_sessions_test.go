package feature_test

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/laraveltest"
	"go.laravel.com/mail"
	"go.laravel.com/mailtest"

	"app/database/factories"
	"app/mails"
	"app/tests"
)

const emailRequest = "/auth/email/request"
const emailVerify = "/auth/email/verify"

func TestOwnerSignsInWithBrowserBoundSingleUseEmailCode(t *testing.T) {
	client := tests.New(t)
	owner := client.Create(factories.User.State(factories.Unverified))
	emails := mailtest.New(client)
	client.PostJSON(emailRequest, map[string]string{"email": "other@example.net"}).AssertStatus(202)
	emails.AssertNothingSent()

	client.PostJSON(emailRequest, map[string]string{"email": owner.Email}).AssertStatus(202).AssertGuest()
	emails.AssertSent(func(_ mails.LoginCode, message *mail.Email) bool { return message.HasTo(owner.Email) })
	code := emails.Sent[mails.LoginCode]()[0].Mailable.Code
	input := map[string]string{"code": code}
	client.PostJSON(emailRequest, map[string]string{"email": owner.Email}).AssertStatus(202)
	emails.AssertSentTimes[mails.LoginCode](1)
	client.NewBrowser().PostJSON(emailVerify, input).AssertUnauthorized().AssertGuest()
	client.PostJSON(emailVerify, input).AssertOK().AssertAuthenticatedAs(&owner)
	client.GetJSON("/auth/session").AssertJSONPath("user.email", owner.Email).AssertJSONMissingPath("user.password")
	client.PostJSON(emailVerify, input).AssertUnauthorized()
	client.DeleteJSON("/auth/session", nil).AssertStatus(204).AssertGuest()
}

func TestEmailCodeExpiresAndLocksAfterFiveWrongAttempts(t *testing.T) {
	client := tests.New(t)
	owner := client.Create(factories.User)
	emails := mailtest.New(client)
	request := map[string]string{"email": owner.Email}
	client.PostJSON(emailRequest, request).AssertStatus(202)
	code := emails.Sent[mails.LoginCode]()[0].Mailable.Code
	wrong := "123456"
	if wrong == code {
		wrong = "234567"
	}
	for range 5 {
		client.PostJSON(emailVerify, map[string]string{"code": wrong}).AssertUnauthorized()
	}
	client.PostJSON(emailVerify, map[string]string{"code": code}).AssertUnauthorized().AssertGuest()
	client.Travel(time.Minute + time.Second)
	client.PostJSON(emailRequest, request).AssertStatus(202)
	code = emails.Sent[mails.LoginCode]()[1].Mailable.Code
	client.Travel(6 * time.Minute)
	client.PostJSON(emailVerify, map[string]string{"code": code}).AssertUnauthorized().AssertGuest()
}

func TestOwnerCanEnrollTOTPAndEmailThenNeedsSecondProof(t *testing.T) {
	client := tests.New(t)
	owner := client.Create(factories.User)
	emails := mailtest.New(client)
	client.PostJSON("/auth/settings/totp/start", nil).AssertUnauthorized()
	client.ActingAs(&owner).PostJSON("/auth/settings/totp/start", nil).AssertForbidden()
	client.PostJSON(emailRequest, map[string]string{"email": owner.Email}).AssertStatus(202)
	code := emails.Sent[mails.LoginCode]()[0].Mailable.Code
	client.PostJSON(emailVerify, map[string]string{"code": code}).AssertAuthenticatedAs(&owner)
	enrollment := client.PostJSON("/auth/settings/totp/start", nil).AssertOK().JSON[struct {
		Secret string `json:"secret"`
	}]()
	now := date.Now(client.Context())
	client.PostJSON("/auth/settings/totp/confirm", map[string]string{"code": authenticatorCode(t, enrollment.Secret, now)}).AssertOK()
	client.DeleteJSON("/auth/session", nil).AssertStatus(204)
	client.Travel(75 * time.Second)
	client.PostJSON(emailRequest, map[string]string{"email": owner.Email}).AssertStatus(202)
	code = emails.Sent[mails.LoginCode]()[1].Mailable.Code
	client.PostJSON(emailVerify, map[string]string{"code": code}).AssertStatus(202).AssertJSONPath("status", "totp_required").AssertGuest()
	totp := authenticatorCode(t, enrollment.Secret, date.Now(client.Context()))
	client.NewBrowser().PostJSON("/auth/totp/verify", map[string]string{"code": totp}).AssertUnauthorized()
	client.PostJSON("/auth/totp/verify", map[string]string{"code": totp}).AssertOK().AssertAuthenticatedAs(&owner)
	client.PostJSON("/auth/totp/verify", map[string]string{"code": totp}).AssertUnauthorized()
}

func TestUnconfiguredAuthProvidersAndGuestSetupAreRejected(t *testing.T) {
	client := tests.New(t, laraveltest.Env(map[string]string{
		"GOOGLE_CLIENT_ID": "", "GOOGLE_CLIENT_SECRET": "", "GOOGLE_REDIRECT_URL": "",
		"PASSKEY_RP_ID": "", "PASSKEY_ORIGINS": "",
	}))
	client.GetJSON("/auth/session").AssertOK().
		AssertJSONPath("google_enabled", false).AssertJSONPath("passkey_enabled", false)
	for _, method := range []string{"google", "passkey"} {
		client.PostJSON("/auth/"+method+"/start", nil).AssertStatus(503).AssertGuest()
	}
	client.PostJSON("/auth/settings/passkey/start", nil).AssertUnauthorized()
	client.PostJSON("/auth/settings/google/start", nil).AssertStatus(404)
	client.GetJSON("/auth/google/callback?state=unbound&code=unbound").AssertStatus(503).AssertGuest()
}

func authenticatorCode(t *testing.T, secret string, now time.Time) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	hash := hmac.New(sha1.New, key)
	hash.Write(binary.BigEndian.AppendUint64(nil, uint64(now.Unix()/30)))
	mac := hash.Sum(nil)
	offset := mac[len(mac)-1] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(mac[offset:])&0x7fffffff)%1000000)
}
