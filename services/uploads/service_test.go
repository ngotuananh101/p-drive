package uploads

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"app/services/cloudstorage"
)

var testNow = time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)

type fixture struct {
	t           *testing.T
	store       *fakeStore
	service     *Service
	now         time.Time
	nonces      int
	requestKeys int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, store: newFakeStore(), now: testNow}
	f.service = NewService(f.store)
	f.service.now = func(context.Context) time.Time { return f.now }
	f.service.newNonce = func() (string, error) {
		f.nonces++
		return fmt.Sprintf("%064d", f.nonces), nil
	}

	return f
}

func (f *fixture) advance(duration time.Duration) { f.now = f.now.Add(duration) }

func (f *fixture) reserve(command ReserveCommand) (Reservation, error) {
	f.t.Helper()
	if command.UserID == 0 {
		command.UserID = f.store.connection.UserID
	}
	if command.ConnectionID == 0 {
		command.ConnectionID = f.store.connection.ID
	}

	return f.service.Reserve(context.Background(), command)
}

func (f *fixture) mustReserve(command ReserveCommand) Reservation {
	f.t.Helper()
	reservation, err := f.reserve(command)
	if err != nil {
		f.t.Fatalf("Reserve() error = %v", err)
	}

	return reservation
}

func (f *fixture) nextKey() string {
	f.requestKeys++
	return fmt.Sprintf("key-%d", f.requestKeys)
}

func (f *fixture) proxy(name string) ReserveCommand {
	return ReserveCommand{Transport: TransportProxy, Name: name, SizeBytes: 5, ContentType: "text/plain", IdempotencyKey: f.nextKey()}
}

func (f *fixture) multipart(name string, size int64) ReserveCommand {
	return ReserveCommand{Transport: TransportMultipart, ParentID: ptrInt64(3), Name: name, SizeBytes: size, ContentType: "application/octet-stream", IdempotencyKey: f.nextKey()}
}

// claimSession claims the one permitted provider multipart initiation.
func (f *fixture) claimSession(reservation Reservation) MultipartSessionClaim {
	f.t.Helper()
	claim, err := f.service.BeginMultipartSession(context.Background(), BeginMultipartSessionCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
	})
	if err != nil {
		f.t.Fatalf("BeginMultipartSession() error = %v", err)
	}

	return claim
}

// attachSession attaches a provider session ID with the claim that authorized it.
func (f *fixture) attachSession(claim MultipartSessionClaim, sessionID string) (Reservation, error) {
	return f.service.AttachMultipartSession(context.Background(), AttachSessionCommand{
		UserID:        claim.Reservation.UserID,
		ConnectionID:  claim.Reservation.ConnectionID,
		ReservationID: claim.Reservation.ID,
		SessionID:     sessionID,
		InitiatedAt:   claim.InitiatedAt,
	})
}

func (f *fixture) multipartReady(name string, size int64) Reservation {
	f.t.Helper()
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	reservation := f.mustReserve(f.multipart(name, size))
	claim := f.claimSession(reservation)
	attached, err := f.attachSession(claim, "provider-upload-1")
	if err != nil {
		f.t.Fatalf("AttachMultipartSession() error = %v", err)
	}
	begun, err := f.service.BeginCompletion(context.Background(), BeginCompletionCommand{
		UserID: attached.UserID, ConnectionID: attached.ConnectionID, ReservationID: attached.ID,
	})
	if err != nil {
		f.t.Fatalf("BeginCompletion() error = %v", err)
	}

	return begun
}

func (f *fixture) proxyReady(name string) Reservation {
	f.t.Helper()
	reservation := f.mustReserve(f.proxy(name))
	begun, err := f.service.BeginCompletion(context.Background(), BeginCompletionCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
	})
	if err != nil {
		f.t.Fatalf("BeginCompletion() error = %v", err)
	}

	return begun
}

func ptrInt64(value int64) *int64 { return &value }

func requireError(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want errors.Is(_, %v)", err, target)
	}
}

func plannedParts(plan PartPlan, etags ...string) ([]Part, []Part) {
	listed := make([]Part, 0, plan.PartCount)
	browser := make([]Part, 0, plan.PartCount)
	for number := 1; number <= plan.PartCount; number++ {
		size := expectedPartSize(plan, number)
		etag := fmt.Sprintf("%q", fmt.Sprintf("etag-%d", number))
		if len(etags) >= number {
			etag = etags[number-1]
		}
		listed = append(listed, Part{Number: number, SizeBytes: size, ETag: etag})
		browser = append(browser, Part{Number: number, ETag: etag})
	}

	return listed, browser
}

func objectFor(reservation Reservation) ObjectMetadata {
	return ObjectMetadata{
		SizeBytes:   reservation.SizeBytes,
		ContentType: reservation.ContentType,
		Nonce:       reservation.Nonce,
		ETag:        `"final"`,
		ProviderRef: reservation.DestinationRef,
	}
}

func indexRecorder(itemID int64, calls *int) IndexFunc {
	return func(context.Context, Reservation, ObjectMetadata) (int64, error) {
		*calls++
		return itemID, nil
	}
}

func TestReserveCreatesPendingProxyReservation(t *testing.T) {
	f := newFixture(t)
	reservation, err := f.reserve(f.proxy("notes.txt"))
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	if reservation.ID == 0 || reservation.Status != StatusPending {
		t.Fatalf("reservation = %+v, want a pending row", reservation)
	}
	if reservation.DestinationRef != "notes.txt" {
		t.Errorf("DestinationRef = %q, want notes.txt", reservation.DestinationRef)
	}
	if !reservation.ExpiresAt.Equal(testNow.Add(MaxReservationTTL)) {
		t.Errorf("ExpiresAt = %v, want %v", reservation.ExpiresAt, testNow.Add(MaxReservationTTL))
	}
	if len(reservation.Nonce) != 64 {
		t.Errorf("Nonce length = %d, want 64", len(reservation.Nonce))
	}
	if reservation.PartCount != 0 || reservation.PartSize != 0 {
		t.Errorf("proxy reservation parts = %d/%d, want 0/0", reservation.PartCount, reservation.PartSize)
	}
	if f.store.lockCalls != 1 {
		t.Errorf("connection lock calls = %d, want 1", f.store.lockCalls)
	}
}

func TestReserveSnapshotsParentAndMultipartPlan(t *testing.T) {
	f := newFixture(t)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	reservation := f.mustReserve(f.multipart("large.bin", DefaultPartBytes+1))
	if reservation.ParentRef != "docs/" || reservation.DestinationRef != "docs/large.bin" {
		t.Errorf("parent/destination = %q/%q", reservation.ParentRef, reservation.DestinationRef)
	}
	if reservation.PartCount != 2 || reservation.PartSize != DefaultPartBytes {
		t.Errorf("multipart plan = %d parts of %d, want 2 of %d", reservation.PartCount, reservation.PartSize, DefaultPartBytes)
	}
}

func TestReserveMultipartUsesBounded24HourWindow(t *testing.T) {
	f := newFixture(t)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	reservation := f.mustReserve(f.multipart("long.bin", 10))
	if !reservation.ExpiresAt.Equal(testNow.Add(MaxMultipartReservationTTL)) {
		t.Errorf("multipart default ExpiresAt = %v, want %v", reservation.ExpiresAt, testNow.Add(MaxMultipartReservationTTL))
	}
	if reservation.ExpiresAt.Sub(testNow) > 24*time.Hour {
		t.Errorf("multipart window = %s, want at most 24h", reservation.ExpiresAt.Sub(testNow))
	}

	shorter := f.mustReserve(ReserveCommand{Transport: TransportMultipart, ParentID: ptrInt64(3), Name: "shorter.bin", SizeBytes: 10, ContentType: "application/octet-stream", IdempotencyKey: f.nextKey(), TTL: time.Hour})
	if !shorter.ExpiresAt.Equal(testNow.Add(time.Hour)) {
		t.Errorf("shorter multipart ExpiresAt = %v, want %v", shorter.ExpiresAt, testNow.Add(time.Hour))
	}

	credentialExpiry := testNow.Add(2 * time.Hour)
	f.store.connection.CredentialExpiresAt = &credentialExpiry
	capped := f.mustReserve(ReserveCommand{Transport: TransportMultipart, ParentID: ptrInt64(3), Name: "capped.bin", SizeBytes: 10, ContentType: "application/octet-stream", IdempotencyKey: f.nextKey()})
	if !capped.ExpiresAt.Equal(credentialExpiry) {
		t.Errorf("credential-capped multipart ExpiresAt = %v, want %v", capped.ExpiresAt, credentialExpiry)
	}
}

