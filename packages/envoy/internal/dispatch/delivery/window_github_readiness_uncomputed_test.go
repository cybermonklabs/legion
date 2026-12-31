package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

// GitHub drops a pull request's mergeable answer at each push to its base and computes it only once
// it is asked, so a sweep that finds UNKNOWN has made GitHub compute it. The readiness repair asks
// again within a minute, with no event to come, and stores the answer. A draft lands nothing and is
// not asked again.
//
// Fails where a pending answer counts as a whole read: nothing asks again before the next sweep.
func TestAMergeableAnswerThatGitHubStillComputesIsAskedForAgainSoon(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, answer, want string
		draft              bool
	}{
		{"it merges", "MERGEABLE", "MERGEABLE", false},
		{"it conflicts", "CONFLICTING", "CONFLICTING", false},
		{"a draft", "MERGEABLE", "UNKNOWN", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			clk := clocktest.New(windowTestStart)
			r, fake := newReadinessTestReconcileWithClock(t, clk)
			pull := readinessTestPull("UNKNOWN", "base")
			merge := pull["potentialMergeCommit"]
			pull["potentialMergeCommit"], pull["isDraft"] = nil, tc.draft
			fake.pulls = []map[string]any{pull}
			primeReadiness(t, r)
			if got := readGitHubReadinessTest(t, r); got["conflict"] != "UNKNOWN" || got["mergeability_pending"] != true {
				t.Fatalf("setup: the sweep stored %v, want a pending answer", got)
			}
			fake.mu.Lock()
			pull["mergeable"] = tc.answer
			if tc.answer == "MERGEABLE" {
				pull["potentialMergeCommit"] = merge
			}
			fake.mu.Unlock()
			reads := readinessReadsOfSeven(fake)
			for end := clk.Now().Add(time.Minute); ; {
				next, err := r.refreshGitHubReadiness(ctx)
				if err != nil {
					t.Fatalf("the repair at %v: %v", clk.Now(), err)
				}
				if next.IsZero() || next.After(end) {
					break
				}
				clk.Set(next)
			}
			if got := readGitHubReadinessTest(t, r)["conflict"]; got != tc.want {
				t.Errorf("a minute after the sweep #7's answer is %v, want %s; the repair asked GitHub for #7 %d times", got, tc.want, readinessReadsOfSeven(fake)-reads)
			}
			if again := readinessReadsOfSeven(fake) - reads; tc.draft && again != 0 {
				t.Errorf("the repair asked GitHub for the draft #7 %d times, want none", again)
			}
		})
	}
}

// The sweep and the readiness repair are two loops, and two processes can hold their leases, so a
// sweep that leaves a pending answer wakes the repair, which then waits until the time to ask again.
//
// Fails where the sweep stores that time and tells nobody: the repair sleeps until some other event.
func TestASweepThatLeavesAPendingAnswerWakesTheReadinessRepair(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	pull := readinessTestPull("UNKNOWN", "base")
	pull["potentialMergeCommit"] = nil
	fake.pulls = []map[string]any{pull}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	wakes := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readGitHubReadinessTest(t, r); got["conflict"] != "UNKNOWN" || got["mergeability_pending"] != true {
		t.Fatalf("setup: the sweep stored %v, want a pending answer", got)
	}
	if wake := notifiedBeforeMarker(t, ctx, r.pool, wakes, MergeWindowRefreshChannel); wake == nil {
		t.Error("the sweep left #7's answer pending and woke no readiness repair")
	}
}
