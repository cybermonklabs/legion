package delivery

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAPullRequestGitHubAnswersConflictingHoldsNothing(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedRankedWindowPair(t, ctx, r.pool, 60, 61, "main")
	held := map[string]string{"head-60": windowFree(60), "head-61": "failure Held by #60"}
	free := map[string]string{"head-60": windowFree(60), "head-61": windowFree(61)}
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
		requireVerdicts(t, step.name, windowVerdicts(t, ctx, r.pool), free)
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
	requireVerdicts(t, "after a MERGEABLE read an event fenced off", windowVerdicts(t, ctx, r.pool), free)
	fake.mu.Lock()
	fake.beforeDirect = nil
	delete(fake.direct, 60)
	fake.mu.Unlock()

	pass("MERGEABLE after the event", at("main", "head-60", "MERGEABLE"), nil)
	requireVerdicts(t, "after GitHub answers #60 MERGEABLE", windowVerdicts(t, ctx, r.pool), held)

	pass("CONFLICTING again", at("main", "head-60", "CONFLICTING"), nil)
	requireVerdicts(t, "after GitHub answers #60 CONFLICTING again", windowVerdicts(t, ctx, r.pool), free)

	pass("a push no event reached", at("main", "head-60b", "UNKNOWN"), windowRESTPullAt(60, "LINK-1: the work", "main", "head-60b"))
	if got := readHead(t, ctx, r.pool, "acme/widgets", 60); got.HeadSHA != "head-60b" || got.BaseRef != "main" {
		t.Fatalf("#60's head row after the push = %s on %s, want head-60b on main", got.HeadSHA, got.BaseRef)
	}
	requireVerdicts(t, "after a push to head-60b GitHub answers UNKNOWN", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-60b": windowFree(60), "head-61": "failure Held by #60"})

	pass("a retarget to release", at("release", "head-60b", "CONFLICTING"), windowRESTPullAt(60, "LINK-1: the work", "release", "head-60b"))
	if got := readHead(t, ctx, r.pool, "acme/widgets", 60); got.HeadSHA != "head-60b" || got.BaseRef != "release" {
		t.Fatalf("#60's head row after the retarget = %s on %s, want head-60b on release", got.HeadSHA, got.BaseRef)
	}
	requireVerdicts(t, "after GitHub answers #60 CONFLICTING on release", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-61": windowFree(61)})

	pass("a retarget back to main", at("main", "head-60b", "UNKNOWN"), windowRESTPullAt(60, "LINK-1: the work", "main", "head-60b"))
	if got := readHead(t, ctx, r.pool, "acme/widgets", 60); got.HeadSHA != "head-60b" || got.BaseRef != "main" {
		t.Fatalf("#60's head row after the retarget back = %s on %s, want head-60b on main", got.HeadSHA, got.BaseRef)
	}
	requireVerdicts(t, "after a retarget back to main GitHub answers UNKNOWN", windowVerdicts(t, ctx, r.pool),
		map[string]string{"head-60b": windowFree(60), "head-61": "failure Held by #60"})
}

func windowPullAnswering(number int, base, head string, mergeable any) map[string]any {
	pull := windowTestPullAt(number, base, head)
	pull["mergeable"] = mergeable
	return pull
}

func stallWindowRead(t *testing.T, ctx context.Context, read func(context.Context) error, arm func(stall func())) func() error {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	answer := sync.OnceFunc(func() { close(release) })
	var held atomic.Bool
	arm(func() {
		if held.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	})
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- read(ctx)
	}()
	t.Cleanup(func() {
		answer()
		if err, ok := <-done; ok && err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("the stalled read: %v", err)
		}
	})
	testwait.Receive(t, "the stalled read", entered)
	return func() error {
		answer()
		return testwait.Receive(t, "the stalled read's end", done)
	}
}

func repairWindowMergeability(t *testing.T, ctx context.Context, r *WindowReconcile) {
	t.Helper()
	repair := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, r.logger).WithMergeableReadSince(time.Now().Add(time.Hour), time.Minute)
	repair.clock = clocktest.New(windowTestStart)
	if err := repair.Refresh(ctx); err != nil {
		t.Fatalf("the successor's mergeability repair: %v", err)
	}
}

func windowMergeabilityOf(t *testing.T, ctx context.Context, r *WindowReconcile, number int) (string, time.Time) {
	t.Helper()
	var conflicting, conflictingBase, mergeable, mergeableBase *string
	var readAt time.Time
	if err := r.pool.QueryRow(ctx, `
		select conflicting_head, conflicting_base_ref, mergeable_head, mergeable_base_ref, mergeable_read_at
		from pull_request_window_facts where repo = 'acme/widgets' and number = $1`, number).
		Scan(&conflicting, &conflictingBase, &mergeable, &mergeableBase, &readAt); err != nil {
		t.Fatalf("read #%d's mergeability: %v", number, err)
	}
	return fmt.Sprintf("conflicting %v on %v, mergeable %v on %v",
		windowValue(conflicting), windowValue(conflictingBase), windowValue(mergeable), windowValue(mergeableBase)), readAt
}

