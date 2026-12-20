package cievents

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
)

// windowTestVerdictApp is the verdict App's id the window tests read verdicts by.
const windowTestVerdictApp = "777"

// windowRun is a run of the window tests: id, name, App, suite, status and conclusion, started at
// started.
func windowRun(id int64, name string, app, suite int64, status cievidence.RunStatus, conclusion cievidence.Conclusion, started time.Time) cievidence.CheckRun {
	return cievidence.CheckRun{ID: id, Name: name, AppID: app, CheckSuiteID: suite, Status: status, Conclusion: conclusion, StartedAt: started,
		URL: "https://github.com/acme/widgets/runs/" + name}
}

// windowInput is the input of the window tests: required the repository's required checks, no
// rule pinning any to an App, the empty CI checks map, and the window's own check left out.
func windowInput(required ...string) WindowInput {
	return WindowInput{Required: required, Repo: "acme/widgets", Place: "h1, the head of acme/widgets#7", VerdictAppID: windowTestVerdictApp,
		LeftOut: []string{"merge-window"}}
}

// Each required check is judged as GitHub's required check judges it, by its newest run from any
// App where no rule pins it to one: a pass or no result passes it with its conclusion, a fail or a
// cancellation fails it, a run that has not concluded runs it, and a name a gap of the record
// touches reads not passed, unread, whatever its run says. A tester run another App than the verdict
// App created is dropped, the window's own check is left out, a pinned name takes its App's runs
// alone, a ci-ok that started after contracts.CIOKEvidenceEnd passes as GitHub reads it, and a name
// that is not required is decided by the selection. Runs holds the newest run of each name the
// verdict rule keeps. Mutants: the oldest run deciding (lint and unit read failed; fails); the gap
// not read (e2e passes; fails); the verdict rule not applied (tester fails; fails); the pin not read
// (deploy fails; fails); the ci-ok end applied to a required check (ci-ok reads absent; fails).
func TestWindowViewDecidesEachNameByItsNewestRunAndLeavesTouchedNamesNotPassed(t *testing.T) {
	t.Parallel()
	before := contracts.CIOKEvidenceEnd.Add(-time.Hour)
	after := contracts.CIOKEvidenceEnd.Add(time.Hour)
	done, running := cievidence.RunCompleted, cievidence.RunInProgress
	head := Head{
		Known:      true,
		Generation: 42,
		Runs: []cievidence.CheckRun{
			windowRun(1, "lint", 15368, 1, done, cievidence.ConclusionFailure, before),
			windowRun(2, "lint", 15368, 1, done, cievidence.ConclusionSuccess, before),
			windowRun(3, "docs", 15368, 1, done, cievidence.ConclusionNeutral, before),
			windowRun(4, "build", 15368, 1, done, cievidence.ConclusionFailure, before),
			windowRun(5, "flaky", 15368, 1, done, cievidence.ConclusionCancelled, before),
			windowRun(6, "unit", 15368, 1, done, cievidence.ConclusionFailure, before),
			windowRun(7, "unit", 15368, 2, running, "", before),
			windowRun(8, "e2e", 15368, 1, done, cievidence.ConclusionSuccess, before),
			windowRun(9, "tester", 888, 3, done, cievidence.ConclusionFailure, before),
			windowRun(10, "merge-window", 5341240, 4, done, cievidence.ConclusionFailure, before),
			windowRun(11, "deploy", 99, 5, done, cievidence.ConclusionSuccess, before),
			windowRun(12, "deploy", 15368, 1, done, cievidence.ConclusionFailure, before),
			windowRun(13, "ci-ok", 15368, 1, done, cievidence.ConclusionSuccess, after),
			windowRun(14, "codeql", 57789, 6, done, cievidence.ConclusionFailure, before),
		},
		Missing: []Gap{{SuiteID: 1, Name: "e2e", Reason: GapUnresolved}},
	}
	in := windowInput("lint", "docs", "build", "flaky", "unit", "e2e", "tester", "merge-window", "deploy", "ci-ok")
	in.RequiredApps = map[string][]int64{"deploy": {99}}
	view := WindowView(head, in)
	if want := map[string]string{"lint": "success", "docs": "neutral", "deploy": "success", "ci-ok": "success"}; !reflect.DeepEqual(view.Passed, want) {
		t.Errorf("Passed = %v, want %v", view.Passed, want)
	}
	if want := map[string]string{"build": "failure", "flaky": "cancelled"}; !reflect.DeepEqual(view.Failed, want) {
		t.Errorf("Failed = %v, want %v", view.Failed, want)
	}
	if want := map[string]string{"unit": "in_progress"}; !reflect.DeepEqual(view.Running, want) {
		t.Errorf("Running = %v, want %v", view.Running, want)
	}
	if len(view.NotPassed) != 1 || !strings.HasPrefix(view.NotPassed["e2e"], "unread: ") || !strings.Contains(view.NotPassed["e2e"], "check suite 1") {
		t.Errorf("NotPassed = %v, want e2e alone, unread, naming check suite 1", view.NotPassed)
	}
	var runs []string
	for _, run := range view.Runs {
		runs = append(runs, run.Name+"="+run.Status+"/"+run.Conclusion)
	}
	wantRuns := []string{"build=completed/failure", "ci-ok=completed/success", "codeql=completed/failure", "deploy=completed/failure",
		"docs=completed/neutral", "e2e=completed/success", "flaky=completed/cancelled", "lint=completed/success", "merge-window=completed/failure",
		"unit=in_progress/"}
	if !reflect.DeepEqual(runs, wantRuns) {
		t.Errorf("Runs = %v, want %v", runs, wantRuns)
	}
	if view.Generation != 42 || view.Source != WindowSourceLane {
		t.Errorf("the view's generation and source are %d and %q, want 42 and %q", view.Generation, view.Source, WindowSourceLane)
	}
	trusted := head
	trusted.Runs = append(trusted.Runs[:0:0], windowRun(15, "tester", 777, 7, done, cievidence.ConclusionFailure, before))
	if got := WindowView(trusted, in).Failed; !reflect.DeepEqual(got, map[string]string{"tester": "failure"}) {
		t.Errorf("a tester run of the verdict App reads Failed %v; want tester failed", got)
	}
}