func TestReserveCapsTTLAndCredentialExpiry(t *testing.T) {
	f := newFixture(t)
	credentialExpiry := testNow.Add(2 * time.Minute)
	f.store.connection.CredentialExpiresAt = &credentialExpiry
	reservation := f.mustReserve(ReserveCommand{Transport: TransportProxy, Name: "cap.txt", SizeBytes: 1, ContentType: "text/plain", IdempotencyKey: "cap", TTL: time.Hour})
	if !reservation.ExpiresAt.Equal(credentialExpiry) {
		t.Errorf("ExpiresAt = %v, want credential expiry %v", reservation.ExpiresAt, credentialExpiry)
	}

	f2 := newFixture(t)
	expired := testNow.Add(-time.Second)
	f2.store.connection.CredentialExpiresAt = &expired
	_, err := f2.reserve(f2.proxy("expired.txt"))
	requireError(t, err, ErrCredentialsExpired)
}

func TestReserveRejectsInactiveOrForeignConnection(t *testing.T) {
	f := newFixture(t)
	f.store.connection.Status = "reauth_required"
	_, err := f.reserve(f.proxy("a.txt"))
	requireError(t, err, ErrConnectionInactive)

	f2 := newFixture(t)
	command := f2.proxy("a.txt")
	command.UserID = 99
	_, err = f2.reserve(command)
	requireError(t, err, ErrConnectionNotFound)
}

func TestReserveRejectsUnsupportedMultipartProvider(t *testing.T) {
	f := newFixture(t)
	f.store.connection.Provider = "google"
	_, err := f.reserve(f.multipart("a.bin", 10))
	requireError(t, err, ErrUnsupportedTransport)
}

func TestReserveRejectsActiveFolderWork(t *testing.T) {
	f := newFixture(t)
	f.store.folderOps = true
	_, err := f.reserve(f.proxy("a.txt"))
	requireError(t, err, ErrFolderWorkPending)
	if f.store.count() != 0 {
		t.Fatal("folder work must block before a reservation row is created")
	}
}

func TestReserveIdempotentReplayAndConflict(t *testing.T) {
	f := newFixture(t)
	command := f.proxy("same.txt")
	command.IdempotencyKey = "request-1"
	first := f.mustReserve(command)
	second := f.mustReserve(command)
	if first.ID != second.ID || first.Nonce != second.Nonce {
		t.Fatalf("replay = %d/%s, want original %d/%s", second.ID, second.Nonce, first.ID, first.Nonce)
	}
	if f.store.createCalls != 1 {
		t.Errorf("create calls = %d, want 1", f.store.createCalls)
	}

	changed := command
	changed.SizeBytes = 6
	_, err := f.reserve(changed)
	requireError(t, err, ErrIdempotencyConflict)

	// A terminal replay returns the original row; callers must inspect Live.
	begun, err := f.service.BeginCompletion(context.Background(), BeginCompletionCommand{
		UserID: first.UserID, ConnectionID: first.ConnectionID, ReservationID: first.ID,
	})
	if err != nil {
		t.Fatalf("BeginCompletion() error = %v", err)
	}
	var indexCalls int
	if _, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: begun.UserID, ConnectionID: begun.ConnectionID, ReservationID: begun.ID,
		Object: objectFor(begun), Index: indexRecorder(3, &indexCalls),
	}); err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}
	third := f.mustReserve(command)
	if third.ID != first.ID || third.Status != StatusCompleted {
		t.Fatalf("terminal replay = %+v, want completed original row %d", third, first.ID)
	}
	if f.store.createCalls != 1 {
		t.Errorf("create calls = %d, want 1", f.store.createCalls)
	}
}

func TestReserveIdempotentReplayDemotesExpiredRow(t *testing.T) {
	f := newFixture(t)
	command := f.proxy("replay-expired.txt")
	command.IdempotencyKey = "expired-replay"
	first := f.mustReserve(command)
	f.advance(MaxReservationTTL + time.Second)
	replay := f.mustReserve(command)
	if replay.ID != first.ID || replay.Status != StatusExpired {
		t.Fatalf("replay = %+v, want expired original row %d", replay, first.ID)
	}
	if f.store.createCalls != 1 {
		t.Errorf("create calls = %d, want 1", f.store.createCalls)
	}
}

func TestReservePendingDestinationConflictAndExpiry(t *testing.T) {
	f := newFixture(t)
	first := f.mustReserve(ReserveCommand{Transport: TransportProxy, Name: "same.txt", SizeBytes: 1, ContentType: "text/plain", IdempotencyKey: "one"})
	_, err := f.reserve(ReserveCommand{Transport: TransportProxy, Name: "same.txt", SizeBytes: 1, ContentType: "text/plain", IdempotencyKey: "two"})
	requireError(t, err, ErrDestinationPending)

	f.advance(MaxReservationTTL + time.Second)
	fresh := f.mustReserve(ReserveCommand{Transport: TransportProxy, Name: "same.txt", SizeBytes: 1, ContentType: "text/plain", IdempotencyKey: "three"})
	if fresh.ID == first.ID {
		t.Fatal("expected a new reservation after the stale pending row expired")
	}
	stale, _ := f.store.reservation(first.ID)
	if stale.Status != StatusExpired {
		t.Errorf("stale status = %q, want expired", stale.Status)
	}
}

func TestReserveRootDestinationUsesNullParentUniqueness(t *testing.T) {
	f := newFixture(t)
	f.mustReserve(ReserveCommand{Transport: TransportProxy, Name: "root.txt", SizeBytes: 1, ContentType: "text/plain", IdempotencyKey: "a"})
	_, err := f.reserve(ReserveCommand{Transport: TransportProxy, Name: "root.txt", SizeBytes: 1, ContentType: "text/plain", IdempotencyKey: "b"})
	requireError(t, err, ErrDestinationPending)
}

func TestReserveRejectsMissingParent(t *testing.T) {
	f := newFixture(t)
	command := f.multipart("a.bin", 10)
	command.ParentID = ptrInt64(99)
	_, err := f.reserve(command)
	requireError(t, err, ErrParentNotFound)
}

func TestReserveValidatesInput(t *testing.T) {
	base := ReserveCommand{Transport: TransportProxy, Name: "a.txt", SizeBytes: 1, ContentType: "text/plain", IdempotencyKey: "base"}
	tests := []struct {
		name   string
		mutate func(*ReserveCommand)
	}{
		{"empty name", func(c *ReserveCommand) { c.Name = "" }},
		{"path name", func(c *ReserveCommand) { c.Name = "a/b.txt" }},
		{"negative size", func(c *ReserveCommand) { c.SizeBytes = -1 }},
		{"over object limit", func(c *ReserveCommand) { c.SizeBytes = 5<<40 + 1 }},
		{"empty content type", func(c *ReserveCommand) { c.ContentType = "" }},
		{"bad content type", func(c *ReserveCommand) { c.ContentType = "not a media type" }},
		{"control content type", func(c *ReserveCommand) { c.ContentType = "text/plain\r\nx: y" }},
		{"unknown transport", func(c *ReserveCommand) { c.Transport = "ftp" }},
		{"zero parent", func(c *ReserveCommand) { c.ParentID = ptrInt64(0) }},
		{"negative ttl", func(c *ReserveCommand) { c.TTL = -time.Second }},
		{"missing idempotency key", func(c *ReserveCommand) { c.IdempotencyKey = "" }},
		{"control idempotency key", func(c *ReserveCommand) { c.IdempotencyKey = "a\nb" }},
		{"long idempotency key", func(c *ReserveCommand) { c.IdempotencyKey = string(make([]byte, 129)) }},
		{"zero multipart", func(c *ReserveCommand) { c.Transport = TransportMultipart; c.SizeBytes = 0 }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			command := base
			test.mutate(&command)
			_, err := f.reserve(command)
			requireError(t, err, ErrInvalidReservation)
			if f.store.count() != 0 {
				t.Fatal("invalid input must not create a reservation")
			}
		})
	}
}

func TestAttachMultipartSession(t *testing.T) {
	f := newFixture(t)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	reservation := f.mustReserve(f.multipart("a.bin", 10))
	claim := f.claimSession(reservation)
	attached, err := f.attachSession(claim, "session-1")
	if err != nil {
		t.Fatalf("AttachMultipartSession() error = %v", err)
	}
	if attached.ProviderUploadID != "session-1" {
		t.Fatalf("ProviderUploadID = %q", attached.ProviderUploadID)
	}
	same, err := f.attachSession(claim, "session-1")
	if err != nil || same.ProviderUploadID != "session-1" {
		t.Fatalf("idempotent attach = %+v, %v", same, err)
	}
	_, err = f.attachSession(claim, "session-2")
	requireError(t, err, ErrSessionConflict)
}

