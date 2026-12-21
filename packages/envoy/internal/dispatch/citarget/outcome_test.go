package citarget

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

const target = "//example:checks_test"

func passing(commit, execution string) Report {
	return Report{Header: Header{ID: "one", Repository: "example/repository", Commit: commit, Job: "tests", Unit: "checks", Configuration: "", RunAttempt: 1, CheckRunID: 1}, Records: []Record{{ID: ResultID{Label: target, Configuration: ConfigurationID{ID: "cfg"}, Run: 1, Shard: 1, Attempt: 1}, Status: "PASSED", Execution: execution, Cases: []Case{{Name: "TestA/sub", Status: "pass"}}}}, Summaries: []Summary{{Label: target, Configuration: "cfg", Status: "PASSED", Runs: 1, Shards: 1, Total: 1}}}
}

func failing(commit string) Report {
	report := passing(commit, "executed")
	report.ID, report.Job = "failing", "failing job"
	report.Records[0].Status, report.Summaries[0].Status = "FAILED", "FAILED"
	return report
}

func nonselection(commit string) Selection {
	return Selection{Repository: "example/repository", Commit: commit, Targets: []SelectedTarget{{Label: target, Selected: false}}}
}

// evidenceAt is what the store answers for each commit: that commit's own reports and selection
// rows of the target, and nothing of any other commit.
func evidenceAt(reports []Report, selections []Selection) map[string]Evidence {
	evidence := map[string]Evidence{}
	for _, report := range reports {
		held := evidence[report.Commit]
		held.Reports = append(held.Reports, report)
		evidence[report.Commit] = held
	}
	for _, selection := range selections {
		held := evidence[selection.Commit]
		held.Selections = append(held.Selections, selection)
		evidence[selection.Commit] = held
	}
	return evidence
}

func derive(t *testing.T, reports []Report, selections []Selection, commit, test, configuration string) Answer {
	t.Helper()
	return DeriveAt(evidenceAt(reports, selections)[commit], commit, Selector{Target: target, Test: test, Config: configuration})
}

func TestTargetOutcomes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, state, test string
		reasons           []string
		reports           []Report
		selections        []Selection
	}{
		{name: "D1 executed", reports: []Report{passing("head", "executed")}, state: "pass"},
		{name: "D2 local reuse", reports: []Report{passing("head", "reused-local")}, state: "pass"},
		{name: "D3 remote reuse", reports: []Report{passing("head", "reused-remote")}, state: "pass"},
		{name: "D5 no report and no selection", reports: []Report{passing("base", "executed")}, state: "no_result", reasons: []string{"sent no selection report"}},
		{name: "D6 selected without report", reports: []Report{passing("base", "executed")}, selections: []Selection{{Repository: "example/repository", Commit: "head", Targets: []SelectedTarget{{Label: target, Selected: true}}}}, state: "no_result", reasons: []string{"selected target has no report"}},
		{name: "D9 absent exact case", reports: []Report{passing("head", "executed")}, test: "TestAbsent", state: "no_result", reasons: []string{"TestAbsent"}},
		{name: "D12 nested case", reports: []Report{passing("head", "executed")}, test: "TestA/sub", state: "pass"},
		{name: "not selected", selections: []Selection{nonselection("head")}, state: "not_selected", reasons: []string{"did not select", "merge group"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := derive(t, row.reports, row.selections, "head", row.test, "")
			if answer.State != row.state {
				t.Fatalf("answer=%+v, want %s", answer, row.state)
			}
			for _, reason := range row.reasons {
				if !strings.Contains(answer.Detail, reason) {
					t.Fatalf("answer=%+v, want a detail containing %q", answer, reason)
				}
			}
			// The reads write the check's own words after the detail, so it ends its sentence.
			if !strings.HasSuffix(answer.Detail, ".") {
				t.Fatalf("answer=%+v, want a detail that ends with a full stop", answer)
			}
		})
	}
	t.Run("a base commit's pass is never borrowed", func(t *testing.T) {
		reports, selections := []Report{passing("base", "executed")}, []Selection{nonselection("head")}
		if answer := derive(t, reports, selections, "head", "", ""); answer.State != "not_selected" {
			t.Fatalf("at the head: %+v, want not_selected", answer)
		}
		if answer := derive(t, reports, selections, "base", "", ""); answer.State != "pass" {
			t.Fatalf("at the base: %+v, want pass", answer)
		}
	})
}

