package cloudfiles

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"app/services/cloudstorage"
	"app/services/uploads"
)

func TestConnectionRecordOwnershipPredicate(t *testing.T) {
	record := connectionRecord{UserID: 7}
	if !record.ownedBy(7) {
		t.Fatal("owner was denied")
	}
	for _, userID := range []int64{0, 8} {
		if record.ownedBy(userID) {
			t.Fatalf("user %d was treated as the owner", userID)
		}
	}
}

func TestConnectionRevisionCoversFullPersistedState(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 0, 0, 123456000, time.UTC)
	base := connectionRecord{
		ID: 1, UserID: 2, Provider: "s3", IdentityKey: "s3:files",
		DisplayName: "Files", Status: "active", Settings: `{"bucket":"files"}`,
		EncryptedPayload: []byte("sealed-material"), UpdatedAt: now,
		CredentialUpdatedAt: timePointer(now.Add(time.Minute)),
	}
	revision := base.revision()
	if revision == "" {
		t.Fatal("empty revision")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(revision)
	if err != nil || len(decoded) != 32 {
		t.Fatalf("revision = %q, impossible digest", revision)
	}
	if strings.Contains(revision, "sealed-material") {
		t.Fatalf("revision exposed payload: %q", revision)
	}

	mutations := []struct {
		name   string
		mutate func(*connectionRecord)
	}{
		{"id", func(r *connectionRecord) { r.ID++ }},
		{"owner", func(r *connectionRecord) { r.UserID++ }},
		{"provider", func(r *connectionRecord) { r.Provider = "google" }},
		{"identity", func(r *connectionRecord) { r.IdentityKey = "other" }},
		{"name", func(r *connectionRecord) { r.DisplayName = "Other" }},
		{"status", func(r *connectionRecord) { r.Status = "disconnecting" }},
		{"settings", func(r *connectionRecord) { r.Settings = `{"bucket":"other"}` }},
		{"payload", func(r *connectionRecord) { r.EncryptedPayload = []byte("other") }},
		{"expiry", func(r *connectionRecord) { r.ExpiresAt = timePointer(now.Add(time.Hour)) }},
		{"updated at", func(r *connectionRecord) { r.UpdatedAt = now.Add(time.Second) }},
		{"credential updated at", func(r *connectionRecord) { r.CredentialUpdatedAt = nil }},
	}
	for _, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			changed := base
			mutation.mutate(&changed)
			if changed.revision() == revision {
				t.Fatal("revision ignored a relevant state change")
			}
		})
	}
}

func TestConnectionRevisionCanonicalizesTimestampsToUTC(t *testing.T) {
	instant := time.Date(2026, 12, 8, 9, 0, 0, 123456000, time.UTC)
	local := instant.In(time.FixedZone("UTC+7", 7*60*60))
	base := connectionRecord{
		UpdatedAt: instant, ExpiresAt: &local, CredentialUpdatedAt: &local,
	}
	same := connectionRecord{
		UpdatedAt: local, ExpiresAt: timePointer(instant), CredentialUpdatedAt: timePointer(instant),
	}
	if base.revision() != same.revision() {
		t.Fatal("revision changed with timestamp location")
	}
}

func TestConnectionStateMatchesExpectedRevision(t *testing.T) {
	current := connectionRecord{
		ID: 7, UserID: 3, Provider: "google", DisplayName: "Drive",
		Status: "active", EncryptedPayload: []byte("sealed"),
		UpdatedAt: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC),
	}
	revision := current.revision()
	if !matchesExpectedState(current, connectionUpdate{ExpectedRevision: revision}) {
		t.Fatal("matching revision was rejected")
	}
	if matchesExpectedState(current, connectionUpdate{}) {
		t.Fatal("missing revision was accepted")
	}
	if matchesExpectedState(current, connectionUpdate{ExpectedRevision: "stale"}) {
		t.Fatal("stale revision was accepted")
	}
	current.DisplayName = "Changed"
	if matchesExpectedState(current, connectionUpdate{ExpectedRevision: revision}) {
		t.Fatal("changed state was accepted")
	}
}

