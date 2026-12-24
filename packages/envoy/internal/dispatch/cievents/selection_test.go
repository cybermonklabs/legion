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
	input, writtenOnly := SelectionInput(head, DispatchChecks{})
	if len(writtenOnly) != 0 {
		t.Errorf("SelectionInput names %v written only; want none", writtenOnly)
	}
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
	if reason, touched := input.Unread("unit-tests", 15368); !touched || !strings.Contains(reason, "9001") {
		t.Errorf("unit-tests, which an unresolved run touches, reads touched %t for %q; want touched, naming suite 9001", touched, reason)
	}
	if reason, touched := input.Unread("CodeQL", 57789); touched {
		t.Errorf("CodeQL, which no gap touches, reads touched for %q", reason)
	}
	empty, _ := SelectionInput(Head{}, DispatchChecks{})
	if empty.Unread == nil {
		t.Fatal("SelectionInput of a head with no row gives no gap")
	}
	if reason, touched := empty.Unread("unit-tests", 15368); !touched || reason == "" {
		t.Errorf("a head the record holds no row of reads touched %t for %q; want every name touched, with a reason", touched, reason)
	}
}

func TestARunDispatchWritesIsNoCIEvidence(t *testing.T) {
	t.Parallel()
	const legionApp, verdictApp, windowApp = 5341240, 5341241, 5341305
	checks := DispatchChecks{VerdictAppID: "5341241", Approval: mergewindow.ApprovalCheck{Name: "Legion verification", AppID: legionApp}}
	head := Head{Known: true, Runs: []cievidence.CheckRun{
		successRun(1, "Legion verification", legionApp),
		successRun(2, "merge-window", windowApp),
		successRun(3, "legion-verdict", verdictApp),
		successRun(4, "legion-verdict", 15368),
		successRun(5, "lint", legionApp),
		successRun(6, "Legion merge order", windowApp),
		successRun(7, "merge-bot", legionApp),
	}}
	input, writtenOnly := SelectionInput(head, checks)
	var kept []int64
	for _, r := range input.Runs {
		kept = append(kept, r.ID)
	}
	if want := []int64{4, 5}; !reflect.DeepEqual(kept, want) {
		t.Errorf("SelectionInput keeps runs %v; want %v, every run Dispatch writes left out", kept, want)
	}
	if want := []string{"Legion merge order", "Legion verification", "merge-bot", "merge-window"}; !reflect.DeepEqual(writtenOnly, want) {
		t.Errorf("SelectionInput names %v written only; want %v (legion-verdict keeps another App's run)", writtenOnly, want)
	}
	input.Map = cichecks.Map{Apps: map[string]int64{"Legion verification": legionApp}}
	input.OpenCurrent, input.Repo, input.Place = false, "acme/widgets", "acme/widgets at the head"
	if got := cichecks.Select(input, []string{"Legion verification"})["Legion verification"]; got.Case != cichecks.CaseAbsent {
		t.Errorf("a Legion verification success of App %d reads %+v; want absent, since Dispatch writes that run", legionApp, got)
	}

	failing := successRun(12, "merge-window", windowApp)
	failing.Conclusion = cievidence.ConclusionFailure
	mixed := Head{Known: true, Runs: []cievidence.CheckRun{
		successRun(11, "unit-tests", 15368), failing, successRun(13, "Legion merge order", windowApp),
		successRun(14, "legion-verdict", verdictApp), successRun(15, "Legion verification", legionApp),
		successRun(16, "Legion verification", 57789),
	}}
	mixedInput, mixedWritten := SelectionInput(mixed, checks)
	var mixedKept []int64
	for _, r := range mixedInput.Runs {
		mixedKept = append(mixedKept, r.ID)
	}
	if want := []int64{11, 16}; !reflect.DeepEqual(mixedKept, want) {
		t.Errorf("SelectionInput of the head with Dispatch's runs keeps runs %v; want %v: unit-tests and the other App's Legion verification", mixedKept, want)
	}
	if want := []string{"Legion merge order", "legion-verdict", "merge-window"}; !reflect.DeepEqual(mixedWritten, want) {
		t.Errorf("SelectionInput of the head with Dispatch's runs names %v written only; want %v", mixedWritten, want)
	}
	mixedInput.OpenCurrent, mixedInput.Repo, mixedInput.Place = false, "acme/widgets", "acme/widgets at the head"
	answers := cichecks.Select(mixedInput, []string{"unit-tests", "merge-window"})
	if got := answers["unit-tests"]; got.Conclusion != "success" {
		t.Errorf("unit-tests at the head with Dispatch's runs reads %+v; want its pass", got)
	}
	if got := answers["merge-window"]; got.Case != cichecks.CaseAbsent {
		t.Errorf("merge-window at the head with Dispatch's runs reads %+v; want absent: its only run is the window's own", got)
	}
}

