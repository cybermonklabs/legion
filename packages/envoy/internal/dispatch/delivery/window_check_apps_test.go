package delivery

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowAppsRecord is the listener's CI record of acme/widgets#7 at sha as this release writes it,
// in the bucket's JSON: ci-ok's newest run, 200, is App 5341240's and failed, and GitHub Actions'
// run of ci-ok, 100, which passed, is kept beside it as the newest run of ci-ok by App 15368
// (checks_by_app). edit, where given, changes the record's JSON first.
func windowAppsRecord(t *testing.T, sha string, edit func(map[string]any)) cistore.State {
	t.Helper()
	wire := map[string]any{
		"owner": "acme", "repo": "widgets", "number": "7", "sha": sha, "generation": 2,
		"checks": map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": 200, "url": "", "status": "completed",
			"conclusion": "failure", "observed_at": "2026-12-20T09:05:00Z", "app_id": "5341240"}},
		"checks_by_app": map[string]any{"ci-ok": map[string]any{"15368": map[string]any{"check_run_id": 100, "status": "completed",
			"conclusion": "success", "observed_at": "2026-12-20T09:04:00Z"}}},
	}
	if edit != nil {
		edit(wire)
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	var st cistore.State
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("decode the record %s: %v", raw, err)
	}
	return st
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

// windowAppsCheckRuns is #7's check runs at head as ReadWindow answers its facts.
func windowAppsCheckRuns(t *testing.T, ctx context.Context, pool *store.Pool, head string) []mergewindow.CheckRun {
	t.Helper()
	return windowAppsFacts(t, ctx, pool, head).CheckRuns
}

// The window takes a required check that the rules pin to an App from that App's run beside a
// newer run of the same name by another App (spec, "Producers"): the listener's CI record keeps
// the newest run of each check name per App, and the window reads them from the settlement's
// check_runs_by_app, on a settlement and on the reconcile's read of the record, so the window's
// facts hold GitHub Actions' run of ci-ok, which passed, beside App 5341240's newer run, which
// failed. Each run is failed by its own conclusion, not by the group of its name, which the newer
// run puts in failed: the Actions run is not. With ci-ok pinned to Actions, the Actions run passes
// it (mergewindow.FirstUnsuccessfulCheck). The view of a head carries each App's runs across
// observations, the highest id of each name and App kept, so two settlements of a listener of the
// release before, each naming one App's run in check_runs alone, give the window both, in either
// order.
func TestTheWindowReadsTheNamedAppsRunBesideANewerRunOfAnotherApp(t *testing.T) {
	t.Parallel()
	want := []mergewindow.CheckRun{
		{Name: "ci-ok", Conclusion: "success", App: 15368},
		{Name: "ci-ok", Conclusion: "failure", App: 5341240, Failed: true},
	}
	judge := func(t *testing.T, ctx context.Context, pool *store.Pool, head string) {
		t.Helper()
		runs := windowAppsCheckRuns(t, ctx, pool, head)
		if !reflect.DeepEqual(runs, want) {
			t.Fatalf("the window's facts of #7 hold the check runs %+v, want %+v", runs, want)
		}
		if name, failed := mergewindow.FirstUnsuccessfulCheck(mergewindow.PullRequest{CheckRuns: runs}, []string{"ci-ok"}, map[string][]int64{"ci-ok": {15368}}); failed {
			t.Fatalf("with ci-ok pinned to App 15368, the window reads %s unsuccessful beside the check runs %+v", name, runs)
		}
	}
	t.Run("a settlement", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedApprovedSeven(t, ctx, pool, "h1")
		recordWindowSettlement(t, ctx, pool, cistore.SummaryOf(windowAppsRecord(t, "h1", nil), true))
		judge(t, ctx, pool, "h1")
	})
	t.Run("the reconcile's read of the record", func(t *testing.T) {
		t.Parallel()
		ci := &windowTestCI{}
		ci.set(windowAppsRecord(t, "head-7", nil), true, nil)
		r, _ := newWindowTestReconcile(t, ci)
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("the reconcile's pass: %v", err)
		}
		judge(t, t.Context(), r.pool, "head-7")
	})
	// Each settlement is of a listener of the release before, whose record keeps one run per name:
	// the first holds Actions' run alone, the second the other App's run alone.
	actions := windowAppsRecord(t, "h1", func(wire map[string]any) {
		delete(wire, "checks_by_app")
		wire["generation"] = 1
		wire["checks"] = map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": 100, "url": "", "status": "completed",
			"conclusion": "success", "observed_at": "2026-12-20T09:04:00Z", "app_id": "15368"}}
	})
	other := windowAppsRecord(t, "h1", func(wire map[string]any) { delete(wire, "checks_by_app") })
	for _, order := range []struct {
		name          string
		first, second cistore.State
	}{
		{"two settlements, the named App's run first", actions, other},
		{"two settlements, the other App's newer run first", other, actions},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowSettlement(t, ctx, pool, cistore.SummaryOf(order.first, true))
			recordWindowSettlement(t, ctx, pool, cistore.SummaryOf(order.second, true))
			judge(t, ctx, pool, "h1")
		})
	}
}