func TestAttachMultipartSessionRequiresInitiationClaim(t *testing.T) {
	f := newFixture(t)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	reservation := f.mustReserve(f.multipart("a.bin", 10))
	_, err := f.service.AttachMultipartSession(context.Background(), AttachSessionCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID, SessionID: "session-1",
	})
	requireError(t, err, ErrInitiationRequired)

	claim := f.claimSession(reservation)
	stale := claim
	stale.InitiatedAt = claim.InitiatedAt.Add(time.Second)
	if _, err := f.attachSession(stale, "session-1"); !errors.Is(err, ErrSessionConflict) {
		t.Fatalf("stale claim attach error = %v, want ErrSessionConflict", err)
	}
	attached, err := f.attachSession(claim, "session-1")
	if err != nil || attached.ProviderUploadID != "session-1" {
		t.Fatalf("attach = %+v, %v", attached, err)
	}
	stored, _ := f.store.reservation(reservation.ID)
	if stored.ProviderUploadID != "session-1" || stored.InitiationAttemptedAt == nil {
		t.Fatalf("stored reservation = %+v, want session with the initiation claim", stored)
	}
}

func TestAttachMultipartSessionRejectsProxyAndExpired(t *testing.T) {
	f := newFixture(t)
	proxy := f.mustReserve(f.proxy("a.txt"))
	_, err := f.service.AttachMultipartSession(context.Background(), AttachSessionCommand{
		UserID: proxy.UserID, ConnectionID: proxy.ConnectionID, ReservationID: proxy.ID, SessionID: "session-1", InitiatedAt: testNow,
	})
	requireError(t, err, ErrUnsupportedTransport)

	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	multipart := f.mustReserve(f.multipart("b.bin", 10))
	f.advance(MaxMultipartReservationTTL + time.Second)
	_, err = f.service.AttachMultipartSession(context.Background(), AttachSessionCommand{
		UserID: multipart.UserID, ConnectionID: multipart.ConnectionID, ReservationID: multipart.ID, SessionID: "session-2", InitiatedAt: testNow,
	})
	requireError(t, err, ErrReservationExpired)
	stored, _ := f.store.reservation(multipart.ID)
	if stored.Status != StatusExpired {
		t.Errorf("status = %q, want expired", stored.Status)
	}
}

func TestAttachMultipartSessionValidatesID(t *testing.T) {
	f := newFixture(t)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	reservation := f.mustReserve(f.multipart("a.bin", 10))
	for _, sessionID := range []string{"", "a\nb"} {
		_, err := f.service.AttachMultipartSession(context.Background(), AttachSessionCommand{
			UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID, SessionID: sessionID, InitiatedAt: testNow,
		})
		requireError(t, err, ErrInvalidReservation)
	}
}

func TestBeginCompletionRequiresSessionAndMarksAttempt(t *testing.T) {
	f := newFixture(t)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	reservation := f.mustReserve(f.multipart("a.bin", 10))
	_, err := f.service.BeginCompletion(context.Background(), BeginCompletionCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
	})
	requireError(t, err, ErrSessionMissing)

	claim := f.claimSession(reservation)
	attached, err := f.attachSession(claim, "session-1")
	if err != nil {
		t.Fatalf("attach = %v", err)
	}
	begun, err := f.service.BeginCompletion(context.Background(), BeginCompletionCommand{
		UserID: attached.UserID, ConnectionID: attached.ConnectionID, ReservationID: attached.ID,
	})
	if err != nil {
		t.Fatalf("BeginCompletion() error = %v", err)
	}
	if begun.CompletionAttempted == nil {
		t.Fatal("BeginCompletion() did not record an attempt")
	}
	again, err := f.service.BeginCompletion(context.Background(), BeginCompletionCommand{
		UserID: attached.UserID, ConnectionID: attached.ConnectionID, ReservationID: attached.ID,
	})
	requireError(t, err, ErrCompletionAttempted)
	if again.ID != begun.ID || again.CompletionAttempted == nil || !again.CompletionAttempted.Equal(*begun.CompletionAttempted) {
		t.Fatalf("replay = %+v, want the original claimed snapshot %+v", again, begun)
	}
	if again.ProviderUploadID != "session-1" {
		t.Errorf("replay ProviderUploadID = %q, want session-1", again.ProviderUploadID)
	}
}

func TestBeginCompletionRejectsExpiredOrStaleParent(t *testing.T) {
	f := newFixture(t)
	reservation := f.mustReserve(f.proxy("a.txt"))
	f.advance(MaxReservationTTL + time.Second)
	_, err := f.service.BeginCompletion(context.Background(), BeginCompletionCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
	})
	requireError(t, err, ErrReservationExpired)
	stored, _ := f.store.reservation(reservation.ID)
	if stored.Status != StatusExpired {
		t.Errorf("status = %q, want expired", stored.Status)
	}

	f2 := newFixture(t)
	f2.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	multipart := f2.mustReserve(f2.multipart("b.bin", 10))
	claim := f2.claimSession(multipart)
	if _, err := f2.attachSession(claim, "session-1"); err != nil {
		t.Fatalf("attach = %v", err)
	}
	f2.store.parents[3] = Parent{ID: 3, ProviderRef: "moved/", Name: "docs"}
	_, err = f2.service.BeginCompletion(context.Background(), BeginCompletionCommand{
		UserID: multipart.UserID, ConnectionID: multipart.ConnectionID, ReservationID: multipart.ID,
	})
	requireError(t, err, ErrParentStale)
	stored, _ = f2.store.reservation(multipart.ID)
	if stored.Status != StatusAborted || stored.FailureCode != "stale_parent" {
		t.Errorf("reservation = %+v, want aborted stale_parent", stored)
	}
	if stored.CompletionAttempted != nil {
		t.Error("stale parent must abort before a completion attempt")
	}
}

func TestFinalizeMultipartIndexesAndReplays(t *testing.T) {
	f := newFixture(t)
	reservation := f.multipartReady("large.bin", DefaultPartBytes+1)
	plan := reservation.Plan()
	listed, browser := plannedParts(plan)
	var indexCalls int
	result, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: objectFor(reservation), ListedParts: listed, BrowserParts: browser,
		Index: indexRecorder(99, &indexCalls),
	})
	if err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}
	if result.ItemID != 99 || result.AlreadyCompleted || indexCalls != 1 {
		t.Fatalf("result = %+v, index calls = %d", result, indexCalls)
	}
	if result.Reservation.Status != StatusCompleted || result.Reservation.ItemID == nil || *result.Reservation.ItemID != 99 {
		t.Fatalf("completed reservation = %+v", result.Reservation)
	}
	stored, _ := f.store.reservation(reservation.ID)
	if stored.Status != StatusCompleted || stored.CompletedAt == nil {
		t.Fatalf("stored reservation = %+v", stored)
	}

	replay, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
	})
	if err != nil {
		t.Fatalf("replay Finalize() error = %v", err)
	}
	if !replay.AlreadyCompleted || replay.ItemID != 99 || indexCalls != 1 {
		t.Fatalf("replay = %+v, index calls = %d", replay, indexCalls)
	}
}

func TestFinalizeProxyUpload(t *testing.T) {
	f := newFixture(t)
	f.store.connection.Provider = "google"
	// Proxy reservations use opaque provider references, not S3 keys.
	reservation := f.proxyReady("notes.txt")
	object := objectFor(reservation)
	object.ProviderRef = "remote-1"
	var indexCalls int
	result, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: object, Index: indexRecorder(7, &indexCalls),
	})
	if err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}
	if result.ItemID != 7 || indexCalls != 1 {
		t.Fatalf("result = %+v, index calls = %d", result, indexCalls)
	}
}

func TestFinalizeExpiredWithoutAttemptReportsExpiry(t *testing.T) {
	f := newFixture(t)
	reservation := f.mustReserve(f.proxy("never-begun.txt"))
	f.advance(MaxReservationTTL + CompletionGrace + time.Second)
	var indexCalls int
	_, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: objectFor(reservation), Index: indexRecorder(1, &indexCalls),
	})
	requireError(t, err, ErrReservationExpired)
	if indexCalls != 0 {
		t.Fatal("expired reservation must not index")
	}
	stored, _ := f.store.reservation(reservation.ID)
	if stored.Status != StatusExpired {
		t.Errorf("status = %q, want expired", stored.Status)
	}
}

func TestFinalizeRejectsMultipartPartsForProxy(t *testing.T) {
	f := newFixture(t)
	reservation := f.proxyReady("a.txt")
	var indexCalls int
	_, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: objectFor(reservation), ListedParts: []Part{{Number: 1, SizeBytes: 1, ETag: `"e"`}},
		Index: indexRecorder(1, &indexCalls),
	})
	requireError(t, err, ErrInvalidReservation)
	if indexCalls != 0 {
		t.Fatal("proxy uploads must not index a multipart completion")
	}
}

