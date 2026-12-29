package delivery

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowConflictRecord reads the exact-head conflict record of #number the way the previous
// release reads it: CONFLICTING or MERGEABLE only at the head and base of its head row.
func windowConflictRecord(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) string {
	t.Helper()
	var record string
	if err := pool.QueryRow(ctx, `
		select case
			when f.conflicting_head = h.head_sha and f.conflicting_base_ref = h.base_ref then $3::text
			when f.mergeable_head = h.head_sha and f.mergeable_base_ref = h.base_ref then $4::text
			else $5::text
		end
		from pull_request_heads h join pull_request_window_facts f on f.repo = $1 and f.number = h.number
		where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open'`,
		repo, number, mergewindow.MergeableConflicting, mergewindow.MergeableYes, mergewindow.MergeableUnknown).Scan(&record); err != nil {
		t.Fatalf("read the conflict record of #%d: %v", number, err)
	}
	return record
}

// The ordinary census preserves its exact-head conflict record for rollback.
// The observed facts, not that record, decide readiness in the running image.
func TestTheOrdinaryCensusKeepsConflictAnswersBoundToHeadAndBase(t *testing.T) {
	t.Parallel()
	r, fake := newWindowVerdictReconcile(t)
	ctx := t.Context()
	seedRankedWindowPair(t, ctx, r.pool, 60, 61, "main")
	held := map[string]string{"head-60": windowFree(60), "head-61": "failure Held by #60"}
	requireConflict := func(step, want string) {
		t.Helper()
		if got := windowConflictRecord(t, ctx, r.pool, "acme/widgets", 60); got != want {
			t.Fatalf("%s: ordinary conflict for #60 = %q, want %q", step, got, want)
		}
	}
	requireVerdicts(t, "before GitHub answers a conflict", windowVerdicts(t, ctx, r.pool), held)

	at := func(base, head string, mergeable any) map[string]any {
		pull := windowTestPullAt(60, base, head)
		pull["mergeable"] = mergeable
		return pull
	}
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
