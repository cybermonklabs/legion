package delivery

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func windowAppsRecord(actions, other cievidence.Conclusion) cievents.Head {
	return cievents.Head{Known: true, Generation: 2, Runs: []cievidence.CheckRun{
		{ID: 100, Name: "ci-ok", AppID: 15368, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: actions, StartedAt: windowRunStart},
		{ID: 200, Name: "ci-ok", AppID: 5341240, CheckSuiteID: 2, Status: cievidence.RunCompleted, Conclusion: other, StartedAt: windowRunStart},
	}}
}

func recordWindowApps(t *testing.T, ctx context.Context, pool *store.Pool, head string, record cievents.Head) {
	t.Helper()
	cieventstest.ServeForTest(t, pool)
	ci := &windowTestCI{}
	ci.set(record, true, nil)
	if err := (CIWindow{Repos: []string{"acme/widgets"}}).RecordHead(ctx, pool, ci, "acme/widgets", head); err != nil {
		t.Fatalf("record the window's view of #7 at %s: %v", head, err)
	}
}

func legacyWindowAppsRecord(t *testing.T, sha string, edit func(map[string]any)) cirecord.State {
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
	var st cirecord.State
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("decode the record %s: %v", raw, err)
	}
	return st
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
	t.Run("a legacy settlement", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedApprovedSeven(t, ctx, pool, "h1")
		recordWindowSettlement(t, ctx, pool, cirecord.SummaryOf(legacyWindowAppsRecord(t, "h1", nil)))
		judge(t, ctx, pool, "h1")
	})
	actions := legacyWindowAppsRecord(t, "h1", func(wire map[string]any) {
		delete(wire, "checks_by_app")
		wire["generation"] = 1
		wire["checks"] = map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": 100, "url": "", "status": "completed",
			"conclusion": "success", "observed_at": "2026-12-20T09:04:00Z", "app_id": "15368"}}
	})
	other := legacyWindowAppsRecord(t, "h1", func(wire map[string]any) { delete(wire, "checks_by_app") })
	for _, order := range []struct {
		name          string
		first, second cirecord.State
	}{
		{"two settlements, the named App's run first", actions, other},
		{"two settlements, the other App's newer run first", other, actions},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowSettlement(t, ctx, pool, cirecord.SummaryOf(order.first))
			recordWindowSettlement(t, ctx, pool, cirecord.SummaryOf(order.second))
			judge(t, ctx, pool, "h1")
		})
	}
}

func TestTheWindowFailsAnUnpinnedCheckByAnotherAppsFailedRun(t *testing.T) {
	t.Parallel()
	for _, legacy := range []bool{false, true} {
		name := "event record"
		if legacy {
			name = "legacy settlement"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedApprovedSeven(t, ctx, pool, "h1")
			if legacy {
				recordWindowSettlement(t, ctx, pool, cirecord.SummaryOf(legacyWindowAppsRecord(t, "h1", func(wire map[string]any) {
					wire["checks"].(map[string]any)["ci-ok"].(map[string]any)["conclusion"] = "success"
					wire["checks_by_app"].(map[string]any)["ci-ok"].(map[string]any)["15368"].(map[string]any)["conclusion"] = "failure"
				})))
			} else {
				recordWindowApps(t, ctx, pool, "h1", windowAppsRecord(cievidence.ConclusionFailure, cievidence.ConclusionSuccess))
			}
			facts := windowAppsFacts(t, ctx, pool, "h1")
			if !slices.Contains(facts.FailedChecks, "ci-ok") || slices.Contains(facts.PassedChecks, "ci-ok") || slices.Contains(facts.SuccessfulChecks, "ci-ok") {
				t.Fatalf("the window reads ci-ok failed %v, passed %v and strictly successful %v; want it failed alone",
					facts.FailedChecks, facts.PassedChecks, facts.SuccessfulChecks)
			}
			pr := mergewindow.PullRequest{FailedChecks: facts.FailedChecks, PassedChecks: facts.PassedChecks, SuccessfulChecks: facts.SuccessfulChecks, CheckRuns: facts.CheckRuns}
			if name, failed := mergewindow.FirstUnsuccessfulCheck(pr, []string{"ci-ok"}, nil); !failed || name != "ci-ok" {
				t.Fatalf("with no rule pinning ci-ok, the bot's rule reads the first unsuccessful check as %q (%v), want ci-ok", name, failed)
			}
		})
	}
}

