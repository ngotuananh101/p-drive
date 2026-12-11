package cloudfiles

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/session"
	"go.laravel.com/web"
	"go.laravel.com/webtest"

	"app/models"
	"app/services/uploads"
)

const (
	chunkFinishPath = "/clouds/42/items/uploads/7/chunks/finish"
	chunkStatusPath = "/clouds/42/items/uploads/7/chunks"
	chunkOwnerToken = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

var chunkFinishNow = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

func newChunkFinishReservation(t *testing.T, sizeBytes int64) ChunkReservation {
	t.Helper()
	token, err := uploads.NewUploadID()
	if err != nil {
		t.Fatal(err)
	}

	return ChunkReservation{
		Reservation: uploads.Reservation{
			ID: 7, UserID: 7, ConnectionID: 42, Provider: "s3", Transport: uploads.TransportProxy,
			Name: "file.bin", DestinationRef: "folder/file.bin", SizeBytes: sizeBytes,
			Status: uploads.StatusPending, ExpiresAt: chunkFinishNow.Add(time.Hour),
		},
		Token:           token,
		IntakeStatus:    uploads.ChunkIntakeReceiving,
		IntakeExpiresAt: chunkFinishNow.Add(uploads.ChunkIntakeTTL),
	}
}

func newChunkIntakeRecord(t *testing.T, reservation ChunkReservation, startedAt time.Time) uploads.ChunkIntakeRecord {
	t.Helper()
	snapshot, err := uploads.NewChunkIntakeSnapshot(reservation.Reservation, reservation.Token, startedAt)
	if err != nil {
		t.Fatalf("NewChunkIntakeSnapshot() error = %v", err)
	}

	return uploads.NewChunkIntakeRecord(snapshot)
}

// stagedChunkRecord commits the first count chunks of a pinned intake.
func stagedChunkRecord(t *testing.T, reservation ChunkReservation, count int64) uploads.ChunkIntakeRecord {
	t.Helper()
	record := newChunkIntakeRecord(t, reservation, chunkFinishNow)
	record, err := record.BeginStaging(chunkFinishNow, chunkOwnerToken)
	if err != nil {
		t.Fatalf("BeginStaging() error = %v", err)
	}
	total, err := uploads.ChunkCount(reservation.SizeBytes)
	if err != nil {
		t.Fatal(err)
	}
	if count > total {
		t.Fatalf("commit %d chunks of %d", count, total)
	}
	for index := int64(0); index < count; index++ {
		length, err := uploads.ChunkLength(reservation.SizeBytes, index)
		if err != nil {
			t.Fatal(err)
		}
		record, err = record.CommitChunk(chunkFinishNow, chunkOwnerToken, index, length)
		if err != nil {
			t.Fatalf("CommitChunk(%d) error = %v", index, err)
		}
	}

	return record
}

func fullyStagedRecord(t *testing.T, reservation ChunkReservation) uploads.ChunkIntakeRecord {
	t.Helper()
	total, err := uploads.ChunkCount(reservation.SizeBytes)
	if err != nil {
		t.Fatal(err)
	}

	return stagedChunkRecord(t, reservation, total)
}

func queuedChunkRecord(t *testing.T, reservation ChunkReservation) uploads.ChunkIntakeRecord {
	t.Helper()
	queued, err := fullyStagedRecord(t, reservation).FinishIntake(chunkFinishNow)
	if err != nil {
		t.Fatalf("FinishIntake() error = %v", err)
	}

	return queued
}

// fakeChunkFinishStore is an in-memory ChunkIntakeStore for the handler tests.
// conflicts makes the next Save calls fail with a revision conflict.
type fakeChunkFinishStore struct {
	mu        sync.Mutex
	records   map[int64]uploads.ChunkIntakeRecord
	saveErr   error
	conflicts int
	saves     int
}

func newFakeChunkFinishStore(records ...uploads.ChunkIntakeRecord) *fakeChunkFinishStore {
	store := &fakeChunkFinishStore{records: map[int64]uploads.ChunkIntakeRecord{}}
	for _, record := range records {
		record.Version = 1
		store.records[record.Snapshot.ReservationID] = cloneChunkFinishRecord(record)
	}

	return store
}

func (s *fakeChunkFinishStore) Load(_ context.Context, userID, connectionID, reservationID int64) (uploads.ChunkIntakeRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[reservationID]
	if !ok || record.Snapshot.UserID != userID || record.Snapshot.ConnectionID != connectionID {
		return uploads.ChunkIntakeRecord{}, false, nil
	}

	return cloneChunkFinishRecord(record), true, nil
}

func (s *fakeChunkFinishStore) Save(_ context.Context, record uploads.ChunkIntakeRecord) (uploads.ChunkIntakeRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saves++
	if s.conflicts > 0 {
		s.conflicts--

		return uploads.ChunkIntakeRecord{}, uploads.ErrChunkIntakeRevision
	}
	if s.saveErr != nil {
		return uploads.ChunkIntakeRecord{}, s.saveErr
	}
	stored, ok := s.records[record.Snapshot.ReservationID]
	switch {
	case ok && stored.Version != record.Version:
		return uploads.ChunkIntakeRecord{}, uploads.ErrChunkIntakeRevision
	case !ok && record.Version != 0:
		return uploads.ChunkIntakeRecord{}, uploads.ErrChunkIntakeRevision
	}
	saved := cloneChunkFinishRecord(record)
	saved.Version = record.Version + 1
	s.records[record.Snapshot.ReservationID] = saved

	return cloneChunkFinishRecord(saved), nil
}

func (s *fakeChunkFinishStore) replace(record uploads.ChunkIntakeRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[record.Snapshot.ReservationID] = cloneChunkFinishRecord(record)
}

func (s *fakeChunkFinishStore) record(reservationID int64) uploads.ChunkIntakeRecord {
	s.mu.Lock()
	defer s.mu.Unlock()

	return cloneChunkFinishRecord(s.records[reservationID])
}

func cloneChunkFinishRecord(record uploads.ChunkIntakeRecord) uploads.ChunkIntakeRecord {
	clone := record
	if record.Manifest != nil {
		clone.Manifest = append([]uploads.ChunkManifestEntry(nil), record.Manifest...)
	}
	if record.StagingLease != nil {
		lease := *record.StagingLease
		clone.StagingLease = &lease
	}
	if record.Handoff != nil {
		handoff := *record.Handoff
		clone.Handoff = &handoff
	}
	if record.ProviderClaim != nil {
		claim := *record.ProviderClaim
		clone.ProviderClaim = &claim
	}

	return clone
}

func newChunkFinishTestClient(t *testing.T, store uploads.ChunkIntakeStore, reservations *fakeChunkReservations) *webtest.Client {
	t.Helper()

	cfg := config.Default()
	cfg.Session.Encrypt = false
	cfg.Session.Cookie = "pdrive_chunk_finish_test_session"
	cfg.Session.Lifetime = time.Hour

	finish := NewChunkFinish(store, reservations)
	finish.now = func(context.Context) time.Time { return chunkFinishNow }
	// No test database: run the same work without a real transaction.
	finish.transactions = func(ctx context.Context, work func(context.Context) (*web.Response, error)) (*web.Response, error) {
		return work(ctx)
	}

	router := routing.New()
	group := router.JSON().Middleware(
		middleware.StartSession{Store: session.NewMemoryStore(time.Hour)},
		middleware.ValidateCSRFToken{},
		auth.Via(func(*web.Request) (*models.User, error) { return &models.User{ID: 7}, nil }),
	)
	group.Get("/clouds/{connection}/items/uploads/{upload}/chunks", finish.Status)
	group.Post("/clouds/{connection}/items/uploads/{upload}/chunks/finish", finish.Finish)

	handler, err := router.Handler()
	if err != nil {
		t.Fatal(err)
	}

	return webtest.New(t, &web.Kernel{Config: cfg, Handler: handler, Logger: slog.New(slog.DiscardHandler)})
}

func chunkFinishReservations(reservation ChunkReservation) *fakeChunkReservations {
	return &fakeChunkReservations{reservation: reservation}
}

func chunkFinishFailure(t *testing.T, response *webtest.Response) (string, int) {
	t.Helper()
	body := decodeUploadBody(t, response)
	code, ok := body["code"].(string)
	if !ok {
		t.Fatalf("failure body has no code: %s", response.Body)
	}

	return code, response.Status
}

func TestChunkFinishQueuesAndRepeatsIdempotently(t *testing.T) {
	reservation := newChunkFinishReservation(t, 10)
	store := newFakeChunkFinishStore(stagedChunkRecord(t, reservation, 1))
	client := newChunkFinishTestClient(t, store, chunkFinishReservations(reservation))

	response := client.PostJSON(chunkFinishPath, map[string]any{})
	if response.Status != http.StatusOK {
		t.Fatalf("finish status = %d body = %s", response.Status, response.Body)
	}
	if body := decodeUploadBody(t, response); body["status"] != "queued" {
		t.Fatalf("finish body = %s", response.Body)
	}
	stored := store.record(reservation.ID)
	if stored.Status != uploads.ChunkIntakeQueued || stored.Handoff == nil || !stored.Handoff.QueuedAt.Equal(chunkFinishNow) {
		t.Fatalf("stored record = %+v", stored)
	}
	if stored.Version != 2 || stored.StagingLease != nil {
		t.Fatalf("stored revision = %d, lease = %+v", stored.Version, stored.StagingLease)
	}

	repeat := client.PostJSON(chunkFinishPath, map[string]any{})
	if repeat.Status != http.StatusOK {
		t.Fatalf("repeat status = %d body = %s", repeat.Status, repeat.Body)
	}
	if body := decodeUploadBody(t, repeat); body["status"] != "queued" {
		t.Fatalf("repeat body = %s", repeat.Body)
	}
	repeated := store.record(reservation.ID)
	if repeated.Version != 2 || repeated.Handoff == nil || !repeated.Handoff.QueuedAt.Equal(chunkFinishNow) {
		t.Fatalf("a repeated finish must not bump the revision that a worker claim depends on: %+v", repeated)
	}
}

func TestChunkFinishRejectsIncompleteManifest(t *testing.T) {
	reservation := newChunkFinishReservation(t, 10)
	store := newFakeChunkFinishStore(stagedChunkRecord(t, reservation, 0))
	client := newChunkFinishTestClient(t, store, chunkFinishReservations(reservation))

	response := client.PostJSON(chunkFinishPath, map[string]any{})
	code, status := chunkFinishFailure(t, response)
	if code != "chunk_manifest_incomplete" || status != http.StatusConflict {
		t.Fatalf("failure = %s/%d, want chunk_manifest_incomplete/409", code, status)
	}
	if stored := store.record(reservation.ID); stored.Status != uploads.ChunkIntakeReceiving {
		t.Fatalf("incomplete finish changed the record: %+v", stored)
	}
}

func TestChunkFinishHidesForeignOrMissingIntake(t *testing.T) {
	reservation := newChunkFinishReservation(t, 10)
	foreign := chunkFinishReservations(reservation)
	foreign.reservation.UserID = 8
	foreignClient := newChunkFinishTestClient(t, newFakeChunkFinishStore(stagedChunkRecord(t, reservation, 1)), foreign)
	if code, status := chunkFinishFailure(t, foreignClient.PostJSON(chunkFinishPath, map[string]any{})); code != "not_found" || status != http.StatusNotFound {
		t.Fatalf("foreign finish = %s/%d, want not_found/404", code, status)
	}

	missing := newChunkFinishTestClient(t, newFakeChunkFinishStore(), chunkFinishReservations(reservation))
	if code, status := chunkFinishFailure(t, missing.PostJSON(chunkFinishPath, map[string]any{})); code != "not_found" || status != http.StatusNotFound {
		t.Fatalf("missing finish = %s/%d, want not_found/404", code, status)
	}
	if code, status := chunkFinishFailure(t, missing.Get(chunkStatusPath)); code != "not_found" || status != http.StatusNotFound {
		t.Fatalf("missing status = %s/%d, want not_found/404", code, status)
	}
}

func TestChunkFinishRefusesClaimedAndTerminalStates(t *testing.T) {
	reservation := newChunkFinishReservation(t, 10)
	queued := queuedChunkRecord(t, reservation)
	claimed, err := queued.ClaimProviderWrite(chunkFinishNow)
	if err != nil {
		t.Fatal(err)
	}
	unconfirmed, err := claimed.MarkUnconfirmed()
	if err != nil {
		t.Fatal(err)
	}
	verified, err := claimed.MarkVerified()
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := stagedChunkRecord(t, reservation, 0).Cancel(chunkFinishNow)
	if err != nil {
		t.Fatal(err)
	}
	failed, err := stagedChunkRecord(t, reservation, 0).MarkFailed("provider_failure")
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name   string
		record uploads.ChunkIntakeRecord
		code   string
		status int
	}{
		{name: "transferring", record: claimed, code: "already_claimed", status: http.StatusConflict},
		{name: "unconfirmed", record: unconfirmed, code: "already_claimed", status: http.StatusConflict},
		{name: "verified", record: verified, code: "verified", status: http.StatusGone},
		{name: "cancelled", record: cancelled, code: "cancelled", status: http.StatusGone},
		{name: "failed", record: failed, code: "failed", status: http.StatusGone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := newFakeChunkFinishStore(tt.record)
			client := newChunkFinishTestClient(t, store, chunkFinishReservations(reservation))
			code, status := chunkFinishFailure(t, client.PostJSON(chunkFinishPath, map[string]any{}))
			if code != tt.code || status != tt.status {
				t.Fatalf("failure = %s/%d, want %s/%d", code, status, tt.code, tt.status)
			}
			if store.saves != 0 {
				t.Fatalf("%s finish saved the record", tt.name)
			}
		})
	}
}