// A late MERGEABLE for a head and base leaves the CONFLICTING a successor's mergeability repair read
// later for the same head and base, whether a pull request read or a mergeability repair answered
// late.
func TestALateMergeableLeavesANewerConflictOfTheSameHeadAndBase(t *testing.T) {
	t.Parallel()
	for _, repair := range []bool{false, true} {
		name := "the pull request read"
		if repair {
			name = "the mergeability repair"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newWindowTestReconcileWithoutRateLedger(t, &windowTestCI{present: true})
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("the first pass: %v", err)
			}
			former := r.Pass
			if repair {
				former = r.WithMergeableReadSince(time.Now().Add(time.Hour), time.Minute).Refresh
			}
			fake.mu.Lock()
			fake.direct[7] = windowPullAnswering(7, "main", "head-7", "CONFLICTING")
			fake.pulls = []map[string]any{withReviewPage(windowPullAnswering(7, "main", "head-7", "MERGEABLE"), windowMorePages())}
			fake.mu.Unlock()
			finish := stallWindowRead(t, ctx, former, func(stall func()) {
				fake.mu.Lock()
				defer fake.mu.Unlock()
				if repair {
					fake.beforeDirect = stall
				} else {
					fake.beforeReviews = stall
				}
			})
			repairWindowMergeability(t, ctx, r)
			const want = "conflicting head-7 on main, mergeable none on none"
			if got, _ := windowMergeabilityOf(t, ctx, r, 7); got != want {
				t.Fatalf("control: the successor's repair recorded %s, want %s", got, want)
			}

			fake.mu.Lock()
			fake.direct[7]["mergeable"] = "MERGEABLE"
			fake.mu.Unlock()
			if err := finish(); err != nil {
				t.Fatalf("the former holder's read: %v", err)
			}
			if got, _ := windowMergeabilityOf(t, ctx, r, 7); got != want {
				t.Fatalf("after the former holder's late MERGEABLE: %s, want its successor's %s", got, want)
			}
		})
	}
}

// A late CONFLICTING for a head and base leaves the MERGEABLE a successor's mergeability repair read
// later for the same head and base, so the pull request keeps holding a lower-ranked one.
func TestALateConflictLeavesANewerMergeableOfTheSameHeadAndBaseAndItsHold(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcileWithoutRateLedger(t, &windowTestCI{present: true})
	seedRankedWindowPair(t, ctx, r.pool, 60, 61, "main")
	held := map[string]string{"head-60": windowFree(60), "head-61": "failure Held by #60"}
	low := windowPullAnswering(61, "main", "head-61", "MERGEABLE")
	fake.mu.Lock()
	fake.pulls = []map[string]any{low, windowPullAnswering(60, "main", "head-60", "MERGEABLE")}
	fake.direct[61] = low
	fake.direct[60] = windowPullAnswering(60, "main", "head-60", "MERGEABLE")
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the pass that reads #60 MERGEABLE: %v", err)
	}
	requireVerdicts(t, "control: after GitHub answers #60 MERGEABLE", windowVerdicts(t, ctx, r.pool), held)

	finish := stallWindowRead(t, ctx, r.WithMergeableReadSince(time.Now().Add(time.Hour), time.Minute).Refresh, func(stall func()) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.beforeDirect = stall
	})
	repairWindowMergeability(t, ctx, r)
	requireVerdicts(t, "control: after the successor's repair reads #60 MERGEABLE", windowVerdicts(t, ctx, r.pool), held)

	fake.mu.Lock()
	fake.direct[60] = windowPullAnswering(60, "main", "head-60", "CONFLICTING")
	fake.mu.Unlock()
	if err := finish(); err != nil {
		t.Fatalf("the former holder's repair: %v", err)
	}
	requireVerdicts(t, "after the former holder's late CONFLICTING", windowVerdicts(t, ctx, r.pool), held)
}

// A pull request read that answers its new head late stores the answer, though a repair of the head
// the pull request left stamped the facts row with a newer read since.
func TestARepairOfALeftHeadDoesNotRefuseALateAnswerForTheNewHead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcileWithoutRateLedger(t, &windowTestCI{present: true})
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	_, before := windowMergeabilityOf(t, ctx, r, 7)
	fake.mu.Lock()
	fake.pulls = []map[string]any{withReviewPage(windowPullAnswering(7, "main", "head-7b", "CONFLICTING"), windowMorePages())}
	fake.direct[7] = windowPullAnswering(7, "main", "head-7b", "CONFLICTING")
	fake.rest[7] = windowRESTPullAt(7, "an approved change", "main", "head-7b")
	fake.mu.Unlock()
	finish := stallWindowRead(t, ctx, r.Pass, func(stall func()) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.beforeReviews = stall
	})
	repairWindowMergeability(t, ctx, r)
	if got, at := windowMergeabilityOf(t, ctx, r, 7); got != "conflicting none on none, mergeable none on none" || !at.After(before) {
		t.Fatalf("control: after the repair of head-7 #7 holds %s, read %s; want no answer, read after %s", got, at, before)
	}

	if err := finish(); err != nil {
		t.Fatalf("the full read: %v", err)
	}
	if got, _ := windowMergeabilityOf(t, ctx, r, 7); got != "conflicting head-7b on main, mergeable none on none" {
		t.Fatalf("after the full read's late answer for head-7b: %s, want conflicting head-7b on main, mergeable none on none", got)
	}
}