// TestAnEmptyReachedIsACompleteSelection: a run whose selection step ran and selected no test
// sends one snapshot whose reached is empty and whose not_selected is the whole universe. That is
// a complete selection, so each of its targets reads not_selected at that commit (not due on the
// pull request), unlike a commit with no snapshot at all, whose target gives no result. A snapshot
// whose reached and not_selected leave a target of its universe out is no selection, and is
// refused. The rows are the snapshot's targets, each selected only where reached names it, as the
// report writer stores them.
func TestAnEmptyReachedIsACompleteSelection(t *testing.T) {
	t.Parallel()
	const other = "//example:other_test"
	universe := []SelectionTargetInput{{Label: target, Tags: []string{}}, {Label: other, Tags: []string{}}}
	reached, notSelected := []string{}, []string{target, other}
	if err := ValidateSelection(universe, reached, notSelected); err != nil {
		t.Fatalf("a snapshot with an empty reached and the whole universe not selected was refused: %v", err)
	}
	var rows []SelectedTarget
	for _, member := range universe {
		rows = append(rows, SelectedTarget{Label: member.Label, Selected: slices.Contains(reached, member.Label), Tags: member.Tags})
	}
	snapshot := []Selection{{Repository: "example/repository", Commit: "head", Targets: rows}}
	if answer := derive(t, nil, snapshot, "head", "", ""); answer.State != StateNotSelected || !strings.Contains(answer.Detail, "did not select") {
		t.Fatalf("with a snapshot that reached nothing: %+v, want not_selected: the run did not select the target", answer)
	}
	if answer := derive(t, nil, nil, "head", "", ""); answer.State != StateNoResult || !strings.Contains(answer.Detail, "sent no selection report") {
		t.Fatalf("with no snapshot: %+v, want no_result: the run sent no selection report", answer)
	}
	if err := ValidateSelection(universe, []string{}, []string{}); err == nil {
		t.Fatal("a snapshot whose reached and not_selected are both empty, over a universe of two targets, was accepted as a selection")
	}
}

