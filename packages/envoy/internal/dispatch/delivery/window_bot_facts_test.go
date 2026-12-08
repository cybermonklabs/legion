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

// The merge bot takes a pull request into a group only where a success stands at its current head
// for ci-ok and for each required check, and where GitHub answers its merge MERGEABLE there
// (the spec's readiness facts). The window accepts neutral and skipped required checks, but the
// bot requires strict successes. The loader keeps those separately and pins the affirmative
// mergeable answer to the current base commit.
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

	// An affirmative answer is current only at the recorded head and base commit. An UNKNOWN
	// or absent answer clears it. The window separately retains a known conflict while GitHub
	// computes the next answer; that remains not ready for the bot too.
	t.Run("GitHub's mergeable answer at the head and base", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		pass := func(step string, mergeable any) {
			t.Helper()
			pull := windowTestPull(7, "main")
			pull["baseRefOid"] = "base"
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

	t.Run("a MERGEABLE answer names the base commit", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		for _, tc := range []struct {
			name, answerBase, currentBase, want string
		}{
			{"current base", "base", "base", mergewindow.MergeableYes},
			{"base moved after the answer", "base", "base-next", mergewindow.MergeableUnknown},
			{"answer for a different base", "base-other", "base", mergewindow.MergeableUnknown},
			{"base commit absent", "", "base", mergewindow.MergeableUnknown},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pull := windowTestPull(7, "main")
				pull["mergeable"], pull["baseRefOid"] = "MERGEABLE", tc.answerBase
				fake.mu.Lock()
				fake.pulls = []map[string]any{pull}
				fake.mu.Unlock()
				if err := r.Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err := r.pool.Exec(t.Context(), `update merge_window_repositories set base_sha = $1 where repo = 'acme/widgets'`, tc.currentBase); err != nil {
					t.Fatal(err)
				}
				if got := windowSnapshotPull(t, t.Context(), r.pool, 7).Mergeable; got != tc.want {
					t.Fatalf("MERGEABLE at base %q with current base %q = %q, want %q", tc.answerBase, tc.currentBase, got, tc.want)
				}
			})
		}
	})

	t.Run("a stacked MERGEABLE answer names its lower layer's head", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "branch-7")
		lower := windowTestPull(7, "main")
		lower["mergeable"], lower["baseRefOid"] = "MERGEABLE", "base"
		upper := windowTestPull(8, "branch-7")
		upper["mergeable"], upper["baseRefOid"] = "MERGEABLE", "head-7"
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
		if got := windowSnapshotPull(t, t.Context(), r.pool, 8).Mergeable; got != mergewindow.MergeableUnknown {
			t.Fatalf("upper layer after its lower head moved = %q, want UNKNOWN", got)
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
