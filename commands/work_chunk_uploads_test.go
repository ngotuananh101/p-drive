package commands

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"go.laravel.com/console"
)

var errChunkUploadTest = errors.New("queue unavailable")

func TestChunkUploadLoopBacksOffOnErrors(t *testing.T) {
	var waits []time.Duration
	wait := func(_ context.Context, interval time.Duration) bool {
		waits = append(waits, interval)
		return len(waits) < 6
	}
	calls := 0
	work := func(context.Context) (bool, error) {
		calls++
		return false, errChunkUploadTest
	}

	runChunkUploadLoop(context.Background(), console.New(nil, io.Discard, io.Discard), work, wait)

	if calls != 6 {
		t.Fatalf("work calls = %d, want one poll per recorded wait", calls)
	}
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute}
	if len(waits) != len(want) {
		t.Fatalf("waits = %v, want %v", waits, want)
	}
	for i := range want {
		if waits[i] != want[i] {
			t.Fatalf("wait[%d] = %v, want %v", i, waits[i], want[i])
		}
	}
	if next := nextChunkUploadRetry(time.Minute); next != time.Minute {
		t.Fatalf("capped retry = %v, want a minute", next)
	}
}

func TestChunkUploadLoopWaitsIdleWhenQueueIsEmpty(t *testing.T) {
	waits := 0
	wait := func(_ context.Context, interval time.Duration) bool {
		if interval != chunkUploadIdleInterval {
			t.Fatalf("idle wait = %v, want %v", interval, chunkUploadIdleInterval)
		}
		waits++
		return waits < 2
	}
	runChunkUploadLoop(context.Background(), console.New(nil, io.Discard, io.Discard), func(context.Context) (bool, error) {
		return false, nil
	}, wait)

	if waits != 2 {
		t.Fatalf("idle waits = %d, want 2", waits)
	}
}

func TestChunkUploadLoopStopsWhenContextEndsDuringWork(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var stderr strings.Builder
	c := console.New(nil, io.Discard, &stderr)
	polls := 0
	work := func(context.Context) (bool, error) {
		polls++
		cancel()

		return false, nil
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		runChunkUploadLoop(ctx, c, work, waitChunkUpload)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("chunk upload loop did not exit after cancellation")
	}
	if polls != 1 {
		t.Fatalf("polls = %d, want the loop to stop before another poll", polls)
	}
	if !strings.Contains(stderr.String(), "stopped") {
		t.Fatalf("stderr = %q, want the final count report", stderr.String())
	}
}

func TestWorkChunkUploadsExitsOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan error, 1)
	go func() { done <- (&WorkChunkUploads{}).Run(ctx, console.New(nil, io.Discard, io.Discard)) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil on cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("WorkChunkUploads.Run did not return after cancellation")
	}
}

func TestChunkUploadWaitStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if waitChunkUpload(ctx, time.Hour) {
		t.Fatal("wait reported completion after cancellation")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("wait took %v after cancellation", elapsed)
	}
}
