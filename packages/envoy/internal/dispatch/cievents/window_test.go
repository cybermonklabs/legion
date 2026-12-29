package cievents

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

const windowTestVerdictApp = "777"

func windowRun(id int64, name string, app, suite int64, status cievidence.RunStatus, conclusion cievidence.Conclusion, started time.Time) cievidence.CheckRun {
	return cievidence.CheckRun{ID: id, Name: name, AppID: app, CheckSuiteID: suite, Status: status, Conclusion: conclusion, StartedAt: started,
		URL: "https://github.com/acme/widgets/runs/" + name}
}

// Each name is judged by the newest run of each App that posts it, every name here by one App: a
// pass or no result passes it with its conclusion, a fail or a cancellation fails it, a run that has
// not concluded runs it, and a name a gap of the record touches reads not passed, unread, whatever
// its run says. A tester run another App than the verdict App created is dropped, a run of another
// App counts like any other, and a ci-ok that started after contracts.CIOKEvidenceEnd passes as GitHub
// reads it. Runs holds the newest run of each name the verdict rule keeps. Mutants: the oldest run
// deciding (lint and unit read failed; fails); the gap not read (e2e passes; fails); the verdict rule
// not applied (tester fails; fails); a run of another App than GitHub Actions dropped (codeql reads
// in no set; fails); the ci-ok end applied (ci-ok reads in no set; fails).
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
			windowRun(13, "ci-ok", 15368, 1, done, cievidence.ConclusionSuccess, after),
			windowRun(14, "codeql", 57789, 6, done, cievidence.ConclusionFailure, before),
		},
		Missing: []Gap{{SuiteID: 1, Name: "e2e", Reason: GapUnresolved}},
	}
	view := WindowView(head, windowTestVerdictApp)
	if want := map[string]string{"lint": "success", "docs": "neutral", "ci-ok": "success"}; !reflect.DeepEqual(view.Passed, want) {
		t.Errorf("Passed = %v, want %v", view.Passed, want)
	}
	if want := map[string]string{"build": "failure", "flaky": "cancelled", "codeql": "failure"}; !reflect.DeepEqual(view.Failed, want) {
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
	wantRuns := []string{"build=completed/failure", "ci-ok=completed/success", "codeql=completed/failure", "docs=completed/neutral",
		"e2e=completed/success", "flaky=completed/cancelled", "lint=completed/success", "unit=in_progress/"}
	if !reflect.DeepEqual(runs, wantRuns) {
		t.Errorf("Runs = %v, want %v", runs, wantRuns)
	}
	if view.Generation != 42 || view.Source != WindowSourceLane {
		t.Errorf("the view's generation and source are %d and %q, want 42 and %q", view.Generation, view.Source, WindowSourceLane)
	}
	trusted := head
	trusted.Runs = append(trusted.Runs[:0:0], windowRun(15, "tester", 777, 7, done, cievidence.ConclusionFailure, before))
	if got := WindowView(trusted, windowTestVerdictApp).Failed; !reflect.DeepEqual(got, map[string]string{"tester": "failure"}) {
		t.Errorf("a tester run of the verdict App reads Failed %v; want tester failed", got)
	}
}

// A required check named in two workflow files is judged as GitHub's required check judges it: its
// newest run decides, whatever workflow file each run is of, so a newer pass passes it and a newer
// failure fails it; the results routes' ambiguous rule does not apply to the window. Mutants: the
// oldest run deciding (fails both rows); the selection's ambiguous rule applied (test held not
// passed; fails the first row).
func TestTheWindowTakesTheNewestRunOfARequiredCheckAcrossWorkflows(t *testing.T) {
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
				windowRun(100, "test", 15368, 9101, cievidence.RunCompleted, row.first, started),
				windowRun(200, "test", 15368, 9102, cievidence.RunCompleted, row.newer, started),
			}, Suites: []Suite{
				{ID: 9101, AppID: 15368, Status: "completed", Workflow: &Workflow{Path: ".github/workflows/ci.yaml", Event: "pull_request"}},
				{ID: 9102, AppID: 15368, Status: "completed", Workflow: &Workflow{Path: ".github/workflows/extra.yaml", Event: "pull_request"}},
			}}
			view := WindowView(head, "")
			if !reflect.DeepEqual(view.Passed, row.passed) || !reflect.DeepEqual(view.Failed, row.failed) || len(view.NotPassed) != 0 {
				t.Errorf("the view of test in two workflows is passed %v, failed %v, not passed %v; want passed %v, failed %v, nothing not passed",
					view.Passed, view.Failed, view.NotPassed, row.passed, row.failed)
			}
		})
	}
}

