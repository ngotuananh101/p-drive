package uploads

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"go.laravel.com/db"
)

func TestReservationRowColumnsMatchDBFields(t *testing.T) {
	fields := db.Fields(reflect.TypeOf(reservationRow{}))
	mapped := make(map[string]bool, len(fields))
	for _, field := range fields {
		mapped[field.Column] = true
	}
	columns := strings.Split(reservationColumns, ",")
	if len(fields) != len(columns) {
		t.Fatalf("db.Fields mapped %d columns, reservationColumns has %d", len(fields), len(columns))
	}
	for _, column := range columns {
		if !mapped[column] {
			t.Errorf("reservationRow has no db field for column %q", column)
		}
	}
}

func TestReservationRowMapsInitiationClaim(t *testing.T) {
	found := false
	for _, field := range db.Fields(reflect.TypeOf(reservationRow{})) {
		if field.Column == "initiation_attempted_at" {
			found = true
		}
	}
	if !found {
		t.Fatal("reservationRow does not map initiation_attempted_at")
	}
	if !strings.Contains(reservationColumns, "initiation_attempted_at") {
		t.Fatal("reservationColumns omits initiation_attempted_at")
	}

	attemptedAt := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	row := reservationRow{InitiationAttemptedAt: &attemptedAt}
	if row.reservation().InitiationAttemptedAt == nil || !row.reservation().InitiationAttemptedAt.Equal(attemptedAt) {
		t.Fatal("reservationRow.reservation() drops the initiation claim")
	}
}