// A required check named in two workflow files is judged as GitHub's required check judges it: its
// newest run decides, whatever workflow file each run is of, so a newer pass passes it and a newer
// failure fails it. Mutant: the oldest run deciding (fails both rows).
func TestTheWindowReadsOneCheckNameInTwoWorkflowsAsNotPassing(t *testing.T) {
	t.Parallel()
	started := contracts.CIOKEvidenceEnd.Add(-time.Hour)
	for _, row := range []struct {
		name           string
		first, newer   cievidence.Conclusion
		passed, failed map[string]string
	}{
		{name: "a newer pass", first: cievidence.ConclusionFailure, newer: cievidence.ConclusionSuccess, passed: map[string]string{"test": "success"}, failed: map[string]string{}},
		{name: "a newer failure", first: cievidence.ConclusionSuccess, newer: cievidence.ConclusionFailure, passed: map[string]string{}, failed: map[string]string{"test": "failure"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			head := Head{Known: true, Runs: []cievidence.CheckRun{
				windowRun(100, "test", 15368, 1, cievidence.RunCompleted, row.first, started),
				windowRun(200, "test", 15368, 2, cievidence.RunCompleted, row.newer, started),
			}}
			view := WindowView(head, windowInput("test"))
			if !reflect.DeepEqual(view.Passed, row.passed) || !reflect.DeepEqual(view.Failed, row.failed) || len(view.NotPassed) != 0 {
				t.Errorf("the view of test in two workflows is passed %v, failed %v, not passed %v; want passed %v, failed %v, nothing not passed",
					view.Passed, view.Failed, view.NotPassed, row.passed, row.failed)
			}
		})
	}
}

