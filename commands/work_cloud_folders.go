package commands

import (
	"context"
	"flag"
	"time"

	"app/jobs"
	"go.laravel.com/console"
)

type WorkCloudFolders struct{ confirm bool }

func (*WorkCloudFolders) Name() string        { return "cloud:work-folders" }
func (*WorkCloudFolders) Description() string { return "Process queued S3 folder operations" }
func (w *WorkCloudFolders) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&w.confirm, "confirm", false, "Allow queued S3 writes and deletions")
}
func (w *WorkCloudFolders) Run(ctx context.Context, c *console.Console) error {
	if !w.confirm {
		c.Error("Pass --confirm to process queued folder mutations.")
		return console.Exit(2)
	}
	for ctx.Err() == nil {
		worked, err := jobs.RunS3FolderOperation(ctx)
		if err != nil {
			return err
		}
		if worked {
			continue
		}
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	return nil
}
