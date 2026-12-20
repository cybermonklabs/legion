package cievents

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// SelectionInput gives the selection each run the record holds, field by field, and for each
// check-run name the gap of the record that touches it, worded with its suite: a name no gap
// touches reads none, so its runs decide. A head the record holds no row of touches every name, so
// missing evidence reads unread, never absent. Mutants: a gap read as one mark of the whole head
// (CodeQL reads touched; fails); the runs left out (fails); a head with no row read as holding no
// gap (fails).
func TestTheSelectionInputCarriesTheRecordsRunsAndEachNamesGap(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 18, 9, 58, 0, 0, time.UTC)
	completed := started.Add(2 * time.Minute)
	unitURL := "https://github.com/acme/widgets/actions/runs/1/job/100"
	codeQLURL := "https://github.com/acme/widgets/runs/200"
	head := Head{
		Known: true,
		Runs: []cievidence.CheckRun{
			{
				ID: 100, AppID: 15368, AppSlug: "github-actions", Name: "unit-tests", Status: cievidence.RunCompleted,
				Conclusion: cievidence.ConclusionFailure, StartedAt: started, CompletedAt: completed, URL: unitURL,
				CheckSuiteID: 9001, Output: cievidence.Output{Title: "2 tests failed"},
			},
			{
				ID: 200, AppID: 57789, AppSlug: "github-advanced-security", Name: "CodeQL", Status: cievidence.RunInProgress,
				StartedAt: started, URL: codeQLURL, CheckSuiteID: 9002,
			},
		},
		Suites: []Suite{
			{ID: 9001, AppID: 15368, Status: "completed", Workflow: &Workflow{Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: 77,
				Attempts: []Attempt{{Number: 1, StartedAt: started, Completed: true}}}},
			{ID: 9002, AppID: 57789, Status: "in_progress"},
		},
		Missing: []Gap{{SuiteID: 9001, Name: "unit-tests", Reason: GapUnresolved}},
	}
	input := SelectionInput(head, nil)
	want := []cichecks.Run{
		{
			ID: 100, Name: "unit-tests", AppID: 15368, AppSlug: "github-actions", SuiteID: 9001, Status: "completed",
			Conclusion: "failure", StartedAt: started, CompletedAt: completed, URL: unitURL,
		},
		{
			ID: 200, Name: "CodeQL", AppID: 57789, AppSlug: "github-advanced-security", SuiteID: 9002, Status: "in_progress",
			StartedAt: started, URL: codeQLURL,
		},
	}
	if !reflect.DeepEqual(input.Runs, want) {
		t.Errorf("SelectionInput carries the runs\n%+v\nwant\n%+v", input.Runs, want)
	}
	wantSuites := map[int64]cichecks.Suite{9001: {State: cichecks.SuiteKnown, Path: ".github/workflows/ci.yaml", Event: "pull_request",
		WorkflowRunID: 77, Attempts: []cichecks.Attempt{{Number: 1, StartedAt: started}}}}
	if !reflect.DeepEqual(input.Suites, wantSuites) {
		t.Errorf("SelectionInput carries the suites\n%+v\nwant each GitHub Actions suite's workflow facts alone\n%+v", input.Suites, wantSuites)
	}
	if input.Unread == nil {
		t.Fatal("SelectionInput gives no gap of any name")
	}
	if reason, touched := input.Unread("unit-tests"); !touched || !strings.Contains(reason, "9001") {
		t.Errorf("unit-tests, which an unresolved run touches, reads touched %t for %q; want touched, naming suite 9001", touched, reason)
	}
	if reason, touched := input.Unread("CodeQL"); touched {
		t.Errorf("CodeQL, which no gap touches, reads touched for %q", reason)
	}
	empty := SelectionInput(Head{}, nil)
	if empty.Unread == nil {
		t.Fatal("SelectionInput of a head with no row gives no gap")
	}
	if reason, touched := empty.Unread("unit-tests"); !touched || reason == "" {
		t.Errorf("a head the record holds no row of reads touched %t for %q; want every name touched, with a reason", touched, reason)
	}
}

