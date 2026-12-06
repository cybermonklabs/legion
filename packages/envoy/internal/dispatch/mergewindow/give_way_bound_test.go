package mergewindow_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// TestTheGiveWayPassRunsAtTheBound: a repository gives way at the first moment the start of its
// last complete read is more than GitHubReadBound old, and no event wakes the evaluator then, so a
// pass whose repository would give way before PassInterval answers that moment as its next pass,
// and the pass at that moment posts the give-way. A complete read before it wakes the evaluator
// itself (dispatch_merge_window) and moves the moment on.
// Negative control: answer PassInterval alone, and the pass 11 minutes after the read began
// answers the 16th minute, a minute after the window should have given way.
func TestTheGiveWayPassRunsAtTheBound(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	x.h.Approve(2, x.q)
	read := time.Now().UTC().Truncate(time.Second)
	if _, err := x.h.Store.Pool.Exec(t.Context(), `update merge_window_repositories set read_at = $1`, read); err != nil {
		t.Fatalf("set the start of the last complete read: %v", err)
	}
	x.h.Clock = clocktest.New(read.Add(11 * time.Minute))
	x.h.Evaluator.Clock = x.h.Clock

	next := x.h.Pass()
	x.w.require(t, "the pass 11 minutes after the last complete read began", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
	if bound := read.Add(mergewindow.GitHubReadBound + time.Nanosecond); !next.Equal(bound) {
		t.Fatalf("the pass 11 minutes after the last complete read began answers its next pass at %s, want %s, the first moment past GitHubReadBound",
			next.Format(time.RFC3339Nano), bound.Format(time.RFC3339Nano))
	}

	x.h.Clock.Set(next)
	x.h.Pass()
	since := gaveWayPrefix + "GitHub not read since " + read.Format(time.RFC3339)
	x.w.require(t, "the pass at the bound", create(x.p, "success", since), create(x.q, "success", since))
}
