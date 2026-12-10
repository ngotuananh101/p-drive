package uploads

import (
	"reflect"
	"strings"
	"testing"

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
