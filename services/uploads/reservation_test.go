package uploads

import (
	"errors"
	"strings"
	"testing"
	"time"

	"app/services/cloudstorage"
)

func TestPlanPartsBounds(t *testing.T) {
	for _, size := range []int64{0, -1, cloudstorage.MaxUploadObjectBytes + 1} {
		if _, err := PlanParts(size); !errors.Is(err, ErrInvalidReservation) {
			t.Errorf("PlanParts(%d) error = %v, want invalid", size, err)
		}
	}
}

func TestPlanPartsLayout(t *testing.T) {
	sizes := []int64{
		1,
		5 << 20,
		DefaultPartBytes,
		DefaultPartBytes + 1,
		17 << 20,
		100 << 20,
		10 << 30,
		cloudstorage.MaxUploadObjectBytes,
	}
	for _, size := range sizes {
		plan, err := PlanParts(size)
		if err != nil {
			t.Fatalf("PlanParts(%d) error = %v", size, err)
		}
		if plan.PartCount < 1 || plan.PartCount > MaxParts {
			t.Errorf("PlanParts(%d) count = %d", size, plan.PartCount)
		}
		if plan.PartSize < 1 || plan.PartSize > MaxPartBytes {
			t.Errorf("PlanParts(%d) part size = %d", size, plan.PartSize)
		}
		if plan.PartCount > 1 && plan.PartSize < MinPartBytes {
			t.Errorf("PlanParts(%d) part size %d below provider minimum", size, plan.PartSize)
		}
		var total int64
		for number := 1; number <= plan.PartCount; number++ {
			partSize := expectedPartSize(plan, number)
			if partSize <= 0 {
				t.Errorf("PlanParts(%d) part %d size = %d", size, number, partSize)
			}
			if number < plan.PartCount && partSize < MinPartBytes {
				t.Errorf("PlanParts(%d) non-final part %d size = %d", size, number, partSize)
			}
			total += partSize
		}
		if total != size {
			t.Errorf("PlanParts(%d) parts sum to %d", size, total)
		}
	}
}

func TestPlanPartsNeedsMoreThanDefaultMaximum(t *testing.T) {
	size := int64(MaxParts+1) * DefaultPartBytes
	plan, err := PlanParts(size)
	if err != nil {
		t.Fatalf("PlanParts() error = %v", err)
	}
	if plan.PartSize <= DefaultPartBytes {
		t.Errorf("part size = %d, want larger than default for %d bytes", plan.PartSize, size)
	}
	if plan.PartCount > MaxParts {
		t.Errorf("part count = %d, want at most %d", plan.PartCount, MaxParts)
	}
}

func TestReservationLiveAndTerminal(t *testing.T) {
	reservation := Reservation{Status: StatusPending, ExpiresAt: testNow.Add(time.Minute)}
	if !reservation.Live(testNow) || reservation.Terminal() {
		t.Error("pending future reservation must be live and not terminal")
	}
	if reservation.Live(reservation.ExpiresAt) {
		t.Error("reservation at its expiry must not be live")
	}
	for _, status := range []Status{StatusCompleted, StatusAborted, StatusExpired} {
		reservation.Status = status
		if reservation.Live(testNow) || !reservation.Terminal() {
			t.Errorf("status %q must be terminal", status)
		}
	}
}

func TestReservationExpiry(t *testing.T) {
	expiry, err := reservationExpiry(testNow, 0, nil, TransportProxy)
	if err != nil || !expiry.Equal(testNow.Add(DefaultReservationTTL)) {
		t.Fatalf("default expiry = %v, %v", expiry, err)
	}
	expiry, err = reservationExpiry(testNow, time.Hour, nil, TransportProxy)
	if err != nil || !expiry.Equal(testNow.Add(MaxReservationTTL)) {
		t.Fatalf("capped expiry = %v, %v", expiry, err)
	}
	credential := testNow.Add(time.Minute)
	expiry, err = reservationExpiry(testNow, time.Hour, &credential, TransportProxy)
	if err != nil || !expiry.Equal(credential) {
		t.Fatalf("credential expiry = %v, %v", expiry, err)
	}
	past := testNow.Add(-time.Second)
	if _, err := reservationExpiry(testNow, time.Minute, &past, TransportProxy); !errors.Is(err, ErrCredentialsExpired) {
		t.Fatalf("expired credential error = %v", err)
	}
	if _, err := reservationExpiry(testNow, -time.Second, nil, TransportProxy); !errors.Is(err, ErrInvalidReservation) {
		t.Fatalf("negative ttl error = %v", err)
	}
}

