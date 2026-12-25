package delivery

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func windowAppsRecord(actions, other cievidence.Conclusion) cievents.Head {
	return cievents.Head{Known: true, Generation: 2, Runs: []cievidence.CheckRun{
		{ID: 100, Name: "ci-ok", AppID: 15368, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: actions, StartedAt: windowRunStart},
		{ID: 200, Name: "ci-ok", AppID: 5341240, CheckSuiteID: 2, Status: cievidence.RunCompleted, Conclusion: other, StartedAt: windowRunStart},
	}}
}

func recordWindowApps(t *testing.T, ctx context.Context, pool *store.Pool, head string, record cievents.Head) {
	t.Helper()
	cieventstest.ActivateLongAgo(t, pool)
	ci := &windowTestCI{}
	ci.set(record, true, nil)
	if err := (CIWindow{Repos: []string{"acme/widgets"}}).RecordHead(ctx, pool, ci, "acme/widgets", head); err != nil {
		t.Fatalf("record the window's view of #7 at %s: %v", head, err)
	}
}

func windowAppsFacts(t *testing.T, ctx context.Context, pool *store.Pool, head string) *WindowFacts {
	t.Helper()
	read, err := ReadWindow(ctx, pool, "acme/widgets")
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	for _, p := range read.PullRequests {
		if p.Head.Number == 7 && p.Facts != nil && p.Facts.ChecksHead == head {
			return p.Facts
		}
	}
	t.Fatalf("ReadWindow answered no checks of #7 at %s: %+v", head, read.PullRequests)
	return nil
}

func windowAppsCheckRuns(t *testing.T, ctx context.Context, pool *store.Pool, head string) []mergewindow.CheckRun {
	t.Helper()
	return windowAppsFacts(t, ctx, pool, head).CheckRuns
}

func TestTheWindowReadsTheNamedAppsRunBesideANewerRunOfAnotherApp(t *testing.T) {
	t.Parallel()
	want := []mergewindow.CheckRun{
		{Name: "ci-ok", Conclusion: "success", App: 15368},
		{Name: "ci-ok", Conclusion: "failure", App: 5341240, Failed: true},
	}
	judge := func(t *testing.T, ctx context.Context, pool *store.Pool, head string) {
		t.Helper()
		runs := windowAppsFacts(t, ctx, pool, head).CheckRuns
		if !reflect.DeepEqual(runs, want) {
			t.Fatalf("the window's facts of #7 hold the check runs %+v, want %+v", runs, want)
		}
		if name, failed := mergewindow.FirstUnsuccessfulCheck(mergewindow.PullRequest{CheckRuns: runs}, []string{"ci-ok"}, map[string][]int64{"ci-ok": {15368}}); failed {
			t.Fatalf("with ci-ok pinned to App 15368, the window reads %s unsuccessful beside the check runs %+v", name, runs)
		}
	}
	t.Run("the CI intake's record of the head", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedApprovedSeven(t, ctx, pool, "h1")
		recordWindowApps(t, ctx, pool, "h1", windowAppsRecord(cievidence.ConclusionSuccess, cievidence.ConclusionFailure))
		judge(t, ctx, pool, "h1")
	})
	t.Run("the reconcile's read of the record", func(t *testing.T) {
		t.Parallel()
		ci := &windowTestCI{}
		ci.set(windowAppsRecord(cievidence.ConclusionSuccess, cievidence.ConclusionFailure), true, nil)
		r, _ := newWindowTestReconcile(t, ci)
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("the reconcile's pass: %v", err)
		}
		judge(t, t.Context(), r.pool, "head-7")
	})
}

func TestTheWindowFailsAnUnpinnedCheckByAnotherAppsFailedRun(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	recordWindowApps(t, ctx, pool, "h1", windowAppsRecord(cievidence.ConclusionFailure, cievidence.ConclusionSuccess))
	facts := windowAppsFacts(t, ctx, pool, "h1")
	if !slices.Contains(facts.FailedChecks, "ci-ok") || slices.Contains(facts.PassedChecks, "ci-ok") || slices.Contains(facts.SuccessfulChecks, "ci-ok") {
		t.Fatalf("the window reads ci-ok failed %v, passed %v and strictly successful %v; want it failed alone",
			facts.FailedChecks, facts.PassedChecks, facts.SuccessfulChecks)
	}
	pr := mergewindow.PullRequest{FailedChecks: facts.FailedChecks, PassedChecks: facts.PassedChecks, SuccessfulChecks: facts.SuccessfulChecks, CheckRuns: facts.CheckRuns}
	if name, failed := mergewindow.FirstUnsuccessfulCheck(pr, []string{"ci-ok"}, nil); !failed || name != "ci-ok" {
		t.Fatalf("with no rule pinning ci-ok, the bot's rule reads the first unsuccessful check as %q (%v), want ci-ok", name, failed)
	}
}
