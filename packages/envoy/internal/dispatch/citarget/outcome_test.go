package citarget

import (
	"fmt"
	"strings"
	"testing"
)

const target = "//example:checks_test"

func passing(commit, execution string) Report {
	return Report{Header: Header{ID: "one", Repository: "example/repository", Commit: commit, Job: "tests", Unit: "checks", Configuration: "", RunAttempt: 1, CheckRunID: 1}, Records: []Record{{ID: ResultID{Label: target, Configuration: ConfigurationID{ID: "cfg"}, Run: 1, Shard: 1, Attempt: 1}, Status: "PASSED", Execution: execution, Cases: []Case{{Name: "TestA/sub", Status: "pass"}}}}, Summaries: []Summary{{Label: target, Configuration: "cfg", Status: "PASSED", Runs: 1, Shards: 1, Total: 1}}}
}

func nonselection(head, base string) Selection {
	return Selection{Repository: "example/repository", Commit: head, Base: base, Targets: []SelectedTarget{{Label: target, Selected: false}}}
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
		{name: "D14 conflicting bases", selections: []Selection{nonselection("head", "base"), nonselection("head", "other")}, state: "no_result", reason: "conflicting"},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := Derive(row.reports, row.selections, "example/repository", "head", target, row.test, "")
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
		answer := Derive([]Report{pass, fail}, nil, pass.Repository, "head", target, "TestA/sub", "")
		if answer.State != "fail" || answer.ReportID != "failed" || answer.JobName != "Actual failing job" {
			t.Fatalf("failure and its explanation: %+v", answer)
		}
	})
	t.Run("D13 newer attempt supersedes only its tuple", func(t *testing.T) {
		older, newer := passing("head", "executed"), passing("head", "executed")
		older.Records[0].Status, older.Summaries[0].Status = "FAILED", "FAILED"
		older.CheckRunID, newer.CheckRunID, newer.RunAttempt = 900, 1, 2
		for _, reports := range [][]Report{{older, newer}, {newer, older}} {
			if answer := Derive(reports, nil, newer.Repository, "head", target, "", ""); answer.State != "pass" {
				t.Fatalf("newest attempt: %+v", answer)
			}
		}
	})
	for _, execution := range []string{"reused-local", "reused-remote"} {
		t.Run("D10 external "+execution, func(t *testing.T) {
			report := passing("head", execution)
			report.Records[0].Tags = []string{"external"}
			if answer := Derive([]Report{report}, nil, report.Repository, "head", target, "", ""); answer.State != "no_result" || !strings.Contains(answer.Detail, "external") {
				t.Fatalf("external reuse: %+v", answer)
			}
		})
	}
	t.Run("D10 retagging does not admit base reuse", func(t *testing.T) {
		report := passing("base", "reused-remote")
		selection := nonselection("head", "base")
		selection.Targets[0].Tags = []string{"external"}
		if answer := Derive([]Report{report}, []Selection{selection}, report.Repository, "head", target, "", ""); answer.State != "no_result" {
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
		if answer := Derive([]Report{report}, nil, report.Repository, "head", target, "", ""); answer.State != "pass" {
			t.Fatalf("completed flaky pass: %+v", answer)
		}
		report.Records = report.Records[:1]
		if answer := Derive([]Report{report}, nil, report.Repository, "head", target, "", ""); answer.State != "no_result" {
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
			if answer := Derive([]Report{report}, nil, report.Repository, "head", target, "", ""); answer.State != want {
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
			answer := Derive([]Report{report}, selections, report.Repository, "0", target, "", "")
			if links == MaxBaseLinks && answer.State != "pass" {
				t.Fatalf("at bound: %+v", answer)
			}
			if links > MaxBaseLinks && (answer.State != "no_result" || !strings.Contains(answer.Detail, fmt.Sprint(MaxBaseLinks))) {
				t.Fatalf("beyond bound: %+v", answer)
			}
		})
	}
}