func TestReservationExpiryWindowIsTransportSpecific(t *testing.T) {
	proxy, err := reservationExpiry(testNow, 0, nil, TransportProxy)
	if err != nil || !proxy.Equal(testNow.Add(MaxReservationTTL)) {
		t.Fatalf("proxy default = %v, %v; want %v", proxy, err, testNow.Add(MaxReservationTTL))
	}
	multipart, err := reservationExpiry(testNow, 0, nil, TransportMultipart)
	if err != nil || !multipart.Equal(testNow.Add(MaxMultipartReservationTTL)) {
		t.Fatalf("multipart default = %v, %v; want %v", multipart, err, testNow.Add(MaxMultipartReservationTTL))
	}
	long, err := reservationExpiry(testNow, 48*time.Hour, nil, TransportMultipart)
	if err != nil || !long.Equal(testNow.Add(MaxMultipartReservationTTL)) {
		t.Fatalf("multipart cap = %v, %v; want %v", long, err, testNow.Add(MaxMultipartReservationTTL))
	}
	credential := testNow.Add(2 * time.Hour)
	capped, err := reservationExpiry(testNow, 0, &credential, TransportMultipart)
	if err != nil || !capped.Equal(credential) {
		t.Fatalf("multipart credential cap = %v, %v; want %v", capped, err, credential)
	}
	if _, err := reservationExpiry(testNow, time.Minute, nil, TransportKind("bogus")); !errors.Is(err, ErrInvalidReservation) {
		t.Fatalf("unknown transport error = %v, want ErrInvalidReservation", err)
	}
}

func TestCompletionDeadlineIsExpiryPlusGrace(t *testing.T) {
	reservation := Reservation{Status: StatusPending, ExpiresAt: testNow.Add(time.Hour)}
	if got := reservation.CompletionDeadline(); !got.Equal(testNow.Add(time.Hour + CompletionGrace)) {
		t.Fatalf("CompletionDeadline() = %v", got)
	}
	if !completionInFlight(Reservation{Status: StatusPending, ExpiresAt: testNow, CompletionAttempted: &testNow}, testNow.Add(CompletionGrace-time.Second)) {
		t.Fatal("completion inside grace must be in flight")
	}
	if completionInFlight(Reservation{Status: StatusPending, ExpiresAt: testNow, CompletionAttempted: &testNow}, testNow.Add(CompletionGrace)) {
		t.Fatal("completion at the deadline must not be in flight")
	}
}

func TestNormalizeContentType(t *testing.T) {
	values := map[string]bool{
		"text/plain":                true,
		"application/octet-stream":  true,
		"text/plain; charset=utf-8": true,
		"":                          false,
		"not a media type":          false,
		"text/plain\r\nx: y":        false,
		strings.Repeat("a", 256):    false,
	}
	for value, valid := range values {
		_, err := normalizeContentType(value)
		if valid && err != nil {
			t.Errorf("normalizeContentType(%q) error = %v", value, err)
		}
		if !valid && !errors.Is(err, ErrInvalidReservation) {
			t.Errorf("normalizeContentType(%q) error = %v, want invalid", value, err)
		}
	}
	canonical, err := normalizeContentType("Text/Plain; Charset=UTF-8")
	if err != nil || !sameContentType(canonical, "text/plain; charset=utf-8") {
		t.Fatalf("canonical content type = %q, %v", canonical, err)
	}
}

func TestValidatePartsRejectsUnexpectedLayout(t *testing.T) {
	reservation := Reservation{Transport: TransportMultipart, SizeBytes: DefaultPartBytes + 1, PartSize: DefaultPartBytes, PartCount: 2}
	listed, browser := plannedParts(reservation.Plan())
	if err := reservation.ValidateParts(listed, browser); err != nil {
		t.Fatalf("ValidateParts() error = %v", err)
	}
	if err := (Reservation{Transport: TransportProxy, SizeBytes: 1}).ValidateParts(nil, nil); !errors.Is(err, ErrPartMismatch) {
		t.Fatalf("proxy ValidateParts error = %v", err)
	}
}

