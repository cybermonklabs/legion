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

// windowAppsRecord is Dispatch's CI record of a head of acme/widgets#7: ci-ok's newest run, 200,
// is App 5341240's and concluded other, and GitHub Actions' run of ci-ok, 100, which concluded
// actions, is the newest run of ci-ok by App 15368.
func windowAppsRecord(actions, other cievidence.Conclusion) cievents.Head {
	return cievents.Head{Known: true, Generation: 2, Runs: []cievidence.CheckRun{
		{ID: 100, Name: "ci-ok", AppID: 15368, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: actions, StartedAt: windowRunStart},
		{ID: 200, Name: "ci-ok", AppID: 5341240, CheckSuiteID: 2, Status: cievidence.RunCompleted, Conclusion: other, StartedAt: windowRunStart},
	}}
}

// recordWindowApps records the window's view of record as the checks of acme/widgets#7 at head, as
// the CI intake records the view of a head after a batch that changed its record
// (CIWindow.RecordHead).
func recordWindowApps(t *testing.T, ctx context.Context, pool *store.Pool, head string, record cievents.Head) {
	t.Helper()
	cieventstest.ServeForTest(t, pool)
	ci := &windowTestCI{}
	ci.set(record, true, nil)
	if err := (CIWindow{Repos: []string{"acme/widgets"}}).RecordHead(ctx, pool, ci, "acme/widgets", head); err != nil {
		t.Fatalf("record the window's view of #7 at %s: %v", head, err)
	}
}

// windowAppsFacts is #7's facts at head as ReadWindow answers them.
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

// The window takes a required check that the rules pin to an App from that App's run beside a
// newer run of the same name by another App (spec, "Producers"): the window's view of Dispatch's
// CI record keeps the newest run of each check name by each App (cievents.WindowChecks.AppRuns),
// on the CI intake's record of the head and on the reconcile's read of the record, so the window's
// facts hold GitHub Actions' run of ci-ok, which passed, beside App 5341240's newer run, which
// failed. Each run is failed by its own conclusion, not by the set of its name, which the other
// App's failure puts in failed: the Actions run is not. With ci-ok pinned to Actions, the Actions
// run passes it (mergewindow.FirstUnsuccessfulCheck). Mutant: the view keeping one newest run of
// each name across Apps (the Actions run missing; fails).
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

// A check that no rule pins to an App counts from every producer of its name, and each must
// succeed: an older run of the name by another App that failed fails the check beside a newer run
// that passed. ci-ok's newest run, App 5341240's run 200, passed here, and Actions' run 100 beside
// it failed, so the window reads ci-ok failed, and neither passed nor a strict success, and with no
// rule pinning ci-ok the bot's rule reads it unsuccessful (mergewindow.FirstUnsuccessfulCheck).
// Mutant: the newest run across Apps deciding (ci-ok passed; fails).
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