// A pull request read that answers a retargeted head on its new base late stores the answer, though a
// repair aimed at the head on its old base stamped the facts row with a newer read since and the
// conflict that read left for the old base still stands.
func TestARepairOfALeftBaseDoesNotRefuseALateAnswerForTheNewBase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcileWithoutRateLedger(t, &windowTestCI{present: true})
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "head-7", HeadRef: "branch-7", BaseRef: "release", State: "open"}); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowPullAnswering(7, "release", "head-7", "CONFLICTING")}
	fake.mu.Unlock()
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the pass that reads #7 CONFLICTING on release: %v", err)
	}
	const onRelease = "conflicting head-7 on release, mergeable none on none"
	got, before := windowMergeabilityOf(t, ctx, r, 7)
	if got != onRelease {
		t.Fatalf("control: #7 on release holds %s, want %s", got, onRelease)
	}
	fake.mu.Lock()
	fake.pulls = []map[string]any{withReviewPage(windowPullAnswering(7, "main", "head-7", "MERGEABLE"), windowMorePages())}
	fake.direct[7] = windowPullAnswering(7, "main", "head-7", "MERGEABLE")
	fake.rest[7] = windowRESTPullAt(7, "an approved change", "main", "head-7")
	fake.mu.Unlock()
	finish := stallWindowRead(t, ctx, r.Pass, func(stall func()) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.beforeReviews = stall
	})
	repairWindowMergeability(t, ctx, r)
	if got, at := windowMergeabilityOf(t, ctx, r, 7); got != onRelease || !at.After(before) {
		t.Fatalf("control: after the repair aimed at release #7 holds %s, read %s; want %s, read after %s", got, at, onRelease, before)
	}

	if err := finish(); err != nil {
		t.Fatalf("the full read: %v", err)
	}
	if got, _ := windowMergeabilityOf(t, ctx, r, 7); got != "conflicting none on none, mergeable head-7 on main" {
		t.Fatalf("after the full read's late answer for head-7 on main: %s, want conflicting none on none, mergeable head-7 on main", got)
	}
}

// A pull request that moves from head-7b to head-7 and back takes its late answer for head-7b,
// though a repair of head-7 stamped the facts row with a newer read since and the conflict an earlier
// read left for head-7b still stands.
func TestAHeadThatComesBackTakesItsLateAnswerOverARepairOfTheHeadBetween(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcileWithoutRateLedger(t, &windowTestCI{present: true})
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	moveTo := func(step, head string, answer map[string]any) {
		t.Helper()
		if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: head, HeadRef: "branch-7", BaseRef: "main", State: "open"}); err != nil {
			t.Fatal(err)
		}
		fake.mu.Lock()
		fake.pulls = []map[string]any{answer}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	moveTo("the pass at head-7b", "head-7b", windowPullAnswering(7, "main", "head-7b", "CONFLICTING"))
	moveTo("the pass back at head-7", "head-7", windowTestPullAt(7, "main", "head-7"))
	const between = "conflicting head-7b on main, mergeable none on none"
	got, before := windowMergeabilityOf(t, ctx, r, 7)
	if got != between {
		t.Fatalf("control: #7 back at head-7 holds %s, want %s", got, between)
	}
	fake.mu.Lock()
	fake.pulls = []map[string]any{withReviewPage(windowPullAnswering(7, "main", "head-7b", "MERGEABLE"), windowMorePages())}
	fake.direct[7] = windowPullAnswering(7, "main", "head-7b", "MERGEABLE")
	fake.rest[7] = windowRESTPullAt(7, "an approved change", "main", "head-7b")
	fake.mu.Unlock()
	finish := stallWindowRead(t, ctx, r.Pass, func(stall func()) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.beforeReviews = stall
	})
	repairWindowMergeability(t, ctx, r)
	if got, at := windowMergeabilityOf(t, ctx, r, 7); got != between || !at.After(before) {
		t.Fatalf("control: after the repair of head-7 #7 holds %s, read %s; want %s, read after %s", got, at, between, before)
	}

	if err := finish(); err != nil {
		t.Fatalf("the full read: %v", err)
	}
	if got, _ := windowMergeabilityOf(t, ctx, r, 7); got != "conflicting none on none, mergeable head-7b on main" {
		t.Fatalf("after the full read's late answer for head-7b: %s, want conflicting none on none, mergeable head-7b on main", got)
	}
}
