package cancel_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
)

// Both processes remain alive while a destroyed event waits between its snapshots.
// A different process can win the second pass. Count every outgoing request,
// including JWT installation lookups and token mints, across that handover.
func TestDestroyedEventAcrossWorkersHasSingleWorkerRequestBudget(t *testing.T) {
	t.Parallel()
	prepare := func(r *rig) int64 {
		removed := groupRun(3103, 9, 1, 3103, ago(10))
		r.gh.add(removed, replacement(3104, removed, ago(8)))
		r.gh.change(func(f *fakeGitHub) { f.refs[removed.HeadBranch] = gone })
		return r.record(destroyedOf("guid-removed", removed, "dequeued"))
	}

	alone := newRig(t)
	aloneID := prepare(alone)
	alone.drain(alone.worker("alone", alone.db.Pool))
	alone.requirePosts(3103, 3104)
	alone.requireOutcome(aloneID, "guid-removed", cancel.OutcomeCancelled)
	alone.requireEveryRequestLogged()

	r := newRig(t)
	id := prepare(r)
	one := r.worker("one", r.db.Pool)
	two := r.worker("two", r.otherPool())
	next := one.Pass(t.Context())
	if next.IsZero() || !next.After(r.clock.Now()) {
		t.Fatalf("first snapshot returned %v, want a later due time", next)
	}
	r.requirePosts()
	r.clock.Set(next)
	r.drain(two)
	one.Pass(t.Context())
	two.Pass(t.Context())
	r.requirePosts(3103, 3104)
	r.requireOutcome(id, "guid-removed", cancel.OutcomeCancelled)
	r.requireEveryRequestLogged()

	got, want := kinds(r.gh.sent()), kinds(alone.gh.sent())
	t.Logf("combined calls: %v; one worker: %v", got, want)
	for kind, count := range got {
		if count > want[kind] {
			t.Errorf("two live workers sent %d %s requests, want no more than one worker's %d", count, kind, want[kind])
		}
	}
}
