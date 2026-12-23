package api

import (
	"fmt"
	"runtime"
	"testing"
	"weak"
)

// testing keeps a finished parallel test's *T in its parent's list until the parent ends.
// common.runCleanup shortens the cleanup slice without clearing its backing array.
//
//nolint:paralleltest // it calls runtime.GC, which the whole process shares, and counts what each collection leaves of the lifecycles' servers.
func TestAFinishedParallelTestsServerIsReleased(t *testing.T) {
	const lifecycles = 20
	refs := make([]weak.Pointer[server], lifecycles)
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
