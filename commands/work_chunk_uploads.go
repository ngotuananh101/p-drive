package commands

import (
	"context"
	"time"

	"go.laravel.com/console"

	"app/jobs"
)

const (
	// chunkUploadIdleInterval bounds the wait when the queue is empty, so an
	// idle worker checks for new handoffs without polling continuously.
	chunkUploadIdleInterval = 2 * time.Second
	// chunkUploadRetryInterval bounds the pause after a failed poll. It grows up
	// to chunkUploadMaxRetryInterval so a database or provider outage cannot turn
	// into a tight error loop.
	chunkUploadRetryInterval    = 2 * time.Second
	chunkUploadMaxRetryInterval = time.Minute
	// chunkUploadWorkInterval separates two successful claims. The worker reports
	// a claim it had to release (for example because the transport was not
	// resolvable) as work without an error, so a small pause keeps a persistent
	// resolution failure from retrying the same handoff in a tight loop.
	chunkUploadWorkInterval = 100 * time.Millisecond
)

type chunkUploadWork func(context.Context) (bool, error)

// chunkUploadWait waits for interval or until the context ends. It reports
// whether the wait completed; false means the command must stop.
type chunkUploadWait func(context.Context, time.Duration) bool

// WorkChunkUploads transfers queued proxy chunk uploads to their cloud
// providers until the process is stopped. Run it as a supervised long-running
// worker, like cloud:work-folders:
//
//	laravel cloud:work-chunk-uploads
//
// It is deliberately not scheduled: a provider write must be driven by a
// running worker, not by the web request that handed it off, and the project
// schedules only periodic maintenance commands.
type WorkChunkUploads struct{}

func (*WorkChunkUploads) Name() string { return "cloud:work-chunk-uploads" }
func (*WorkChunkUploads) Description() string {
	return "Transfer queued proxy chunk uploads to their cloud providers"
}

// LongRunning keeps the command outside one process-lifetime trace span.
func (*WorkChunkUploads) LongRunning() bool { return true }

func (*WorkChunkUploads) Run(ctx context.Context, c *console.Console) error {
	runChunkUploadLoop(ctx, c, jobs.RunChunkUpload, waitChunkUpload)

	return nil
}

// runChunkUploadLoop polls the durable chunk queue until ctx ends. Failures back
// off exponentially to a minute; idle polls wait a bounded interval. Only the
// final counts are logged, because the worker is expected to run for weeks.
func runChunkUploadLoop(ctx context.Context, c *console.Console, work chunkUploadWork, wait chunkUploadWait) {
	transferred, failed := 0, 0
	retry := time.Duration(0)
	for ctx.Err() == nil {
		worked, err := work(ctx)
		switch {
		case err != nil:
			failed++
			c.Errorf("chunk upload worker: %v", err)
			retry = nextChunkUploadRetry(retry)
			if !wait(ctx, retry) {
				chunkUploadStopped(c, transferred, failed)
				return
			}
		case worked:
			transferred++
			retry = 0
			if !wait(ctx, chunkUploadWorkInterval) {
				chunkUploadStopped(c, transferred, failed)
				return
			}
		default:
			if !wait(ctx, chunkUploadIdleInterval) {
				chunkUploadStopped(c, transferred, failed)
				return
			}
		}
	}
	chunkUploadStopped(c, transferred, failed)
}

func chunkUploadStopped(c *console.Console, transferred, failed int) {
	c.Infof("chunk upload worker stopped: %d transferred, %d errors", transferred, failed)
}

// nextChunkUploadRetry doubles the failed-poll pause up to the ceiling. A zero
// retry is the first failure.
func nextChunkUploadRetry(previous time.Duration) time.Duration {
	if previous <= 0 {
		return chunkUploadRetryInterval
	}
	if previous >= chunkUploadMaxRetryInterval {
		return chunkUploadMaxRetryInterval
	}
	next := previous * 2
	if next > chunkUploadMaxRetryInterval {
		return chunkUploadMaxRetryInterval
	}

	return next
}

func waitChunkUpload(ctx context.Context, interval time.Duration) bool {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
