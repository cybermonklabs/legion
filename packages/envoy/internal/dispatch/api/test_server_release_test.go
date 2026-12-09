package api

import (
	"fmt"
	"runtime"
	"testing"
	"weak"
)

// A test's server stops being reachable once its test and that test's cleanups have run, also when
// testing keeps the finished test. testing holds a finished parallel test's *T in its parent's list
// of parallel subtests until the parent ends, the binary's root for a top-level test, so until the
// package's last parallel test ends, and that *T still holds each closure its cleanups registered
// (common.runCleanup shortens the slice and leaves the closure in its backing array). The server's
// cleanups, registered with t.Cleanup, kept the server, with its route tables, route index and
// delivery attributor, for the rest of the run; newRegisteredTestServer registers them through
// testcleanup.Add, which drops each closure once it has run. Each lifecycle here is a parallel
// test under a parent this test keeps to its end, and the count of the lifecycles' servers still
// reachable after a collection stays at zero however many lifecycles have run.
func TestAFinishedParallelTestsServerIsReleased(t *testing.T) {
	// Not parallel: it calls runtime.GC, which the whole process shares, and counts what each
	// collection leaves of the lifecycles' servers.
	const lifecycles = 20
	refs := make([]weak.Pointer[server], lifecycles)
	// Each lifecycle's parent, kept to the end as testing keeps a finished parallel test's parent.
	var groups []*testing.T
	first := 0
	for i := range lifecycles {
		t.Run(fmt.Sprintf("lifecycle-%02d", i), func(group *testing.T) {
			groups = append(groups, group)
			group.Run("server", func(st *testing.T) {
				st.Parallel()
				_, _, _, served := newRegisteredTestServer(st, testServerOptions{})
				refs[i] = weak.Make(served)
			})
		})
		// t.Run has returned, so the parallel subtest and every cleanup it registered have run.
		if refs[i] == (weak.Pointer[server]{}) {
			t.Skipf("lifecycle-%02d built no server (its subtest skipped or stopped before it), so there is no server to count", i)
		}
		runtime.GC()
		runtime.GC()
		reachable := 0
		for _, ref := range refs[:i+1] {
			if ref.Value() != nil {
				reachable++
			}
		}
		t.Logf("lifecycle-%02d: %d of %d servers still reachable", i, reachable, i+1)
		if i == 0 {
			first = reachable
			continue
		}
		// The tolerance is zero: a lifecycle's cleanups wait out every goroutine of its server
		// (waitBackgroundOf, the document service's shutdown), so once they have run nothing but a
		// kept closure can still reach it.
		if reachable != first {
			t.Fatalf("after lifecycle-%02d %d servers are still reachable, against %d after lifecycle-00: a finished test's cleanups keep its server",
				i, reachable, first)
		}
	}
	if first != 0 {
		t.Fatalf("after lifecycle-00 %d server is still reachable, want 0", first)
	}
	runtime.KeepAlive(groups)
}
