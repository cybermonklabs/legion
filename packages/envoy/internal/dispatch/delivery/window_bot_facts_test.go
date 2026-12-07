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
// (dispatch://INFRA-7964/spec, "Readiness facts"). The window's own verdict reads neither fact:
// it holds a head for a failed required check, and a check still running does not hold it
// (mergewindow.Ready), and of GitHub's mergeable answer it keeps only whether the answer was
// CONFLICTING, which a head GitHub has never answered for reads the same as a mergeable one. So
// the loader carries two more facts, and this test reads them as the bot does, through the
// window's snapshot and the window's facts.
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
		},
			cistore.StatusRef{Context: "legacy", State: "success", CreatedAt: "2026-01-01T00:01:00Z"},
			cistore.StatusRef{Context: "old", State: "failure", CreatedAt: "2026-01-01T00:01:00Z"}))
		pr := windowSnapshotPull(t, ctx, pool, 7)
		if want := []string{"ci-ok", "legacy"}; !slices.Equal(pr.PassedChecks, want) {
			t.Errorf("the passed checks of #7 at h1 = %v, want %v", pr.PassedChecks, want)
		}
		if want := []string{"lint", "old"}; !slices.Equal(pr.FailedChecks, want) {
			t.Errorf("the failed checks of #7 at h1 = %v, want %v", pr.FailedChecks, want)
		}
	})

	// GitHub's mergeable answer is one of three values at the head row's head and base: its
	// MERGEABLE answer there, its CONFLICTING answer there, and no answer for that pair, which is
	// what an UNKNOWN answer, an answer at another head or base, and a head no read has answered
	// all leave. Each answer replaces the one before it; UNKNOWN, or no mergeable at all, leaves
	// the last answer standing while GitHub computes the next.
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
			{"GitHub answers UNKNOWN after MERGEABLE", "UNKNOWN", mergewindow.MergeableYes},
			{"GitHub answers CONFLICTING", "CONFLICTING", mergewindow.MergeableConflicting},
			{"GitHub's answer holds no mergeable", nil, mergewindow.MergeableConflicting},
			{"GitHub answers MERGEABLE again", "MERGEABLE", mergewindow.MergeableYes},
		} {
			pass(step.name, step.mergeable)
			if got := mergeable(step.name); got != step.want {
				t.Errorf("after %s, #7's mergeable answer = %q, want %q", step.name, got, step.want)
			}
		}
	})
}

// windowSnapshotPull is acme/widgets#number as the window's snapshot holds it, the pull request
// the merge bot judges (LoadWindowSnapshot).
func windowSnapshotPull(t *testing.T, ctx context.Context, pool *store.Pool, number int) mergewindow.PullRequest {
	t.Helper()
	s, err := LoadWindowSnapshot(ctx, pool, "acme/widgets", time.Now())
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
