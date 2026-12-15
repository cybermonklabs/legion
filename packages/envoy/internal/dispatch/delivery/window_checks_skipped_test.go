package delivery

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// copiedWindowRun is check run id named name as the copy holds it, at status with conclusion, in a
// check suite of its own (ciTestRun), so each run is of a workflow run of its own, made by event.
func copiedWindowRun(id int64, name string, status cievidence.RunStatus, conclusion cievidence.Conclusion, event string) CopiedCheck {
	run := ciTestRun(id, status, conclusion, 1)
	run.Name, run.WorkflowEvent = name, event
	return CopiedCheck{CheckRun: run, Revision: 1}
}

// copiedWindowHead is a head as the copy holds it once a settled, complete revision holding checks
// was applied.
func copiedWindowHead(checks ...CopiedCheck) CopiedHead {
	return CopiedHead{Known: true, Held: true, Revision: 1, Settled: true, Complete: true, Checks: checks}
}

// lintSkippedAfterSuccess is lint's runs where a pull_request workflow run, made after a dispatched
// one, skipped the job the dispatched one ran: its success, and a skipped run of a higher id, listed
// first.
func lintSkippedAfterSuccess() []CopiedCheck {
	return []CopiedCheck{
		copiedWindowRun(201, "lint / lint", cievidence.RunCompleted, cievidence.ConclusionSkipped, "pull_request"),
		copiedWindowRun(101, "lint / lint", cievidence.RunCompleted, cievidence.ConclusionSuccess, "workflow_dispatch"),
	}
}

// testSkippedAfterFailure is test's runs where the same later workflow run skipped it: its failure,
// and a skipped run of a higher id, listed last.
func testSkippedAfterFailure() []CopiedCheck {
	return []CopiedCheck{
		copiedWindowRun(102, "test", cievidence.RunCompleted, cievidence.ConclusionFailure, "workflow_dispatch"),
		copiedWindowRun(202, "test", cievidence.RunCompleted, cievidence.ConclusionSkipped, "pull_request"),
	}
}

// windowRunsAndResults is s's runs, each name#id=conclusion, sorted, and what s says of each check
// name as the merge window's readiness reads them (windowCheckResults).
func windowRunsAndResults(s windowChecks) (string, string) {
	var runs []string
	for _, run := range s.CheckRuns {
		runs = append(runs, fmt.Sprintf("%s#%d=%s", run.Name, run.ID, run.Conclusion))
	}
	slices.Sort(runs)
	failed, passed, running, _ := windowCheckResults(s)
	return strings.Join(runs, ", "), fmt.Sprintf("failed=%q passed=%q running=%q", failed, passed, running)
}

// The window's view of the copy takes each name's run by the one order of a name's runs
// (RunRank.DecidesOver): a run that concluded decides over a skipped run of the name of a higher
// id, whichever the copy lists first, so lint passes from its success and test fails from its
// failure, where the skipped runs would have read both as passing. A run still running is not
// skipped, so it decides over a skipped run too, and e2e is running; a skipped run decides a name
// that has no other run, so docs keeps its skipped run.
func TestTheWindowsViewKeepsAConcludedRunOverASkippedOneOfItsName(t *testing.T) {
	t.Parallel()
	view := windowChecksOfCopy(copiedWindowHead(slices.Concat(lintSkippedAfterSuccess(), testSkippedAfterFailure(), []CopiedCheck{
		copiedWindowRun(203, "e2e", cievidence.RunCompleted, cievidence.ConclusionSkipped, "pull_request"),
		copiedWindowRun(103, "e2e", cievidence.RunInProgress, "", "workflow_dispatch"),
		copiedWindowRun(204, "docs", cievidence.RunCompleted, cievidence.ConclusionSkipped, "pull_request"),
	})...))
	runs, results := windowRunsAndResults(view)
	if want := "docs#204=skipped, e2e#103=, lint / lint#101=success, test#102=failure"; runs != want {
		t.Errorf("the view's runs = %q, want %q: a concluded or running run over a skipped one of its name", runs, want)
	}
	if want := `failed=["test"] passed=["docs" "lint / lint"] running=["e2e"]`; results != want {
		t.Errorf("the view's checks = %s, want %s", results, want)
	}
	if !slices.Equal(view.Failed.Checks, []string{"test"}) || len(view.Cancelled.Checks) != 0 {
		t.Errorf("the view's failed group = %v and cancelled group = %v, want test failed and none cancelled", view.Failed.Checks, view.Cancelled.Checks)
	}
}

