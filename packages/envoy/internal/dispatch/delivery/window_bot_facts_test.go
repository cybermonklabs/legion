package delivery

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The merge bot takes a pull request into a group only where strict successes stand at its current
// head and GitHub answers MERGEABLE for that head and base branch. The window's conflict worker
// checks against the current base.
func TestTheLoaderCarriesThePassedChecksAndGitHubsMergeableAnswer(t *testing.T) {
	t.Parallel()

	// The checks that passed at the head are the names GitHub concluded a success there, check
	// runs and commit statuses alike: a run still running, one the record holds no conclusion of,
	// a skipped one and a failed one are no success, and the window's failed checks stand as they
	// were.
	t.Run("the checks that passed at the head", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedWindowRepository(t, ctx, pool)
		seedApprovedSeven(t, ctx, pool, "h1")
		recordWindowSettlement(t, ctx, pool, windowSettlement("h1", 1, []windowSettledRun{
			{"ci-ok", 100, "success"},
			{"lint", 101, "failure"},
			{"slow", 102, ""},
			{"optional", 103, "skipped"},
			{"neutral", 104, "neutral"},
		},
			cistore.StatusRef{Context: "legacy", State: "success", CreatedAt: "2026-01-01T00:01:00Z"},
			cistore.StatusRef{Context: "old", State: "failure", CreatedAt: "2026-01-01T00:01:00Z"}))
		pr := windowSnapshotPull(t, ctx, pool, 7)
		if want := []string{"ci-ok", "legacy"}; !slices.Equal(pr.SuccessfulChecks, want) {
			t.Errorf("the successful checks of #7 at h1 = %v, want %v", pr.SuccessfulChecks, want)
		}
		if want := []string{"ci-ok", "legacy", "neutral", "optional"}; !slices.Equal(pr.PassedChecks, want) {
			t.Errorf("the window's passed checks of #7 at h1 = %v, want %v", pr.PassedChecks, want)
		}
		if want := []string{"lint", "old"}; !slices.Equal(pr.FailedChecks, want) {
			t.Errorf("the failed checks of #7 at h1 = %v, want %v", pr.FailedChecks, want)
		}
	})

	// UNKNOWN or an absent answer clears an affirmative answer. The window separately retains
	// a known conflict while GitHub computes the next answer; that remains not ready for the bot.
	t.Run("GitHub's mergeable answer at the head and base", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		pass := func(step string, mergeable any) {
			t.Helper()
			pull := windowTestPull(7, "main")
			if mergeable != nil {
				pull["mergeable"] = mergeable
			}
			fake.mu.Lock()
			fake.pulls = []map[string]any{pull}
			fake.mu.Unlock()
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("%s: Pass: %v", step, err)
			}
		}
		mergeable := func(step string) string {
			t.Helper()
			facts := windowFactsOf(t, r, 7).Facts
			if facts == nil {
				t.Fatalf("after %s, ReadWindow answers no facts of #7", step)
			}
			return facts.Mergeable
		}
		for _, step := range []struct {
			name      string
			mergeable any
			want      string
		}{
			{"GitHub's first answer holds no mergeable", nil, mergewindow.MergeableUnknown},
			{"GitHub answers MERGEABLE", "MERGEABLE", mergewindow.MergeableYes},
			{"GitHub answers UNKNOWN after MERGEABLE", "UNKNOWN", mergewindow.MergeableUnknown},
			{"GitHub answers CONFLICTING", "CONFLICTING", mergewindow.MergeableConflicting},
			{"GitHub answers UNKNOWN after CONFLICTING", "UNKNOWN", mergewindow.MergeableConflicting},
			{"GitHub's answer holds no mergeable", nil, mergewindow.MergeableConflicting},
			{"GitHub answers MERGEABLE again", "MERGEABLE", mergewindow.MergeableYes},
			{"GitHub's answer holds no mergeable after MERGEABLE", nil, mergewindow.MergeableUnknown},
		} {
			pass(step.name, step.mergeable)
			if got := mergeable(step.name); got != step.want {
				t.Errorf("after %s, #7's mergeable answer = %q, want %q", step.name, got, step.want)
			}
		}
	})

	t.Run("a stacked MERGEABLE answer survives a lower layer's push", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "branch-7")
		lower := windowTestPull(7, "main")
		lower["mergeable"] = "MERGEABLE"
		upper := windowTestPull(8, "branch-7")
		upper["mergeable"] = "MERGEABLE"
		for _, pull := range []map[string]any{lower, upper} {
			pull["stack"] = map[string]any{"number": 1, "baseRefName": "main"}
		}
		fake.mu.Lock()
		fake.pulls = []map[string]any{lower, upper}
		fake.mu.Unlock()
		if err := r.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := windowSnapshotPull(t, t.Context(), r.pool, 8).Mergeable; got != mergewindow.MergeableYes {
			t.Fatalf("upper layer at its current lower head = %q, want MERGEABLE", got)
		}
		if _, err := r.pool.Exec(t.Context(), `update pull_request_heads set head_sha = 'head-7-next' where repo = 'acme/widgets' and number = 7`); err != nil {
			t.Fatal(err)
		}
		if got := windowSnapshotPull(t, t.Context(), r.pool, 8).Mergeable; got != mergewindow.MergeableYes {
			t.Fatalf("upper layer's MERGEABLE answer after its lower head moved = %q, want MERGEABLE", got)
		}
	})
}

// windowSnapshotPull is acme/widgets#number as the window's snapshot holds it, the pull request
// the merge bot judges (LoadWindowSnapshot).
func windowSnapshotPull(t *testing.T, ctx context.Context, pool *store.Pool, number int) mergewindow.PullRequest {
	t.Helper()
	s, err := windowAttributor().LoadWindowSnapshot(ctx, pool, "acme/widgets", time.Now())
	if err != nil {
		t.Fatalf("LoadWindowSnapshot: %v", err)
	}
	for _, pr := range s.PullRequests {
		if pr.Number == number {
			return pr
		}
	}
	t.Fatalf("the snapshot holds no #%d: %+v", number, s.PullRequests)
	return mergewindow.PullRequest{}
}