func TestValidateObject(t *testing.T) {
	reservation := Reservation{
		DestinationRef: "docs/a.txt",
		SizeBytes:      10,
		ContentType:    "text/plain",
		Nonce:          "nonce",
	}
	object := ObjectMetadata{SizeBytes: 10, ContentType: "text/plain", Nonce: "nonce", ProviderRef: "docs/a.txt"}
	if err := reservation.validateObject(object); err != nil {
		t.Fatalf("validateObject() error = %v", err)
	}
	object.ProviderRef = ""
	if err := reservation.validateObject(object); err != nil {
		t.Fatalf("empty provider ref for a known key error = %v", err)
	}
	object.ContentType = "Text/Plain"
	if err := reservation.validateObject(object); err != nil {
		t.Fatalf("provider-normalized content type error = %v", err)
	}

	opaque := Reservation{SizeBytes: 1, ContentType: "text/plain", Nonce: "n"}
	if err := opaque.validateObject(ObjectMetadata{SizeBytes: 1, ContentType: "text/plain", Nonce: "n"}); !errors.Is(err, ErrMetadataMismatch) {
		t.Fatalf("opaque missing provider ref error = %v", err)
	}
}

func TestIndexedRef(t *testing.T) {
	reservation := Reservation{DestinationRef: "docs/a.txt"}
	if ref := reservation.IndexedRef(ObjectMetadata{}); ref != "docs/a.txt" {
		t.Errorf("fallback ref = %q", ref)
	}
	if ref := reservation.IndexedRef(ObjectMetadata{ProviderRef: "remote-1"}); ref != "remote-1" {
		t.Errorf("reported ref = %q", ref)
	}
}

func TestReservationExpirySubsecondBoundary(t *testing.T) {
	expiry, err := reservationExpiry(testNow, 250*time.Millisecond, nil, TransportProxy)
	if err != nil || !expiry.Equal(testNow.Add(MinReservationTTL)) {
		t.Fatalf("subsecond ttl = %v, %v; want minimum %v", expiry, err, MinReservationTTL)
	}
	expiry, err = reservationExpiry(testNow, time.Nanosecond, nil, TransportProxy)
	if err != nil || !expiry.Equal(testNow.Add(MinReservationTTL)) {
		t.Fatalf("nanosecond ttl = %v, %v; want minimum %v", expiry, err, MinReservationTTL)
	}

	shortCredential := testNow.Add(500 * time.Millisecond)
	if _, err := reservationExpiry(testNow, time.Minute, &shortCredential, TransportProxy); !errors.Is(err, ErrCredentialsExpired) {
		t.Fatalf("temporary credential error = %v, want credentials expiry", err)
	}
	minimumCredential := testNow.Add(MinReservationTTL)
	expiry, err = reservationExpiry(testNow, time.Minute, &minimumCredential, TransportProxy)
	if err != nil || !expiry.Equal(minimumCredential) {
		t.Fatalf("minimum credential = %v, %v", expiry, err)
	}
	longerCredential := testNow.Add(1500 * time.Millisecond)
	expiry, err = reservationExpiry(testNow, time.Minute, &longerCredential, TransportProxy)
	if err != nil || !expiry.Equal(longerCredential) {
		t.Fatalf("subsecond credential = %v, %v", expiry, err)
	}
}

func TestContentTypesMatchByParsedMIME(t *testing.T) {
	tests := []struct {
		expected string
		actual   string
		want     bool
	}{
		{"text/plain", "Text/Plain", true},
		{"text/plain; charset=utf-8", "text/plain; charset=UTF-8", true},
		{"text/plain", "text/plain; charset=utf-8", false},
		{"text/plain; charset=utf-8", "text/plain", false},
		{"text/plain", "application/octet-stream", false},
		{"text/plain", "", false},
	}
	for _, test := range tests {
		if got := sameContentType(test.expected, test.actual); got != test.want {
			t.Errorf("sameContentType(%q, %q) = %v, want %v", test.expected, test.actual, got, test.want)
		}
	}
}
