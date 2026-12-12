//go:build testhooks

package upkeep_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStoppedWorkerResumesWithoutLossOrDouble(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	w, hold := f.worker(t)
	must(t, w.Activate(t.Context()))
	issue := f.create(t, "Original", "")
	drain(t, w, f)
	exec(t, f.Pool, `delete from search_upkeep_enqueues`)
	f.title(t, issue.Key, "Before batch commit")
	first := queuedWrite(t, f, issue.Key)
	entered := make(chan struct{})
	w.BeforeBatchCommit(func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	interrupted := async(func() error { _, err := w.Batch(ctx); return err })
	testwait.Receive(t, "the first worker to apply the batch without committing it", entered)
	cancel()
	if err := testwait.Receive(t, "the canceled batch to return", interrupted); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled batch: %v", err)
	}
	requireAudits(t, f)
	requireQueue(t, f, issue.Key, "Original")
	must(t, hold.Release(t.Context()))
	next, nextHold := f.worker(t)
	if _, err := w.Batch(t.Context()); !errors.Is(err, duty.ErrHoldLost) {
		t.Fatalf("former holder applied or returned a different error: %v", err)
	}
	drain(t, next, f)
	requireAudits(t, f, first)
	must(t, nextHold.Release(t.Context()))
	f.title(t, issue.Key, "After batch commit")
	second := queuedWrite(t, f, issue.Key)
	f.start(t, nil)
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the restarted worker to apply exactly one new write", func() bool {
		return number(t, f, `select count(*) from search_upkeep_enqueues`) == 2 &&
			number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources) == 0
	})
	requireAudits(t, f, first, second)
	requireQueue(t, f, issue.Key, "After batch commit")
	requireNoMarkLeft(t, f)
}
