package mergewindow_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// evaluationSeen is one call of Evaluator.OnEvaluation as the hook below records it, with how many
// check runs the fake GitHub had taken when it was called.
type evaluationSeen struct {
	repo         string
	snapshot     mergewindow.Snapshot
	evaluation   mergewindow.Evaluation
	postedBefore int
}

// TestTheEvaluationHookSeesTheJudgedEvaluationBeforeThePosts: with both pull requests of the pair
// approved, a pass that judges the pair's repository calls a set OnEvaluation once, with the
// repository, the snapshot it judged (both pull requests) and that snapshot's evaluation (P held by
// Q, and Q alone admitted), before the pass posts any check run; and a pass whose hook is unset
// posts exactly what it posts with one. A hook called after the publication fails the first row
// (the fake GitHub already holds the pair's runs), a hook not called fails it too, a hook handed
// another evaluation fails it on P's verdict, and a call of the hook with no nil check panics in
// the second row.
func TestTheEvaluationHookSeesTheJudgedEvaluationBeforeThePosts(t *testing.T) {
	t.Parallel()
	storetest.RequireDatabaseInCI(t)
	for _, row := range []struct {
		name   string
		hooked bool
	}{{"a set hook sees the evaluation", true}, {"an unset hook changes nothing", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x := newPair(t)
			h, w := x.h, x.w
			h.Approve(2, x.q)
			var (
				mu    sync.Mutex
				calls []evaluationSeen
			)
			if row.hooked {
				h.Evaluator.OnEvaluation = func(_ context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
					mu.Lock()
					defer mu.Unlock()
					calls = append(calls, evaluationSeen{repo: repo, snapshot: s, evaluation: e, postedBefore: len(h.Posted())})
				}
			}

			h.Pass()

			w.require(t, "the pass", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
			if !row.hooked {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if len(calls) != 1 {
				t.Fatalf("the hook was called %d times in one pass that judged %s; want once", len(calls), mergewindowtest.Repo)
			}
			call := calls[0]
			if call.repo != mergewindowtest.Repo || call.snapshot.Repo != mergewindowtest.Repo {
				t.Errorf("the hook got repository %q and a snapshot of %q; want %q for both", call.repo, call.snapshot.Repo, mergewindowtest.Repo)
			}
			var judged []int
			for _, p := range call.snapshot.PullRequests {
				judged = append(judged, p.Number)
			}
			slices.Sort(judged)
			if !slices.Equal(judged, []int{1, 2}) {
				t.Errorf("the hook's snapshot holds pull requests %v; want [1 2]", judged)
			}
			at := slices.IndexFunc(call.evaluation.Heads, func(v mergewindow.HeadVerdict) bool { return v.Head == x.p })
			if at < 0 || call.evaluation.Heads[at].Conclusion != "failure" || call.evaluation.Heads[at].Title != "Held by #2" {
				t.Errorf("the hook's evaluation of P's head %s = %+v; want the failure the pass posted, Held by #2", x.p, call.evaluation.Heads)
			}
			var admitted []int
			for _, a := range call.evaluation.Admissions {
				admitted = append(admitted, a.Number)
			}
			slices.Sort(admitted)
			if !slices.Equal(admitted, []int{2}) {
				t.Errorf("the hook's evaluation admits %v; want [2], Q alone, since Q holds P", admitted)
			}
			if call.postedBefore != 0 {
				t.Errorf("the hook was called once the fake GitHub held %d check runs; want it called before the pass posts", call.postedBefore)
			}
		})
	}
}
