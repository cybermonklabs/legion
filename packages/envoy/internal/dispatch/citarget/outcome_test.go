package citarget

import (
	"fmt"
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

func nonselection(head, base string) Selection {
	return Selection{Repository: "example/repository", Commit: head, Base: base, Targets: []SelectedTarget{{Label: target, Selected: false}}}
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

// from is the Source over evidence; reads, where given, collects each commit asked for.
func from(evidence map[string]Evidence, reads *[]string) Source {
	return func(commit string) (Evidence, error) {
		if reads != nil {
			*reads = append(*reads, commit)
		}
		return evidence[commit], nil
	}
}

func deriveFrom(t *testing.T, evidence map[string]Evidence, commit, test, configuration string) Answer {
	t.Helper()
	answer, err := Derive(from(evidence, nil), commit, target, test, configuration)
	if err != nil {
		t.Fatalf("derive: %v", err)
	}
	return answer
}

func derive(t *testing.T, reports []Report, selections []Selection, commit, test, configuration string) Answer {
	t.Helper()
	return deriveFrom(t, evidenceAt(reports, selections), commit, test, configuration)
}

func TestTargetOutcomes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, state, reason, test string
		reports                   []Report
		selections                []Selection
	}{
		{name: "D1 executed", reports: []Report{passing("head", "executed")}, state: "pass"},
		{name: "D2 local reuse", reports: []Report{passing("head", "reused-local")}, state: "pass"},
		{name: "D3 remote reuse", reports: []Report{passing("head", "reused-remote")}, state: "pass"},
		{name: "D4 explicit base", reports: []Report{passing("base", "executed")}, selections: []Selection{nonselection("head", "base")}, state: "pass"},
		{name: "D5 absent base", selections: []Selection{nonselection("head", "base")}, state: "no_result", reason: "no report"},
		{name: "D6 selected without report", reports: []Report{passing("base", "executed")}, selections: []Selection{{Repository: "example/repository", Commit: "head", Base: "base", Targets: []SelectedTarget{{Label: target, Selected: true}}}}, state: "no_result", reason: "selected target has no report"},
		{name: "D9 absent exact case", reports: []Report{passing("head", "executed")}, test: "TestAbsent", state: "no_result", reason: "TestAbsent"},
		{name: "D12 nested case", reports: []Report{passing("head", "executed")}, test: "TestA/sub", state: "pass"},
		{name: "D14 recursive base", reports: []Report{passing("ancestor", "executed")}, selections: []Selection{nonselection("head", "base"), nonselection("base", "ancestor")}, state: "pass"},
		{name: "D14 cycle", selections: []Selection{nonselection("head", "base"), nonselection("base", "head")}, state: "no_result", reason: "cycle"},
		{name: "D14 equally new conflicting bases", selections: []Selection{nonselection("head", "base"), nonselection("head", "other")}, state: "no_result", reason: "conflicting"},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := derive(t, row.reports, row.selections, "head", row.test, "")
			if answer.State != row.state || !strings.Contains(answer.Detail, row.reason) {
				t.Fatalf("answer=%+v, want %s containing %q", answer, row.state, row.reason)
			}
			if row.state == "pass" && len(row.selections) > 0 && (answer.Base != "base" || answer.SourceCommit == "head") {
				t.Fatalf("borrowed pass lost its immediate and terminal commits: %+v", answer)
			}
		})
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
		base         bool
		observations []observation
		deciding     int
	}{
		{"newer run's first attempt fails after an older run's second attempt passed", "fail", false, []observation{{"PASSED", 100, 2, 302}, {"FAILED", 200, 1, 399}}, 1},
		{"newer run's first attempt passes after an older run's second attempt failed", "pass", false, []observation{{"FAILED", 100, 2, 302}, {"PASSED", 200, 1, 399}}, 1},
		{"rerun of one run passes after its first attempt failed", "pass", false, []observation{{"FAILED", 100, 1, 301}, {"PASSED", 100, 2, 302}}, 1},
		{"rerun of one run fails after its first attempt passed", "fail", false, []observation{{"PASSED", 100, 1, 301}, {"FAILED", 100, 2, 302}}, 1},
		{"base newer run's failure denies an older run's later pass", "no_result", true, []observation{{"PASSED", 100, 2, 302}, {"FAILED", 200, 1, 399}}, 1},
		{"base newer run's pass supersedes an older run's later failure", "pass", true, []observation{{"FAILED", 100, 2, 302}, {"PASSED", 200, 1, 399}}, 1},
		{"base rerun passes after its first attempt failed", "pass", true, []observation{{"FAILED", 100, 1, 301}, {"PASSED", 100, 2, 302}}, 1},
	} {
		for _, reversed := range []bool{false, true} {
			name := "D13 " + row.name
			if reversed {
				name += " in reversed arrival order"
			}
			t.Run(name, func(t *testing.T) {
				commit := "head"
				var selections []Selection
				if row.base {
					commit, selections = "base", []Selection{nonselection("head", "base")}
				}
				reports := make([]Report, len(row.observations))
				for index, observation := range row.observations {
					report := passing(commit, "executed")
					report.ID = fmt.Sprintf("report-%d", index)
					report.RunID, report.RunAttempt, report.CheckRunID = observation.runID, observation.attempt, observation.checkRun
					report.Records[0].Status, report.Summaries[0].Status = observation.status, observation.status
					reports[index] = report
				}
				if reversed {
					slices.Reverse(reports)
				}
				answer := derive(t, reports, selections, "head", "", "")
				want := row.observations[row.deciding]
				if answer.State != row.want || answer.CheckRunID != want.checkRun || answer.RunID != want.runID ||
					answer.RunAttempt != want.attempt || answer.ReportID != fmt.Sprintf("report-%d", row.deciding) {
					t.Fatalf("answer=%+v, want %s decided by %+v", answer, row.want, want)
				}
				if row.base && (answer.Base != "base" || answer.SourceCommit != "base") {
					t.Fatalf("base provenance lost: %+v", answer)
				}
				if row.base && row.want == "no_result" && !strings.Contains(answer.Detail, "base target failed at base") {
					t.Fatalf("a newest base failure must deny the borrowed pass: %+v", answer)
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
	t.Run("D10 retagging does not admit base reuse", func(t *testing.T) {
		report := passing("base", "reused-remote")
		selection := nonselection("head", "base")
		selection.Targets[0].Tags = []string{"external"}
		if answer := derive(t, []Report{report}, []Selection{selection}, "head", "", ""); answer.State != "no_result" {
			t.Fatalf("retagged base: %+v", answer)
		}
	})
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

func TestBaseWalkBound(t *testing.T) {
	t.Parallel()
	for _, links := range []int{MaxBaseLinks, MaxBaseLinks + 1} {
		t.Run(fmt.Sprint(links), func(t *testing.T) {
			selections := make([]Selection, 0, links)
			for i := range links {
				selections = append(selections, nonselection(fmt.Sprint(i), fmt.Sprint(i+1)))
			}
			report := passing(fmt.Sprint(links), "executed")
			var reads []string
			answer, err := Derive(from(evidenceAt([]Report{report}, selections), &reads), "0", target, "", "")
			if err != nil {
				t.Fatal(err)
			}
			if links == MaxBaseLinks && answer.State != "pass" {
				t.Fatalf("at bound: %+v", answer)
			}
			if links > MaxBaseLinks && (answer.State != "no_result" || !strings.Contains(answer.Detail, fmt.Sprint(MaxBaseLinks))) {
				t.Fatalf("beyond bound: %+v", answer)
			}
			// One commit at a time, each once, and never more than the bound's commits.
			for index, commit := range reads {
				if commit != fmt.Sprint(index) {
					t.Fatalf("read %d asked for %q, want one commit at a time from the head", index, commit)
				}
			}
			if len(reads) != MaxBaseLinks+1 {
				t.Fatalf("the walk read %d commits, want %d", len(reads), MaxBaseLinks+1)
			}
		})
	}
}

func TestNewestSelectionDecidesAtAHead(t *testing.T) {
	t.Parallel()
	link := func(base string, checkRun int64, selected bool, configuration string, tags ...string) Selection {
		selection := nonselection("head", base)
		selection.CheckRunID, selection.Configuration = checkRun, configuration
		selection.Targets[0].Selected, selection.Targets[0].Tags = selected, tags
		return selection
	}
	race := passing("base", "executed")
	race.Configuration = "race"
	for _, row := range []struct {
		name, want, reason, base, selector string
		reports                            []Report
		selections                         []Selection
	}{
		{name: "a newer selection's base decides over an older one", want: "no_result", reason: "at other", base: "other", reports: []Report{passing("base", "executed")}, selections: []Selection{link("base", 1, false, ""), link("other", 2, false, "")}},
		{name: "the newest selection's base gives the pass", want: "pass", base: "base", reports: []Report{passing("base", "executed")}, selections: []Selection{link("other", 1, false, ""), link("base", 2, false, "")}},
		{name: "a newest selection that selects the target needs a head report", want: "no_result", reason: "selected target has no report", reports: []Report{passing("base", "executed")}, selections: []Selection{link("base", 1, false, ""), link("base", 2, true, "")}},
		{name: "an older selection that selected the target decides nothing", want: "pass", base: "base", reports: []Report{passing("base", "executed")}, selections: []Selection{link("base", 1, true, ""), link("base", 2, false, "")}},
		{name: "a head pass decides whatever the newest selection says", want: "pass", reports: []Report{passing("head", "executed")}, selections: []Selection{link("base", 2, true, "")}},
		{name: "a head failure decides whatever the newest selection says", want: "fail", reports: []Report{failing("head"), passing("base", "executed")}, selections: []Selection{link("base", 2, false, "")}},
		{name: "equally new selections naming two bases give none", want: "no_result", reason: "conflicting", reports: []Report{passing("base", "executed")}, selections: []Selection{link("base", 2, false, ""), link("other", 2, false, "")}},
		{name: "equally new selections that disagree on selection give no base", want: "no_result", reports: []Report{passing("base", "executed")}, selections: []Selection{link("base", 2, false, ""), link("base", 2, true, "")}},
		{name: "without a selector each configuration's newest base must agree", want: "no_result", reason: "conflicting", reports: []Report{race}, selections: []Selection{link("base", 1, false, "race"), link("other", 2, false, "")}},
		{name: "a selector reads only its configuration's newest selection", want: "pass", base: "base", selector: "race", reports: []Report{race}, selections: []Selection{link("base", 1, false, "race"), link("other", 2, false, "")}},
		{name: "an older selection's external tag decides nothing", want: "pass", base: "base", reports: []Report{passing("base", "reused-remote")}, selections: []Selection{link("base", 1, false, "", "external"), link("base", 2, false, "")}},
		{name: "the newest selection's external tag refuses a reused base pass", want: "no_result", reason: "external", base: "base", reports: []Report{passing("base", "reused-remote")}, selections: []Selection{link("base", 1, false, ""), link("base", 2, false, "", "external")}},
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
				if answer.State != row.want || !strings.Contains(answer.Detail, row.reason) || answer.Base != row.base {
					t.Fatalf("answer=%+v, want %s containing %q with base %q", answer, row.want, row.reason, row.base)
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
		name, want, bound, at       string
		reports                     []Report
		selections                  []Selection
		targetMarks, selectionMarks []string
	}{
		{name: "a marked head's stored pass gives no pass", want: "no_result", bound: targetBound, at: "head", reports: []Report{passing("head", "executed")}, targetMarks: []string{"head"}},
		{name: "a marked head's stored newest failure still fails", want: "fail", reports: []Report{failing("head"), passing("head", "executed")}, targetMarks: []string{"head"}},
		{name: "a marked head's superseded failure decides nothing", want: "no_result", bound: targetBound, at: "head", reports: []Report{superseded, newer}, targetMarks: []string{"head"}},
		{name: "a marked head with nothing stored gives no pass", want: "no_result", bound: targetBound, at: "head", targetMarks: []string{"head"}},
		{name: "a marked base's stored pass is not borrowed", want: "no_result", bound: targetBound, at: "base", reports: []Report{passing("base", "executed")}, selections: []Selection{nonselection("head", "base")}, targetMarks: []string{"base"}},
		{name: "a marked base's stored failure still denies the borrowed pass", want: "no_result", at: "base target failed at base", reports: []Report{failing("base")}, selections: []Selection{nonselection("head", "base")}, targetMarks: []string{"base"}},
		{name: "a selection mark at the head permits no base", want: "no_result", bound: selectionBound, at: "head", reports: []Report{passing("base", "executed")}, selections: []Selection{nonselection("head", "base")}, selectionMarks: []string{"head"}},
		{name: "a selection mark at the head keeps a head pass", want: "pass", reports: []Report{passing("head", "executed")}, selections: []Selection{nonselection("head", "base")}, selectionMarks: []string{"head"}},
		{name: "a selection mark at the head keeps a head failure", want: "fail", reports: []Report{failing("head"), passing("base", "executed")}, selections: []Selection{nonselection("head", "base")}, selectionMarks: []string{"head"}},
		{name: "a selection mark at a base link permits no further base", want: "no_result", bound: selectionBound, at: "base", reports: []Report{passing("ancestor", "executed")}, selections: []Selection{nonselection("head", "base"), nonselection("base", "ancestor")}, selectionMarks: []string{"base"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			evidence := evidenceAt(row.reports, row.selections)
			for _, commit := range row.targetMarks {
				held := evidence[commit]
				held.TargetOverflow = true
				evidence[commit] = held
			}
			for _, commit := range row.selectionMarks {
				held := evidence[commit]
				held.SelectionOverflow = true
				evidence[commit] = held
			}
			answer := deriveFrom(t, evidence, "head", "", "")
			if answer.State != row.want || !strings.Contains(answer.Detail, row.bound) || !strings.Contains(answer.Detail, row.at) {
				t.Fatalf("answer=%+v, want %s naming bound %q and %q", answer, row.want, row.bound, row.at)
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