// A run Dispatch writes itself is no CI evidence (dispatch://INFRA-7388/comment/a7ac99d8-aeaa-47c7-88e0-2c5df0a504f1):
// a `Legion verification` success of App 5341240, the verification writer's App, at a head does
// not make that name pass, though the CI checks map gives the name that App; it reads absent,
// saying a run Dispatch writes proves no check. legion-verdict by the verdict App, and the merge
// window's own runs by name (merge-window, Legion merge order, merge-bot) by any App, are left out
// the same way; a run of legion-verdict or Legion verification by another App, and every other
// run, stay. Mutant: the list not applied (SelectionInput keeps every run; the name passes).
func TestARunDispatchWritesIsNoCIEvidence(t *testing.T) {
	t.Parallel()
	const legionApp, verdictApp, windowApp = 5341240, 5341241, 5341305
	checks := NewDispatchChecks(verdictApp, mergewindow.ApprovalCheck{Name: "Legion verification", AppID: legionApp})
	started := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	run := func(id int64, name string, app int64) cievidence.CheckRun {
		return cievidence.CheckRun{ID: id, AppID: app, Name: name, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess,
			StartedAt: started, CompletedAt: started.Add(time.Minute), CheckSuiteID: id + 1000}
	}
	head := Head{Known: true, Runs: []cievidence.CheckRun{
		run(1, "Legion verification", legionApp),
		run(2, "merge-window", windowApp),
		run(3, "legion-verdict", verdictApp),
		run(4, "legion-verdict", 15368),
		run(5, "lint", legionApp),
		run(6, "Legion merge order", windowApp),
		run(7, "merge-bot", legionApp),
	}}
	input := SelectionInput(head, checks)
	var kept []int64
	for _, r := range input.Runs {
		kept = append(kept, r.ID)
	}
	if want := []int64{4, 5}; !reflect.DeepEqual(kept, want) {
		t.Errorf("SelectionInput keeps runs %v; want %v, every run Dispatch writes left out", kept, want)
	}
	input.Map = cichecks.Map{Apps: map[string]int64{"Legion verification": legionApp}}
	input.OpenCurrent, input.Repo, input.Place = false, "acme/widgets", "acme/widgets at the head"
	got := cichecks.Select(input, []string{"Legion verification"})["Legion verification"]
	if got.Case != cichecks.CaseAbsent || !strings.Contains(got.Detail, "Dispatch writes") {
		t.Errorf("a Legion verification success of App %d reads %+v; want absent, saying a run Dispatch writes proves no check", legionApp, got)
	}
}

// The approval check is keyed on its settings' name and App, never on a fixed name: renamed
// `Dispatch verification`, a run of that name by the approval App is left out, and a `Legion
// verification` run of the same App then stays; with either setting unset no approval run is on
// the list. Mutant: the fixed name `Legion verification` (the renamed run counts; fails).
func TestTheApprovalCheckIsKeyedOnItsSettings(t *testing.T) {
	t.Parallel()
	const app = 5341240
	renamed := NewDispatchChecks(0, mergewindow.ApprovalCheck{Name: "Dispatch verification", AppID: app})
	if !renamed.Holds("Dispatch verification", app) || renamed.Holds("Legion verification", app) {
		t.Errorf("the approval check renamed Dispatch verification gives %+v; want its run of App %d listed and Legion verification not", renamed, app)
	}
	for _, unset := range []mergewindow.ApprovalCheck{{AppID: app}, {Name: "Legion verification"}, {}} {
		checks := NewDispatchChecks(0, unset)
		for _, name := range []string{"Legion verification", "Dispatch verification"} {
			if checks.Holds(name, app) {
				t.Errorf("the approval check %+v, with a setting unset, lists a run %q of App %d: %+v", unset, name, app, checks)
			}
		}
	}
}