func TestFinalizeRejectsWithoutCompletionAttempt(t *testing.T) {
	f := newFixture(t)
	reservation := f.mustReserve(f.proxy("a.txt"))
	var indexCalls int
	_, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: objectFor(reservation), Index: indexRecorder(1, &indexCalls),
	})
	requireError(t, err, ErrCompletionNotAllowed)
	if indexCalls != 0 {
		t.Fatal("index must not run without a completion attempt")
	}
}

func TestFinalizeExpiryAndCompletionGrace(t *testing.T) {
	f := newFixture(t)
	reservation := f.proxyReady("late.txt")
	f.advance(MaxReservationTTL + CompletionGrace/2)
	var indexCalls int
	if _, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: objectFor(reservation), Index: indexRecorder(1, &indexCalls),
	}); err != nil {
		t.Fatalf("finalize within grace error = %v", err)
	}

	f2 := newFixture(t)
	late := f2.proxyReady("too-late.txt")
	f2.advance(MaxReservationTTL + CompletionGrace + time.Second)
	_, err := f2.service.Finalize(context.Background(), FinalizeCommand{
		UserID: late.UserID, ConnectionID: late.ConnectionID, ReservationID: late.ID,
		Object: objectFor(late), Index: indexRecorder(2, &indexCalls),
	})
	requireError(t, err, ErrReservationExpired)
	stored, _ := f2.store.reservation(late.ID)
	if stored.Status != StatusExpired {
		t.Errorf("status = %q, want expired", stored.Status)
	}
	if indexCalls != 1 {
		t.Errorf("index calls = %d, want only the in-grace completion", indexCalls)
	}
}

func TestFinalizeRejectsMetadataMismatch(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*ObjectMetadata)
	}{
		{"nonce", func(o *ObjectMetadata) { o.Nonce = "other" }},
		{"size", func(o *ObjectMetadata) { o.SizeBytes++ }},
		{"content type", func(o *ObjectMetadata) { o.ContentType = "application/json" }},
		{"provider ref", func(o *ObjectMetadata) { o.ProviderRef = "docs/other.txt" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			reservation := f.proxyReady("a.txt")
			object := objectFor(reservation)
			test.mutate(&object)
			var indexCalls int
			_, err := f.service.Finalize(context.Background(), FinalizeCommand{
				UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
				Object: object, Index: indexRecorder(1, &indexCalls),
			})
			requireError(t, err, ErrMetadataMismatch)
			if indexCalls != 0 {
				t.Fatal("metadata mismatch must not index")
			}
			stored, _ := f.store.reservation(reservation.ID)
			if stored.Status != StatusAborted || stored.FailureCode != "metadata_mismatch" {
				t.Fatalf("reservation = %+v, want aborted metadata_mismatch", stored)
			}
		})
	}
}

func TestFinalizeRequiresProviderReferenceForOpaqueDestinations(t *testing.T) {
	f := newFixture(t)
	f.store.connection.Provider = "google"
	reservation := f.proxyReady("a.txt")
	object := objectFor(reservation)
	object.ProviderRef = ""
	_, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: object, Index: indexRecorder(1, new(int)),
	})
	requireError(t, err, ErrMetadataMismatch)
}

func TestFinalizeRejectsPartMismatch(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(listed, browser []Part) ([]Part, []Part)
	}{
		{"missing part", func(listed, browser []Part) ([]Part, []Part) {
			return listed[:len(listed)-1], browser
		}},
		{"extra part", func(listed, browser []Part) ([]Part, []Part) {
			return append(listed, Part{Number: len(listed) + 1, SizeBytes: 1, ETag: `"extra"`}), browser
		}},
		{"reordered part", func(listed, browser []Part) ([]Part, []Part) {
			listCopy := append([]Part(nil), listed...)
			listCopy[0].Number = 3
			return listCopy, browser
		}},
		{"wrong size", func(listed, browser []Part) ([]Part, []Part) {
			listCopy := append([]Part(nil), listed...)
			listCopy[0].SizeBytes++
			return listCopy, browser
		}},
		{"empty etag", func(listed, browser []Part) ([]Part, []Part) {
			listCopy := append([]Part(nil), listed...)
			listCopy[0].ETag = ""
			return listCopy, browser
		}},
		{"browser etag", func(listed, browser []Part) ([]Part, []Part) {
			browserCopy := append([]Part(nil), browser...)
			browserCopy[0].ETag = `"forged"`
			return listed, browserCopy
		}},
		{"browser part count", func(listed, browser []Part) ([]Part, []Part) {
			return listed, browser[:len(browser)-1]
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			reservation := f.multipartReady("large.bin", DefaultPartBytes+1)
			listed, browser := plannedParts(reservation.Plan())
			listed, browser = test.mutate(listed, browser)
			var indexCalls int
			_, err := f.service.Finalize(context.Background(), FinalizeCommand{
				UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
				Object: objectFor(reservation), ListedParts: listed, BrowserParts: browser,
				Index: indexRecorder(1, &indexCalls),
			})
			requireError(t, err, ErrPartMismatch)
			if indexCalls != 0 {
				t.Fatal("part mismatch must not index")
			}
			stored, _ := f.store.reservation(reservation.ID)
			if stored.Status != StatusAborted || stored.FailureCode != "part_mismatch" {
				t.Fatalf("reservation = %+v, want aborted part_mismatch", stored)
			}
		})
	}
}

func TestFinalizeRejectsStaleParent(t *testing.T) {
	f := newFixture(t)
	reservation := f.multipartReady("large.bin", DefaultPartBytes+1)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "moved/", Name: "docs"}
	listed, browser := plannedParts(reservation.Plan())
	var indexCalls int
	_, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: objectFor(reservation), ListedParts: listed, BrowserParts: browser,
		Index: indexRecorder(1, &indexCalls),
	})
	requireError(t, err, ErrParentStale)
	if indexCalls != 0 {
		t.Fatal("stale parent must not index")
	}
	stored, _ := f.store.reservation(reservation.ID)
	if stored.Status != StatusAborted || stored.FailureCode != "stale_parent" {
		t.Fatalf("reservation = %+v, want aborted stale_parent", stored)
	}
}

func TestFinalizeIndexFailureLeavesReservationRetryable(t *testing.T) {
	f := newFixture(t)
	reservation := f.proxyReady("retry.txt")
	indexErr := errors.New("index insert failed")
	_, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: objectFor(reservation),
		Index: func(context.Context, Reservation, ObjectMetadata) (int64, error) {
			return 0, indexErr
		},
	})
	if !errors.Is(err, indexErr) {
		t.Fatalf("Finalize() error = %v, want index error", err)
	}
	stored, _ := f.store.reservation(reservation.ID)
	if stored.Status != StatusPending || stored.CompletionAttempted == nil {
		t.Fatalf("reservation = %+v, want pending with attempt for retry", stored)
	}
	if f.store.rollbackWrites() != 1 {
		t.Fatalf("rollbacks = %d, want the failed index transaction rolled back", f.store.rollbackWrites())
	}

	var indexCalls int
	if _, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: objectFor(reservation), Index: indexRecorder(5, &indexCalls),
	}); err != nil {
		t.Fatalf("retry Finalize() error = %v", err)
	}
	if indexCalls != 1 {
		t.Fatalf("index calls = %d, want 1", indexCalls)
	}
}

func TestFinalizeRequiresIndexForPendingReservation(t *testing.T) {
	f := newFixture(t)
	reservation := f.proxyReady("a.txt")
	_, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: objectFor(reservation),
	})
	requireError(t, err, ErrInvalidReservation)
}

func TestAbortRules(t *testing.T) {
	f := newFixture(t)
	reservation := f.mustReserve(f.proxy("a.txt"))
	if err := f.service.Abort(context.Background(), AbortCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID, Reason: "user cancelled",
	}); err != nil {
		t.Fatalf("Abort() error = %v", err)
	}
	stored, _ := f.store.reservation(reservation.ID)
	if stored.Status != StatusAborted || stored.FailureCode != "user cancelled" {
		t.Fatalf("reservation = %+v", stored)
	}
	if err := f.service.Abort(context.Background(), AbortCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
	}); err != nil {
		t.Fatalf("idempotent Abort() error = %v", err)
	}

	attempted := f.proxyReady("attempted.txt")
	err := f.service.Abort(context.Background(), AbortCommand{
		UserID: attempted.UserID, ConnectionID: attempted.ConnectionID, ReservationID: attempted.ID,
	})
	requireError(t, err, ErrCompletionAttempted)
}

