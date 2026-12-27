package cievents

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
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
	if reason, _, touched := input.Unread("unit-tests", 15368); !touched || !strings.Contains(reason, "9001") {
		t.Errorf("unit-tests, which an unresolved run touches, reads touched %t for %q; want touched, naming suite 9001", touched, reason)
	}
	if reason, _, touched := input.Unread("CodeQL", 57789); touched {
		t.Errorf("CodeQL, which no gap touches, reads touched for %q", reason)
	}
	empty, _ := SelectionInput(Head{}, DispatchChecks{})
	if empty.Unread == nil {
		t.Fatal("SelectionInput of a head with no row gives no gap")
	}
	if reason, _, touched := empty.Unread("unit-tests", 15368); !touched || reason == "" {
		t.Errorf("a head the record holds no row of reads touched %t for %q; want every name touched, with a reason", touched, reason)
	}
}

// A run Dispatch writes itself is no CI evidence: a `Legion verification` success of App 5341240,
// the approval App, at a head does not make that name pass, though the CI checks map gives the name
// that App: it reads absent, and SelectionInput names it written only. legion-verdict by the
// verdict App, and the merge window's own runs by name (merge-window, Legion merge order,
// merge-bot) by any App, are left out the same way; a run of legion-verdict by another App, and
// every other run, stay. Mutant: the list not applied (SelectionInput keeps every run; the name
// passes).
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

// A name whose only runs at a head are ones Dispatch writes reads as a name with no run: so a gap
// of a suite that names no check run, which touches every name with no run of its own, touches it
// too, and it reads unread, never absent. Mutant: the gap check built from every run of the head,
// Dispatch's own included (merge-window reads absent beside the running suite; fails).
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
	if reason, _, touched := input.Unread("merge-window", 0); !touched || !strings.Contains(reason, "9009") {
		t.Errorf("merge-window, whose only run is Dispatch's, reads touched %t for %q; want the running suite 9009's gap", touched, reason)
	}
	if reason, _, touched := input.Unread("unit-tests", 0); touched {
		t.Errorf("unit-tests, whose run is in a suite of its own, reads touched for %q; want no gap", reason)
	}
	input.Repo, input.Place = "acme/widgets", "acme/widgets at the head"
	if got := cichecks.Select(input, []string{"merge-window"})["merge-window"]; got.Case != cichecks.CaseReadFailed {
		t.Errorf("merge-window beside the running suite reads %+v; want read_failed, never absent", got)
	}
}