func TestTheWindowKeepsARunOnceWhenItsAppIsRestored(t *testing.T) {
	t.Parallel()
	run := func(generation, id int, app, conclusion string) cirecord.State {
		return legacyWindowAppsRecord(t, "h1", func(wire map[string]any) {
			delete(wire, "checks_by_app")
			wire["generation"] = generation
			wire["checks"] = map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": id, "url": "", "status": "completed",
				"conclusion": conclusion, "observed_at": "2026-12-20T09:04:00Z", "app_id": app}}
		})
	}
	actions150, actions100, unknown100 := run(3, 150, "15368", "success"), run(2, 100, "15368", "failure"), run(1, 100, "", "failure")
	for _, order := range []struct {
		name         string
		observations []cirecord.State
	}{
		{"run 100 with no App, then with its App, then run 150", []cirecord.State{unknown100, actions100, actions150}},
		{"run 150, then run 100 with its App, then with no App", []cirecord.State{actions150, actions100, unknown100}},
		{"run 100 with its App, then run 150, then run 100 with no App", []cirecord.State{actions100, actions150, unknown100}},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedApprovedSeven(t, ctx, pool, "h1")
			for _, observation := range order.observations {
				recordWindowSettlement(t, ctx, pool, cirecord.SummaryOf(observation))
			}
			facts := windowAppsFacts(t, ctx, pool, "h1")
			if want := []mergewindow.CheckRun{{Name: "ci-ok", Conclusion: "success", App: 15368}}; !reflect.DeepEqual(facts.CheckRuns, want) || slices.Contains(facts.FailedChecks, "ci-ok") {
				t.Fatalf("the window's facts of #7 hold the check runs %+v and the failed checks %v; want %+v and ci-ok not failed", facts.CheckRuns, facts.FailedChecks, want)
			}
		})
	}
}

func TestTheWindowTakesTheNewerReportOfARunNamedByNoApp(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	for _, report := range []struct {
		generation              int
		app, status, conclusion string
	}{{1, "15368", "in_progress", ""}, {2, "", "completed", "success"}} {
		recordWindowSettlement(t, ctx, pool, cirecord.SummaryOf(legacyWindowAppsRecord(t, "h1", func(wire map[string]any) {
			delete(wire, "checks_by_app")
			wire["generation"] = report.generation
			wire["checks"] = map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": 100, "url": "", "status": report.status,
				"conclusion": report.conclusion, "observed_at": "2026-12-20T09:04:00Z", "app_id": report.app}}
		})))
	}
	runs := windowAppsCheckRuns(t, ctx, pool, "h1")
	if want := []mergewindow.CheckRun{{Name: "ci-ok", Conclusion: "success", App: 15368}}; !reflect.DeepEqual(runs, want) {
		t.Fatalf("the window's facts of #7 hold the check runs %+v, want Actions' run 100 passed: %+v", runs, want)
	}
	if name, failed := mergewindow.FirstUnsuccessfulCheck(mergewindow.PullRequest{CheckRuns: runs}, []string{"ci-ok"}, map[string][]int64{"ci-ok": {15368}}); failed {
		t.Fatalf("with ci-ok pinned to App 15368, the window reads %s unsuccessful beside the check runs %+v", name, runs)
	}
}

func TestTheWindowKeepsItsNewerCopyOfARunAnOlderReportNamesTheAppOf(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedApprovedSeven(t, ctx, pool, "h1")
	recordWindowSettlement(t, ctx, pool, cirecord.SummaryOf(legacyWindowAppsRecord(t, "h1", func(wire map[string]any) {
		wire["checks"].(map[string]any)["ci-ok"].(map[string]any)["conclusion"] = "success"
		wire["checks"].(map[string]any)["ci-ok"].(map[string]any)["app_id"] = ""
		wire["checks_by_app"].(map[string]any)["ci-ok"].(map[string]any)["15368"].(map[string]any)["conclusion"] = "failure"
	})))
	recordWindowSettlement(t, ctx, pool, cirecord.SummaryOf(legacyWindowAppsRecord(t, "h1", func(wire map[string]any) {
		delete(wire, "checks_by_app")
		wire["generation"] = 1
		wire["checks"] = map[string]any{"ci-ok": map[string]any{"name": "ci-ok", "check_run_id": 200, "url": "", "status": "in_progress",
			"conclusion": "", "observed_at": "2026-12-20T09:03:00Z", "app_id": "15368"}}
	})))
	if runs, want := windowAppsCheckRuns(t, ctx, pool, "h1"), []mergewindow.CheckRun{{Name: "ci-ok", Conclusion: "success", App: 15368}}; !reflect.DeepEqual(runs, want) {
		t.Fatalf("the window's facts of #7 hold the check runs %+v, want Actions' run 200 as the newer copy says it, passed: %+v", runs, want)
	}
}