func TestAbortRejectsExpiredAndCompleted(t *testing.T) {
	f := newFixture(t)
	expired := f.mustReserve(f.proxy("expired.txt"))
	f.advance(MaxReservationTTL + time.Second)
	err := f.service.Abort(context.Background(), AbortCommand{
		UserID: expired.UserID, ConnectionID: expired.ConnectionID, ReservationID: expired.ID,
	})
	requireError(t, err, ErrReservationExpired)

	f2 := newFixture(t)
	completed := f2.proxyReady("done.txt")
	var indexCalls int
	if _, err := f2.service.Finalize(context.Background(), FinalizeCommand{
		UserID: completed.UserID, ConnectionID: completed.ConnectionID, ReservationID: completed.ID,
		Object: objectFor(completed), Index: indexRecorder(1, &indexCalls),
	}); err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}
	err = f2.service.Abort(context.Background(), AbortCommand{
		UserID: completed.UserID, ConnectionID: completed.ConnectionID, ReservationID: completed.ID,
	})
	requireError(t, err, ErrReservationCompleted)
}

func TestExpireStaleOnlyMarksPendingRows(t *testing.T) {
	f := newFixture(t)
	first := f.mustReserve(f.proxy("a.txt"))
	second := f.mustReserve(f.proxy("b.txt"))
	f.advance(MaxReservationTTL + time.Second)
	count, err := f.service.ExpireStale(context.Background(), first.UserID, first.ConnectionID)
	if err != nil {
		t.Fatalf("ExpireStale() error = %v", err)
	}
	if count != 2 {
		t.Errorf("expired = %d, want 2", count)
	}
	for _, id := range []int64{first.ID, second.ID} {
		stored, _ := f.store.reservation(id)
		if stored.Status != StatusExpired {
			t.Errorf("reservation %d status = %q, want expired", id, stored.Status)
		}
	}
	count, err = f.service.ExpireStale(context.Background(), first.UserID, first.ConnectionID)
	if err != nil || count != 0 {
		t.Fatalf("second ExpireStale() = %d, %v; want 0, nil", count, err)
	}
}

func TestGuardMutationBlocksWhileAReservationIsLive(t *testing.T) {
	f := newFixture(t)
	reservation := f.mustReserve(f.proxy("guarded.txt"))
	err := f.service.GuardMutation(context.Background(), reservation.UserID, reservation.ConnectionID)
	requireError(t, err, ErrUploadPending)

	f.advance(MaxReservationTTL + time.Second)
	if err := f.service.GuardMutation(context.Background(), reservation.UserID, reservation.ConnectionID); err != nil {
		t.Fatalf("GuardMutation() after expiry error = %v", err)
	}

	f2 := newFixture(t)
	other := f2.mustReserve(f2.proxy("done.txt"))
	f2.store.rows[other.ID] = Reservation{
		ID: other.ID, UserID: other.UserID, ConnectionID: other.ConnectionID, Name: other.Name,
		Status: StatusCompleted, ExpiresAt: other.ExpiresAt, CreatedAt: other.CreatedAt, UpdatedAt: other.UpdatedAt,
	}
	if err := f2.service.GuardMutation(context.Background(), other.UserID, other.ConnectionID); err != nil {
		t.Fatalf("GuardMutation() with completed reservation error = %v", err)
	}
}

func TestGuardMutationRejectsForeignConnection(t *testing.T) {
	f := newFixture(t)
	err := f.service.GuardMutation(context.Background(), 99, f.store.connection.ID)
	requireError(t, err, ErrConnectionNotFound)
}

func TestReservationStateReadsCurrentRow(t *testing.T) {
	f := newFixture(t)
	reservation := f.mustReserve(f.proxy("state.txt"))
	current, err := f.service.ReservationState(context.Background(), reservation.UserID, reservation.ConnectionID, reservation.ID)
	if err != nil || current.ID != reservation.ID || current.Nonce != reservation.Nonce {
		t.Fatalf("ReservationState() = %+v, %v", current, err)
	}
	_, err = f.service.ReservationState(context.Background(), reservation.UserID, reservation.ConnectionID, reservation.ID+1)
	requireError(t, err, ErrReservationNotFound)
}

func TestInFlightCompletionBlocksMutationsAndDestination(t *testing.T) {
	f := newFixture(t)
	reservation := f.proxyReady("inflight.txt")
	f.advance(MaxReservationTTL + CompletionGrace/2)

	// The URL has expired but the completion attempt may still create the object.
	err := f.service.GuardMutation(context.Background(), reservation.UserID, reservation.ConnectionID)
	requireError(t, err, ErrUploadPending)
	_, err = f.reserve(f.proxy("inflight.txt"))
	requireError(t, err, ErrDestinationPending)
	expired, err := f.service.ExpireStale(context.Background(), reservation.UserID, reservation.ConnectionID)
	if err != nil || expired != 0 {
		t.Fatalf("ExpireStale() during grace = %d, %v; want 0, nil", expired, err)
	}

	// After expiry plus grace the attempt is abandoned and the destination frees.
	f.advance(CompletionGrace)
	if err := f.service.GuardMutation(context.Background(), reservation.UserID, reservation.ConnectionID); err != nil {
		t.Fatalf("GuardMutation() after grace error = %v", err)
	}
	expired, err = f.service.ExpireStale(context.Background(), reservation.UserID, reservation.ConnectionID)
	if err != nil || expired != 1 {
		t.Fatalf("ExpireStale() after grace = %d, %v; want 1, nil", expired, err)
	}
	if _, err := f.reserve(f.proxy("inflight.txt")); err != nil {
		t.Fatalf("Reserve() after grace error = %v", err)
	}
}

func TestBeginCompletionRetryDoesNotDiscardInFlightAttempt(t *testing.T) {
	f := newFixture(t)
	reservation := f.proxyReady("retry.txt")
	f.advance(MaxReservationTTL + time.Second)
	replay, err := f.service.BeginCompletion(context.Background(), BeginCompletionCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
	})
	requireError(t, err, ErrCompletionAttempted)
	if replay.CompletionAttempted == nil {
		t.Fatal("replay must return the original claimed snapshot")
	}
	stored, _ := f.store.reservation(reservation.ID)
	if stored.Status != StatusPending || stored.CompletionAttempted == nil {
		t.Fatalf("reservation = %+v, want pending in-flight attempt", stored)
	}
	var indexCalls int
	if _, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: objectFor(reservation), Index: indexRecorder(4, &indexCalls),
	}); err != nil {
		t.Fatalf("Finalize() within grace error = %v", err)
	}
}

func TestAttachPreservesInFlightCompletionGrace(t *testing.T) {
	f := newFixture(t)
	reservation := f.multipartReady("grace.bin", 10)
	f.advance(MaxMultipartReservationTTL + CompletionGrace/2)
	_, err := f.service.AttachMultipartSession(context.Background(), AttachSessionCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID, SessionID: "other-session",
		InitiatedAt: *reservation.InitiationAttemptedAt,
	})
	requireError(t, err, ErrReservationExpired)
	stored, _ := f.store.reservation(reservation.ID)
	if stored.Status != StatusPending || stored.CompletionAttempted == nil {
		t.Fatalf("reservation = %+v, want pending in-flight attempt", stored)
	}
}

// The fake connection lock runs beforeLock while the caller is inside
// WithConnectionLock, which models a real lock wait. Any liveness, grace, TTL,
// or credential decision must read the clock after that wait.

func TestReserveReadsClockInsideLock(t *testing.T) {
	f := newFixture(t)
	credentialExpiry := testNow.Add(time.Minute)
	f.store.connection.CredentialExpiresAt = &credentialExpiry
	f.store.beforeLock = func() { f.now = testNow.Add(2 * time.Minute) }

	_, err := f.reserve(f.proxy("stale-clock.txt"))
	requireError(t, err, ErrCredentialsExpired)
	if f.store.count() != 0 {
		t.Fatal("a credential that expired while waiting for the lock must not create a reservation")
	}
}

func TestBeginCompletionReadsClockInsideLock(t *testing.T) {
	f := newFixture(t)
	reservation := f.mustReserve(f.proxy("late.txt"))
	f.store.beforeLock = func() { f.now = testNow.Add(MaxReservationTTL + time.Second) }

	_, err := f.service.BeginCompletion(context.Background(), BeginCompletionCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
	})
	requireError(t, err, ErrReservationExpired)
	stored, _ := f.store.reservation(reservation.ID)
	if stored.Status != StatusExpired || stored.CompletionAttempted != nil {
		t.Fatalf("reservation = %+v, want expired without a completion attempt", stored)
	}
}