func TestDecodeConnectionUpdateAcceptsOnlyEditableFields(t *testing.T) {
	input, err := decodeConnectionUpdate(map[string]json.RawMessage{
		"name":       json.RawMessage(`"  Files  "`),
		"access_key": json.RawMessage(`"AKIAEXAMPLE"`),
		"secret_key": json.RawMessage(`"secret"`),
		"revision":   json.RawMessage(`"revision-token"`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if input.Name != "  Files  " || input.AccessKey == nil || *input.AccessKey != "AKIAEXAMPLE" || input.SecretKey == nil || *input.SecretKey != "secret" || input.Revision != "revision-token" {
		t.Fatalf("input = %#v", input)
	}
}

func TestDecodeConnectionUpdateRejectsEveryImmutableField(t *testing.T) {
	for _, field := range []string{
		"provider", "endpoint", "bucket", "region", "addressing_style", "skip_tls_verify",
		"access_key_id", "secret_access_key", "session_token", "identity_key", "connection_id",
	} {
		t.Run(field, func(t *testing.T) {
			_, err := decodeConnectionUpdate(map[string]json.RawMessage{
				"name": json.RawMessage(`"Files"`),
				field:  json.RawMessage(`"changed"`),
			})
			var fieldErr connectionFieldError
			if !errors.As(err, &fieldErr) {
				t.Fatalf("err = %v, want field error", err)
			}
			if got := string(fieldErr); got != field {
				t.Fatalf("field = %q, want %q", got, field)
			}
		})
	}
}

func TestDecodeConnectionUpdateRejectsUnknownField(t *testing.T) {
	_, err := decodeConnectionUpdate(map[string]json.RawMessage{
		"name":       json.RawMessage(`"Files"`),
		"revision":   json.RawMessage(`"revision-token"`),
		"unexpected": json.RawMessage(`true`),
	})
	var fieldErr connectionFieldError
	if !errors.As(err, &fieldErr) || string(fieldErr) != "unexpected" {
		t.Fatalf("err = %v", err)
	}
}

func TestValidateConnectionUpdateTrimsAndBoundsName(t *testing.T) {
	plan, err := validateConnectionUpdate(connectionUpdateRequest{Name: "  Files  ", Revision: "revision-token"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Name != "Files" || plan.Revision != "revision-token" {
		t.Fatalf("plan = %#v", plan)
	}

	for _, name := range []string{"", "   ", strings.Repeat("a", 101), "line\nbreak", "nul\x00byte"} {
		_, err := validateConnectionUpdate(connectionUpdateRequest{Name: name, Revision: "revision-token"})
		var fieldErr connectionFieldError
		if !errors.As(err, &fieldErr) || string(fieldErr) != "name" {
			t.Fatalf("name %q error = %v, want name field error", name, err)
		}
	}

	invalidUTF8 := string([]byte{0xff})
	if _, err := validateConnectionUpdate(connectionUpdateRequest{Name: invalidUTF8, Revision: "revision-token"}); err == nil {
		t.Fatal("invalid UTF-8 name was accepted")
	}
}

func TestValidateConnectionUpdateRequiresRevision(t *testing.T) {
	for _, revision := range []string{"", "   ", strings.Repeat("r", 129)} {
		_, err := validateConnectionUpdate(connectionUpdateRequest{Name: "Files", Revision: revision})
		var fieldErr connectionFieldError
		if !errors.As(err, &fieldErr) || string(fieldErr) != "revision" {
			t.Fatalf("revision %q error = %v, want revision field error", revision, err)
		}
	}
}

func TestValidateConnectionUpdateRequiresBothOrNeitherCredential(t *testing.T) {
	access := "AKIAEXAMPLE"
	secret := "secret"
	empty := ""

	cases := []struct {
		name       string
		access     *string
		secret     *string
		wantRotate bool
		wantField  string
	}{
		{name: "absent", wantRotate: false},
		{name: "blank", access: &empty, secret: &empty, wantRotate: false},
		{name: "access only", access: &access, wantField: "secret_key"},
		{name: "secret only", secret: &secret, wantField: "access_key"},
		{name: "access with blank secret", access: &access, secret: &empty, wantField: "secret_key"},
		{name: "blank access with secret", access: &empty, secret: &secret, wantField: "access_key"},
		{name: "pair", access: &access, secret: &secret, wantRotate: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := validateConnectionUpdate(connectionUpdateRequest{Name: "Files", AccessKey: tc.access, SecretKey: tc.secret, Revision: "revision-token"})
			if tc.wantField != "" {
				var fieldErr connectionFieldError
				if !errors.As(err, &fieldErr) || string(fieldErr) != tc.wantField {
					t.Fatalf("err = %v, want field %q", err, tc.wantField)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if plan.Rotate != tc.wantRotate {
				t.Fatalf("rotate = %t, want %t", plan.Rotate, tc.wantRotate)
			}
		})
	}
}

func TestUpdateConnectionNameOnlyKeepsStoredCredentials(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	store := &fakeConnectionStore{record: connectionRecord{
		ID: 9, UserID: 3, Provider: "s3", DisplayName: "Old", Status: "active",
		EncryptedPayload: []byte("sealed"), UpdatedAt: now,
	}}
	summary, err := updateConnection(t.Context(), store, unexpectedVerifier(t), nil, 3, 9, updateInput(store.record, connectionUpdateRequest{Name: "  New name  "}))
	if err != nil {
		t.Fatal(err)
	}
	if summary.DisplayName != "New name" || summary.Provider != "s3" || summary.Status != "active" {
		t.Fatalf("summary = %#v", summary)
	}
	if len(store.writes) != 1 {
		t.Fatalf("writes = %d", len(store.writes))
	}
	update := store.writes[0]
	if update.SealedPayload != nil {
		t.Fatalf("name-only update rewrote credentials: %#v", update)
	}
	if update.ExpectedRevision != store.record.revision() {
		t.Fatalf("expected revision = %q", update.ExpectedRevision)
	}
}

func TestUpdateConnectionRejectsPartialCredentialPairWithoutWriting(t *testing.T) {
	store := &fakeConnectionStore{record: connectionRecord{ID: 4, UserID: 2, Provider: "s3", Status: "active"}}
	access := "AKIAEXAMPLE"
	for name, input := range map[string]connectionUpdateRequest{
		"access only": updateInput(store.record, connectionUpdateRequest{Name: "Files", AccessKey: &access}),
		"secret only": updateInput(store.record, connectionUpdateRequest{Name: "Files", SecretKey: &access}),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), nil, 2, 4, input)
			var fieldErr connectionFieldError
			if !errors.As(err, &fieldErr) {
				t.Fatalf("err = %v, want field error", err)
			}
			if len(store.updateCalls) != 0 {
				t.Fatal("partial pair was written")
			}
		})
	}
}

func TestUpdateConnectionRotatesPairedCredentialsAgainstStoredLocation(t *testing.T) {
	cipher := testConnectionCipher(t)
	old := cloudstorage.S3Credentials{AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "old-secret"}
	record := testS3ConnectionRecord(t, cipher, 11, 5, old)
	store := &fakeConnectionStore{record: record}
	verifiers := &verifierRecorder{}
	newAccess := "AKIANEWACCESSKEY0001"
	newSecret := "new-secret"
	summary, err := updateConnection(t.Context(), store, verifiers.factory, cipher, 5, 11, updateInput(record, connectionUpdateRequest{
		Name: "Renamed", AccessKey: &newAccess, SecretKey: &newSecret,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if summary.DisplayName != "Renamed" {
		t.Fatalf("summary = %#v", summary)
	}
	if verifiers.calls != 1 || verifiers.verifier == nil || !verifiers.verifier.called {
		t.Fatal("replacement credentials were not verified")
	}
	if verifiers.settings != testS3Settings() {
		t.Fatalf("verified settings = %#v", verifiers.settings)
	}
	if verifiers.credentials != (cloudstorage.S3Credentials{AccessKeyID: newAccess, SecretAccessKey: newSecret}) {
		t.Fatalf("verified credentials = %#v", verifiers.credentials)
	}
	if len(store.writes) != 1 {
		t.Fatalf("writes = %d", len(store.writes))
	}
	update := store.writes[0]
	if update.SealedPayload == nil || update.ExpectedRevision != record.revision() {
		t.Fatalf("rotation update = %#v", update)
	}
	plaintext, err := cipher.Open(11, "s3", update.SealedPayload)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(plaintext)
	var payload cloudstorage.S3CredentialPayload
	if err := json.Unmarshal(plaintext, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Settings != testS3Settings() {
		t.Fatalf("rotated settings = %#v", payload.Settings)
	}
	if payload.Credentials != (cloudstorage.S3Credentials{AccessKeyID: newAccess, SecretAccessKey: newSecret}) {
		t.Fatalf("rotated credentials = %#v", payload.Credentials)
	}
}

func TestUpdateConnectionPreservesExactPersistedS3Settings(t *testing.T) {
	cipher := testConnectionCipher(t)
	settings := cloudstorage.S3Settings{Bucket: "files-bucket", Region: "US-EAST-1", AddressingStyle: "path"}
	record := testS3ConnectionRecordWithSettings(t, cipher, 19, 5, settings, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	store := &fakeConnectionStore{record: record}
	verifiers := &verifierRecorder{}
	newAccess, newSecret := "AKIANEW", "new-secret"
	_, err := updateConnection(t.Context(), store, verifiers.factory, cipher, 5, 19, updateInput(record, connectionUpdateRequest{
		Name: "Files", AccessKey: &newAccess, SecretKey: &newSecret,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if verifiers.settings != settings {
		t.Fatalf("verification normalized settings: %#v", verifiers.settings)
	}
	plaintext, err := cipher.Open(19, "s3", store.writes[0].SealedPayload)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(plaintext)
	var payload cloudstorage.S3CredentialPayload
	if err := json.Unmarshal(plaintext, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Settings != settings {
		t.Fatalf("resealed settings = %#v, want exact %#v", payload.Settings, settings)
	}
}

func TestUpdateConnectionRejectsStaleRevisionBeforeProvider(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 26, 5, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	store := &fakeConnectionStore{record: record}
	stale := record.revision()
	store.record.DisplayName = "Changed elsewhere"
	newAccess, newSecret := "AKIANEW", "new-secret"
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 5, 26, connectionUpdateRequest{
		Name: "Files", AccessKey: &newAccess, SecretKey: &newSecret, Revision: stale,
	})
	if !errors.Is(err, errConnectionConflict) {
		t.Fatalf("err = %v, want conflict", err)
	}
	if len(store.updateCalls) != 0 || len(store.writes) != 0 {
		t.Fatal("stale dialog wrote state")
	}
	response := updateFailure(err)
	if response.Status != 409 || !bytes.Contains(response.Body, []byte(`"code":"conflict"`)) {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
}

func TestUpdateConnectionRejectsRacingWriterAfterVerification(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 27, 5, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	store := &fakeConnectionStore{record: record}
	verifiers := &verifierRecorder{verifier: &fakeVerifier{onVerify: func() {
		store.record.DisplayName = "Concurrent writer"
	}}}
	newAccess, newSecret := "AKIANEW", "new-secret"
	_, err := updateConnection(t.Context(), store, verifiers.factory, cipher, 5, 27, updateInput(record, connectionUpdateRequest{
		Name: "Files", AccessKey: &newAccess, SecretKey: &newSecret,
	}))
	if !errors.Is(err, errConnectionConflict) {
		t.Fatalf("err = %v, want conflict", err)
	}
	if !verifiers.verifier.called {
		t.Fatal("provider verification did not run")
	}
	if len(store.updateCalls) != 1 || len(store.writes) != 0 {
		t.Fatalf("attempts = %d writes = %d", len(store.updateCalls), len(store.writes))
	}
	if response := updateFailure(err); response.Status != 409 {
		t.Fatalf("status = %d", response.Status)
	}
}

func TestUpdateConnectionRejectsTemporaryCredentialRotation(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 28, 5, cloudstorage.S3Credentials{
		AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret", SessionToken: "temporary-token",
	})
	store := &fakeConnectionStore{record: record}
	newAccess, newSecret := "AKIANEW", "new-secret"
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 5, 28, updateInput(record, connectionUpdateRequest{
		Name: "Files", AccessKey: &newAccess, SecretKey: &newSecret,
	}))
	var fieldErr connectionFieldError
	if !errors.As(err, &fieldErr) || string(fieldErr) != "credentials" {
		t.Fatalf("err = %v", err)
	}
	if len(store.updateCalls) != 0 {
		t.Fatal("temporary credential rotation was written")
	}
}

func TestUpdateConnectionRejectsDisconnectingRotation(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 29, 5, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	record.Status = "disconnecting"
	store := &fakeConnectionStore{record: record}
	newAccess, newSecret := "AKIANEW", "new-secret"
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 5, 29, updateInput(record, connectionUpdateRequest{
		Name: "Files", AccessKey: &newAccess, SecretKey: &newSecret,
	}))
	if !errors.Is(err, errConnectionInactive) {
		t.Fatalf("err = %v, want inactive", err)
	}
	if len(store.updateCalls) != 0 {
		t.Fatal("disconnecting credential rotation was written")
	}
	response := updateFailure(err)
	if response.Status != 409 || !bytes.Contains(response.Body, []byte(`"code":"inactive"`)) {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
}

func TestUpdateConnectionVerificationFailureLeavesStateAndLeaksNothing(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 12, 6, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	store := &fakeConnectionStore{record: record}
	providerError := errors.New("provider said secret old-secret was rejected")
	verifiers := &verifierRecorder{verifier: &fakeVerifier{err: providerError}}
	newAccess := "AKIANEW"
	newSecret := "new-secret"
	_, err := updateConnection(t.Context(), store, verifiers.factory, cipher, 6, 12, updateInput(record, connectionUpdateRequest{
		Name: "Files", AccessKey: &newAccess, SecretKey: &newSecret,
	}))
	if !errors.Is(err, errCredentialVerification) {
		t.Fatalf("err = %v, want verification failure", err)
	}
	if len(store.updateCalls) != 0 {
		t.Fatal("failed verification wrote credentials")
	}
	response := updateFailure(err)
	if response.Status != 422 {
		t.Fatalf("status = %d", response.Status)
	}
	if !bytes.Contains(response.Body, []byte(`"field":"credentials"`)) {
		t.Fatalf("body = %s", response.Body)
	}
	if bytes.Contains(response.Body, []byte("old-secret")) || bytes.Contains(response.Body, []byte("provider said")) {
		t.Fatalf("provider error leaked: %s", response.Body)
	}
}

func TestUpdateConnectionRejectsOAuthCredentialRotation(t *testing.T) {
	store := &fakeConnectionStore{record: connectionRecord{ID: 15, UserID: 8, Provider: "google", Status: "active"}}
	access, secret := "token", "secret"
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), nil, 8, 15, updateInput(store.record, connectionUpdateRequest{
		Name: "Drive", AccessKey: &access, SecretKey: &secret,
	}))
	var fieldErr connectionFieldError
	if !errors.As(err, &fieldErr) || string(fieldErr) != "credentials" {
		t.Fatalf("err = %v", err)
	}
	if len(store.updateCalls) != 0 {
		t.Fatal("OAuth rotation was written")
	}
}

func TestUpdateConnectionNameOnlyWorksForOAuth(t *testing.T) {
	store := &fakeConnectionStore{record: connectionRecord{ID: 16, UserID: 8, Provider: "dropbox", DisplayName: "Old", Status: "active"}}
	summary, err := updateConnection(t.Context(), store, unexpectedVerifier(t), nil, 8, 16, updateInput(store.record, connectionUpdateRequest{Name: "New"}))
	if err != nil {
		t.Fatal(err)
	}
	if summary.DisplayName != "New" {
		t.Fatalf("summary = %#v", summary)
	}
}

func TestUpdateConnectionRejectsForeignOrMissingRecord(t *testing.T) {
	store := &fakeConnectionStore{record: connectionRecord{ID: 13, UserID: 1, Provider: "s3", Status: "active", UpdatedAt: time.Now()}}
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), nil, 2, 13, updateInput(store.record, connectionUpdateRequest{Name: "Files"}))
	if !errors.Is(err, errConnectionNotFound) {
		t.Fatalf("err = %v", err)
	}
	if len(store.updateCalls) != 0 {
		t.Fatal("foreign record was updated")
	}
}

func TestUpdateConnectionReportsConcurrentChangeAsConflict(t *testing.T) {
	store := &fakeConnectionStore{
		record:    connectionRecord{ID: 14, UserID: 1, Provider: "s3", DisplayName: "Old", Status: "active", UpdatedAt: time.Now()},
		updateErr: errConnectionConflict,
	}
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), nil, 1, 14, updateInput(store.record, connectionUpdateRequest{Name: "New"}))
	if !errors.Is(err, errConnectionConflict) {
		t.Fatalf("err = %v", err)
	}
	response := updateFailure(err)
	if response.Status != 409 || !bytes.Contains(response.Body, []byte(`"code":"conflict"`)) {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
}

func TestPublicConnectionSummaryExcludesCredentials(t *testing.T) {
	data, err := json.Marshal(connection{ID: 3, Provider: "s3", DisplayName: "Files", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	got := mapKeys(fields)
	slices.Sort(got)
	if !slices.Equal(got, []string{"display_name", "id", "provider", "status"}) {
		t.Fatalf("fields = %v", got)
	}
}

func TestEditConnectionDetailsReturnsFullAccessKeyWithoutSecrets(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 21, 4, cloudstorage.S3Credentials{
		AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
	})
	details, err := editConnectionDetails(t.Context(), &fakeConnectionStore{record: record}, cipher, 4, 21)
	if err != nil {
		t.Fatal(err)
	}
	if details.ID != 21 || details.DisplayName != "Files" || details.Provider != "s3" || details.Revision != record.revision() {
		t.Fatalf("details = %#v", details)
	}
	if details.S3 == nil {
		t.Fatal("S3 details missing")
	}
	if details.S3.AccessKeyID != "AKIAIOSFODNN7EXAMPLE" || details.S3.Endpoint != testS3Settings().Endpoint ||
		details.S3.Bucket != testS3Settings().Bucket || details.S3.Region != testS3Settings().Region || details.S3.TemporaryCredentials {
		t.Fatalf("s3 details = %#v", details.S3)
	}

	data, err := json.Marshal(details)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	got := mapKeys(fields)
	slices.Sort(got)
	if !slices.Equal(got, []string{"display_name", "id", "max_upload_bytes", "provider", "revision", "s3"}) {
		t.Fatalf("fields = %v", got)
	}
	var s3Fields map[string]json.RawMessage
	if err := json.Unmarshal(fields["s3"], &s3Fields); err != nil {
		t.Fatal(err)
	}
	got = mapKeys(s3Fields)
	slices.Sort(got)
	if !slices.Equal(got, []string{"access_key_id", "bucket", "direct_download", "direct_upload", "endpoint", "region", "temporary_credentials"}) {
		t.Fatalf("s3 fields = %v", got)
	}
	if bytes.Contains(data, []byte("wJalrXUtnFEMI")) || bytes.Contains(data, []byte("encrypted")) {
		t.Fatalf("secret leaked: %s", data)
	}
	if !bytes.Contains(fields["revision"], []byte(`"`)) {
		t.Fatalf("revision = %s", fields["revision"])
	}
}

func TestEditConnectionDetailsMarksTemporaryCredentials(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 30, 4, cloudstorage.S3Credentials{
		AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret", SessionToken: "temporary-token",
	})
	details, err := editConnectionDetails(t.Context(), &fakeConnectionStore{record: record}, cipher, 4, 30)
	if err != nil {
		t.Fatal(err)
	}
	if details.S3 == nil || !details.S3.TemporaryCredentials {
		t.Fatalf("temporary credentials not disclosed: %#v", details.S3)
	}
}

func TestEditConnectionDetailsMarksExpiredCredentialsTemporary(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 31, 4, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	record.ExpiresAt = timePointer(time.Now().Add(time.Hour))
	details, err := editConnectionDetails(t.Context(), &fakeConnectionStore{record: record}, cipher, 4, 31)
	if err != nil {
		t.Fatal(err)
	}
	if details.S3 == nil || !details.S3.TemporaryCredentials {
		t.Fatalf("expiring credentials not disclosed: %#v", details.S3)
	}
}

func TestUpdateConnectionRejectsExpiredTemporaryCredentialRotation(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 32, 5, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	record.ExpiresAt = timePointer(time.Now().Add(time.Hour))
	store := &fakeConnectionStore{record: record}
	newAccess, newSecret := "AKIANEW", "new-secret"
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 5, 32, updateInput(record, connectionUpdateRequest{
		Name: "Files", AccessKey: &newAccess, SecretKey: &newSecret,
	}))
	var fieldErr connectionFieldError
	if !errors.As(err, &fieldErr) || string(fieldErr) != "credentials" {
		t.Fatalf("err = %v", err)
	}
	if len(store.updateCalls) != 0 {
		t.Fatal("expired temporary credential rotation was written")
	}
}

func TestEditConnectionDetailsOmitsS3FieldsForOAuth(t *testing.T) {
	record := connectionRecord{
		ID: 22, UserID: 4, Provider: "google", DisplayName: "Drive", Status: "active",
		EncryptedPayload: []byte("sealed"), UpdatedAt: time.Now(),
	}
	details, err := editConnectionDetails(t.Context(), &fakeConnectionStore{record: record}, nil, 4, 22)
	if err != nil {
		t.Fatal(err)
	}
	if details.S3 != nil || details.Revision != record.revision() {
		t.Fatalf("details = %#v", details)
	}
	data, err := json.Marshal(details)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(`"s3"`)) || !bytes.Contains(data, []byte(`"revision"`)) {
		t.Fatalf("OAuth details serialized incorrectly: %s", data)
	}
}

func TestEditConnectionDetailsRejectsForeignRecord(t *testing.T) {
	store := &fakeConnectionStore{record: connectionRecord{ID: 23, UserID: 1, Provider: "s3"}}
	_, err := editConnectionDetails(t.Context(), store, nil, 2, 23)
	if !errors.Is(err, errConnectionNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestEditConnectionDetailsKeepsBasicDetailsForUnreadableConfig(t *testing.T) {
	record := connectionRecord{
		ID: 24, UserID: 1, Provider: "s3", DisplayName: "Files", Status: "active",
		Settings:         `{"bucket":"files","region":"us-east-1","endpoint":"https://s3.us-east-1.amazonaws.com","addressing_style":"virtual","skip_tls_verify":false}`,
		EncryptedPayload: []byte("not-a-valid-envelope"),
	}
	details, err := editConnectionDetails(t.Context(), &fakeConnectionStore{record: record}, testConnectionCipher(t), 1, 24)
	if err != nil {
		t.Fatalf("basic details were rejected: %v", err)
	}
	if details.ID != 24 || details.DisplayName != "Files" || details.Provider != "s3" || details.Revision != record.revision() || details.DetailStatus != "unreadable" || details.S3 != nil {
		t.Fatalf("details = %#v", details)
	}
	data, err := json.Marshal(details)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	got := mapKeys(fields)
	slices.Sort(got)
	if !slices.Equal(got, []string{"detail_status", "display_name", "id", "max_upload_bytes", "provider", "revision"}) {
		t.Fatalf("fields = %v", got)
	}
	if bytes.Contains(data, []byte("not-a-valid-envelope")) || bytes.Contains(data, []byte(`"s3":`)) {
		t.Fatalf("unreadable payload or S3 details leaked: %s", data)
	}
}

func TestEditConnectionDetailsKeepsBasicDetailsForUnavailableEncryption(t *testing.T) {
	record := connectionRecord{ID: 25, UserID: 1, Provider: "s3", DisplayName: "Files", Status: "active"}
	details, err := editConnectionDetails(t.Context(), &fakeConnectionStore{record: record}, nil, 1, 25)
	if err != nil {
		t.Fatalf("basic details were rejected: %v", err)
	}
	if details.ID != 25 || details.DisplayName != "Files" || details.Provider != "s3" || details.Revision != record.revision() || details.DetailStatus != "unavailable" || details.S3 != nil {
		t.Fatalf("details = %#v", details)
	}
}

func TestUpdateConnectionNameOnlyWorksWithUnreadableS3(t *testing.T) {
	record := connectionRecord{
		ID: 33, UserID: 1, Provider: "s3", DisplayName: "Files", Status: "active",
		EncryptedPayload: []byte("not-a-valid-envelope"),
	}
	store := &fakeConnectionStore{record: record}
	summary, err := updateConnection(t.Context(), store, unexpectedVerifier(t), nil, 1, 33, updateInput(record, connectionUpdateRequest{Name: "Renamed"}))
	if err != nil {
		t.Fatalf("name-only edit was blocked: %v", err)
	}
	if summary.DisplayName != "Renamed" || len(store.writes) != 1 || len(store.updateCalls) != 1 {
		t.Fatalf("summary = %#v writes = %d attempts = %d", summary, len(store.writes), len(store.updateCalls))
	}
}

func TestUpdateConnectionRejectsMalformedS3CredentialSafely(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 17, 9, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	store := &fakeConnectionStore{record: record}
	verifiers := &verifierRecorder{err: cloudstorage.S3InputError("access_key_id")}
	newAccess, newSecret := "bad key", "new-secret"
	_, err := updateConnection(t.Context(), store, verifiers.factory, cipher, 9, 17, updateInput(record, connectionUpdateRequest{
		Name: "Files", AccessKey: &newAccess, SecretKey: &newSecret,
	}))
	var fieldErr connectionFieldError
	if !errors.As(err, &fieldErr) || string(fieldErr) != "access_key" {
		t.Fatalf("err = %v", err)
	}
	if len(store.updateCalls) != 0 {
		t.Fatal("invalid credentials were written")
	}
	response := updateFailure(err)
	if response.Status != 422 || bytes.Contains(response.Body, []byte("bad key")) {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
}

func TestUpdateConnectionMapsUnreadableStoredConfigSafely(t *testing.T) {
	store := &fakeConnectionStore{record: connectionRecord{
		ID: 18, UserID: 9, Provider: "s3", DisplayName: "Files", Status: "active",
		Settings:         `{"bucket":"files-bucket","region":"us-east-1","endpoint":"https://s3.us-east-1.amazonaws.com","addressing_style":"virtual","skip_tls_verify":false}`,
		EncryptedPayload: []byte("not-a-valid-envelope"),
	}}
	newAccess, newSecret := "AKIANEW", "new-secret"
	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), testConnectionCipher(t), 9, 18, updateInput(store.record, connectionUpdateRequest{
		Name: "Files", AccessKey: &newAccess, SecretKey: &newSecret,
	}))
	if !errors.Is(err, errConnectionUnreadable) {
		t.Fatalf("err = %v", err)
	}
	if len(store.updateCalls) != 0 {
		t.Fatal("unreadable connection was written")
	}
	response := updateFailure(err)
	if response.Status != 409 || !bytes.Contains(response.Body, []byte(`"code":"unreadable"`)) {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
}

type fakeConnectionStore struct {
	record          connectionRecord
	findErr         error
	updateErr       error
	liveReservation bool
	updateCalls     []connectionUpdate
	writes          []connectionUpdate
}

func (s *fakeConnectionStore) FindOwned(context.Context, int64, int64) (connectionRecord, error) {
	if s.findErr != nil {
		return connectionRecord{}, s.findErr
	}
	return s.record, nil
}

func (s *fakeConnectionStore) Update(_ context.Context, connectionID, _ int64, update connectionUpdate) (connection, error) {
	s.updateCalls = append(s.updateCalls, update)
	if s.updateErr != nil {
		return connection{}, s.updateErr
	}
	if !matchesExpectedState(s.record, update) {
		return connection{}, errConnectionConflict
	}
	if update.RequireIdle && s.liveReservation {
		return connection{}, uploads.ErrUploadPending
	}
	s.writes = append(s.writes, update)
	return connection{ID: connectionID, Provider: s.record.Provider, DisplayName: update.Name, Status: s.record.Status}, nil
}

type fakeVerifier struct {
	called   bool
	err      error
	onVerify func()
}

func (v *fakeVerifier) Verify(context.Context) error {
	v.called = true
	if v.onVerify != nil {
		v.onVerify()
	}
	return v.err
}

type verifierRecorder struct {
	calls       int
	settings    cloudstorage.S3Settings
	credentials cloudstorage.S3Credentials
	verifier    *fakeVerifier
	err         error
}

func (r *verifierRecorder) factory(settings cloudstorage.S3Settings, credentials cloudstorage.S3Credentials) (replacementVerifier, error) {
	r.calls++
	r.settings = settings
	r.credentials = credentials
	if r.err != nil {
		return nil, r.err
	}
	if r.verifier == nil {
		r.verifier = &fakeVerifier{}
	}
	return r.verifier, nil
}

func unexpectedVerifier(t *testing.T) replacementVerifierFactory {
	t.Helper()
	return func(cloudstorage.S3Settings, cloudstorage.S3Credentials) (replacementVerifier, error) {
		t.Fatal("provider verification was called")
		return nil, nil
	}
}

func testConnectionCipher(t *testing.T) *cloudstorage.CredentialCipher {
	t.Helper()
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	cipher, err := cloudstorage.NewCredentialCipher("base64:" + key)
	if err != nil {
		t.Fatal(err)
	}
	return cipher
}

func testS3Settings() cloudstorage.S3Settings {
	return cloudstorage.S3Settings{
		Bucket:          "files-bucket",
		Region:          "us-east-1",
		Endpoint:        "https://s3.us-east-1.amazonaws.com",
		AddressingStyle: "virtual",
	}
}

func testS3ConnectionRecord(t *testing.T, cipher *cloudstorage.CredentialCipher, id, owner int64, credentials cloudstorage.S3Credentials) connectionRecord {
	t.Helper()
	return testS3ConnectionRecordWithSettings(t, cipher, id, owner, testS3Settings(), credentials)
}

func testS3ConnectionRecordWithSettings(t *testing.T, cipher *cloudstorage.CredentialCipher, id, owner int64, settings cloudstorage.S3Settings, credentials cloudstorage.S3Credentials) connectionRecord {
	t.Helper()
	payload, err := json.Marshal(cloudstorage.S3CredentialPayload{Settings: settings, Credentials: credentials})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := cipher.Seal(id, "s3", payload)
	if err != nil {
		t.Fatal(err)
	}
	settingsJSON, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	updatedAt := time.Date(2026, 12, 8, 9, 30, 0, 0, time.UTC)
	return connectionRecord{
		ID: id, UserID: owner, Provider: "s3", IdentityKey: "s3:" + settings.Endpoint + "/" + settings.Bucket,
		DisplayName: "Files", Status: "active", Settings: string(settingsJSON), EncryptedPayload: sealed,
		UpdatedAt: updatedAt, CredentialUpdatedAt: &updatedAt,
	}
}

func testS3ConnectionRecordWithRawSettings(t *testing.T, cipher *cloudstorage.CredentialCipher, id, owner int64, settingsJSON string, credentials cloudstorage.S3Credentials) connectionRecord {
	t.Helper()
	var settings cloudstorage.S3Settings
	if err := json.Unmarshal([]byte(settingsJSON), &settings); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(cloudstorage.S3CredentialPayload{Settings: settings, Credentials: credentials})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := cipher.Seal(id, "s3", payload)
	if err != nil {
		t.Fatal(err)
	}
	updatedAt := time.Date(2026, 12, 8, 9, 30, 0, 0, time.UTC)
	return connectionRecord{
		ID: id, UserID: owner, Provider: "s3", IdentityKey: "s3:" + settings.Endpoint + "/" + settings.Bucket,
		DisplayName: "Files", Status: "active", Settings: settingsJSON, EncryptedPayload: sealed,
		UpdatedAt: updatedAt, CredentialUpdatedAt: &updatedAt,
	}
}

func updateInput(record connectionRecord, input connectionUpdateRequest) connectionUpdateRequest {
	input.Revision = record.revision()
	return input
}

func timePointer(value time.Time) *time.Time { return &value }

func mapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	return keys
}

func TestDecodeConnectionUpdateAcceptsDirectUpload(t *testing.T) {
	input, err := decodeConnectionUpdate(map[string]json.RawMessage{
		"name":          json.RawMessage(`"Files"`),
		"direct_upload": json.RawMessage(`true`),
		"revision":      json.RawMessage(`"revision-token"`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if input.DirectUpload == nil || !*input.DirectUpload {
		t.Fatalf("direct upload = %#v", input.DirectUpload)
	}

	if _, err := decodeConnectionUpdate(map[string]json.RawMessage{
		"name":          json.RawMessage(`"Files"`),
		"direct_upload": json.RawMessage(`null`),
		"revision":      json.RawMessage(`"revision-token"`),
	}); err == nil {
		t.Fatal("null direct_upload was accepted")
	}
}

func TestUpdateConnectionPersistsDirectUploadAndRequiresIdle(t *testing.T) {
	cipher := testConnectionCipher(t)
	record := testS3ConnectionRecord(t, cipher, 41, 5, cloudstorage.S3Credentials{AccessKeyID: "AKIAOLD", SecretAccessKey: "old-secret"})
	store := &fakeConnectionStore{record: record, liveReservation: true}
	enabled := true

	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 5, 41, updateInput(record, connectionUpdateRequest{
		Name: "Files", DirectUpload: &enabled,
	}))
	if !errors.Is(err, uploads.ErrUploadPending) {
		t.Fatalf("err = %v, want ErrUploadPending", err)
	}
	if len(store.writes) != 0 {
		t.Fatal("direct upload was persisted during a live upload")
	}

	store.liveReservation = false
	if _, err := updateConnection(t.Context(), store, unexpectedVerifier(t), cipher, 5, 41, updateInput(record, connectionUpdateRequest{
		Name: "Files", DirectUpload: &enabled,
	})); err != nil {
		t.Fatal(err)
	}
	if len(store.writes) != 1 {
		t.Fatalf("writes = %d, want 1", len(store.writes))
	}
	if !store.writes[0].RequireIdle {
		t.Fatal("direct upload write must require an idle connection")
	}
	if store.writes[0].Settings == nil || !strings.Contains(*store.writes[0].Settings, `"direct_upload":true`) {
		t.Fatalf("settings = %v, want direct_upload true", store.writes[0].Settings)
	}
	plaintext, err := cipher.Open(41, "s3", store.writes[0].SealedPayload)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(plaintext)
	var payload cloudstorage.S3CredentialPayload
	if err := json.Unmarshal(plaintext, &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Settings.DirectUpload {
		t.Fatal("sealed credential mirror did not receive direct_upload")
	}
	if payload.Settings.Bucket != testS3Settings().Bucket || payload.Credentials.AccessKeyID != "AKIAOLD" {
		t.Fatalf("destination or credentials changed: %#v", payload)
	}
}

func TestUpdateConnectionRejectsDirectUploadForOAuth(t *testing.T) {
	record := connectionRecord{
		ID: 42, UserID: 5, Provider: "google", DisplayName: "Drive", Status: "active",
		Settings: `{"folder_id":"root"}`, UpdatedAt: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
	}
	store := &fakeConnectionStore{record: record}
	enabled := true

	_, err := updateConnection(t.Context(), store, unexpectedVerifier(t), nil, 5, 42, updateInput(record, connectionUpdateRequest{
		Name: "Drive", DirectUpload: &enabled,
	}))
	var fieldErr connectionFieldError
	if !errors.As(err, &fieldErr) || string(fieldErr) != "direct_upload" {
		t.Fatalf("err = %v, want direct_upload field error", err)
	}
	if len(store.writes) != 0 {
		t.Fatal("an OAuth connection received direct_upload")
	}
}

func TestEditConnectionDetailsIncludesDirectUpload(t *testing.T) {
	cipher := testConnectionCipher(t)
	settings := testS3Settings()
	settings.DirectUpload = true
	record := testS3ConnectionRecordWithSettings(t, cipher, 43, 5, settings, cloudstorage.S3Credentials{AccessKeyID: "AKIA", SecretAccessKey: "secret"})
	store := &fakeConnectionStore{record: record}

	details, err := editConnectionDetails(t.Context(), store, cipher, 5, 43)
	if err != nil {
		t.Fatal(err)
	}
	if details.S3 == nil || !details.S3.DirectUpload {
		t.Fatalf("details = %#v", details)
	}
}

func TestConnectionWriteRequiresIdleForDirectUpload(t *testing.T) {
	next := `{"bucket":"b","direct_upload":true}`
	if !connectionWriteRequiresIdle(`{"bucket":"b"}`, connectionUpdate{Name: "Files", Settings: &next}, false) {
		t.Fatal("direct_upload change must require an idle connection")
	}
}
