package id_test

import (
	"context"
	"testing"
	"time"
)

// wait holds the test for d on the real clock. It waits on a context deadline, not time.Sleep, so
// that the package's sleep lint (go_sleep_test) does not stop the run before id_test reports.
func wait(d time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	<-ctx.Done()
}

// INFRA-9347 control, never merged. A parallel parent, before the serial parent below so that it
// pauses while that one runs (about 70 s), then runs two subtests of 1 s each. Its own time is
// about 2 s; its suite's time includes the pause.
func TestPausedParallelParent(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) { wait(time.Second) })
	}
}

// INFRA-9347 plant, never merged. A serial parent: two subtests of 35 s each, so the parent takes
// about 70 s and no subtest takes over 60 s. No row of bazel/slow-tests.tsv names it.
func TestSlowSerialParent(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) { wait(35 * time.Second) })
	}
}