func TestFinalizeReadsClockInsideLock(t *testing.T) {
	f := newFixture(t)
	reservation := f.proxyReady("too-late.txt")
	f.store.beforeLock = func() { f.now = testNow.Add(MaxReservationTTL + CompletionGrace + time.Second) }
	var indexCalls int
	_, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: objectFor(reservation), Index: indexRecorder(1, &indexCalls),
	})
	requireError(t, err, ErrReservationExpired)
	if indexCalls != 0 {
		t.Fatal("a completion whose grace elapsed while waiting for the lock must not index")
	}
	stored, _ := f.store.reservation(reservation.ID)
	if stored.Status != StatusExpired {
		t.Fatalf("status = %q, want expired", stored.Status)
	}
}

func TestGuardMutationReadsClockInsideLock(t *testing.T) {
	f := newFixture(t)
	reservation := f.mustReserve(f.proxy("guarded.txt"))
	f.store.beforeLock = func() { f.now = testNow.Add(MaxReservationTTL + time.Second) }

	if err := f.service.GuardMutation(context.Background(), reservation.UserID, reservation.ConnectionID); err != nil {
		t.Fatalf("GuardMutation() after the lock wait = %v, want no block", err)
	}
}

func TestExpireStaleReadsClockInsideLock(t *testing.T) {
	f := newFixture(t)
	first := f.mustReserve(f.proxy("a.txt"))
	f.store.beforeLock = func() { f.now = testNow.Add(MaxReservationTTL + time.Second) }
	expired, err := f.service.ExpireStale(context.Background(), first.UserID, first.ConnectionID)
	if err != nil || expired != 1 {
		t.Fatalf("ExpireStale() = %d, %v; want 1, nil", expired, err)
	}
	stored, _ := f.store.reservation(first.ID)
	if stored.Status != StatusExpired {
		t.Fatalf("status = %q, want expired", stored.Status)
	}
}

func TestBeginCompletionHasOneWinner(t *testing.T) {
	f := newFixture(t)
	reservation := f.mustReserve(f.proxy("race.txt"))
	const callers = 8
	results := make([]Reservation, callers)
	errs := make([]error, callers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for index := range callers {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			results[index], errs[index] = f.service.BeginCompletion(context.Background(), BeginCompletionCommand{
				UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
			})
		}(index)
	}
	close(start)
	wg.Wait()

	claimed := 0
	var attemptedAt time.Time
	for index := range callers {
		if errs[index] != nil {
			continue
		}
		claimed++
		if results[index].CompletionAttempted == nil {
			t.Fatalf("winner %d has no completion attempt marker", index)
		}
		attemptedAt = *results[index].CompletionAttempted
	}
	if claimed != 1 {
		t.Fatalf("claim winners = %d, want exactly 1", claimed)
	}
	for index := range callers {
		if errs[index] == nil {
			continue
		}
		requireError(t, errs[index], ErrCompletionAttempted)
		if results[index].ID != reservation.ID || results[index].CompletionAttempted == nil ||
			!results[index].CompletionAttempted.Equal(attemptedAt) {
			t.Fatalf("loser %d = %+v, want pending original state with attempt %v", index, results[index], attemptedAt)
		}
	}
	stored, _ := f.store.reservation(reservation.ID)
	if stored.CompletionAttempted == nil || !stored.CompletionAttempted.Equal(attemptedAt) {
		t.Fatalf("stored attempt = %v, want %v", stored.CompletionAttempted, attemptedAt)
	}
}

func TestCompletionReplayDoesNotExtendGrace(t *testing.T) {
	f := newFixture(t)
	reservation := f.proxyReady("replayed.txt")
	claimedAt := *reservation.CompletionAttempted
	f.advance(MaxReservationTTL + CompletionGrace/2)

	replay, err := f.service.BeginCompletion(context.Background(), BeginCompletionCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
	})
	requireError(t, err, ErrCompletionAttempted)
	if replay.CompletionAttempted == nil || !replay.CompletionAttempted.Equal(claimedAt) {
		t.Fatalf("replay attempt = %v, want original %v", replay.CompletionAttempted, claimedAt)
	}
	var indexCalls int
	if _, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: objectFor(reservation), Index: indexRecorder(3, &indexCalls),
	}); err != nil {
		t.Fatalf("Finalize() within the original grace = %v", err)
	}
}

func TestBeginMultipartSessionClaimsOnce(t *testing.T) {
	f := newFixture(t)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	reservation := f.mustReserve(f.multipart("a.bin", 10))

	claim := f.claimSession(reservation)
	if claim.InitiatedAt.IsZero() {
		t.Fatal("claim has no initiation marker")
	}
	if claim.Reservation.InitiationAttemptedAt == nil || !claim.Reservation.InitiationAttemptedAt.Equal(claim.InitiatedAt) {
		t.Fatalf("claim reservation = %+v, want the initiation marker %v", claim.Reservation, claim.InitiatedAt)
	}
	if claim.Reservation.ProviderUploadID != "" {
		t.Fatalf("ProviderUploadID = %q, want an unknown session before the provider call", claim.Reservation.ProviderUploadID)
	}

	replay, err := f.service.BeginMultipartSession(context.Background(), BeginMultipartSessionCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
	})
	requireError(t, err, ErrInitiationAttempted)
	if !replay.InitiatedAt.Equal(claim.InitiatedAt) || !replay.Reservation.InitiationAttemptedAt.Equal(claim.InitiatedAt) {
		t.Fatalf("replay = %+v, want the original initiation %v", replay, claim.InitiatedAt)
	}
	if replay.Reservation.ProviderUploadID != "" {
		t.Fatalf("replay ProviderUploadID = %q, want unknown", replay.Reservation.ProviderUploadID)
	}

	stored, _ := f.store.reservation(reservation.ID)
	if stored.InitiationAttemptedAt == nil || !stored.InitiationAttemptedAt.Equal(claim.InitiatedAt) {
		t.Fatalf("stored initiation = %v, want %v", stored.InitiationAttemptedAt, claim.InitiatedAt)
	}
}

func TestBeginMultipartSessionHasOneWinner(t *testing.T) {
	f := newFixture(t)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	reservation := f.mustReserve(f.multipart("race.bin", 10))

	const callers = 8
	claims := make([]MultipartSessionClaim, callers)
	errs := make([]error, callers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for index := range callers {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			claims[index], errs[index] = f.service.BeginMultipartSession(context.Background(), BeginMultipartSessionCommand{
				UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
			})
		}(index)
	}
	close(start)
	wg.Wait()

	winner := 0
	var initiatedAt time.Time
	for index := range callers {
		if errs[index] != nil {
			continue
		}
		winner++
		initiatedAt = claims[index].InitiatedAt
	}
	if winner != 1 {
		t.Fatalf("initiation winners = %d, want exactly 1", winner)
	}
	for index := range callers {
		if errs[index] == nil {
			continue
		}
		requireError(t, errs[index], ErrInitiationAttempted)
		if !claims[index].InitiatedAt.Equal(initiatedAt) {
			t.Fatalf("loser %d initiation = %v, want %v", index, claims[index].InitiatedAt, initiatedAt)
		}
	}
	stored, _ := f.store.reservation(reservation.ID)
	if stored.InitiationAttemptedAt == nil || !stored.InitiationAttemptedAt.Equal(initiatedAt) || stored.ProviderUploadID != "" {
		t.Fatalf("stored reservation = %+v, want one unknown initiation", stored)
	}
}

func TestBeginMultipartSessionReturnsKnownSessionState(t *testing.T) {
	f := newFixture(t)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	reservation := f.mustReserve(f.multipart("a.bin", 10))
	claim := f.claimSession(reservation)
	if _, err := f.attachSession(claim, "session-1"); err != nil {
		t.Fatalf("attach = %v", err)
	}

	known, err := f.service.BeginMultipartSession(context.Background(), BeginMultipartSessionCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
	})
	requireError(t, err, ErrSessionConflict)
	if known.Reservation.ProviderUploadID != "session-1" {
		t.Fatalf("known session = %+v, want session-1 to be read", known.Reservation)
	}
	if !known.InitiatedAt.Equal(claim.InitiatedAt) {
		t.Fatalf("known initiation = %v, want %v", known.InitiatedAt, claim.InitiatedAt)
	}
}

