package delivery

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The ordinary census preserves its exact-head conflict record for rollback.
// The observed facts, not that record, decide readiness in the running image.
func TestTheOrdinaryCensusKeepsConflictAnswersBoundToHeadAndBase(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedRankedWindowPair(t, ctx, r.pool, 60, 61, "main")
	held := map[string]string{"head-60": windowFree(60), "head-61": "failure Held by #60"}
	requireConflict := func(step, want string) {
		t.Helper()
		rows, err := readWindowPullRequests(ctx, r.pool, windowPullRequests, "acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Head.Number == 60 {
				if row.Facts == nil || row.Facts.Mergeable != want {
					t.Fatalf("%s: ordinary conflict for #60 = %+v, want %s", step, row.Facts, want)
				}
				return
			}
		}
		t.Fatalf("%s: no open head for #60", step)
	}
	requireVerdicts(t, "before GitHub answers a conflict", windowVerdicts(t, ctx, r.pool), held)

	// at is GitHub's answer for #60 on base at head, approved there, with mergeable as its
	// mergeable field.
	at := func(base, head string, mergeable any) map[string]any {
		pull := windowTestPullAt(60, base, head)
		pull["mergeable"] = mergeable
		return pull
	}
	// pass runs a complete pass in which the list answers #61 MERGEABLE at its head and high
	// (none where it is nil), and a REST read of #60, which only a repair of its head row makes,
	// answers rest where it is not nil.
	pass := func(step string, high, rest map[string]any) {
		t.Helper()
		low := windowTestPull(61, "main")
		low["mergeable"] = "MERGEABLE"
		fake.mu.Lock()
		fake.pulls = []map[string]any{low}
		if high != nil {
			fake.pulls = append(fake.pulls, high)
		}
		if rest != nil {
			fake.rest[60] = rest
		}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("%s: Pass: %v", step, err)
		}
	}

	noMergeable := windowTestPullAt(60, "main", "head-60")
	for _, step := range []struct {
		name string
		high map[string]any
	}{
		{"after GitHub answers #60 CONFLICTING", at("main", "head-60", "CONFLICTING")},
		{"after GitHub answers #60 UNKNOWN at the same head and base", at("main", "head-60", "UNKNOWN")},
		{"after GitHub answers #60's mergeable null", at("main", "head-60", nil)},
		{"after GitHub's answer for #60 holds no mergeable", noMergeable},
	} {
		pass(step.name, step.high, nil)
		requireConflict(step.name, mergewindow.MergeableConflicting)
		requireVerdicts(t, step.name, windowVerdicts(t, ctx, r.pool), held)
	}

	// The list omits a possible holder. Its direct read is fenced by a later event.
	var fenced atomic.Bool
	fake.mu.Lock()
	fake.direct[60] = at("main", "head-60", "MERGEABLE")
	fake.beforeDirect = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"},
			`{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"60","head_sha":"head-60","base_ref":"main","draft":"false","state":"open"}`); err != nil {
			t.Error(err)
		}
		fenced.Store(true)
	})
	fake.mu.Unlock()
	pass("a MERGEABLE read an event fenced off", nil, nil)
	if !fenced.Load() {
		t.Fatal("the pass did not read #60 directly, so no event fenced its read")
	}
	requireConflict("after a MERGEABLE read an event fenced off", mergewindow.MergeableConflicting)
	fake.mu.Lock()
	fake.beforeDirect = nil
	delete(fake.direct, 60)
	fake.mu.Unlock()

	pass("MERGEABLE after the event", at("main", "head-60", "MERGEABLE"), nil)
	requireConflict("after GitHub answers #60 MERGEABLE", mergewindow.MergeableYes)

	pass("CONFLICTING again", at("main", "head-60", "CONFLICTING"), nil)
	requireConflict("after GitHub answers #60 CONFLICTING again", mergewindow.MergeableConflicting)

	pass("a push no event reached", at("main", "head-60b", "UNKNOWN"), windowRESTPullAt(60, "LINK-1: the work", "main", "head-60b"))
	if got := readHead(t, ctx, r.pool, "acme/widgets", 60); got.HeadSHA != "head-60b" || got.BaseRef != "main" {
		t.Fatalf("#60's head row after the push = %s on %s, want head-60b on main", got.HeadSHA, got.BaseRef)
	}
	requireConflict("after a push to head-60b GitHub answers UNKNOWN", mergewindow.MergeableUnknown)

	pass("a retarget to release", at("release", "head-60b", "CONFLICTING"), windowRESTPullAt(60, "LINK-1: the work", "release", "head-60b"))
	if got := readHead(t, ctx, r.pool, "acme/widgets", 60); got.HeadSHA != "head-60b" || got.BaseRef != "release" {
		t.Fatalf("#60's head row after the retarget = %s on %s, want head-60b on release", got.HeadSHA, got.BaseRef)
	}
	requireConflict("after GitHub answers #60 CONFLICTING on release", mergewindow.MergeableConflicting)

	pass("a retarget back to main", at("main", "head-60b", "UNKNOWN"), windowRESTPullAt(60, "LINK-1: the work", "main", "head-60b"))
	if got := readHead(t, ctx, r.pool, "acme/widgets", 60); got.HeadSHA != "head-60b" || got.BaseRef != "main" {
		t.Fatalf("#60's head row after the retarget back = %s on %s, want head-60b on main", got.HeadSHA, got.BaseRef)
	}
	requireConflict("after a retarget back to main GitHub answers UNKNOWN", mergewindow.MergeableUnknown)
}