func TestAGapTouchesANameWhoseOnlyRunsAreDispatchs(t *testing.T) {
	t.Parallel()
	const windowApp = 5341305
	head := Head{Known: true,
		Runs:    []cievidence.CheckRun{successRun(21, "merge-window", windowApp), successRun(22, "unit-tests", 15368)},
		Missing: []Gap{{SuiteID: 9009, Reason: GapSuiteRunning}},
	}
	input, writtenOnly := SelectionInput(head, DispatchChecks{})
	if want := []string{"merge-window"}; !reflect.DeepEqual(writtenOnly, want) {
		t.Fatalf("SelectionInput names %v written only; want %v", writtenOnly, want)
	}
	if reason, touched := input.Unread("merge-window", 0); !touched || !strings.Contains(reason, "9009") {
		t.Errorf("merge-window, whose only run is Dispatch's, reads touched %t for %q; want the running suite 9009's gap", touched, reason)
	}
	if reason, touched := input.Unread("unit-tests", 0); touched {
		t.Errorf("unit-tests, whose run is in a suite of its own, reads touched for %q; want no gap", reason)
	}
	input.Repo, input.Place = "acme/widgets", "acme/widgets at the head"
	if got := cichecks.Select(input, []string{"merge-window"})["merge-window"]; got.Case != cichecks.CaseReadFailed {
		t.Errorf("merge-window beside the running suite reads %+v; want read_failed, never absent", got)
	}
}

func TestASuiteOfAnotherAppDoesNotTouchANamesRuns(t *testing.T) {
	t.Parallel()
	const actions, reviewer = 15368, 57790
	head := Head{Known: true,
		Runs:    []cievidence.CheckRun{successRun(31, "unit-tests", actions)},
		Suites:  []Suite{{ID: 7001, AppID: reviewer, Status: "queued"}, {ID: 7002, AppID: actions, Status: "in_progress"}},
		Missing: []Gap{{SuiteID: 7001, Reason: GapSuiteRunning}},
	}
	input, _ := SelectionInput(head, DispatchChecks{})
	if reason, touched := input.Unread("lint", actions); touched {
		t.Errorf("lint, a GitHub Actions name, reads touched by the queued suite of App %d, for %q; want it decided", reviewer, reason)
	}
	if reason, touched := input.Unread("lint", reviewer); !touched || !strings.Contains(reason, "7001") {
		t.Errorf("a name of App %d reads touched %t for %q; want its own App's queued suite 7001", reviewer, touched, reason)
	}
	ownSuite := head
	ownSuite.Missing = []Gap{{SuiteID: 7002, Reason: GapSuiteRunning}}
	own, _ := SelectionInput(ownSuite, DispatchChecks{})
	if reason, touched := own.Unread("lint", actions); !touched || !strings.Contains(reason, "7002") {
		t.Errorf("lint reads touched %t for %q beside its own App's running suite 7002; want it unread", touched, reason)
	}
	unknown := head
	unknown.Missing = []Gap{{SuiteID: 7009, Reason: GapSuiteRunning}}
	none, _ := SelectionInput(unknown, DispatchChecks{})
	if reason, touched := none.Unread("lint", actions); !touched || !strings.Contains(reason, "7009") {
		t.Errorf("lint reads touched %t for %q beside a gap of the unknown suite 7009; want it unread", touched, reason)
	}
	named := Head{Known: true,
		Runs: []cievidence.CheckRun{
			{ID: 41, AppID: actions, Name: "lint", Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess, CheckSuiteID: 7005},
			{ID: 42, AppID: reviewer, Name: "review", Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess, CheckSuiteID: 7006},
		},
		Missing: []Gap{{SuiteID: 7005, Reason: GapSuiteRunning}},
	}
	byRuns, _ := SelectionInput(named, DispatchChecks{})
	if reason, touched := byRuns.Unread("deploy", reviewer); touched {
		t.Errorf("a name of App %d reads touched by suite 7005, whose runs are App %d's, for %q; want it decided", reviewer, actions, reason)
	}
	if reason, touched := byRuns.Unread("deploy", actions); !touched || !strings.Contains(reason, "7005") {
		t.Errorf("a GitHub Actions name reads touched %t for %q beside suite 7005, whose runs are its App's; want it unread", touched, reason)
	}
	if answer := cichecks.Select(input, []string{"lint"})["lint"]; answer.Case != cichecks.CaseAbsent {
		t.Errorf("the selection reads lint %q (%s) beside the queued suite of App %d; want %q", answer.Case, answer.Detail, reviewer, cichecks.CaseAbsent)
	}
	if answer := cichecks.Select(own, []string{"lint"})["lint"]; answer.Case != cichecks.CaseReadFailed {
		t.Errorf("the selection reads lint %q (%s) beside its own App's running suite; want %q", answer.Case, answer.Detail, cichecks.CaseReadFailed)
	}
}

