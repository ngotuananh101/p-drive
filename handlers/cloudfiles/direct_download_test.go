package cloudfiles

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"app/services/cloudstorage"
)

func TestDecodeConnectionUpdateAcceptsDirectDownloadBoolean(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{`true`, true},
		{`false`, false},
	} {
		input, err := decodeConnectionUpdate(map[string]json.RawMessage{
			"name":            json.RawMessage(`"Files"`),
			"revision":        json.RawMessage(`"revision-token"`),
			"direct_download": json.RawMessage(tc.raw),
		})
		if err != nil {
			t.Fatal(err)
		}
		if input.DirectDownload == nil || *input.DirectDownload != tc.want {
			t.Fatalf("direct_download %s = %v, want %t", tc.raw, input.DirectDownload, tc.want)
		}
	}
}

func TestDecodeConnectionUpdateKeepsOmittedDirectDownloadDistinct(t *testing.T) {
	input, err := decodeConnectionUpdate(map[string]json.RawMessage{
		"name":     json.RawMessage(`"Files"`),
		"revision": json.RawMessage(`"revision-token"`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if input.DirectDownload != nil {
		t.Fatalf("omitted direct_download = %v, want nil", input.DirectDownload)
	}
}

func TestDecodeConnectionUpdateRejectsNonBooleanDirectDownload(t *testing.T) {
	for _, raw := range []string{`null`, `"true"`, `1`, `{}`, `[]`} {
		t.Run(raw, func(t *testing.T) {
			_, err := decodeConnectionUpdate(map[string]json.RawMessage{
				"name":            json.RawMessage(`"Files"`),
				"revision":        json.RawMessage(`"revision-token"`),
				"direct_download": json.RawMessage(raw),
			})
			var fieldErr connectionFieldError
			if !errors.As(err, &fieldErr) || string(fieldErr) != "direct_download" {
				t.Fatalf("err = %v, want direct_download field error", err)
			}
		})
	}
}

func TestUpdateConnectionEnablesDirectDownloadWithoutRotatingCredentials(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := legacyS3ConnectionRecord(t, cipher, 41, 7)
	oldPayload := storedS3Payload(t, cipher, record)
	store := &fakeConnectionStore{record: record}
	enabled := true
	summary, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 7, 41, updateInput(record, connectionUpdateRequest{
		Name: "Files", DirectDownload: &enabled,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if summary.DisplayName != "Files" {
		t.Fatalf("summary = %#v", summary)
	}
	if len(store.writes) != 1 || len(store.updateCalls) != 1 {
		t.Fatalf("writes = %d calls = %d", len(store.writes), len(store.updateCalls))
	}
	update := store.writes[0]
	if update.ExpectedRevision != record.revision() {
		t.Fatalf("expected revision = %q, want %q", update.ExpectedRevision, record.revision())
	}
	if update.Settings == nil || update.SealedPayload == nil {
		t.Fatalf("settings/payload were not rewritten: %#v", update)
	}
	var settings cloudstorage.S3Settings
	if err := json.Unmarshal([]byte(*update.Settings), &settings); err != nil {
		t.Fatal(err)
	}
	if !settings.DirectDownload {
		t.Fatalf("stored settings = %#v", settings)
	}
	payload := openedS3Payload(t, cipher, 41, update.SealedPayload)
	if payload.Settings != settings {
		t.Fatalf("payload settings = %#v, want %#v", payload.Settings, settings)
	}
	if payload.Credentials != oldPayload.Credentials {
		t.Fatalf("credentials changed: %#v", payload.Credentials)
	}
	// The pair written by the edit must open a download without a reload.
	location, direct, err := cloudstorage.PresignDownload(cipher, 41, *update.Settings, update.SealedPayload, nil, "folder/report.pdf", "report.pdf", time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	if err != nil || !direct || location == "" {
		t.Fatalf("presign after edit = %q, %t, %v", location, direct, err)
	}
}

func TestUpdateConnectionDirectDownloadKeepsTemporarySessionToken(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 40, 7, cloudstorage.S3Credentials{
		AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret", SessionToken: "temporary-token",
	})
	store := &fakeConnectionStore{record: record}
	enabled := true
	if _, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 7, 40, updateInput(record, connectionUpdateRequest{
		Name: "Files", DirectDownload: &enabled,
	})); err != nil {
		t.Fatal(err)
	}
	payload := openedS3Payload(t, cipher, 40, store.writes[0].SealedPayload)
	if payload.Credentials.SessionToken != "temporary-token" {
		t.Fatalf("session token was dropped: %#v", payload.Credentials)
	}
}

func TestUpdateConnectionDisablesDirectDownloadExplicitly(t *testing.T) {
	cipher := testConnectionCipher(t)
	settings := testS3Settings()
	settings.DirectDownload = true
	record := testS3ConnectionRecordWithSettings(t, cipher, 42, 7, settings, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	store := &fakeConnectionStore{record: record}
	disabled := false
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 7, 42, updateInput(record, connectionUpdateRequest{
		Name: "Files", DirectDownload: &disabled,
	}))
	if err != nil {
		t.Fatal(err)
	}
	update := store.writes[0]
	if update.Settings == nil {
		t.Fatal("settings were not rewritten")
	}
	var stored cloudstorage.S3Settings
	if err := json.Unmarshal([]byte(*update.Settings), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.DirectDownload {
		t.Fatalf("stored settings = %#v", stored)
	}
	if payload := openedS3Payload(t, cipher, 42, update.SealedPayload); payload.Settings.DirectDownload {
		t.Fatalf("payload settings = %#v", payload.Settings)
	}
}

func TestUpdateConnectionOmittedDirectDownloadLeavesSettingsAlone(t *testing.T) {
	cipher := testConnectionCipher(t)
	settings := testS3Settings()
	settings.DirectDownload = true
	record := testS3ConnectionRecordWithSettings(t, cipher, 43, 7, settings, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	store := &fakeConnectionStore{record: record}
	if _, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 7, 43, updateInput(record, connectionUpdateRequest{Name: "Renamed"})); err != nil {
		t.Fatal(err)
	}
	update := store.writes[0]
	if update.Settings != nil || update.SealedPayload != nil {
		t.Fatalf("omitted direct_download rewrote settings: %#v", update)
	}
	if payload := storedS3Payload(t, cipher, record); !payload.Settings.DirectDownload {
		t.Fatalf("stored settings were not left alone: %#v", payload.Settings)
	}
}

func TestUpdateConnectionCombinesDirectDownloadWithCredentialRotation(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := legacyS3ConnectionRecord(t, cipher, 44, 7)
	store := &fakeConnectionStore{record: record}
	verifiers := &verifierRecorder{}
	enabled := true
	access, secret := "AKIANEWACCESSKEY0001", "new-secret"
	if _, err := updateConnection(t.Context(), store, verifiers.factory, cipher, 7, 44, updateInput(record, connectionUpdateRequest{
		Name: "Files", AccessKey: &access, SecretKey: &secret, DirectDownload: &enabled,
	})); err != nil {
		t.Fatal(err)
	}
	if verifiers.calls != 1 {
		t.Fatalf("verifications = %d", verifiers.calls)
	}
	update := store.writes[0]
	var settings cloudstorage.S3Settings
	if err := json.Unmarshal([]byte(*update.Settings), &settings); err != nil {
		t.Fatal(err)
	}
	payload := openedS3Payload(t, cipher, 44, update.SealedPayload)
	if !settings.DirectDownload || payload.Settings != settings {
		t.Fatalf("settings = %#v payload = %#v", settings, payload)
	}
	if payload.Credentials != (cloudstorage.S3Credentials{AccessKeyID: access, SecretAccessKey: secret}) {
		t.Fatalf("payload credentials = %#v", payload.Credentials)
	}
}

func TestUpdateConnectionRejectsDirectDownloadForOtherProviders(t *testing.T) {
	store := &fakeConnectionStore{record: connectionRecord{ID: 45, UserID: 8, Provider: "google", DisplayName: "Drive", Status: "active", UpdatedAt: time.Now()}}
	enabled := true
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), nil, 8, 45, updateInput(store.record, connectionUpdateRequest{
		Name: "Drive", DirectDownload: &enabled,
	}))
	var fieldErr connectionFieldError
	if !errors.As(err, &fieldErr) || string(fieldErr) != "direct_download" {
		t.Fatalf("err = %v, want direct_download field error", err)
	}
	if len(store.updateCalls) != 0 {
		t.Fatal("OAuth connection was written")
	}
}

func TestUpdateConnectionDirectDownloadRequiresReadableCredentials(t *testing.T) {
	enabled := true
	record := connectionRecord{
		ID: 46, UserID: 1, Provider: "s3", DisplayName: "Files", Status: "active",
		Settings:         `{"bucket":"files-bucket","direct_download":true}`,
		EncryptedPayload: []byte("not-a-valid-envelope"),
	}
	store := &fakeConnectionStore{record: record}
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), testConnectionCipher(t), 1, 46, updateInput(record, connectionUpdateRequest{
		Name: "Files", DirectDownload: &enabled,
	}))
	if !errors.Is(err, errConnectionUnreadable) {
		t.Fatalf("err = %v, want unreadable", err)
	}
	if len(store.updateCalls) != 0 {
		t.Fatal("unreadable connection was written")
	}
}

func TestUpdateConnectionDirectDownloadRequiresEncryption(t *testing.T) {
	enabled := true
	record := connectionRecord{
		ID: 47, UserID: 1, Provider: "s3", DisplayName: "Files", Status: "active",
		Settings:         `{"bucket":"files-bucket","direct_download":true}`,
		EncryptedPayload: []byte("sealed"),
	}
	store := &fakeConnectionStore{record: record}
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), nil, 1, 47, updateInput(record, connectionUpdateRequest{
		Name: "Files", DirectDownload: &enabled,
	}))
	if !errors.Is(err, errConnectionUnavailable) {
		t.Fatalf("err = %v, want unavailable", err)
	}
	if len(store.updateCalls) != 0 {
		t.Fatal("connection without encryption was written")
	}
}