// A name two Apps post is judged by each App's newest run, as #11225 and #11280 judge it: the
// newest run of one App failing fails the name, though the other App's run of it is newer and
// passed, and a name passes only where each App's newest run passed, strict only where each
// concluded success. AppRuns holds one run of each name and App, the highest id of each, with its
// App, in the order of name and then App; Runs still names each check once, by its newest run of
// any App. Mutant: the newest run across Apps deciding (test reads passed success; fails).
func TestWindowViewJudgesANameByTheNewestRunOfEachApp(t *testing.T) {
	t.Parallel()
	started := contracts.CIOKEvidenceEnd.Add(-time.Hour)
	done := cievidence.RunCompleted
	head := Head{Known: true, Generation: 7, Runs: []cievidence.CheckRun{
		windowRun(1, "test", 15368, 1, done, cievidence.ConclusionSuccess, started),
		windowRun(2, "test", 57789, 2, done, cievidence.ConclusionSuccess, started),
		windowRun(3, "test", 57789, 2, done, cievidence.ConclusionFailure, started),
		windowRun(4, "test", 15368, 1, done, cievidence.ConclusionSuccess, started),
		windowRun(5, "lint", 15368, 1, done, cievidence.ConclusionSuccess, started),
		windowRun(6, "lint", 57789, 2, done, cievidence.ConclusionNeutral, started),
	}}
	view := WindowView(head, "")
	if want := map[string]string{"test": "failure"}; !reflect.DeepEqual(view.Failed, want) {
		t.Errorf("Failed = %v, want %v: App 57789's newest run of test failed", view.Failed, want)
	}
	if want := map[string]string{"lint": "neutral"}; !reflect.DeepEqual(view.Passed, want) {
		t.Errorf("Passed = %v, want %v: each App's newest run of lint passed, one of them neutral", view.Passed, want)
	}
	completed := string(done)
	wantAppRuns := []RunRef{
		{ID: 5, Name: "lint", AppID: 15368, Status: completed, Conclusion: "success"},
		{ID: 6, Name: "lint", AppID: 57789, Status: completed, Conclusion: "neutral"},
		{ID: 4, Name: "test", AppID: 15368, Status: completed, Conclusion: "success"},
		{ID: 3, Name: "test", AppID: 57789, Status: completed, Conclusion: "failure"},
	}
	if !reflect.DeepEqual(view.AppRuns, wantAppRuns) {
		t.Errorf("AppRuns = %+v, want %+v", view.AppRuns, wantAppRuns)
	}
	wantRuns := []RunRef{
		{ID: 6, Name: "lint", Status: completed, Conclusion: "neutral"},
		{ID: 4, Name: "test", Status: completed, Conclusion: "success"},
	}
	if !reflect.DeepEqual(view.Runs, wantRuns) {
		t.Errorf("Runs = %+v, want %+v", view.Runs, wantRuns)
	}
}