// The window's reduction of a view of the copy into the row it holds reads the same order: a row
// the release before wrote kept each name's run of the highest id, so it can hold a skipped run of
// a higher id than the copy's concluded run of that name. The view's concluded run decides over it,
// so the view applies and the row takes the concluded run, at the row's generation. Two reports of
// one run id are not ordered by skippedness: the newer report applies, so a run the row holds
// running that the copy now holds skipped is skipped. The row's report of a run the copy holds is
// replaced by the copy's before the row's runs are compared, so a run the row holds running, taken
// from an earlier view over a concluded run of a lower id, no longer keeps the row ahead of the
// copy once the copy holds it skipped: the row takes lint's success and test's failure. A row whose
// run of a name is one the copy does not hold, not skipped and of a higher id than every run of
// that name the copy holds, is ahead of the copy, and stays.
func TestTheWindowTakesAConcludedRunOverAHeldSkippedRunOfAHigherID(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		held        windowChecks
		copied      CopiedHead
		wantRuns    string
		wantResults string
	}{
		{
			name: "a held skipped run of a higher id",
			held: windowChecks{Kind: "checks", Generation: 7,
				CheckRuns: []windowCheckRun{{Name: "lint / lint", ID: 201, Conclusion: "skipped"}, {Name: "test", ID: 202, Conclusion: "skipped"}},
				Skipped:   windowCheckGroup{Count: 2, Checks: []string{"lint / lint", "test"}}},
			copied:      copiedWindowHead(slices.Concat(lintSkippedAfterSuccess(), testSkippedAfterFailure())...),
			wantRuns:    "lint / lint#101=success, test#102=failure",
			wantResults: `failed=["test"] passed=["lint / lint"] running=[]`,
		},
		{
			name: "one run held running and copied skipped",
			held: windowChecks{Kind: "checks", Generation: 7,
				CheckRuns: []windowCheckRun{{Name: "e2e", ID: 103}},
				Running:   windowCheckGroup{Count: 1, Checks: []string{"e2e"}}},
			copied:      copiedWindowHead(copiedWindowRun(103, "e2e", cievidence.RunCompleted, cievidence.ConclusionSkipped, "workflow_dispatch")),
			wantRuns:    "e2e#103=skipped",
			wantResults: `failed=[] passed=["e2e"] running=[]`,
		},
		{
			name: "runs held running over concluded runs of lower ids, now copied skipped",
			held: windowChecks{Kind: "checks", Generation: 7,
				CheckRuns: []windowCheckRun{{Name: "lint / lint", ID: 201}, {Name: "test", ID: 202}},
				Running:   windowCheckGroup{Count: 2, Checks: []string{"lint / lint", "test"}}},
			copied:      copiedWindowHead(slices.Concat(lintSkippedAfterSuccess(), testSkippedAfterFailure())...),
			wantRuns:    "lint / lint#101=success, test#102=failure",
			wantResults: `failed=["test"] passed=["lint / lint"] running=[]`,
		},
		{
			name: "a held row ahead of the copy",
			held: windowChecks{Kind: "checks", Generation: 7,
				CheckRuns: []windowCheckRun{{Name: "lint / lint", ID: 301, Conclusion: "success"}},
				Passed:    windowCheckGroup{Count: 1, Checks: []string{"lint / lint"}}},
			copied:      copiedWindowHead(lintSkippedAfterSuccess()...),
			wantRuns:    "lint / lint#301=success",
			wantResults: `failed=[] passed=["lint / lint"] running=[]`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			held := test.held
			view := reduceWindowCopy(&held, windowChecksOfCopy(test.copied), test.copied.Checks)
			runs, results := windowRunsAndResults(view)
			if runs != test.wantRuns {
				t.Errorf("the reduced runs = %q, want %q", runs, test.wantRuns)
			}
			if results != test.wantResults {
				t.Errorf("the reduced checks = %s, want %s", results, test.wantResults)
			}
			if view.Generation != 7 {
				t.Errorf("the reduced view's generation = %d, want the row's 7", view.Generation)
			}
		})
	}
}

// A row the release before reduced from a listener settlement can hold a run of a name that the
// copy does not hold, of a higher id than every run of that name the copy holds: lint's 301 here.
// The row is then ahead of the copy at that name, so it keeps that run, and the copy's runs of
// lint do not apply. A run the row holds not yet concluded that the copy holds concluded under the
// same id is concluded in the row all the same, since a report of a run concluded is never older
// than a report of it running: e2e passes from its success and test fails from its failure, where
// both would stay running and hold the head. A run the row holds concluded that the copy still
// holds running keeps the row's conclusion: docs passes. The copy's newer status applies, and the
// row keeps its generation. The reduction that returns such a row as it was, its statuses apart,
// fails on e2e and test.
func TestARowAheadOfTheCopyTakesTheCopysConclusionOfARunItHeldRunning(t *testing.T) {
	t.Parallel()
	held := windowChecks{Kind: "checks", Generation: 7,
		CheckRuns: []windowCheckRun{
			{Name: "docs", ID: 105, Conclusion: "success"},
			{Name: "e2e", ID: 103},
			{Name: "lint / lint", ID: 301, Conclusion: "success"},
			{Name: "test", ID: 104},
		},
		Running:  windowCheckGroup{Count: 2, Checks: []string{"e2e", "test"}},
		Passed:   windowCheckGroup{Count: 2, Checks: []string{"docs", "lint / lint"}},
		Statuses: []windowStatus{{Context: "ci/build", State: "pending", CreatedAt: "2026-12-15T08:00:00Z"}},
	}
	copied := copiedWindowHead(
		copiedWindowRun(101, "lint / lint", cievidence.RunCompleted, cievidence.ConclusionSuccess, "workflow_dispatch"),
		copiedWindowRun(103, "e2e", cievidence.RunCompleted, cievidence.ConclusionSuccess, "pull_request"),
		copiedWindowRun(104, "test", cievidence.RunCompleted, cievidence.ConclusionFailure, "pull_request"),
		copiedWindowRun(105, "docs", cievidence.RunInProgress, "", "pull_request"),
	)
	copied.Statuses = []CopiedStatus{{Status: cievidence.Status{ID: 1, Context: "ci/build", State: cievidence.StateSuccess,
		CreatedAt: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)}, Revision: 1}}

	view := reduceWindowCopy(&held, windowChecksOfCopy(copied), copied.Checks)

	runs, results := windowRunsAndResults(view)
	if want := "docs#105=success, e2e#103=success, lint / lint#301=success, test#104=failure"; runs != want {
		t.Errorf("the reduced runs = %q, want %q", runs, want)
	}
	if want := `failed=["test"] passed=["ci/build" "docs" "e2e" "lint / lint"] running=[]`; results != want {
		t.Errorf("the reduced checks = %s, want %s", results, want)
	}
	if view.Generation != 7 {
		t.Errorf("the reduced view's generation = %d, want the row's 7", view.Generation)
	}
}