func TestBeginMultipartSessionTerminalReplayNeverClaims(t *testing.T) {
	f := newFixture(t)
	completed := f.multipartReady("done.bin", 10)
	listed, browser := plannedParts(completed.Plan())
	var indexCalls int
	if _, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: completed.UserID, ConnectionID: completed.ConnectionID, ReservationID: completed.ID,
		Object: objectFor(completed), ListedParts: listed, BrowserParts: browser,
		Index: indexRecorder(11, &indexCalls),
	}); err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}
	initiatedAt := *completed.InitiationAttemptedAt
	if _, err := f.service.BeginMultipartSession(context.Background(), BeginMultipartSessionCommand{
		UserID: completed.UserID, ConnectionID: completed.ConnectionID, ReservationID: completed.ID,
	}); !errors.Is(err, ErrReservationCompleted) {
		t.Fatalf("completed BeginMultipartSession() error = %v, want ErrReservationCompleted", err)
	}
	stored, _ := f.store.reservation(completed.ID)
	if stored.InitiationAttemptedAt == nil || !stored.InitiationAttemptedAt.Equal(initiatedAt) {
		t.Fatalf("completed initiation = %v, want the original %v", stored.InitiationAttemptedAt, initiatedAt)
	}

	f2 := newFixture(t)
	f2.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	aborted := f2.mustReserve(f2.multipart("abort.bin", 10))
	f2.claimSession(aborted)
	if err := f2.service.Abort(context.Background(), AbortCommand{
		UserID: aborted.UserID, ConnectionID: aborted.ConnectionID, ReservationID: aborted.ID, Reason: "user cancelled",
	}); err != nil {
		t.Fatalf("Abort() error = %v", err)
	}
	if _, err := f2.service.BeginMultipartSession(context.Background(), BeginMultipartSessionCommand{
		UserID: aborted.UserID, ConnectionID: aborted.ConnectionID, ReservationID: aborted.ID,
	}); !errors.Is(err, ErrReservationAborted) {
		t.Fatalf("aborted BeginMultipartSession() error = %v, want ErrReservationAborted", err)
	}

	f3 := newFixture(t)
	f3.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	expiredReservation := f3.mustReserve(f3.multipart("expired.bin", 10))
	f3.advance(MaxMultipartReservationTTL + time.Second)
	if _, err := f3.service.BeginMultipartSession(context.Background(), BeginMultipartSessionCommand{
		UserID: expiredReservation.UserID, ConnectionID: expiredReservation.ConnectionID, ReservationID: expiredReservation.ID,
	}); !errors.Is(err, ErrReservationExpired) {
		t.Fatalf("expired BeginMultipartSession() error = %v, want ErrReservationExpired", err)
	}
	stale, _ := f3.store.reservation(expiredReservation.ID)
	if stale.Status != StatusExpired || stale.InitiationAttemptedAt != nil {
		t.Fatalf("expired reservation = %+v, want expired without an initiation claim", stale)
	}
}

func TestInitiationClaimStaysUnknownUntilExpiry(t *testing.T) {
	f := newFixture(t)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	reservation := f.mustReserve(f.multipart("unknown.bin", 10))
	claim := f.claimSession(reservation)

	state, err := f.service.ReservationState(context.Background(), reservation.UserID, reservation.ConnectionID, reservation.ID)
	if err != nil || state.ProviderUploadID != "" || state.InitiationAttemptedAt == nil {
		t.Fatalf("ReservationState() = %+v, %v; want an unknown initiated session", state, err)
	}

	f.advance(MaxMultipartReservationTTL + time.Second)
	expired, err := f.service.ExpireStale(context.Background(), reservation.UserID, reservation.ConnectionID)
	if err != nil || expired != 1 {
		t.Fatalf("ExpireStale() = %d, %v; want the unattempted initiation released", expired, err)
	}
	stale, _ := f.store.reservation(reservation.ID)
	if stale.Status != StatusExpired || stale.ProviderUploadID != "" {
		t.Fatalf("expired reservation = %+v, want expired with an unchanged unknown session", stale)
	}
	if _, err := f.attachSession(claim, "late-session"); !errors.Is(err, ErrReservationExpired) {
		t.Fatalf("late attach error = %v, want ErrReservationExpired", err)
	}
}

func TestBeginMultipartSessionReadsClockInsideLock(t *testing.T) {
	f := newFixture(t)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	reservation := f.mustReserve(f.multipart("late.bin", 10))
	f.store.beforeLock = func() { f.now = testNow.Add(MaxMultipartReservationTTL + time.Second) }

	_, err := f.service.BeginMultipartSession(context.Background(), BeginMultipartSessionCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
	})
	requireError(t, err, ErrReservationExpired)
	stored, _ := f.store.reservation(reservation.ID)
	if stored.Status != StatusExpired || stored.InitiationAttemptedAt != nil {
		t.Fatalf("reservation = %+v, want expired without an initiation claim", stored)
	}
}

func TestReserveEnforcesConnectionUploadLimit(t *testing.T) {
	tests := []struct {
		name     string
		settings string
		size     int64
		wantErr  error
	}{
		{"default zero is unlimited", `{}`, 4096, nil},
		{"explicit zero is unlimited", `{"max_upload_bytes":0}`, 4096, nil},
		{"malformed legacy setting is unlimited", `{"max_upload_bytes":"1024"}`, 4096, nil},
		{"exact limit is allowed", `{"max_upload_bytes":4096}`, 4096, nil},
		{"over limit is rejected", `{"max_upload_bytes":4096}`, 4097, ErrUploadTooLarge},
		{"stored value above provider max preserves provider max", `{"max_upload_bytes":9223372036854775807}`, cloudstorage.MaxUploadObjectBytes, nil},
		{"provider object limit still applies", `{}`, cloudstorage.MaxUploadObjectBytes + 1, ErrInvalidReservation},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			f.store.connection.Settings = test.settings
			_, err := f.reserve(ReserveCommand{
				Transport: TransportProxy, Name: "limited.txt", SizeBytes: test.size,
				ContentType: "text/plain", IdempotencyKey: f.nextKey(),
			})
			if test.wantErr == nil {
				if err != nil {
					t.Fatalf("Reserve() error = %v", err)
				}
				return
			}
			requireError(t, err, test.wantErr)
			if f.store.count() != 0 {
				t.Fatal("an over-limit upload must not create a reservation")
			}
			if f.nonces != 0 {
				t.Fatal("an over-limit upload must be rejected before a nonce is created")
			}
		})
	}
}

func TestReserveUploadLimitIsPerConnectionAndProvider(t *testing.T) {
	for _, provider := range []string{"google", "onedrive", "dropbox", "s3"} {
		t.Run(provider, func(t *testing.T) {
			limited := newFixture(t)
			limited.store.connection.Provider = provider
			limited.store.connection.Settings = `{"max_upload_bytes":10,"direct_download":true}`
			_, err := limited.reserve(ReserveCommand{
				Transport: TransportProxy, Name: "denied.txt", SizeBytes: 11,
				ContentType: "text/plain", IdempotencyKey: "denied",
			})
			requireError(t, err, ErrUploadTooLarge)

			unlimited := newFixture(t)
			unlimited.store.connection.Provider = provider
			unlimited.store.connection.Settings = `{"direct_download":true}`
			if _, err := unlimited.reserve(ReserveCommand{
				Transport: TransportProxy, Name: "allowed.txt", SizeBytes: 11,
				ContentType: "text/plain", IdempotencyKey: "allowed",
			}); err != nil {
				t.Fatalf("Reserve() without a limit error = %v", err)
			}
		})
	}
}

func TestReserveReplayDoesNotReauthorizeUnderAShrunkLimit(t *testing.T) {
	f := newFixture(t)
	f.store.connection.Settings = `{"max_upload_bytes":10}`
	command := ReserveCommand{Transport: TransportProxy, Name: "kept.txt", SizeBytes: 10, ContentType: "text/plain", IdempotencyKey: "kept"}
	first := f.mustReserve(command)

	f.store.connection.Settings = `{"max_upload_bytes":5}`
	replay := f.mustReserve(command)
	if replay.ID != first.ID {
		t.Fatalf("replay = %+v, want the original reservation", replay)
	}
	// The replay returns the row so the handler can re-check policy before
	// issuing a body read or URL; it is not a new authorization.
	if replay.SizeBytes != 10 || replay.Status != StatusPending {
		t.Fatalf("replay = %+v, want the original pending size", replay)
	}
}

func TestReserveParentRefUsesIndexedNonS3Limit(t *testing.T) {
	longRef := strings.Repeat("p", 2000)
	f := newFixture(t)
	f.store.connection.Provider = "google"
	f.store.parents[5] = Parent{ID: 5, ProviderRef: longRef, Name: "long"}
	reservation := f.mustReserve(ReserveCommand{
		Transport: TransportProxy, ParentID: ptrInt64(5), Name: "under.txt", SizeBytes: 1,
		ContentType: "text/plain", IdempotencyKey: "non-s3-parent",
	})
	if reservation.ParentRef != longRef {
		t.Fatalf("ParentRef length = %d, want the 2000 byte non-S3 provider reference", len(reservation.ParentRef))
	}

	over := newFixture(t)
	over.store.connection.Provider = "google"
	over.store.parents[5] = Parent{ID: 5, ProviderRef: strings.Repeat("p", 2049), Name: "too-long"}
	_, err := over.reserve(ReserveCommand{
		Transport: TransportProxy, ParentID: ptrInt64(5), Name: "over.txt", SizeBytes: 1,
		ContentType: "text/plain", IdempotencyKey: "over-parent",
	})
	requireError(t, err, ErrInvalidReservation)
	if over.store.count() != 0 {
		t.Fatal("an over-limit parent reference must not create a reservation")
	}

	s3 := newFixture(t)
	s3.store.parents[6] = Parent{ID: 6, ProviderRef: strings.Repeat("a", 1024) + "/", Name: "s3-parent"}
	_, err = s3.reserve(ReserveCommand{
		Transport: TransportProxy, ParentID: ptrInt64(6), Name: "key.txt", SizeBytes: 1,
		ContentType: "text/plain", IdempotencyKey: "s3-key-limit",
	})
	requireError(t, err, ErrInvalidReservation)
}