func TestTheSelectionReadsTheRecordWithoutWhatACommitStatusAloneHolds(t *testing.T) {
	t.Parallel()
	const actions = 15368
	created := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	status := func(context string, state cievidence.StatusState, at time.Time) cievidence.Status {
		return cievidence.Status{ID: at.Unix(), Context: context, State: state, CreatedAt: at}
	}
	empty, _ := SelectionInput(Head{}, DispatchChecks{})
	if reason, touched := empty.Unread("ci/lint", actions); !touched || !strings.Contains(reason, "no row of the head") {
		t.Errorf("before any evidence ci/lint reads touched %t for %q; want the head's missing evidence", touched, reason)
	}

	statusOnly := Head{Known: true, StatusOnly: true,
		Statuses: []cievidence.Status{status("ci/lint", cievidence.StateSuccess, created)},
		Missing:  []Gap{{Name: "ci/lint", Reason: GapBeforeActivation, FromStatus: true}, {Reason: GapHeadBeforeActivation, FromStatus: true}},
	}
	only, _ := SelectionInput(statusOnly, DispatchChecks{})
	if reason, touched := only.Unread("ci/lint", actions); !touched || !strings.Contains(reason, "a commit status proves no check") || !strings.Contains(reason, `"ci/lint"`) {
		t.Errorf("after its success status ci/lint reads touched %t for %q; want not known because a commit status proves no check", touched, reason)
	}
	if answer := cichecks.Select(only, []string{"ci/lint"})["ci/lint"]; answer.Case != cichecks.CaseReadFailed {
		t.Errorf("the selection reads ci/lint %q (%s) after its success status; want %q", answer.Case, answer.Detail, cichecks.CaseReadFailed)
	}
	if reason, touched := only.Unread("unit-tests", actions); !touched || !strings.Contains(reason, "no check run, check suite or workflow run") {
		t.Errorf("at a status-only head unit-tests reads touched %t for %q; want the head's missing check evidence", touched, reason)
	}

	started := created.Add(-time.Hour)
	shared := Head{Known: true,
		Runs: []cievidence.CheckRun{successRun(51, "review", actions)},
		Suites: []Suite{{ID: 1051, AppID: actions, Status: "completed", Workflow: &Workflow{Path: ".github/workflows/ci.yaml", Event: "pull_request",
			RunID: 61, Attempts: []Attempt{{Number: 1, StartedAt: started, Completed: true}}}}},
		Statuses: []cievidence.Status{status("review", cievidence.StateFailure, created.Add(time.Hour))},
		Missing:  []Gap{{Name: "review", Reason: GapStatusBeforeLaneGap, FromStatus: true}, {Reason: GapHeadBeforeActivation, FromStatus: true}},
	}
	both, _ := SelectionInput(shared, DispatchChecks{})
	if reason, touched := both.Unread("review", actions); touched {
		t.Errorf("review, a passing check run and a later failure status, reads touched for %q; want the check run to decide", reason)
	}
	if answer := cichecks.Select(both, []string{"review"})["review"]; answer.Case != "" || len(answer.Runs) != 1 || answer.Runs[0].ID != 51 {
		t.Errorf("the selection reads review %q (%s) with runs %+v; want run 51 to decide", answer.Case, answer.Detail, answer.Runs)
	}
	byCheck := shared
	byCheck.Missing = []Gap{{Reason: GapHeadBeforeActivation}}
	held, _ := SelectionInput(byCheck, DispatchChecks{})
	if reason, touched := held.Unread("review", actions); !touched || !strings.Contains(reason, "before the CI lane's latest activation") {
		t.Errorf("review beside a head gap a check fact holds reads touched %t for %q; want unread", touched, reason)
	}
}