func TestFailuresAttemptsExternalAndFinalShards(t *testing.T) {
	t.Parallel()
	t.Run("D7 cross job failure dominates", func(t *testing.T) {
		pass, fail := passing("head", "executed"), passing("head", "executed")
		fail.Job, fail.ID, fail.JobName = "other", "failed", "Actual failing job"
		fail.Records[0].Status, fail.Summaries[0].Status = "FAILED", "FAILED"
		answer := derive(t, []Report{pass, fail}, nil, "head", "TestA/sub", "")
		if answer.State != "fail" || answer.ReportID != "failed" || answer.JobName != "Actual failing job" {
			t.Fatalf("failure and its explanation: %+v", answer)
		}
	})
	type observation struct {
		status                   string
		runID, attempt, checkRun int64
	}
	for _, row := range []struct {
		name, want   string
		observations []observation
		deciding     int
	}{
		{"newer run's first attempt fails after an older run's second attempt passed", "fail", []observation{{"PASSED", 100, 2, 302}, {"FAILED", 200, 1, 399}}, 1},
		{"newer run's first attempt passes after an older run's second attempt failed", "pass", []observation{{"FAILED", 100, 2, 302}, {"PASSED", 200, 1, 399}}, 1},
		{"rerun of one run passes after its first attempt failed", "pass", []observation{{"FAILED", 100, 1, 301}, {"PASSED", 100, 2, 302}}, 1},
		{"rerun of one run fails after its first attempt passed", "fail", []observation{{"PASSED", 100, 1, 301}, {"FAILED", 100, 2, 302}}, 1},
	} {
		for _, reversed := range []bool{false, true} {
			name := "D13 " + row.name
			if reversed {
				name += " in reversed arrival order"
			}
			t.Run(name, func(t *testing.T) {
				reports := make([]Report, len(row.observations))
				for index, observation := range row.observations {
					report := passing("head", "executed")
					report.ID = fmt.Sprintf("report-%d", index)
					report.RunID, report.RunAttempt, report.CheckRunID = observation.runID, observation.attempt, observation.checkRun
					report.Records[0].Status, report.Summaries[0].Status = observation.status, observation.status
					reports[index] = report
				}
				if reversed {
					slices.Reverse(reports)
				}
				answer := derive(t, reports, nil, "head", "", "")
				want := row.observations[row.deciding]
				if answer.State != row.want || answer.CheckRunID != want.checkRun || answer.RunID != want.runID ||
					answer.RunAttempt != want.attempt || answer.ReportID != fmt.Sprintf("report-%d", row.deciding) {
					t.Fatalf("answer=%+v, want %s decided by %+v", answer, row.want, want)
				}
			})
		}
	}
	t.Run("D13 the greatest failing check run explains a failure across jobs", func(t *testing.T) {
		first, second, pass := failing("head"), failing("head"), passing("head", "executed")
		first.ID, first.Job, first.JobName, first.CheckRunID, first.RunAttempt = "first", "first", "first failed job", 399, 1
		second.ID, second.Job, second.JobName, second.CheckRunID, second.RunAttempt = "second", "second", "second failed job", 302, 2
		pass.ID, pass.CheckRunID, pass.RunAttempt = "pass", 400, 4
		for _, reports := range [][]Report{{first, second, pass}, {pass, second, first}} {
			answer := derive(t, reports, nil, "head", "", "")
			if answer.State != "fail" || answer.ReportID != "first" || answer.JobName != "first failed job" ||
				!slices.Contains(answer.Evidence, "first") || !slices.Contains(answer.Evidence, "second") {
				t.Fatalf("failure explanation: %+v", answer)
			}
		}
	})
	for _, execution := range []string{"reused-local", "reused-remote"} {
		t.Run("D10 external "+execution, func(t *testing.T) {
			report := passing("head", execution)
			report.Records[0].Tags = []string{"external"}
			if answer := derive(t, []Report{report}, nil, "head", "", ""); answer.State != "no_result" || !strings.Contains(answer.Detail, "external") {
				t.Fatalf("external reuse: %+v", answer)
			}
		})
	}
	t.Run("D15 final Bazel attempt", func(t *testing.T) {
		report := passing("head", "executed")
		failed := report.Records[0]
		failed.Status = "FAILED"
		report.Records[0].ID.Attempt = 2
		report.Records = append(report.Records, failed)
		report.Summaries[0].Status, report.Summaries[0].Total = "FLAKY", 2
		if answer := derive(t, []Report{report}, nil, "head", "", ""); answer.State != "pass" {
			t.Fatalf("completed flaky pass: %+v", answer)
		}
		report.Records = report.Records[:1]
		if answer := derive(t, []Report{report}, nil, "head", "", ""); answer.State != "no_result" {
			t.Fatalf("partial flaky records: %+v", answer)
		}
	})
	for _, status := range []string{"FAILED", "TIMEOUT", "REMOTE_FAILURE", "INCOMPLETE", "FAILED_TO_BUILD", "TOOL_HALTED_BEFORE_TESTING", "NO_STATUS", "SKIPPED", "UNKNOWN"} {
		t.Run("D15 "+status, func(t *testing.T) {
			report := passing("head", "executed")
			report.Records[0].Status, report.Summaries[0].Status = status, status
			want := "fail"
			if status == "NO_STATUS" || status == "SKIPPED" || status == "UNKNOWN" {
				want = "no_result"
			}
			if answer := derive(t, []Report{report}, nil, "head", "", ""); answer.State != want {
				t.Fatalf("%s: %+v", status, answer)
			}
		})
	}
}

