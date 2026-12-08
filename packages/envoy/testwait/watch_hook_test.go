package testwait

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A watcher whose Cleanup registration cancels its test's Context and drops the callback stands
// for no running test. A later spent give-up names no wait of it, even after any timer Watch armed
// for its deadline bound has run.
func TestAWatcherWhoseCleanupNeverRunsStandsForNoRunningTest(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	double := &cleanupCancelsAndDrops{TB: t, ctx: ctx, cancel: cancel}
	key := watcherKey(double)
	t.Cleanup(func() { watchers.Delete(key) })
	now := time.Now()
	Watch(double, endedDeadline("DroppedCleanupsDeadline", now))

	end, bounded := t.Deadline()
	if bounded {
		end = end.Add(-time.Second)
	} else {
		end = time.Now().Add(time.Minute)
	}
	for !BoundTimersRan(double) {
		if !time.Now().Before(end) {
			t.Fatal("the dropped-cleanup test's bound timers have neither run nor been stopped")
		}
		// A span of real time is this row's subject: a timer Watch armed runs on the wall clock,
		// and the give-up must follow its flag. S's internal tests cannot import Envoy's Until,
		// since Envoy's internal/testwait imports S, so this row polls the hook in its own loop.
		time.Sleep(time.Millisecond)
	}
	now = time.Now()
	line, _, _ := strings.Cut(Diagnostics(t, Wait{
		Began: now, End: now.Add(-time.Second), Spent: true, EndDescription: "the observer's end",
	}), "\n")
	t.Logf("the observer's collateral line: %s", line)
	if strings.Contains(line, double.Name()) {
		t.Errorf("the spent give-up's collateral line names a wait of the test whose cleanup never runs; want no wait of it: %s", line)
	}
}

// cleanupCancelsAndDrops models cleanup registration as the test's body ends without its callback
// ever running. Its context and name distinguish its lifetime from the test that observes it.
type cleanupCancelsAndDrops struct {
	testing.TB
	ctx    context.Context
	cancel context.CancelFunc
}

func (d *cleanupCancelsAndDrops) Context() context.Context { return d.ctx }
func (d *cleanupCancelsAndDrops) Cleanup(func())           { d.cancel() }
func (d *cleanupCancelsAndDrops) Name() string             { return d.TB.Name() + "/dropped" }