func TestChunkFinishExpiresReceivingIntake(t *testing.T) {
	reservation := newChunkFinishReservation(t, 10)
	reservation.IntakeExpiresAt = chunkFinishNow.Add(-time.Minute)
	record := newChunkIntakeRecord(t, reservation, chunkFinishNow.Add(-25*time.Hour))
	client := newChunkFinishTestClient(t, newFakeChunkFinishStore(record), chunkFinishReservations(reservation))

	code, status := chunkFinishFailure(t, client.PostJSON(chunkFinishPath, map[string]any{}))
	if code != "expired" || status != http.StatusGone {
		t.Fatalf("failure = %s/%d, want expired/410", code, status)
	}
}

func TestChunkFinishIgnoresTheReservationWindow(t *testing.T) {
	reservation := newChunkFinishReservation(t, 10)
	// The expiry sweep demotes the reservation row after its short window while
	// the pinned intake is still receiving.
	reservation.Status = uploads.StatusExpired
	reservation.ExpiresAt = chunkFinishNow.Add(-time.Hour)
	store := newFakeChunkFinishStore(stagedChunkRecord(t, reservation, 1))
	client := newChunkFinishTestClient(t, store, chunkFinishReservations(reservation))

	response := client.PostJSON(chunkFinishPath, map[string]any{})
	if response.Status != http.StatusOK {
		t.Fatalf("finish status = %d body = %s, want a live intake to hand off", response.Status, response.Body)
	}
	if body := decodeUploadBody(t, response); body["status"] != "queued" {
		t.Fatalf("finish body = %s", response.Body)
	}
	if stored := store.record(reservation.ID); stored.Status != uploads.ChunkIntakeQueued {
		t.Fatalf("stored record = %+v", stored)
	}
}