func TestUpdateConnectionDirectDownloadRejectsStaleRevision(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := legacyS3ConnectionRecord(t, cipher, 48, 7)
	store := &fakeConnectionStore{record: record}
	stale := record.revision()
	store.record.DisplayName = "Changed elsewhere"
	enabled := true
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 7, 48, connectionUpdateRequest{
		Name: "Files", DirectDownload: &enabled, Revision: stale,
	})
	if !errors.Is(err, errConnectionConflict) {
		t.Fatalf("err = %v, want conflict", err)
	}
	if len(store.updateCalls) != 0 {
		t.Fatal("stale dialog wrote state")
	}
}

func TestEditConnectionDetailsReturnsDirectDownloadFlag(t *testing.T) {
	cipher := testConnectionCipher(t)
	credentials := cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"}
	for _, tc := range []struct {
		name       string
		direct     bool
		legacyJSON bool
	}{
		{name: "legacy omitted", direct: false, legacyJSON: true},
		{name: "explicit false", direct: false},
		{name: "enabled", direct: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := testS3Settings()
			settings.DirectDownload = tc.direct
			record := testS3ConnectionRecordWithSettings(t, cipher, 49, 4, settings, credentials)
			if tc.legacyJSON {
				record.Settings = strings.Replace(record.Settings, `"direct_download":false,`, "", 1)
				record.Settings = strings.Replace(record.Settings, `,"direct_download":false`, "", 1)
			}
			details, err := editConnectionDetails(t.Context(), &fakeConnectionStore{record: record}, cipher, 4, 49)
			if err != nil {
				t.Fatal(err)
			}
			if details.S3 == nil || details.S3.DirectDownload != tc.direct {
				t.Fatalf("s3 details = %#v, want direct_download %t", details.S3, tc.direct)
			}
			data, err := json.Marshal(details)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(data, []byte(`"direct_download":`)) {
				t.Fatalf("edit payload has no direct_download: %s", data)
			}
		})
	}
}