// A name that is not required goes to the selection (cichecks.Select) under the repository's CI
// checks map: a run of another App than the one the map gives the name proves nothing, so the name
// is in no set. Mutant: every name judged as a required check (codeql reads failed; fails).
func TestTheWindowDecidesANameThatIsNotRequiredByTheSelection(t *testing.T) {
	t.Parallel()
	started := contracts.CIOKEvidenceEnd.Add(-time.Hour)
	head := Head{Known: true, Runs: []cievidence.CheckRun{windowRun(1, "codeql", 57789, 1, cievidence.RunCompleted, cievidence.ConclusionFailure, started)}}
	view := WindowView(head, windowInput("ci-ok"))
	if len(view.Passed)+len(view.Failed)+len(view.Running)+len(view.NotPassed) != 0 {
		t.Errorf("codeql of App 57789, which the empty map does not name, reads %+v; want it in no set", view)
	}
	in := windowInput("ci-ok")
	in.Map = cichecks.Map{Apps: map[string]int64{"codeql": 57789}}
	if got := WindowView(head, in).Failed; !reflect.DeepEqual(got, map[string]string{"codeql": "failure"}) {
		t.Errorf("codeql of App 57789, which the map names, reads Failed %v; want codeql failed", got)
	}
}

// A commit status merges with the runs of its name, as GitHub's required check reads it: a failure
// or an error fails the name whatever its runs say; a pending status runs a name its runs passed,
// and leaves a failed or unread name as it is; a success passes a name no run decides, and leaves a
// name a neutral run passed not strict, a running name running and a failed name failed. Statuses
// holds each status in context order. Mutants: a success that passes a running name (fails); a
// pending status over a failed name (fails); a failure that leaves a passed name passed (fails).
func TestWindowStatusesMergeWithRunsOfTheirName(t *testing.T) {
	t.Parallel()
	view := WindowChecks{
		Passed:    map[string]string{"lint": "success", "docs": "neutral", "deploy": "success"},
		Failed:    map[string]string{"build": "failure"},
		Running:   map[string]string{"unit": "in_progress"},
		NotPassed: map[string]string{"e2e": "unread: a gap"},
	}
	at := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	view.MergeStatuses([]WindowStatus{
		{Context: "lint", State: "failure", CreatedAt: at},
		{Context: "docs", State: "success", CreatedAt: at},
		{Context: "deploy", State: "pending", CreatedAt: at},
		{Context: "build", State: "pending", CreatedAt: at},
		{Context: "unit", State: "success", CreatedAt: at},
		{Context: "e2e", State: "pending", CreatedAt: at},
		{Context: "ci/legacy", State: "success", CreatorLogin: "ci-bot", CreatorID: 9, CreatedAt: at},
		{Context: "ci/broken", State: "error", CreatedAt: at},
	})
	if want := map[string]string{"docs": "neutral", "ci/legacy": "success"}; !reflect.DeepEqual(view.Passed, want) {
		t.Errorf("Passed = %v, want %v", view.Passed, want)
	}
	if want := map[string]string{"lint": "failure", "build": "failure", "ci/broken": "error"}; !reflect.DeepEqual(view.Failed, want) {
		t.Errorf("Failed = %v, want %v", view.Failed, want)
	}
	if want := map[string]string{"unit": "in_progress", "deploy": "pending"}; !reflect.DeepEqual(view.Running, want) {
		t.Errorf("Running = %v, want %v", view.Running, want)
	}
	if want := map[string]string{"e2e": "unread: a gap"}; !reflect.DeepEqual(view.NotPassed, want) {
		t.Errorf("NotPassed = %v, want %v", view.NotPassed, want)
	}
	var contexts []string
	for _, status := range view.Statuses {
		contexts = append(contexts, status.Context)
	}
	if want := []string{"build", "ci/broken", "ci/legacy", "deploy", "docs", "e2e", "lint", "unit"}; !reflect.DeepEqual(contexts, want) {
		t.Errorf("Statuses are of %v, want %v in context order", contexts, want)
	}
}