func TestChunkFinishRetriesARevisionConflict(t *testing.T) {
	reservation := newChunkFinishReservation(t, 10)
	store := newFakeChunkFinishStore(stagedChunkRecord(t, reservation, 1))
	store.conflicts = 1
	client := newChunkFinishTestClient(t, store, chunkFinishReservations(reservation))

	response := client.PostJSON(chunkFinishPath, map[string]any{})
	if response.Status != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Status, response.Body)
	}
	if stored := store.record(reservation.ID); stored.Status != uploads.ChunkIntakeQueued {
		t.Fatalf("stored record = %+v", stored)
	}
	if store.saves != 2 {
		t.Fatalf("saves = %d, want one conflict and one success", store.saves)
	}
}

func TestChunkFinishReportsAContinuousRevisionConflict(t *testing.T) {
	reservation := newChunkFinishReservation(t, 10)
	store := newFakeChunkFinishStore(stagedChunkRecord(t, reservation, 1))
	store.conflicts = 99
	client := newChunkFinishTestClient(t, store, chunkFinishReservations(reservation))

	code, status := chunkFinishFailure(t, client.PostJSON(chunkFinishPath, map[string]any{}))
	if code != "conflict" || status != http.StatusConflict {
		t.Fatalf("failure = %s/%d, want conflict/409", code, status)
	}
	if stored := store.record(reservation.ID); stored.Status != uploads.ChunkIntakeReceiving {
		t.Fatalf("conflicted finish changed the record: %+v", stored)
	}
}

