package workflowstore

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func TestPullAttestationsKeepTheSettledDecisionForEachInput(t *testing.T) {
	t.Parallel()
	const issue = "ACME-1"
	const repository = "example-org/source"
	const checked = "0123456789abcdef0123456789abcdef01234567"
	const completed = "abcdef0123456789abcdef0123456789abcdef01"
	makeAttempt := func(name, role string) TaskAttempt {
		id, session := name+"-attempt", name+"-session"
		return TaskAttempt{
			ID: id, Task: name, TaskKey: "b-" + name,
			Definition: report.AttemptPlanTask{ID: name, Role: role, BlockID: "b-" + name},
			Launches: []AttemptLaunch{{Number: 1, Session: session,
				Placement: &report.Placement{Repository: repository, PullRequest: 2, Revision: checked}}},
			Report: &report.Receipt{ID: name + "-receipt", Issue: issue, Run: id, Launch: 1, Session: session,
				Status: report.Accepted, HandoffID: name + "-handoff", Facts: report.Facts{Commit: checked}},
			Decision: report.TaskPass,
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*TaskWorkflow, *TaskAttempt)
		want   []string
	}{
		{"independent pass for both inputs", func(*TaskWorkflow, *TaskAttempt) {}, []string{"a/pass/0", "b/pass/0"}},
		{"settled named failure", func(_ *TaskWorkflow, check *TaskAttempt) {
			check.Decision, check.CheckSerial = report.TaskFail, 41
			check.Report.FailedTasks = []string{"b"}
		}, []string{"b/fail/41"}},
		{"sole input failed", func(_ *TaskWorkflow, check *TaskAttempt) {
			check.Inputs, check.Decision = check.Inputs[:1], report.TaskFail
		}, []string{"a/fail/0"}},
		{"saved test decision fails only the input named by settlement", func(w *TaskWorkflow, check *TaskAttempt) {
			check.Decision, check.CheckSerial = report.TaskFail, 44
			state := w.byAttempt[check.ID]
			state.testedFailure = &testedTaskFailure{Receipt: check.Report.ID, Targets: []string{w.Attempts[1].ID}}
			w.byAttempt[check.ID] = state
		}, []string{"b/fail/44"}},
		{"applied reports use the confirmed tested revision", func(w *TaskWorkflow, check *TaskAttempt) {
			check.Report.Status, check.Report.Commit = report.Applied, ""
			w.Attempts[0].Report.Status = report.Applied
		}, []string{"a/pass/0", "b/pass/0"}},
		{"tester that omitted the commit settled at the completion head", func(_ *TaskWorkflow, check *TaskAttempt) {
			check.Report.Commit = ""
			check.TestedCommit = completed
			check.CheckSerial = 43
		}, []string{"a/pass/43", "b/pass/43"}},
		{"acceptance writes no independent attestation", func(_ *TaskWorkflow, check *TaskAttempt) {
			check.Definition.Role, check.Launches[0].RoleType = "acceptance", "reviewing"
		}, nil},
		{"shared author does not attest its own work", func(_ *TaskWorkflow, check *TaskAttempt) {
			check.Independent = []string{"b-b"}
		}, []string{"b/pass/0"}},
		{"delivered defect names only its failed input", func(w *TaskWorkflow, check *TaskAttempt) {
			check.Report.Verdict = "fail"
			w.Defects = []report.TaskDefect{{Attempt: "a-attempt", Receipt: check.Report.ID}}
		}, []string{"a/fail/0"}},
		{"the original custom checker keeps its confirmed role and repository", func(w *TaskWorkflow, check *TaskAttempt) {
			check.Definition.Role = "custom-checker"
			check.Launches[0].RoleType = "testing"
			check.Launches = append(check.Launches, AttemptLaunch{Number: 2, Session: "other-launch", RoleType: "implementation",
				Placement: &report.Placement{Repository: "example-org/renamed", PullRequest: 2, Revision: checked}})
			w.Repository = new("example-org/renamed")
		}, []string{"a/pass/0", "b/pass/0"}},
		{"a receipt from another attempt authorizes no write", func(_ *TaskWorkflow, check *TaskAttempt) {
			check.Report.Run = "prior-check-attempt"
		}, nil},
		{"a receipt from another launch authorizes no write", func(_ *TaskWorkflow, check *TaskAttempt) {
			check.Report.Launch = 2
		}, nil},
		{"a moved task cannot give its old attempt to a replacement with the same name", func(w *TaskWorkflow, _ *TaskAttempt) {
			w.Plan.Tasks[0].BlockID = "b-replacement"
		}, []string{"b/pass/0"}},
		{"a reused old name fails only the resolved input and uses its current name", func(w *TaskWorkflow, check *TaskAttempt) {
			w.Attempts[1].Task = "a"
			w.Plan.Tasks[0].ID, w.Plan.Tasks[1].ID = "retained", "a"
			check.Decision, check.CheckSerial = report.TaskFail, 42
			check.Report.FailedTasks = []string{"a"}
		}, []string{"retained/fail/42"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b, check := makeAttempt("a", "implementer"), makeAttempt("b", "implementer"), makeAttempt("check", "tester")
			check.Inputs = []AttemptInput{{Attempt: a.ID, Attests: true}, {Attempt: b.ID, Attests: true}}
			check.Independent = []string{a.TaskKey, b.TaskKey}
			workflow := TaskWorkflow{
				TaskWorkflow: report.TaskWorkflow{Issue: issue, Attempts: []TaskAttempt{a, b, check}},
				Plan:         &Plan{Generation: 7, Tasks: []PlanTask{PlanTask(a.Definition), PlanTask(b.Definition), PlanTask(check.Definition)}},
				byAttempt:    map[string]taskAttemptState{a.ID: {index: 0}, b.ID: {index: 1}, check.ID: {index: 2}},
			}
			tc.change(&workflow, &workflow.Attempts[2])
			wantReadHead := checked
			if tc.name == "tester that omitted the commit settled at the completion head" {
				wantReadHead = completed
			}
			var got []string
			for _, item := range workflow.PullAttestations() {
				got = append(got, fmt.Sprintf("%s/%s/%d", item.Task, item.Verdict, item.CheckSerial))
				if item.Generation != 7 || item.AttesterBlockID != "b-check" || item.ReadHead != wantReadHead || item.Handoff != "check-handoff" ||
					item.Receipt != "check-receipt" || item.Step != "check-attempt" || item.Repository != repository || item.PullRequest != 2 {
					t.Errorf("the projection lost its report, plan identity or confirmed pull: %+v", item)
				}
				if item.Task == "retained" && (item.Producer != "a-attempt" || item.TaskBlockID != "b-a") {
					t.Errorf("the projection credited a replacement for the retained input: %+v", item)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("attestations = %v, want %v", got, tc.want)
			}
		})
	}
}