func TestNewestSelectionDecidesAtAHead(t *testing.T) {
	t.Parallel()
	link := func(checkRun int64, selected bool, configuration string, tags ...string) Selection {
		selection := nonselection("head")
		selection.CheckRunID, selection.Configuration = checkRun, configuration
		selection.Targets[0].Selected, selection.Targets[0].Tags = selected, tags
		return selection
	}
	for _, row := range []struct {
		name, want, reason, selector string
		reports                      []Report
		selections                   []Selection
	}{
		{name: "a newer non-selection decides over an older selection", want: "not_selected", reason: "did not select", selections: []Selection{link(1, true, ""), link(2, false, "")}},
		{name: "a newer selection decides over an older non-selection", want: "no_result", reason: "selected target has no report", selections: []Selection{link(1, false, ""), link(2, true, "")}},
		{name: "equally new selections that disagree count as selected", want: "no_result", reason: "selected target has no report", selections: []Selection{link(2, false, ""), link(2, true, "")}},
		{name: "a head pass decides whatever the newest selection says", want: "pass", reports: []Report{passing("head", "executed")}, selections: []Selection{link(2, true, "")}},
		{name: "a head failure decides whatever the newest selection says", want: "fail", reports: []Report{failing("head")}, selections: []Selection{link(2, false, "")}},
		{name: "a selector reads only its configuration's newest selection", want: "not_selected", reason: "did not select", selector: "race", selections: []Selection{link(1, false, "race"), link(2, true, "")}},
		{name: "a selector's configuration that selected the target needs a report", want: "no_result", reason: "selected target has no report", selector: "race", selections: []Selection{link(1, true, "race"), link(2, false, "")}},
		{name: "a selector reads no other configuration's non-selection", want: "no_result", reason: "no report and no selection of " + target + " in configuration race at head", selector: "race", selections: []Selection{link(2, false, "")}},
		{name: "a selector names its configuration where only another configuration reported", want: "no_result", reason: "no report and no selection of " + target + " in configuration race at head", selector: "race", reports: []Report{passing("head", "executed")}, selections: []Selection{link(2, true, "")}},
		{name: "without a selector a selection in any configuration needs a report", want: "no_result", reason: "selected target has no report", selections: []Selection{link(1, false, "race"), link(2, true, "")}},
		{name: "the newest selection's external tag refuses a reused head pass", want: "no_result", reason: "external", reports: []Report{passing("head", "reused-remote")}, selections: []Selection{link(1, false, ""), link(2, false, "", "external")}},
		{name: "an older selection's external tag decides nothing", want: "pass", reports: []Report{passing("head", "reused-remote")}, selections: []Selection{link(1, false, "", "external"), link(2, false, "")}},
	} {
		for _, reversed := range []bool{false, true} {
			name := row.name
			if reversed {
				name += " in reversed arrival order"
			}
			t.Run(name, func(t *testing.T) {
				selections := slices.Clone(row.selections)
				if reversed {
					slices.Reverse(selections)
				}
				answer := derive(t, row.reports, selections, "head", "", row.selector)
				if answer.State != row.want || !strings.Contains(answer.Detail, row.reason) {
					t.Fatalf("answer=%+v, want %s containing %q", answer, row.want, row.reason)
				}
			})
		}
	}
}

