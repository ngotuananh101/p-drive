package cloudstorage

import (
	"context"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	ErrInvalidName   = errors.New("invalid file name")
	ErrInvalidTarget = errors.New("invalid file destination")
)

// Item is an indexed file or folder that has already been scoped to an owner.
type Item struct {
	ID           int64
	ConnectionID int64
	Ref          Ref
	Name         string
	Folder       bool
}

// Folder identifies an indexed folder. A zero ID and empty Ref designate the root.
type Folder struct {
	ID           int64
	ConnectionID int64
	Ref          Ref
}

// Files binds operations to a single resolved connection. Index reconciliation
// belongs to the caller and must only run after the provider reports success.
type Files struct {
	connectionID int64
	driver       Driver
}

func NewFiles(connectionID int64, driver Driver) (*Files, error) {
	if connectionID <= 0 || driver == nil {
		return nil, ErrInvalidTarget
	}
	return &Files{connectionID: connectionID, driver: driver}, nil
}

func (f *Files) Open(ctx context.Context, item Item) (io.ReadCloser, error) {
	if err := f.checkItem(item); err != nil {
		return nil, err
	}
	if item.Folder {
		return nil, ErrUnsupported
	}
	return f.driver.Open(ctx, item.Ref)
}

func (f *Files) Upload(ctx context.Context, parent Folder, name string, body io.Reader) (Ref, error) {
	if err := f.checkFolder(parent); err != nil {
		return "", err
	}
	if err := validateName(name); err != nil {
		return "", err
	}
	if body == nil {
		return "", ErrInvalidTarget
	}
	return f.driver.Upload(ctx, parent.Ref, name, body)
}

func (f *Files) CreateFolder(ctx context.Context, parent Folder, name string) (Ref, error) {
	if err := f.checkFolder(parent); err != nil {
		return "", err
	}
	if err := validateName(name); err != nil {
		return "", err
	}
	return f.driver.CreateFolder(ctx, parent.Ref, name)
}

func (f *Files) Rename(ctx context.Context, item Item, name string) (Ref, error) {
	if err := f.checkItem(item); err != nil {
		return "", err
	}
	if err := validateName(name); err != nil {
		return "", err
	}
	if item.Name == name {
		return item.Ref, nil
	}
	return f.driver.Rename(ctx, item.Ref, name)
}

// Move is only allowed inside one connection. The provider must reject cycles
// (including moving a directory inside one of its descendants).
func (f *Files) Move(ctx context.Context, item Item, parent Folder) (Ref, error) {
	if err := f.checkItem(item); err != nil {
		return "", err
	}
	if err := f.checkFolder(parent); err != nil {
		return "", err
	}
	if item.ID == parent.ID || item.Ref == parent.Ref {
		return "", ErrInvalidTarget
	}
	if err := validateName(item.Name); err != nil {
		return "", err
	}
	return f.driver.Move(ctx, item.Ref, parent.Ref, item.Name)
}

func (f *Files) checkItem(item Item) error {
	if item.ConnectionID != f.connectionID || item.ID <= 0 || item.Ref == "" {
		return ErrInvalidRef
	}
	return nil
}

func (f *Files) checkFolder(folder Folder) error {
	if folder.ConnectionID != f.connectionID || folder.ID < 0 || (folder.ID == 0) != (folder.Ref == "") {
		return ErrInvalidTarget
	}
	return nil
}

func validateName(name string) error {
	if strings.TrimSpace(name) == "" || name == "." || name == ".." || strings.EqualFold(name, ".pdrive-trash") || !utf8.ValidString(name) || len(name) > 1024 || strings.ContainsAny(name, "/\\") || strings.ContainsFunc(name, unicode.IsControl) {
		return ErrInvalidName
	}
	return nil
}