// A check that no rule pins to an App counts from every producer of its name, and each must
// succeed: an older run of the name by another App that failed fails the check beside a newer run
// that passed, though only check_runs_by_app names that run, its name's group being the newer
// run's. ci-ok's newest run, App 5341240's run 200, passed here, and Actions' run 100 beside it
// failed, so the window reads ci-ok failed, and neither passed nor a strict success, and with no
// rule pinning ci-ok the bot's rule reads it unsuccessful (mergewindow.FirstUnsuccessfulCheck).
func TestTheWindowFailsAnUnpinnedCheckByAnotherAppsFailedRun(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	recordWindowSettlement(t, ctx, pool, cistore.SummaryOf(windowAppsRecord(t, "h1", func(wire map[string]any) {
		wire["checks"].(map[string]any)["ci-ok"].(map[string]any)["conclusion"] = "success"
		wire["checks_by_app"].(map[string]any)["ci-ok"].(map[string]any)["15368"].(map[string]any)["conclusion"] = "failure"
	}), true))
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

// A run the window saw named by no App is one of the runs it saw named by their Apps, or none: the
// window keeps a run once, under its App, and a run named by no App counts for no App beside the
// name's newest run. A listener of an earlier release named no App for a run of ci-ok. In each
// order below, Actions' run 150 passed and is ci-ok's newest; its run 100, which failed, the window
// saw named by no App and by Actions, in any order, so the window holds Actions' run 150 alone and
// does not read ci-ok failed.
func TestTheWindowKeepsARunOnceWhenItsAppIsRestored(t *testing.T) {
	t.Parallel()
	run := func(generation, id int, app, conclusion string) cistore.State {
		return windowAppsRecord(t, "h1", func(wire map[string]any) {
			delete(wire, "checks_by_app")
			wire["generation"] = generation
			wire["checks"] = map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": id, "url": "", "status": "completed",
				"conclusion": conclusion, "observed_at": "2026-12-20T09:04:00Z", "app_id": app}}
		})
	}
	actions150, actions100, unknown100 := run(3, 150, "15368", "success"), run(2, 100, "15368", "failure"), run(1, 100, "", "failure")
	for _, order := range []struct {
		name         string
		observations []cistore.State
	}{
		{"run 100 with no App, then with its App, then run 150", []cistore.State{unknown100, actions100, actions150}},
		{"run 150, then run 100 with its App, then with no App", []cistore.State{actions150, actions100, unknown100}},
		{"run 100 with its App, then run 150, then run 100 with no App", []cistore.State{actions100, actions150, unknown100}},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedApprovedSeven(t, ctx, pool, "h1")
			for _, observation := range order.observations {
				recordWindowSettlement(t, ctx, pool, cistore.SummaryOf(observation, true))
			}
			facts := windowAppsFacts(t, ctx, pool, "h1")
			if want := []mergewindow.CheckRun{{Name: "ci-ok", Conclusion: "success", App: 15368}}; !reflect.DeepEqual(facts.CheckRuns, want) || slices.Contains(facts.FailedChecks, "ci-ok") {
				t.Fatalf("the window's facts of #7 hold the check runs %+v and the failed checks %v; want %+v and ci-ok not failed", facts.CheckRuns, facts.FailedChecks, want)
			}
		})
	}
}

