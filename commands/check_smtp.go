package commands

import (
	"context"

	"go.laravel.com/config"
	"go.laravel.com/console"

	"app/mails"
)

type CheckSMTP struct{}

func (*CheckSMTP) Name() string { return "mail:check" }
func (*CheckSMTP) Description() string {
	return "Check SMTP connectivity, TLS, authentication and sender without sending a message"
}

func (*CheckSMTP) Run(ctx context.Context, c *console.Console) error {
	if err := mails.CheckSMTP(ctx, config.From(ctx)); err != nil {
		c.Error(err.Error())
		return console.Exit(1)
	}
	c.Success("SMTP accepted the configured sender. No message was sent.")
	return nil
}
