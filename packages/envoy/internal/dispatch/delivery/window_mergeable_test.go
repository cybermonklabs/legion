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

// A former holder's late mergeability answer for a head and base leaves the answer its successor's
// mergeability repair read later for the same head and base, whether the former's pull request read
// or its own mergeability repair answered late.
func TestALateMergeabilityReadOfAHolderThatLostItsLeaseKeepsItsSuccessorsAnswer(t *testing.T) {
	t.Parallel()
	for _, repair := range []bool{false, true} {
		name := "the pull request read"
		if repair {
			name = "the mergeability repair"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r, fake := newWindowTestReconcileWithoutRateLedger(t, &windowTestCI{present: true})
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("the first pass: %v", err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			answer := sync.OnceFunc(func() { close(release) })
			var held atomic.Bool
			stall := func() {
				if held.CompareAndSwap(false, true) {
					close(entered)
					<-release
				}
			}
			former := r.Pass
			fake.mu.Lock()
			fake.direct[7] = windowTestPull(7, "main")
			fake.direct[7]["mergeable"] = "CONFLICTING"
			if repair {
				former = r.WithMergeableReadSince(time.Now().Add(time.Hour), time.Minute).Refresh
				fake.beforeDirect = stall
			} else {
				fake.pulls[0]["mergeable"] = "MERGEABLE"
				fake.pulls[0]["latestOpinionatedReviews"].(map[string]any)["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "page-1"}
				fake.beforeReviews = stall
			}
			fake.mu.Unlock()
			done := make(chan error, 1)
			go func() {
				defer close(done)
				done <- former(ctx)
			}()
			defer func() {
				cancel()
				answer()
				if err, ok := <-done; ok && err != nil && !errors.Is(err, context.Canceled) {
					t.Errorf("cancel the former holder's read: %v", err)
				}
			}()
			testwait.Receive(t, "the former holder's read of #7", entered)

			successor := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, r.logger).WithMergeableReadSince(time.Now().Add(time.Hour), time.Minute)
			successor.clock = clocktest.New(windowTestStart)
			if err := successor.Refresh(ctx); err != nil {
				t.Fatalf("the successor's refresh: %v", err)
			}
			mergeability := func() string {
				t.Helper()
				var conflicting, conflictingBase, mergeable *string
				if err := r.pool.QueryRow(ctx, `select conflicting_head, conflicting_base_ref, mergeable_head from pull_request_window_facts
					where repo = 'acme/widgets' and number = 7`).Scan(&conflicting, &conflictingBase, &mergeable); err != nil {
					t.Fatalf("read #7's mergeability: %v", err)
				}
				return fmt.Sprintf("conflicting %v on %v, mergeable %v", windowValue(conflicting), windowValue(conflictingBase), windowValue(mergeable))
			}
			const want = "conflicting head-7 on main, mergeable none"
			if got := mergeability(); got != want {
				t.Fatalf("control: the successor's mergeability repair recorded %s, want %s", got, want)
			}

			fake.mu.Lock()
			fake.direct[7]["mergeable"] = "MERGEABLE"
			fake.mu.Unlock()
			answer()
			if err := testwait.Receive(t, "the former holder's read", done); err != nil {
				t.Fatalf("the former holder's read: %v", err)
			}
			if got := mergeability(); got != want {
				t.Fatalf("after the former holder's late MERGEABLE: %s, want its successor's %s", got, want)
			}
		})
	}
}

// A pull request read that answers its new head's mergeability late stores it though a repair of the
// head the pull request left stamped the facts row since: that newer read answered nothing for the
// new head.
func TestARepairOfALeftHeadDoesNotRefuseALateAnswerForTheNewHead(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, fake := newWindowTestReconcileWithoutRateLedger(t, &windowTestCI{present: true})
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	stamped := func() (string, time.Time) {
		t.Helper()
		var head string
		var at time.Time
		if err := r.pool.QueryRow(ctx, `select head_sha, mergeable_read_at from pull_request_window_facts
			where repo = 'acme/widgets' and number = 7`).Scan(&head, &at); err != nil {
			t.Fatalf("read #7's facts: %v", err)
		}
		return head, at
	}
	_, first := stamped()
	entered, release := make(chan struct{}), make(chan struct{})
	answer := sync.OnceFunc(func() { close(release) })
	var held atomic.Bool
	fake.mu.Lock()
	moved := windowTestPullAt(7, "main", "head-7b")
	moved["mergeable"] = "CONFLICTING"
	moved["latestOpinionatedReviews"].(map[string]any)["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "page-1"}
	fake.pulls = []map[string]any{moved}
	fake.direct[7] = windowTestPullAt(7, "main", "head-7b")
	fake.direct[7]["mergeable"] = "CONFLICTING"
	fake.rest[7] = windowRESTPullAt(7, "an approved change", "main", "head-7b")
	fake.beforeReviews = func() {
		if held.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}
	fake.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- r.Pass(ctx)
	}()
	defer func() {
		cancel()
		answer()
		if err, ok := <-done; ok && err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("cancel the full read: %v", err)
		}
	}()
	testwait.Receive(t, "the full read of #7 at head-7b", entered)

	repair := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, r.logger).WithMergeableReadSince(time.Now().Add(time.Hour), time.Minute)
	repair.clock = clocktest.New(windowTestStart)
	if err := repair.Refresh(ctx); err != nil {
		t.Fatalf("the mergeability repair: %v", err)
	}
	if head, at := stamped(); head != "head-7" || !at.After(first) {
		t.Fatalf("control: after the repair #7's facts are at %s, read %s; want head-7, read after %s", head, at, first)
	}

	answer()
	if err := testwait.Receive(t, "the full read", done); err != nil {
		t.Fatalf("the full read: %v", err)
	}
	var conflicting, conflictingBase, mergeable *string
	if err := r.pool.QueryRow(ctx, `select conflicting_head, conflicting_base_ref, mergeable_head from pull_request_window_facts
		where repo = 'acme/widgets' and number = 7`).Scan(&conflicting, &conflictingBase, &mergeable); err != nil {
		t.Fatalf("read #7's mergeability: %v", err)
	}
	if got, want := fmt.Sprintf("conflicting %v on %v, mergeable %v", windowValue(conflicting), windowValue(conflictingBase), windowValue(mergeable)),
		"conflicting head-7b on main, mergeable none"; got != want {
		t.Fatalf("after the full read's late answer for head-7b: %s, want %s", got, want)
	}
}