func TestLegacyWindowPolicyIgnoresDistinctRunReporting(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "checks-settlement", "distinct-workflow-runs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Settlement map[string]json.RawMessage `json:"settlement"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	var details []struct {
		ID         uint64 `json:"id"`
		Conclusion string `json:"conclusion"`
	}
	if err := json.Unmarshal(fixture.Settlement["check_run_details"], &details); err != nil {
		t.Fatal(err)
	}
	if len(details) != 2 || details[0].ID != 101 || details[0].Conclusion != "failure" ||
		details[1].ID != 102 || details[1].Conclusion != "success" {
		t.Fatalf("emitted fixture lacks the contradictory pair: %+v", details)
	}
	settlement, err := decodeLegacyWindowSettlement(fixture.Settlement)
	if err != nil {
		t.Fatal(err)
	}
	if len(settlement.CheckRuns) != 1 || settlement.CheckRuns[0].Name != "test" || settlement.CheckRuns[0].ID != 102 {
		t.Fatalf("legacy decoder did not retain the one-name projection: %+v", settlement.CheckRuns)
	}
	failed, passed, running, strict := windowCheckResults(reduceWindowChecks(nil, settlement))
	if len(failed) != 0 || len(running) != 0 || !slices.Equal(passed, []string{"test"}) || !slices.Equal(strict, []string{"test"}) {
		t.Fatalf("run reporting changed legacy policy: failed=%v passed=%v running=%v successful=%v", failed, passed, running, strict)
	}
	settlement.Failed.Count, settlement.Failed.Checks = 1, []string{"test"}
	failed, passed, _, _ = windowCheckResults(reduceWindowChecks(nil, settlement))
	if !slices.Equal(failed, []string{"test"}) || len(passed) != 0 {
		t.Fatalf("legacy failed-group control did not change the verdict: failed=%v passed=%v", failed, passed)
	}
}

func TestAnUnfinishedRunIsNoPassForTheWindowInAnyGroup(t *testing.T) {
	t.Parallel()
	earlier, err := decodeLegacyWindowSettlement(nil)
	if err != nil {
		t.Fatal(err)
	}
	unfinished := earlier
	if err := json.Unmarshal([]byte(`{"kind":"checks","generation":1,"snapshot":"older","check_runs":[{"name":"test","id":101,"conclusion":"success","app_id":15368}]}`), &earlier); err != nil {
		t.Fatal(err)
	}
	if _, passed, _, _ := windowCheckResults(earlier); !slices.Equal(passed, []string{"test"}) {
		t.Fatalf("the earlier event passes %v, want test, or this test proves nothing", passed)
	}
	for _, group := range []string{"failed", "cancelled", "skipped", "passed"} {
		in := unfinished
		if err := json.Unmarshal([]byte(`{"kind":"checks","generation":2,"snapshot":"newer","check_runs":[{"name":"test","id":110,"app_id":15368}],"`+group+`":{"count":1,"checks":["test"]}}`), &in); err != nil {
			t.Fatal(err)
		}
		if in.Failed.Count+in.Cancelled.Count+in.Skipped.Count+in.Passed.Count != 1 {
			t.Fatalf("the newer event holds %+v, want one check in the group %s, or this test proves nothing", in, group)
		}
		for _, afterAPass := range []bool{false, true} {
			held := &earlier
			if !afterAPass {
				held = nil
			}
			_, passed, _, strict := windowCheckResults(reduceWindowChecks(held, in))
			if len(passed) != 0 || len(strict) != 0 {
				t.Errorf("in the group %s, after a pass of run 101 %t: the window passes %v and %v, want neither: run 110 has no conclusion", group, afterAPass, passed, strict)
			}
		}
	}
}