func successRun(id int64, name string, app int64) cievidence.CheckRun {
	started := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	return cievidence.CheckRun{ID: id, AppID: app, Name: name, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess,
		StartedAt: started, CompletedAt: started.Add(time.Minute), CheckSuiteID: id + 1000}
}

func TestTheApprovalCheckIsKeyedOnItsSettings(t *testing.T) {
	t.Parallel()
	const app = 5341240
	renamed := DispatchChecks{Approval: mergewindow.ApprovalCheck{Name: "Dispatch verification", AppID: app}}
	if !renamed.Written(successRun(1, "Dispatch verification", app)) || renamed.Written(successRun(2, "Legion verification", app)) {
		t.Errorf("the approval check renamed Dispatch verification: want its run of App %d written and Legion verification's not", app)
	}
	if renamed.Written(successRun(3, "Dispatch verification", app+1)) {
		t.Errorf("a Dispatch verification run of another App is written; want it kept")
	}
	for _, unset := range []mergewindow.ApprovalCheck{{AppID: app}, {Name: "Legion verification"}, {}} {
		checks := DispatchChecks{Approval: unset}
		for _, name := range []string{"Legion verification", "Dispatch verification"} {
			if checks.Written(successRun(4, name, app)) {
				t.Errorf("the approval check %+v, with a setting unset, writes a run %q of App %d", unset, name, app)
			}
		}
	}
}

func TestEachGapReasonIsWorded(t *testing.T) {
	t.Parallel()
	for _, gap := range []Gap{
		{SuiteID: 9001, Reason: GapUnresolved}, {SuiteID: 9001, Reason: GapBodyOmitted}, {SuiteID: 9001, Reason: GapGone},
		{SuiteID: 9001, Reason: GapSuiteMissing}, {SuiteID: 9001, Reason: GapSuiteRunning},
		{SuiteID: 9001, Reason: GapNoWorkflowRun}, {SuiteID: 9001, Reason: GapAttemptMissing},
		{SuiteID: 9001, Reason: GapSuiteShort}, {SuiteID: 9001, Reason: GapRepairGaveUp},
		{Name: "ci/lint", Reason: GapStatusBeforeLaneGap}, {Name: "ci/lint", Reason: GapBodyOmitted},
		{Reason: GapLaneNotActive}, {Reason: GapLaneSuspended}, {Reason: GapHeadBeforeActivation},
		{SuiteID: 9001, Reason: GapBeforeActivation}, {SuiteID: 9001, Name: "lint", Reason: GapBeforeActivation},
		{Name: "ci/lint", Reason: GapBeforeActivation},
	} {
		words := gap.words()
		if strings.Contains(words, gap.Reason) || strings.Contains(words, "the record lacks a fact of") {
			t.Errorf("gap %+v reads %q: want words of its own, not the reason %q nor the words of a reason with no case", gap, words, gap.Reason)
		}
		if gap.SuiteID == 0 && gap.Name != "" && (!strings.Contains(words, `"ci/lint"`) || strings.Contains(words, "check suite")) {
			t.Errorf("the status gap %+v reads %q: want it to name the context \"ci/lint\" and no check suite", gap, words)
		}
		if gap.SuiteID == 0 && gap.Name == "" && strings.Contains(words, "check suite") {
			t.Errorf("the gap %+v of the whole lane or head reads %q: want it to name no check suite", gap, words)
		}
	}
	if words := (Gap{Name: "ci/lint", Reason: GapRepairGaveUp}).words(); !strings.Contains(words, `"ci/lint"`) || strings.Contains(words, GapRepairGaveUp) {
		t.Errorf("a repair that gave up on ci/lint reads %q: want it to name \"ci/lint\" in words of its own", words)
	}
}