// A gap of a suite the record knows touches only a name whose CI App is that suite's App: a queued
// suite of another App, which GitHub opens on every head and never completes (legion-reviewer's,
// say), leaves every name of GitHub Actions decided, while a gap of the name's own App's suite
// still touches it, and a gap of a suite the record holds no facts of touches every name, since
// nothing says whose it is. The selection reads the name's App of its own map, so lint, which no
// run of the head holds, reads absent beside the queued suite of another App and unread beside its
// own App's. Mutants: the App not read (the GitHub Actions name reads unread beside the queued
// suite; fails); the selection asking with no App (fails).
func TestASuiteOfAnotherAppDoesNotTouchANamesRuns(t *testing.T) {
	t.Parallel()
	const actions, reviewer = 15368, 57790
	head := Head{Known: true,
		Runs:    []cievidence.CheckRun{successRun(31, "unit-tests", actions)},
		Suites:  []Suite{{ID: 7001, AppID: reviewer, Status: "queued"}, {ID: 7002, AppID: actions, Status: "in_progress"}},
		Missing: []Gap{{SuiteID: 7001, Reason: GapSuiteRunning}},
	}
	input, _ := SelectionInput(head, DispatchChecks{})
	if reason, _, touched := input.Unread("lint", actions); touched {
		t.Errorf("lint, a GitHub Actions name, reads touched by the queued suite of App %d, for %q; want it decided", reviewer, reason)
	}
	if reason, _, touched := input.Unread("lint", reviewer); !touched || !strings.Contains(reason, "7001") {
		t.Errorf("a name of App %d reads touched %t for %q; want its own App's queued suite 7001", reviewer, touched, reason)
	}
	ownSuite := head
	ownSuite.Missing = []Gap{{SuiteID: 7002, Reason: GapSuiteRunning}}
	own, _ := SelectionInput(ownSuite, DispatchChecks{})
	if reason, _, touched := own.Unread("lint", actions); !touched || !strings.Contains(reason, "7002") {
		t.Errorf("lint reads touched %t for %q beside its own App's running suite 7002; want it unread", touched, reason)
	}
	unknown := head
	unknown.Missing = []Gap{{SuiteID: 7009, Reason: GapSuiteRunning}}
	none, _ := SelectionInput(unknown, DispatchChecks{})
	if reason, _, touched := none.Unread("lint", actions); !touched || !strings.Contains(reason, "7009") {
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
	if reason, _, touched := byRuns.Unread("deploy", reviewer); touched {
		t.Errorf("a name of App %d reads touched by suite 7005, whose runs are App %d's, for %q; want it decided", reviewer, actions, reason)
	}
	if reason, _, touched := byRuns.Unread("deploy", actions); !touched || !strings.Contains(reason, "7005") {
		t.Errorf("a GitHub Actions name reads touched %t for %q beside suite 7005, whose runs are its App's; want it unread", touched, reason)
	}
	if answer := cichecks.Select(input, []string{"lint"})["lint"]; answer.Case != cichecks.CaseAbsent {
		t.Errorf("the selection reads lint %q (%s) beside the queued suite of App %d; want %q", answer.Case, answer.Detail, reviewer, cichecks.CaseAbsent)
	}
	if answer := cichecks.Select(own, []string{"lint"})["lint"]; answer.Case != cichecks.CaseReadFailed {
		t.Errorf("the selection reads lint %q (%s) beside its own App's running suite; want %q", answer.Case, answer.Detail, cichecks.CaseReadFailed)
	}
}

// The selection reads the record's check-only view (Head.Checks), which the results routes, the
// merge gate's choice of a check's CI and the check states settler share: a commit status proves no
// check (INFRA-7179 spec v28). Before any evidence of the head a name reads the head's missing
// evidence; once a commit status of the name arrives and no check run of it, the name reads not
// known because a commit status proves no check. A name a check run and a later commit status share
// is decided by the check run alone, whatever the status says and whatever gap the status alone
// holds (Gap.FromStatus); a head whose only facts are statuses (Head.StatusOnly) reads as one whose
// checks the record holds nothing of. A gap of the head a check fact holds still touches every name.
//
// Mutants: the status rule removed (ci/lint reads absent after its status; fails); the view keeping
// the gaps a status alone holds (review reads unread beside the later status; fails); StatusOnly
// ignored (unit-tests reads absent at a status-only head; fails).
func TestTheSelectionReadsTheRecordWithoutWhatACommitStatusAloneHolds(t *testing.T) {
	t.Parallel()
	const actions = 15368
	created := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	status := func(context string, state cievidence.StatusState, at time.Time) cievidence.Status {
		return cievidence.Status{ID: at.Unix(), Context: context, State: state, CreatedAt: at}
	}
	empty, _ := SelectionInput(Head{}, DispatchChecks{})
	if reason, _, touched := empty.Unread("ci/lint", actions); !touched || !strings.Contains(reason, "no row of the head") {
		t.Errorf("before any evidence ci/lint reads touched %t for %q; want the head's missing evidence", touched, reason)
	}

	statusOnly := Head{Known: true, StatusOnly: true,
		Statuses: []cievidence.Status{status("ci/lint", cievidence.StateSuccess, created)},
		Missing:  []Gap{{Name: "ci/lint", Reason: GapBeforeActivation, FromStatus: true}, {Reason: GapHeadBeforeActivation, FromStatus: true}},
	}
	only, _ := SelectionInput(statusOnly, DispatchChecks{})
	if reason, _, touched := only.Unread("ci/lint", actions); !touched || !strings.Contains(reason, "a commit status proves no check") || !strings.Contains(reason, `"ci/lint"`) {
		t.Errorf("after its success status ci/lint reads touched %t for %q; want not known because a commit status proves no check", touched, reason)
	}
	if answer := cichecks.Select(only, []string{"ci/lint"})["ci/lint"]; answer.Case != cichecks.CaseReadFailed {
		t.Errorf("the selection reads ci/lint %q (%s) after its success status; want %q", answer.Case, answer.Detail, cichecks.CaseReadFailed)
	}
	if reason, _, touched := only.Unread("unit-tests", actions); !touched || !strings.Contains(reason, "no check run, check suite or workflow run") {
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
	if reason, _, touched := both.Unread("review", actions); touched {
		t.Errorf("review, a passing check run and a later failure status, reads touched for %q; want the check run to decide", reason)
	}
	if answer := cichecks.Select(both, []string{"review"})["review"]; answer.Case != "" || len(answer.Runs) != 1 || answer.Runs[0].ID != 51 {
		t.Errorf("the selection reads review %q (%s) with runs %+v; want run 51 to decide", answer.Case, answer.Detail, answer.Runs)
	}
	byCheck := shared
	byCheck.Missing = []Gap{{Reason: GapHeadBeforeActivation}}
	held, _ := SelectionInput(byCheck, DispatchChecks{})
	if reason, _, touched := held.Unread("review", actions); !touched || !strings.Contains(reason, "before the CI lane's latest activation") {
		t.Errorf("review beside a head gap a check fact holds reads touched %t for %q; want unread", touched, reason)
	}
}

func successRun(id int64, name string, app int64) cievidence.CheckRun {
	started := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	return cievidence.CheckRun{ID: id, AppID: app, Name: name, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess,
		StartedAt: started, CompletedAt: started.Add(time.Minute), CheckSuiteID: id + 1000}
}

func TestUnreadNamesAReadOfGitHubTheRecordHoldsAsFailed(t *testing.T) {
	t.Parallel()
	const actions = 15368
	for _, row := range []struct {
		reason string
		failed bool
	}{
		{GapGone, true}, {GapRepairGaveUp, true},
		{GapSuiteRunning, false}, {GapUnresolved, false}, {GapSuiteShort, false}, {GapBeforeActivation, false},
	} {
		head := Head{Known: true, Runs: []cievidence.CheckRun{successRun(61, "unit-tests", actions)},
			Missing: []Gap{{SuiteID: 1061, Reason: row.reason, ObjectKind: "check_suite", ObjectID: 1061}}}
		input, _ := SelectionInput(head, DispatchChecks{})
		reason, reads, touched := input.Unread("unit-tests", actions)
		if !touched || (len(reads) > 0) != row.failed {
			t.Errorf("a gap %s of unit-tests' suite reads touched %t, failed reads %+v, for %q; want touched, failed %t",
				row.reason, touched, reads, reason, row.failed)
		}
		var want []cichecks.FailedRead
		if row.failed {
			want = []cichecks.FailedRead{{Kind: "check_suite", ObjectID: 1061, Reason: reason}}
		}
		input.Repo, input.Place = "acme/widgets", "acme/widgets at the head"
		if answer := cichecks.Select(input, []string{"unit-tests"})["unit-tests"]; answer.Case != cichecks.CaseReadFailed || !reflect.DeepEqual(answer.FailedReads, want) {
			t.Errorf("beside a gap %s the selection reads unit-tests %q with the failed reads %+v; want %q with %+v",
				row.reason, answer.Case, answer.FailedReads, cichecks.CaseReadFailed, want)
		}
	}
	empty, _ := SelectionInput(Head{}, DispatchChecks{})
	if _, reads, _ := empty.Unread("unit-tests", actions); len(reads) != 0 {
		t.Error("a head the record holds no row of reads as a failed read of GitHub")
	}
}

// The approval check is keyed on its settings' name and App, never on a fixed name: renamed
// `Dispatch verification`, a run of that name by the approval App is written, and a `Legion
// verification` run of the same App then is not; with either setting unset, as production has both
// today, no approval run is written. Mutant: the fixed name `Legion verification` (the renamed run
// counts; fails).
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

// Each gap reason the record gives reads as words of its own in a name's detail, never as the bare
// reason nor as the words of a reason with no case; a gap of a status context names the context
// rather than a check suite, and a gap of the whole lane or head names no check suite. Mutant: a
// reason with no case (repair_gave_up, status_before_lane_gap or lane_not_active read as "the
// record lacks a fact of ...").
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

func TestSelectionRetainsFailedGapIdentitiesBeyondTheDisplayGap(t *testing.T) {
	t.Parallel()
	const actions = 15368
	for _, row := range []struct {
		name string
		head Head
		ask  string
		ids  []int64
	}{
		{
			name: "two runs with identical suite wording",
			head: Head{Known: true, Missing: []Gap{
				{SuiteID: 100, Name: "unit", Reason: GapRepairGaveUp, ObjectKind: "check_run", ObjectID: 11},
				{SuiteID: 100, Name: "unit", Reason: GapRepairGaveUp, ObjectKind: "check_run", ObjectID: 12},
			}},
			ask: "unit", ids: []int64{11, 12},
		},
		{
			name: "later failures behind an unresolved display reason",
			head: Head{Known: true, Missing: []Gap{
				{SuiteID: 100, Name: "unit", Reason: GapUnresolved},
				{SuiteID: 100, Name: "unit", Reason: GapRepairGaveUp, ObjectKind: "check_run", ObjectID: 11},
				{SuiteID: 100, Name: "unit", Reason: GapGone, ObjectKind: "check_run", ObjectID: 12},
			}},
			ask: "unit", ids: []int64{11, 12},
		},
		{
			name: "a gone stub beside no known head",
			head: Head{Missing: []Gap{{Reason: GapGone, ObjectKind: "check_run", ObjectID: 11}}},
			ask:  "unit", ids: []int64{11},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			input, _ := SelectionInput(row.head, DispatchChecks{})
			display, failed, touched := input.Unread(row.ask, actions)
			if !touched || display == "" {
				t.Fatalf("Unread answers %q, %+v, %t; want a display reason", display, failed, touched)
			}
			var ids []int64
			for _, read := range failed {
				if read.Kind != "check_run" || read.Reason == "" {
					t.Errorf("failed read %+v lost its object kind or explanation", read)
				}
				ids = append(ids, read.ObjectID)
			}
			if !slices.Equal(ids, row.ids) {
				t.Errorf("Unread retained failed objects %v, want %v", ids, row.ids)
			}
			input.Repo, input.Place = "acme/widgets", "the named head"
			answer := cichecks.Select(input, []string{row.ask})[row.ask]
			if answer.Case != cichecks.CaseReadFailed || !slices.Equal(answer.FailedReads, failed) {
				t.Errorf("selected answer %+v lost actual reads %+v", answer, failed)
			}
		})
	}
}

func TestARepeatedSharedSuiteGapNamesOneActualReadAcrossMappedNames(t *testing.T) {
	t.Parallel()
	head := Head{Known: true, Missing: []Gap{
		{SuiteID: 100, Name: "unit", Reason: GapRepairGaveUp, ObjectKind: "check_suite", ObjectID: 100},
		{SuiteID: 100, Name: "lint", Reason: GapGone, ObjectKind: "check_suite", ObjectID: 100},
	}}
	input, _ := SelectionInput(head, DispatchChecks{})
	mapped, err := cichecks.Parse([]byte("checks:\n  build:\n    - unit\n    - lint\n"))
	if err != nil {
		t.Fatal(err)
	}
	input.Map, input.Repo, input.Place = mapped, "acme/widgets", "the named head"
	answer := cichecks.Select(input, []string{"build"})["build"]
	if answer.Case != cichecks.CaseReadFailed || !answer.Mapped || len(answer.FailedReads) != 1 ||
		answer.FailedReads[0].Kind != "check_suite" || answer.FailedReads[0].ObjectID != 100 {
		t.Errorf("mapped answer is %+v, want one actual suite read despite two names and explanations", answer)
	}
}

func TestARecordedUnnamedSuiteFailureTouchesItsDirectAndMappedChecksOnly(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	const reviewer = 57790
	sha := strings.Repeat("d", 40)
	suite := newTestSuite(8001, sha, 2, stamp(40))
	other := newTestSuite(8002, sha, 2, stamp(40))
	other.app = reviewer
	wrongApp := testRun{id: 80021, suite: 8002, sha: sha, repo: testRepo}
	wrongAppBuild := testRun{id: 80022, suite: 8002, sha: sha, repo: testRepo}
	applyEach(t, pool,
		newTestAttempt(9011, 1, 8001, sha, stamp(10)).delivery(t, seq.take()),
		runDelivery(t, 80011, 8001, sha, "unit", stamp(20), stamp(30), seq.take()),
		runDelivery(t, 80012, 8001, sha, "lint", stamp(20), stamp(30), seq.take()),
		suite.delivery(t, seq.take()),
		delivery(t, recorded(t, "completed", wrongApp, func(_, run map[string]any) {
			run["name"], run["conclusion"] = "review", "success"
			run["app"] = map[string]any{"id": reviewer, "slug": "reviewer"}
			run["check_suite"].(map[string]any)["app"] = run["app"]
		}), seq.take()),
		delivery(t, recorded(t, "completed", wrongAppBuild, func(_, run map[string]any) {
			run["name"], run["conclusion"] = "build", "success"
			run["app"] = map[string]any{"id": reviewer, "slug": "reviewer"}
			run["check_suite"].(map[string]any)["app"] = run["app"]
		}), seq.take()),
		other.delivery(t, seq.take()),
		failedRead(t, contracts.GithubCheckSuite, 8001, 0, sha, 404, stamp(50), seq.take()))
	head := readHead(t, pool, testRepo, sha)
	gaps := gapsOf(head, GapGone)
	if len(gaps) != 1 || gaps[0].Name != "" || gaps[0].ObjectKind != contracts.GithubCheckSuite || gaps[0].ObjectID != 8001 {
		t.Fatalf("the record's failed suite gaps are %+v, want one unnamed check_suite 8001", gaps)
	}
	input, _ := SelectionInput(head, DispatchChecks{})
	mapped, err := cichecks.Parse([]byte("apps:\n  review: 57790\n  review-build: 57790\nchecks:\n  build:\n    - unit\n    - lint\n  review-build:\n    - review\n"))
	if err != nil {
		t.Fatal(err)
	}
	input.Map, input.Repo, input.Place = mapped, testRepo, "the recorded head"
	answers := cichecks.Select(input, []string{"unit", "lint", "build", "review", "review-build"})
	for _, name := range []string{"unit", "lint", "build"} {
		answer := answers[name]
		if answer.Case != cichecks.CaseReadFailed || len(answer.FailedReads) != 1 ||
			answer.FailedReads[0].Kind != contracts.GithubCheckSuite || answer.FailedReads[0].ObjectID != 8001 {
			t.Errorf("%s reads %+v, want the one failed read of its shared suite 8001", name, answer)
		}
	}
	if !answers["build"].Mapped || !answers["review-build"].Mapped {
		t.Errorf("the mapped selections are build=%+v and review-build=%+v, want both to read through their mappings", answers["build"], answers["review-build"])
	}
	for _, name := range []string{"review", "review-build"} {
		if answer := answers[name]; answer.Conclusion != "success" || len(answer.FailedReads) != 0 {
			t.Errorf("%s reads %+v, want its wrong-App sibling's pass without suite 8001's failure", name, answer)
		}
	}
}