func TestChunkFinishRejectsMalformedRequests(t *testing.T) {
	reservation := newChunkFinishReservation(t, 10)
	client := newChunkFinishTestClient(t, newFakeChunkFinishStore(stagedChunkRecord(t, reservation, 1)), chunkFinishReservations(reservation))

	notJSON := httptest.NewRequest(http.MethodPost, chunkFinishPath, strings.NewReader("{}"))
	response := client.Do(notJSON)
	if code, status := chunkFinishFailure(t, response); code != "unsupported_media_type" || status != http.StatusUnsupportedMediaType {
		t.Fatalf("non-JSON finish = %s/%d, want unsupported_media_type/415", code, status)
	}

	malformed := httptest.NewRequest(http.MethodPost, chunkFinishPath, strings.NewReader("{"))
	malformed.Header.Set("Content-Type", "application/json")
	response = client.Do(malformed)
	if response.Status != http.StatusBadRequest {
		t.Fatalf("malformed finish status = %d body = %s, want 400", response.Status, response.Body)
	}
}

func TestChunkStatusView(t *testing.T) {
	reservation := newChunkFinishReservation(t, 10)
	expiresAtMS := chunkFinishNow.Add(uploads.ChunkIntakeTTL).UnixMilli()
	for _, tt := range []struct {
		name   string
		record uploads.ChunkIntakeRecord
		want   chunkStatusView
	}{
		{
			name:   "receiving",
			record: stagedChunkRecord(t, reservation, 0),
			want:   chunkStatusView{Status: "receiving", ChunksReceived: 0, ChunksRequired: 1, ExpiresAtMS: expiresAtMS},
		},
		{
			name:   "partially received",
			record: stagedChunkRecord(t, reservation, 1),
			want:   chunkStatusView{Status: "receiving", ChunksReceived: 1, ChunksRequired: 1, ExpiresAtMS: expiresAtMS},
		},
		{
			name:   "queued",
			record: queuedChunkRecord(t, reservation),
			want:   chunkStatusView{Status: "queued", ChunksReceived: 1, ChunksRequired: 1, ExpiresAtMS: expiresAtMS},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := newChunkFinishTestClient(t, newFakeChunkFinishStore(tt.record), chunkFinishReservations(reservation))
			response := client.Get(chunkStatusPath)
			if response.Status != http.StatusOK {
				t.Fatalf("status = %d body = %s", response.Status, response.Body)
			}
			var view chunkStatusView
			if err := json.Unmarshal([]byte(response.Body), &view); err != nil {
				t.Fatalf("body is not the status view: %v: %s", err, response.Body)
			}
			if view != tt.want {
				t.Fatalf("view = %+v, want %+v", view, tt.want)
			}
		})
	}
}

func TestChunkStatusHidesForeignIntake(t *testing.T) {
	reservation := newChunkFinishReservation(t, 10)
	foreign := chunkFinishReservations(reservation)
	foreign.reservation.UserID = 8
	client := newChunkFinishTestClient(t, newFakeChunkFinishStore(stagedChunkRecord(t, reservation, 0)), foreign)

	code, status := chunkFinishFailure(t, client.Get(chunkStatusPath))
	if code != "not_found" || status != http.StatusNotFound {
		t.Fatalf("foreign status = %s/%d, want not_found/404", code, status)
	}
}

func TestChunkFinishMapsStoreFailure(t *testing.T) {
	reservation := newChunkFinishReservation(t, 10)
	store := newFakeChunkFinishStore(stagedChunkRecord(t, reservation, 1))
	store.saveErr = errors.New("database unavailable")
	client := newChunkFinishTestClient(t, store, chunkFinishReservations(reservation))

	if code, status := chunkFinishFailure(t, client.PostJSON(chunkFinishPath, map[string]any{})); code != "chunk_finish_failed" || status != http.StatusInternalServerError {
		t.Fatalf("store failure = %s/%d, want chunk_finish_failed/500", code, status)
	}
}