func TestOverflowMarksGiveNoPassButKeepFailures(t *testing.T) {
	t.Parallel()
	superseded := failing("head")
	superseded.Job, superseded.CheckRunID = "tests", 1
	newer := passing("head", "executed")
	newer.ID, newer.CheckRunID = "newer", 2
	targetBound, selectionBound := fmt.Sprint(MaxTargetRows), fmt.Sprint(MaxSelectionReports)
	for _, row := range []struct {
		name, want, bound         string
		reports                   []Report
		selections                []Selection
		targetMark, selectionMark bool
	}{
		{name: "a marked head's stored pass gives no pass", want: "no_result", bound: targetBound, reports: []Report{passing("head", "executed")}, targetMark: true},
		{name: "a marked head's stored newest failure still fails", want: "fail", reports: []Report{failing("head"), passing("head", "executed")}, targetMark: true},
		{name: "a marked head's superseded failure decides nothing", want: "no_result", bound: targetBound, reports: []Report{superseded, newer}, targetMark: true},
		{name: "a marked head with nothing stored gives no pass", want: "no_result", bound: targetBound, targetMark: true},
		{name: "a selection mark with no report", want: "no_result", bound: selectionBound, selections: []Selection{nonselection("head")}, selectionMark: true},
		{name: "a selection mark keeps a head pass", want: "pass", reports: []Report{passing("head", "executed")}, selections: []Selection{nonselection("head")}, selectionMark: true},
		{name: "a selection mark keeps a head failure", want: "fail", reports: []Report{failing("head")}, selections: []Selection{nonselection("head")}, selectionMark: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			evidence := evidenceAt(row.reports, row.selections)["head"]
			evidence.TargetOverflow, evidence.SelectionOverflow = row.targetMark, row.selectionMark
			answer := DeriveAt(evidence, "head", Selector{Target: target})
			if answer.State != row.want {
				t.Fatalf("answer=%+v, want %s", answer, row.want)
			}
			if row.bound != "" && (!strings.Contains(answer.Detail, row.bound) || !strings.Contains(answer.Detail, "head")) {
				t.Fatalf("answer=%+v, want a detail naming bound %s and the commit", answer, row.bound)
			}
		})
	}
}

func TestIdenticalRetriesKeepTheDecidingCheckRun(t *testing.T) {
	t.Parallel()
	first := passing("head", "executed")
	first.ID = "b-first"
	// Each retry's new append-only id sorts on either side of the first report's.
	early, late := first, first
	early.ID, late.ID = "a-retry", "z-retry"
	alone := derive(t, []Report{first}, nil, "head", "", "")
	for _, reports := range [][]Report{{first, early, late}, {late, early, first}} {
		answer := derive(t, reports, nil, "head", "", "")
		if answer.State != "pass" || answer.CheckRunID != alone.CheckRunID || answer.RunID != alone.RunID || answer.JobName != alone.JobName {
			t.Fatalf("an identical retry moved the deciding check run: %+v, want %+v", answer, alone)
		}
		for _, id := range []string{first.ID, early.ID, late.ID} {
			if !slices.Contains(answer.Evidence, id) {
				t.Fatalf("retried report %s left the evidence: %+v", id, answer)
			}
		}
	}
	newer := first
	newer.ID, newer.CheckRunID = "a-newer", 2
	answer := derive(t, []Report{first, late, newer}, nil, "head", "", "")
	if answer.State != "pass" || answer.CheckRunID != 2 || answer.ReportID != newer.ID {
		t.Fatalf("a newer check run did not decide: %+v", answer)
	}
}

func TestCheckStateMapsEachAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ answer, state, reason, ciCase string }{
		{"pass", "yes", "", "target_pass"},
		{"fail", "no", "fail", "target_fail"},
		{"no_result", "no", "no_result", "target_no_result"},
		{"not_selected", "yes", "", "target_not_selected"},
	} {
		state, reason, ciCase := Answer{State: row.answer}.CheckState()
		if state != row.state || reason != row.reason || ciCase != row.ciCase {
			t.Errorf("%s maps to (%q, %q, %q), want (%q, %q, %q)", row.answer, state, reason, ciCase, row.state, row.reason, row.ciCase)
		}
	}
}

func TestTheWritersReportShapeDecodes(t *testing.T) {
	t.Parallel()
	decode := func(name string, into any) {
		t.Helper()
		file, err := os.Open("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		decoder := json.NewDecoder(file)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(into); err != nil {
			t.Fatalf("decode %s: %v", name, err)
		}
	}
	var report TargetReportInput
	decode("target-report.json", &report)
	var selections []SelectionReportInput
	decode("selection-report.json", &selections)
	var configurations []string
	for _, selection := range selections {
		if selection.Producer == nil || selection.Producer.CheckRunID != 146500009991 {
			t.Fatalf("selection %q names producer %+v, want check run 146500009991", selection.Configuration, selection.Producer)
		}
		configurations = append(configurations, selection.Configuration)
	}
	if want := []string{"", "race", "natslive race"}; !slices.Equal(configurations, want) {
		t.Fatalf("selection configurations %q, want %q", configurations, want)
	}
}
