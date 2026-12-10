package cloudstorage

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateUploadName(t *testing.T) {
	for _, name := range []string{"notes.txt", "a b", "ümlaut.md", ".hidden"} {
		if err := ValidateUploadName(name); err != nil {
			t.Errorf("ValidateUploadName(%q) error = %v", name, err)
		}
	}
	for _, name := range []string{"", " ", ".", "..", "a/b", `a\b`, "a\nb", ".pdrive-trash", strings.Repeat("a", 1025)} {
		if err := ValidateUploadName(name); !errors.Is(err, ErrInvalidName) {
			t.Errorf("ValidateUploadName(%q) error = %v, want ErrInvalidName", name, err)
		}
	}
}

func TestS3DestinationKey(t *testing.T) {
	key, err := S3DestinationKey("docs/", "notes.txt")
	if err != nil || key != "docs/notes.txt" {
		t.Fatalf("S3DestinationKey() = %q, %v", key, err)
	}
	key, err = S3DestinationKey("", "root.txt")
	if err != nil || key != "root.txt" {
		t.Fatalf("root S3DestinationKey() = %q, %v", key, err)
	}
	for _, parent := range []Ref{"docs", "docs//", "docs/.."} {
		if _, err := S3DestinationKey(parent, "notes.txt"); !errors.Is(err, ErrInvalidRef) {
			t.Errorf("S3DestinationKey(%q) error = %v, want ErrInvalidRef", parent, err)
		}
	}
	if _, err := S3DestinationKey("docs/", "../escape"); !errors.Is(err, ErrInvalidRef) {
		t.Errorf("traversal error = %v", err)
	}
}