// The record's commit statuses reach the view through WindowView: each context's newest status, in
// any state, with its time, merged with the runs of its name. Mutant: WindowView reading no status
// (ci/legacy in no set; fails).
func TestTheWindowViewHoldsEachContextsNewestStatus(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	head := Head{Known: true, Statuses: []cievidence.Status{
		{ID: 1, Context: "ci/legacy", State: cievidence.StatePending, CreatedAt: at},
	}}
	view := WindowView(head, "")
	if want := map[string]string{"ci/legacy": "pending"}; !reflect.DeepEqual(view.Running, want) || len(view.Passed) != 0 {
		t.Errorf("Running = %v and Passed = %v, want ci/legacy running and nothing passed", view.Running, view.Passed)
	}
	if want := []WindowStatus{{Context: "ci/legacy", State: "pending", CreatedAt: at}}; !reflect.DeepEqual(view.Statuses, want) {
		t.Errorf("Statuses = %+v, want %+v", view.Statuses, want)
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
		{Context: "ci/legacy", State: "success", CreatedAt: at},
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

// A gap in the statuses of a name that Dispatch's or Legion's own processes post hides nothing of
// that name's runs, since the window reads no status of such a name (spec R32); a gap in its runs
// still leaves it unread, and a gap in the statuses of any other name still hides that name. A hold
// of the head as a whole that statuses alone caused, such as an ordinary status made before the CI
// lane's activation, also hides nothing of such a name's runs and hides every other name; a hold of
// the head that a check run caused hides every name (the control).
// Mutants: every gap applied alike (Dispatch verification reads unread; fails); the exemption kept
// to a gap that names the check (the head-wide status hold hides Dispatch verification; fails).
func TestAGapInTheStatusesOfASelfPostedCheckHidesNothingOfItsRuns(t *testing.T) {
	t.Parallel()
	before := contracts.CIOKEvidenceEnd.Add(-time.Hour)
	done := cievidence.RunCompleted
	head := Head{
		Known: true,
		Runs: []cievidence.CheckRun{
			windowRun(1, "Dispatch verification", 5341305, 1, done, cievidence.ConclusionSuccess, before),
			windowRun(2, "Legion verification", 5341305, 2, done, cievidence.ConclusionSuccess, before),
			windowRun(3, "lint", 15368, 3, done, cievidence.ConclusionSuccess, before),
		},
		Missing: []Gap{
			{Name: "Dispatch verification", Reason: GapBodyOmitted, FromStatus: true},
			{Name: "lint", Reason: GapBodyOmitted, FromStatus: true},
			{SuiteID: 2, Name: "Legion verification", Reason: GapUnresolved},
		},
	}
	view := WindowView(head, windowTestVerdictApp)
	if want := map[string]string{"Dispatch verification": "success"}; !reflect.DeepEqual(view.Passed, want) {
		t.Errorf("Passed = %v, want %v", view.Passed, want)
	}
	if len(view.NotPassed) != 2 || !strings.HasPrefix(view.NotPassed["lint"], "unread: ") || !strings.HasPrefix(view.NotPassed["Legion verification"], "unread: ") {
		t.Errorf("NotPassed = %v, want lint and Legion verification unread", view.NotPassed)
	}
	for _, row := range []struct {
		name       string
		fromStatus bool
		passed     map[string]string
		unread     []string
	}{
		{"a head-wide hold that statuses alone caused", true, map[string]string{"Dispatch verification": "success"}, []string{"lint"}},
		{"a head-wide hold that a check run caused", false, map[string]string{}, []string{"Dispatch verification", "lint"}},
	} {
		held := Head{
			Known: true,
			Runs: []cievidence.CheckRun{
				windowRun(1, "Dispatch verification", 5341305, 1, done, cievidence.ConclusionSuccess, before),
				windowRun(3, "lint", 15368, 3, done, cievidence.ConclusionSuccess, before),
			},
			Missing: []Gap{{Reason: GapHeadBeforeActivation, FromStatus: row.fromStatus}},
		}
		view := WindowView(held, windowTestVerdictApp)
		if !reflect.DeepEqual(view.Passed, row.passed) {
			t.Errorf("%s: Passed = %v, want %v", row.name, view.Passed, row.passed)
		}
		if len(view.NotPassed) != len(row.unread) {
			t.Errorf("%s: NotPassed = %v, want %v unread", row.name, view.NotPassed, row.unread)
		}
		for _, name := range row.unread {
			if !strings.HasPrefix(view.NotPassed[name], "unread: ") {
				t.Errorf("%s: NotPassed = %v, want %s unread", row.name, view.NotPassed, name)
			}
		}
	}
}

// A view stored before the window left out statuses of the names that Dispatch's or Legion's own
// processes post (spec R32) can hold such a name decided by its status. RedecideSelfPosted decides
// each such name that has a status from its runs (AppRuns) alone: a name with no run reads in no
// set, a failed status beside a passing run passes, a pending status beside a failed run fails, a
// name a gap left unread stays unread, and every other name keeps its status's decision. It does on
// a view WindowView takes today what WindowView did, and reads a stored view with no sets.
// Mutants: no re-decision (Dispatch verification stays passed; fails); the unread names re-decided
// too (merge-window leaves NotPassed; fails).
func TestRedecideSelfPostedDecidesTheSelfPostedNamesOfAStoredViewByTheirRunsAlone(t *testing.T) {
	t.Parallel()
	statuses := []WindowStatus{
		{Context: "Dispatch verification", State: "success"},
		{Context: "Legion merge order", State: "pending"},
		{Context: "Legion verification", State: "failure"},
		{Context: "lint", State: "failure"},
		{Context: "merge-window", State: "success"},
	}
	stored := WindowChecks{
		Passed:    map[string]string{"Dispatch verification": "success"},
		Failed:    map[string]string{"Legion verification": "failure", "lint": "failure"},
		Running:   map[string]string{"Legion merge order": "pending"},
		NotPassed: map[string]string{"merge-window": "unread: check suite 9 was not read"},
		AppRuns: []RunRef{
			{ID: 6, Name: "Legion merge order", AppID: 5341305, Status: "completed", Conclusion: "failure"},
			{ID: 5, Name: "Legion verification", AppID: 5341305, Status: "completed", Conclusion: "success"},
			{ID: 7, Name: "lint", AppID: 15368, Status: "completed", Conclusion: "success"},
			{ID: 8, Name: "merge-window", AppID: 5341305, Status: "completed", Conclusion: "success"},
		},
		Statuses: statuses,
	}
	stored.RedecideSelfPosted()
	if want := map[string]string{"Legion verification": "success"}; !reflect.DeepEqual(stored.Passed, want) {
		t.Errorf("Passed = %v, want %v", stored.Passed, want)
	}
	if want := map[string]string{"Legion merge order": "failure", "lint": "failure"}; !reflect.DeepEqual(stored.Failed, want) {
		t.Errorf("Failed = %v, want %v", stored.Failed, want)
	}
	if len(stored.Running) != 0 {
		t.Errorf("Running = %v, want none", stored.Running)
	}
	if want := map[string]string{"merge-window": "unread: check suite 9 was not read"}; !reflect.DeepEqual(stored.NotPassed, want) {
		t.Errorf("NotPassed = %v, want %v", stored.NotPassed, want)
	}

	before := contracts.CIOKEvidenceEnd.Add(-time.Hour)
	head := Head{Known: true, Runs: []cievidence.CheckRun{
		windowRun(1, "Dispatch verification", 5341305, 1, cievidence.RunCompleted, cievidence.ConclusionFailure, before),
		windowRun(2, "lint", 15368, 1, cievidence.RunCompleted, cievidence.ConclusionSuccess, before),
	}}
	for _, status := range statuses {
		head.Statuses = append(head.Statuses, cievidence.Status{Context: status.Context, State: cievidence.StatusState(status.State)})
	}
	fresh := WindowView(head, windowTestVerdictApp)
	again := WindowView(head, windowTestVerdictApp)
	again.RedecideSelfPosted()
	if !reflect.DeepEqual(again, fresh) {
		t.Errorf("RedecideSelfPosted changed a view WindowView took today:\n got %+v\nwant %+v", again, fresh)
	}

	bare := WindowChecks{
		AppRuns:  []RunRef{{ID: 1, Name: "Dispatch verification", AppID: 5341305, Status: "completed", Conclusion: "success"}},
		Statuses: []WindowStatus{{Context: "Dispatch verification", State: "failure"}},
	}
	bare.RedecideSelfPosted()
	if want := map[string]string{"Dispatch verification": "success"}; !reflect.DeepEqual(bare.Passed, want) || len(bare.Failed) != 0 {
		t.Errorf("a stored view with no sets: Passed = %v, Failed = %v, want Dispatch verification passed", bare.Passed, bare.Failed)
	}
}

// Unread holds a view that leaves any name unread, whether or not it holds a status of that name:
// one of the six beside its status, one of the six with no status (a status whose body was not
// stored), and an ordinary name that an older build's head-wide gap left unread. It holds no view
// whose names are all decided, or not passed for a reason that is no gap.
// Mutants: every view held; only a name beside its status held; only a self-posted name held.
func TestUnreadHoldsEveryViewThatLeavesANameUnread(t *testing.T) {
	t.Parallel()
	status := func(context string) []WindowStatus { return []WindowStatus{{Context: context, State: "success"}} }
	for _, row := range []struct {
		name string
		view WindowChecks
		want bool
	}{
		{"one of the six unread beside its status", WindowChecks{NotPassed: map[string]string{"Dispatch verification": "unread: a gap"}, Statuses: status("Dispatch verification")}, true},
		{"one of the six unread with no status", WindowChecks{NotPassed: map[string]string{"Dispatch verification": "unread: a gap"}, Statuses: status("lint")}, true},
		{"an ordinary name unread", WindowChecks{Passed: map[string]string{"ci-ok": "success"}, NotPassed: map[string]string{"lint": "unread: a gap"}}, true},
		{"decided by its runs beside its status", WindowChecks{Passed: map[string]string{"legion-verdict": "success"}, Statuses: status("legion-verdict")}, false},
		{"not passed for no gap", WindowChecks{NotPassed: map[string]string{"lint": "cancelled"}}, false},
	} {
		if got := row.view.Unread(); got != row.want {
			t.Errorf("%s: Unread = %t, want %t", row.name, got, row.want)
		}
	}
}