func TestReserveReplayPropagatesExpiryFailure(t *testing.T) {
	f := newFixture(t)
	command := f.proxy("replay.txt")
	command.IdempotencyKey = "replay-failure"
	f.mustReserve(command)
	f.advance(MaxReservationTTL + time.Second)
	boom := errors.New("mark expired failed")
	f.store.markErr = boom

	_, err := f.reserve(command)
	if !errors.Is(err, boom) {
		t.Fatalf("Reserve() error = %v, want the failed expiry transition", err)
	}
	stored, _ := f.store.reservation(1)
	if stored.Status != StatusPending {
		t.Fatalf("status = %q, want the failed transition rolled back", stored.Status)
	}
}

func TestBeginCompletionPropagatesExpiryFailure(t *testing.T) {
	f := newFixture(t)
	reservation := f.mustReserve(f.proxy("late.txt"))
	f.advance(MaxReservationTTL + time.Second)
	boom := errors.New("mark expired failed")
	f.store.markErr = boom

	_, err := f.service.BeginCompletion(context.Background(), BeginCompletionCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
	})
	if !errors.Is(err, boom) {
		t.Fatalf("BeginCompletion() error = %v, want the failed expiry transition", err)
	}
	stored, _ := f.store.reservation(reservation.ID)
	if stored.Status != StatusPending || stored.CompletionAttempted != nil {
		t.Fatalf("reservation = %+v, want the failed transition rolled back", stored)
	}
}

func TestFinalizePropagatesAbortFailure(t *testing.T) {
	f2 := newFixture(t)
	f2.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	staleReservation := f2.multipartReady("stale.bin", 10)
	f2.store.parents[3] = Parent{ID: 3, ProviderRef: "moved/", Name: "docs"}
	boom := errors.New("mark aborted failed")
	f2.store.markErr = boom
	listed, browser := plannedParts(staleReservation.Plan())
	_, err := f2.service.Finalize(context.Background(), FinalizeCommand{
		UserID: staleReservation.UserID, ConnectionID: staleReservation.ConnectionID, ReservationID: staleReservation.ID,
		Object: objectFor(staleReservation), ListedParts: listed, BrowserParts: browser,
		Index: indexRecorder(1, new(int)),
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Finalize() error = %v, want the failed abort transition", err)
	}
	stored, _ := f2.store.reservation(staleReservation.ID)
	if stored.Status != StatusPending || stored.CompletionAttempted == nil {
		t.Fatalf("reservation = %+v, want the failed transition rolled back", stored)
	}
}

func TestInitiationClaimIsNotStolenByWallClock(t *testing.T) {
	f := newFixture(t)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	reservation := f.mustReserve(f.multipart("stuck.bin", 10))
	claim := f.claimSession(reservation)

	f.advance(time.Hour)
	replay, err := f.service.BeginMultipartSession(context.Background(), BeginMultipartSessionCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
	})
	requireError(t, err, ErrInitiationAttempted)
	if !replay.InitiatedAt.Equal(claim.InitiatedAt) {
		t.Fatalf("initiation = %v, want the original claim %v; wall-clock age must not lease it again", replay.InitiatedAt, claim.InitiatedAt)
	}
	stored, _ := f.store.reservation(reservation.ID)
	if stored.ProviderUploadID != "" || !stored.InitiationAttemptedAt.Equal(claim.InitiatedAt) {
		t.Fatalf("stored reservation = %+v, want one unchanged unknown initiation", stored)
	}
}

func TestAttachMultipartSessionReadsClockInsideLock(t *testing.T) {
	f := newFixture(t)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	reservation := f.mustReserve(f.multipart("late-attach.bin", 10))
	claim := f.claimSession(reservation)
	f.store.beforeLock = func() { f.now = testNow.Add(MaxMultipartReservationTTL + time.Second) }

	if _, err := f.attachSession(claim, "late-session"); !errors.Is(err, ErrReservationExpired) {
		t.Fatalf("AttachMultipartSession() after the lock wait error = %v, want ErrReservationExpired", err)
	}
	stored, _ := f.store.reservation(reservation.ID)
	if stored.Status != StatusExpired || stored.ProviderUploadID != "" {
		t.Fatalf("reservation = %+v, want expired without a bound provider session", stored)
	}

	// The committed expiry stays authoritative: a later attach with the same
	// claim must not bind a provider session ID either.
	if _, err := f.attachSession(claim, "later-session"); !errors.Is(err, ErrReservationExpired) {
		t.Fatalf("later AttachMultipartSession() error = %v, want ErrReservationExpired", err)
	}
	retried, _ := f.store.reservation(reservation.ID)
	if retried.Status != StatusExpired || retried.ProviderUploadID != "" {
		t.Fatalf("later reservation = %+v, want expired without a provider session", retried)
	}
}

func TestAbortReadsClockInsideLock(t *testing.T) {
	f := newFixture(t)
	reservation := f.mustReserve(f.proxy("late-abort.txt"))
	f.store.beforeLock = func() { f.now = testNow.Add(MaxReservationTTL + time.Second) }

	err := f.service.Abort(context.Background(), AbortCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID, Reason: "user cancelled",
	})
	requireError(t, err, ErrReservationExpired)
	stored, _ := f.store.reservation(reservation.ID)
	if stored.Status != StatusExpired {
		t.Fatalf("status = %q, want expired; a stale time must not abort a live-at-capture row into a different terminal state", stored.Status)
	}
}

func TestReserveEnforcesDirectUploadUnderConnectionLock(t *testing.T) {
	f := newFixture(t)
	f.store.parents[3] = Parent{ID: 3, ProviderRef: "docs/", Name: "docs"}
	f.store.connection.Settings = `{}`

	_, err := f.reserve(f.multipart("disabled.bin", 8<<20))
	requireError(t, err, ErrDirectUploadDisabled)
	if f.store.count() != 0 || f.nonces != 0 {
		t.Fatal("a disabled direct upload created a reservation or nonce")
	}

	// A policy read before the lock may see true, then a toggle may land before
	// the reservation callback. The decision must use the locked settings.
	f.store.beforeLock = func() { f.store.connection.Settings = `{"direct_upload":false}` }
	f.store.connection.Settings = `{"direct_upload":true}`
	_, err = f.reserve(f.multipart("raced.bin", 8<<20))
	requireError(t, err, ErrDirectUploadDisabled)
	if f.store.count() != 0 || f.nonces != 0 {
		t.Fatal("a stale direct policy created a reservation or nonce")
	}

	f.store.beforeLock = nil
	f.store.connection.Settings = `{"direct_upload":true}`
	reservation := f.mustReserve(f.multipart("enabled.bin", 8<<20))
	if reservation.Transport != TransportMultipart {
		t.Fatalf("transport = %q", reservation.Transport)
	}
}

func TestFinalizeMultipartWithoutBrowserPartsOrListing(t *testing.T) {
	f := newFixture(t)
	reservation := f.multipartReady("no-etag.bin", DefaultPartBytes+1)
	var indexCalls int
	result, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: objectFor(reservation), Index: indexRecorder(123, &indexCalls),
	})
	if err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}
	if result.ItemID != 123 || indexCalls != 1 {
		t.Fatalf("result = %+v, index calls = %d", result, indexCalls)
	}
}

func TestFinalizeRejectsBrowserEvidenceWithoutListing(t *testing.T) {
	f := newFixture(t)
	reservation := f.multipartReady("evidence-only.bin", DefaultPartBytes+1)
	var indexCalls int
	_, err := f.service.Finalize(context.Background(), FinalizeCommand{
		UserID: reservation.UserID, ConnectionID: reservation.ConnectionID, ReservationID: reservation.ID,
		Object: objectFor(reservation), BrowserParts: []Part{{Number: 1, ETag: `"e"`}},
		Index: indexRecorder(1, &indexCalls),
	})
	requireError(t, err, ErrInvalidReservation)
	if indexCalls != 0 {
		t.Fatal("browser-only evidence must not index")
	}
}
