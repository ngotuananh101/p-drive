package commands

import (
	"context"
	"flag"
	"fmt"
	"net/mail"
	"strings"
	"unicode/utf8"

	"go.laravel.com/console"
	"go.laravel.com/date"
	"go.laravel.com/db"
)

type CreateOwner struct {
	name  string
	email string
}

func (*CreateOwner) Name() string        { return "owner:create" }
func (*CreateOwner) Description() string { return "Create the sole owner for passwordless sign-in" }

func (command *CreateOwner) Flags(flags *flag.FlagSet) {
	flags.StringVar(&command.name, "name", "", "The owner's name (required)")
	flags.StringVar(&command.email, "email", "", "The owner's email address (required)")
}

func (command *CreateOwner) Run(ctx context.Context, c *console.Console) error {
	name := strings.TrimSpace(command.name)
	email := strings.ToLower(strings.TrimSpace(command.email))
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 255 || strings.ContainsRune(name, 0) {
		c.Error("--name is required and must be at most 255 characters.")
		return console.Exit(2)
	}
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || len(email) > 254 {
		c.Error("--email is required and must be a valid email address.")
		return console.Exit(2)
	}

	// Target the singleton index explicitly so provisioning also requires the migration.
	now := date.Now(ctx)
	result, err := db.Exec(ctx,
		"insert into users (name, email, password, created_at, updated_at) values (?, ?, '', ?, ?) on conflict ((1)) do nothing",
		name, email, now, now)
	if db.IsUniqueViolation(err) {
		c.Error("An owner already exists.")
		return console.Exit(1)
	}
	if err != nil {
		return fmt.Errorf("create owner: %w", err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check owner creation: %w", err)
	}
	if inserted == 0 {
		c.Error("An owner already exists.")
		return console.Exit(1)
	}

	c.Success("Owner created. Sign in with the owner's email address.")
	return nil
}