func TestDirectDownloadRedirectsOptedInS3File(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	cipher := testConnectionCipher(t)
	settings := testS3Settings()
	settings.DirectDownload = true
	row := directDownloadRow(t, cipher, 51, settings, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	row.Name = "quarterly report.pdf"
	row.ProviderRef = "folder/quarterly report.pdf"

	res, direct, err := directDownload(row, cipher, now)
	if err != nil || !direct {
		t.Fatalf("directDownload = %v, %t, %v", res, direct, err)
	}
	if res.Status != 302 || len(res.Body) != 0 {
		t.Fatalf("status = %d body = %q", res.Status, res.Body)
	}
	for key, want := range map[string]string{
		"Cache-Control":   "no-store",
		"Referrer-Policy": "no-referrer",
	} {
		if got := res.Header.Get(key); got != want {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
	location := res.Header.Get("Location")
	link, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	if link.Scheme != "https" || link.Host != "files-bucket.s3.us-east-1.amazonaws.com" || link.EscapedPath() != "/folder/quarterly%20report.pdf" {
		t.Fatalf("location = %s", location)
	}
	query := link.Query()
	if got := query.Get("X-Amz-Expires"); got != "600" {
		t.Fatalf("expires = %q, want 600", got)
	}
	if got := query.Get("response-content-disposition"); got != `attachment; filename="quarterly report.pdf"` {
		t.Fatalf("disposition = %q", got)
	}
	if !strings.Contains(query.Get("X-Amz-Credential"), "/20261209/us-east-1/s3/aws4_request") {
		t.Fatalf("credential scope = %q", query.Get("X-Amz-Credential"))
	}
	if strings.Contains(location, "old-secret") {
		t.Fatal("secret appeared in the redirect")
	}
}

func TestDirectDownloadStopsAtCredentialExpiry(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	cipher := testConnectionCipher(t)
	settings := testS3Settings()
	settings.DirectDownload = true
	row := directDownloadRow(t, cipher, 52, settings, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	row.ExpiresAt = timePointer(now.Add(42 * time.Second))

	res, direct, err := directDownload(row, cipher, now)
	if err != nil || !direct {
		t.Fatalf("directDownload = %v, %t, %v", res, direct, err)
	}
	link, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if got := link.Query().Get("X-Amz-Expires"); got != "42" {
		t.Fatalf("expires = %q, want 42", got)
	}
}

func TestDirectDownloadLeavesDisabledLegacyAndNonS3OnProxyPath(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	cipher := testConnectionCipher(t)
	credentials := cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"}

	legacySettings := testS3Settings()
	legacy := directDownloadRow(t, cipher, 53, legacySettings, credentials)
	legacy.Settings = strings.Replace(legacy.Settings, `"direct_download":false,`, "", 1)
	legacy.Settings = strings.Replace(legacy.Settings, `,"direct_download":false`, "", 1)

	disabled := directDownloadRow(t, cipher, 54, testS3Settings(), credentials)

	other := directDownloadRow(t, cipher, 55, testS3Settings(), credentials)
	other.Provider = "google"

	for name, row := range map[string]contentItem{"legacy": legacy, "disabled": disabled, "other provider": other} {
		t.Run(name, func(t *testing.T) {
			res, direct, err := directDownload(row, cipher, now)
			if err != nil || direct || res != nil {
				t.Fatalf("directDownload = %v, %t, %v, want proxy path", res, direct, err)
			}
		})
	}
}

func TestDirectDownloadExpiredCredentialsFailSafely(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	cipher := testConnectionCipher(t)
	settings := testS3Settings()
	settings.DirectDownload = true
	row := directDownloadRow(t, cipher, 56, settings, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	row.ExpiresAt = timePointer(now.Add(-time.Second))

	res, direct, err := directDownload(row, cipher, now)
	if !errors.Is(err, cloudstorage.ErrReconnect) || !direct || res != nil {
		t.Fatalf("directDownload = %v, %t, %v, want reconnect failure", res, direct, err)
	}
	failure := contentFailure(err)
	if failure.Status != 409 {
		t.Fatalf("status = %d, want 409", failure.Status)
	}
	if location := failure.Header.Get("Location"); location != "" {
		t.Fatalf("failure leaked a location: %s", location)
	}
	if bytes.Contains(failure.Body, []byte("X-Amz")) || bytes.Contains(failure.Body, []byte("old-secret")) {
		t.Fatalf("failure leaked signing data: %s", failure.Body)
	}
}

func TestDirectDownloadSigningFailureLeaksNoLink(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	cipher := testConnectionCipher(t)
	settings := testS3Settings()
	settings.DirectDownload = true
	row := directDownloadRow(t, cipher, 57, settings, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	row.ProviderRef = "../escape"

	res, direct, err := directDownload(row, cipher, now)
	if err == nil || !direct || res != nil {
		t.Fatalf("directDownload = %v, %t, %v, want safe failure", res, direct, err)
	}
	failure := contentFailure(err)
	if failure.Status != 502 {
		t.Fatalf("status = %d, want generic bad gateway", failure.Status)
	}
	if location := failure.Header.Get("Location"); location != "" {
		t.Fatalf("failure leaked a location: %s", location)
	}
	if bytes.Contains(failure.Body, []byte("X-Amz")) || bytes.Contains(failure.Body, []byte("escape")) {
		t.Fatalf("failure leaked the object or link: %s", failure.Body)
	}
}

func legacyS3ConnectionRecord(t *testing.T, cipher *cloudstorage.CredentialCipher, id, owner int64) connectionRecord {
	t.Helper()
	record := testS3ConnectionRecord(t, cipher, id, owner, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	record.Settings = strings.Replace(record.Settings, `"direct_download":false,`, "", 1)
	record.Settings = strings.Replace(record.Settings, `,"direct_download":false`, "", 1)
	return record
}

func storedS3Payload(t *testing.T, cipher *cloudstorage.CredentialCipher, record connectionRecord) cloudstorage.S3CredentialPayload {
	t.Helper()
	return openedS3Payload(t, cipher, record.ID, record.EncryptedPayload)
}

func openedS3Payload(t *testing.T, cipher *cloudstorage.CredentialCipher, connectionID int64, sealed []byte) cloudstorage.S3CredentialPayload {
	t.Helper()
	plaintext, err := cipher.Open(connectionID, "s3", sealed)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(plaintext)
	var payload cloudstorage.S3CredentialPayload
	if err := json.Unmarshal(plaintext, &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func directDownloadRow(t *testing.T, cipher *cloudstorage.CredentialCipher, connectionID int64, settings cloudstorage.S3Settings, credentials cloudstorage.S3Credentials) contentItem {
	t.Helper()
	payload, err := json.Marshal(cloudstorage.S3CredentialPayload{Settings: settings, Credentials: credentials})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := cipher.Seal(connectionID, "s3", payload)
	if err != nil {
		t.Fatal(err)
	}
	settingsJSON, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	return contentItem{
		ID: 1, ConnectionID: connectionID, Kind: "file", Name: "report.pdf",
		Provider: "s3", Status: "active", ProviderRef: "folder/report.pdf",
		Settings: string(settingsJSON), EncryptedPayload: sealed,
	}
}
