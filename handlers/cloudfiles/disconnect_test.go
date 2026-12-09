package cloudfiles

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"go.laravel.com/db"
)

func TestDecodeConnectionDeleteAcceptsOnlyTheConfirmationName(t *testing.T) {
	input, err := decodeConnectionDelete(map[string]json.RawMessage{"name": json.RawMessage(`"Team bucket"`)})
	if err != nil {
		t.Fatal(err)
	}
	if input.Name != "Team bucket" {
		t.Fatalf("name = %q", input.Name)
	}
}

func TestDecodeConnectionDeleteRejectsUnknownFieldsAndWrongTypes(t *testing.T) {
	for _, fields := range []map[string]json.RawMessage{
		{"revision": json.RawMessage(`"opaque"`)},
		{"provider": json.RawMessage(`"s3"`)},
		{"name": json.RawMessage(`true`)},
		{"name": json.RawMessage(`{"value":"Team bucket"}`)},
	} {
		_, err := decodeConnectionDelete(fields)
		var fieldErr connectionFieldError
		if !errors.As(err, &fieldErr) {
			t.Fatalf("fields %v error = %v, want a field error", fields, err)
		}
	}
}

func TestValidateConnectionDeleteRequiresTheExactDisplayName(t *testing.T) {
	target := connectionDeleteState{ID: 12, DisplayName: "Team bucket"}

	if err := validateConnectionDelete(target, "Team bucket"); err != nil {
		t.Fatalf("exact name rejected: %v", err)
	}
	for _, name := range []string{"", "   ", "team bucket", "Team bucket ", "Team  bucket"} {
		err := validateConnectionDelete(target, name)
		var fieldErr connectionFieldError
		if name == "" || name == "   " {
			if !errors.As(err, &fieldErr) || string(fieldErr) != "name" {
				t.Fatalf("blank name %q error = %v, want name field error", name, err)
			}
			continue
		}
		if !errors.Is(err, errConnectionNameMismatch) {
			t.Fatalf("name %q error = %v, want name mismatch", name, err)
		}
	}
}

func TestValidateConnectionDeleteBlocksAnyTrashEntry(t *testing.T) {
	target := connectionDeleteState{ID: 12, DisplayName: "Team bucket", HasTrash: true}

	if err := validateConnectionDelete(target, "Team bucket"); !errors.Is(err, errConnectionTrashPending) {
		t.Fatalf("error = %v, want trash pending", err)
	}
}

func TestValidateConnectionDeleteBlocksQueuedOrRunningOperations(t *testing.T) {
	target := connectionDeleteState{ID: 12, DisplayName: "Team bucket", HasActiveOperations: true}

	if err := validateConnectionDelete(target, "Team bucket"); !errors.Is(err, errConnectionOperationsPending) {
		t.Fatalf("error = %v, want operations pending", err)
	}
}

func TestValidateConnectionDeleteAllowsFinishedOperationHistory(t *testing.T) {
	target := connectionDeleteState{ID: 12, DisplayName: "Team bucket"}

	if err := validateConnectionDelete(target, "Team bucket"); err != nil {
		t.Fatalf("finished history blocked delete: %v", err)
	}
}

func TestValidateConnectionDeleteChecksTheNameBeforeOtherBlockers(t *testing.T) {
	target := connectionDeleteState{DisplayName: "Team bucket", HasTrash: true, HasActiveOperations: true}

	if err := validateConnectionDelete(target, "Other"); !errors.Is(err, errConnectionNameMismatch) {
		t.Fatalf("error = %v, want name mismatch first", err)
	}
}

func TestDeleteFailureReturnsSafeCodes(t *testing.T) {
	cases := []struct {
		err    error
		status int
		body   string
	}{
		{errConnectionNotFound, 404, ""},
		{errConnectionNameMismatch, 409, `"code":"name_mismatch"`},
		{errConnectionTrashPending, 409, `"code":"trash_pending"`},
		{errConnectionOperationsPending, 409, `"code":"operations_pending"`},
		{&db.QueryError{Failure: db.LockTimeout}, 409, `"code":"busy"`},
		{fmt.Errorf("lock connection: %w", &db.QueryError{Failure: db.LockTimeout}), 409, `"code":"busy"`},
		{connectionFieldError("name"), 422, `"field":"name"`},
	}
	for _, tc := range cases {
		response := deleteFailure(tc.err)
		if response.Status != tc.status {
			t.Fatalf("error %v status = %d, want %d", tc.err, response.Status, tc.status)
		}
		if tc.body != "" && !bytes.Contains(response.Body, []byte(tc.body)) {
			t.Fatalf("error %v body = %s, want %s", tc.err, response.Body, tc.body)
		}
		if bytes.Contains(response.Body, []byte("SQL")) || bytes.Contains(response.Body, []byte("pq:")) {
			t.Fatalf("error %v leaked database text: %s", tc.err, response.Body)
		}
	}
}

func stringsEqual(a, b string) bool { return a == b }