// A newer report of a run the window holds under its App counts under that App, also where the
// report names no App: the window held Actions' run 100 of ci-ok still running, and a newer
// settlement, of a record whose writer dropped the run's App, says run 100 passed, so Actions' run
// of ci-ok passed and a check pinned to Actions passes.
func TestTheWindowTakesTheNewerReportOfARunNamedByNoApp(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	for _, report := range []struct {
		generation              int
		app, status, conclusion string
	}{{1, "15368", "in_progress", ""}, {2, "", "completed", "success"}} {
		recordWindowSettlement(t, ctx, pool, cistore.SummaryOf(windowAppsRecord(t, "h1", func(wire map[string]any) {
			delete(wire, "checks_by_app")
			wire["generation"] = report.generation
			wire["checks"] = map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": 100, "url": "", "status": report.status,
				"conclusion": report.conclusion, "observed_at": "2026-12-20T09:04:00Z", "app_id": report.app}}
		}), true))
	}
	runs := windowAppsCheckRuns(t, ctx, pool, "h1")
	if want := []mergewindow.CheckRun{{Name: "ci-ok", Conclusion: "success", App: 15368}}; !reflect.DeepEqual(runs, want) {
		t.Fatalf("the window's facts of #7 hold the check runs %+v, want Actions' run 100 passed: %+v", runs, want)
	}
	if name, failed := mergewindow.FirstUnsuccessfulCheck(mergewindow.PullRequest{CheckRuns: runs}, []string{"ci-ok"}, map[string][]int64{"ci-ok": {15368}}); failed {
		t.Fatalf("with ci-ok pinned to App 15368, the window reads %s unsuccessful beside the check runs %+v", name, runs)
	}
}

// An older report that names a run's App keeps the window's newer copy of that run: the window
// holds ci-ok's newest run, 200, which passed, named by no App, beside Actions' run 100, which
// failed; an older settlement then names Actions for run 200, still running. Run 200 is Actions'
// newest run, and the window keeps its newer copy, which passed, under Actions.
func TestTheWindowKeepsItsNewerCopyOfARunAnOlderReportNamesTheAppOf(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	recordWindowSettlement(t, ctx, pool, cistore.SummaryOf(windowAppsRecord(t, "h1", func(wire map[string]any) {
		wire["checks"].(map[string]any)["ci-ok"].(map[string]any)["conclusion"] = "success"
		wire["checks"].(map[string]any)["ci-ok"].(map[string]any)["app_id"] = ""
		wire["checks_by_app"].(map[string]any)["ci-ok"].(map[string]any)["15368"].(map[string]any)["conclusion"] = "failure"
	}), true))
	recordWindowSettlement(t, ctx, pool, cistore.SummaryOf(windowAppsRecord(t, "h1", func(wire map[string]any) {
		delete(wire, "checks_by_app")
		wire["generation"] = 1
		wire["checks"] = map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": 200, "url": "", "status": "in_progress",
			"conclusion": "", "observed_at": "2026-12-20T09:03:00Z", "app_id": "15368"}}
	}), true))
	if runs, want := windowAppsCheckRuns(t, ctx, pool, "h1"), []mergewindow.CheckRun{{Name: "ci-ok", Conclusion: "success", App: 15368}}; !reflect.DeepEqual(runs, want) {
		t.Fatalf("the window's facts of #7 hold the check runs %+v, want Actions' run 200 as the newer copy says it, passed: %+v", runs, want)
	}
}
