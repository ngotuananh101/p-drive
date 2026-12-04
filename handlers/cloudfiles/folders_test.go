package cloudfiles

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"testing"

	"app/services/cloudstorage"
)

func TestFolderRenameUsesStoredParentAndQueuesMove(t *testing.T) {
	storedParent := int64(41)
	payloadParent := int64(99)
	row := folderItem{Name: "old", ProviderRef: "parent/old/", ParentID: &storedParent}
	input := folderOperationInput{
		Action:   "rename",
		Name:     "new",
		ParentID: json.RawMessage("99"),
	}

	plan, err := planFolderRename(row, input)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Action != "move" {
		t.Fatalf("action = %q, want move", plan.Action)
	}
	if plan.Name != "new" {
		t.Fatalf("name = %q, want new", plan.Name)
	}
	if plan.ParentID == nil || *plan.ParentID != storedParent {
		t.Fatalf("parent = %v, want stored parent %d", plan.ParentID, storedParent)
	}
	if *plan.ParentID == payloadParent {
		t.Fatal("used caller-supplied parent")
	}
}

func TestFolderRenameRejectsBlankName(t *testing.T) {
	row := folderItem{Name: "old", ProviderRef: "old/"}
	if _, err := planFolderRename(row, folderOperationInput{Action: "rename", Name: "  "}); !errors.Is(err, cloudstorage.ErrInvalidName) {
		t.Fatalf("err = %v, want ErrInvalidName", err)
	}
}

func TestFolderOperationInputDecodesLowercaseActionAndName(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantAction string
		wantName   string
	}{
		{name: "rename", body: `{"action":"rename","name":"new"}`, wantAction: "rename", wantName: "new"},
		{name: "restore", body: `{"action":"restore","name":"restored"}`, wantAction: "restore", wantName: "restored"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var input folderOperationInput
			if err := jsonv2.Unmarshal([]byte(tt.body), &input); err != nil {
				t.Fatal(err)
			}
			if input.Action != tt.wantAction {
				t.Errorf("action = %q, want %q", input.Action, tt.wantAction)
			}
			if input.Name != tt.wantName {
				t.Errorf("name = %q, want %q", input.Name, tt.wantName)
			}
		})
	}
}
