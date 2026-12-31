package delivery

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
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

func TestEachWindowCheckReadTimesTheConfiguredOwnCIJob(t *testing.T) {
	t.Parallel()
	const repo = "cybermonklabs/legion"
	verify := cievents.Head{Known: true, Generation: 1, Runs: []cievidence.CheckRun{
		{ID: 700, Name: "verify", AppID: 15368, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess, StartedAt: windowRunStart}}}
	reads := map[string]func(t *testing.T, ctx context.Context, pool *store.Pool, job, head string){
		"the CI intake": func(t *testing.T, ctx context.Context, pool *store.Pool, job, head string) {
			cieventstest.ServeForTest(t, pool)
			ci := &windowTestCI{}
			ci.set(verify, true, nil)
			if err := (CIWindow{Repos: []string{repo}, OwnCIJob: job}).RecordHead(ctx, pool, ci, repo, head); err != nil {
				t.Fatalf("record the window's view of #7 at %s: %v", head, err)
			}
		},
		"the delivery intake": func(t *testing.T, ctx context.Context, pool *store.Pool, job, head string) {
			listener, records := openJournalCIStore(t, ctx)
			if _, err := listener.Record(ctx, contracts.CIObservation{Owner: "cybermonklabs", Repo: "legion", Number: "7", SHA: head, CheckName: "verify",
				CheckRunID: 700, AppID: "15368", Status: "completed", Conclusion: "success", ObservedAt: "2026-01-01T00:17:00Z"}); err != nil {
				t.Fatal(err)
			}
			state, found, err := records.Head(ctx, "cybermonklabs", "legion", "7", head)
			if err != nil || !found {
				t.Fatalf("read the settlement's records: found=%t, err=%v", found, err)
			}
			raw, err := json.Marshal(map[string]any{"kind": "checks", "repo": repo, "number": "7", "sha": head, "check_runs": cirecord.SummaryOf(state).CheckRuns})
			if err != nil {
				t.Fatal(err)
			}
			in := &Intake{pool: pool, attributor: NewAttributor().WithOwnCIJob(job), windowRepos: []string{repo}, windowCI: records, heldDurable: heldDurable{tuning: tuningFor(t)}}
			if _, err := in.route(ctx, nil, &contracts.Envelope{SourceEventID: "verify-700", Payload: string(raw)}); err != nil {
				t.Fatalf("the settlement answered %v", err)
			}
		},
		"the reconcile": func(t *testing.T, ctx context.Context, pool *store.Pool, job, head string) {
			cieventstest.ServeForTest(t, pool)
			ci := &windowTestCI{}
			ci.set(verify, true, nil)
			r := NewWindowReconcile(pool, nil, ci, []string{repo}, nil)
			r.attributor.WithOwnCIJob(job)
			if err := r.readChecks(ctx, windowRepo{repo, "cybermonklabs", "legion"}, 7, head, &windowPassCost{}); err != nil {
				t.Fatalf("the reconcile's read of #7 at %s: %v", head, err)
			}
		},
	}
	for name, read := range reads {
		for label, job := range map[string]string{"own CI job verify": "verify", "no own CI job": ""} {
			t.Run(name+", "+label, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				head := sha("7")
				seedWindowLanePull(t, ctx, pool, []string{repo}, repo, 7, head, "title")
				read(t, ctx, pool, job, head)
				var started *time.Time
				if err := pool.QueryRow(ctx, `select required_check_started_at from pull_request_window_check_first_reads
					where repo = $1 and number = 7 and head_sha = $2`, repo, head).Scan(&started); err != nil {
					t.Fatalf("read the first check read of #7: %v", err)
				}
				if want := job != ""; (started != nil) != want {
					t.Fatalf("with own CI job %q, the window timed the required checks of #7 from %v, want a time: %t", job, started, want)
				}
			})
		}
	}
}
