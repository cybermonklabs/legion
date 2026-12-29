package workflowstore

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestWorkflowPullCutRemovesHiddenEvidenceAndKeepsState(t *testing.T) {
	visible := PullReference{Repository: "example/visible", Number: 17}
	hidden := PullReference{Repository: "example/concealed", Number: 931847}
	privateHead, privateMerge, shared := "concealed-head", "concealed-merge", "shared-head"
	placement := &report.Placement{Repository: hidden.Repository, PullRequest: hidden.Number, Revision: privateHead, PlaceKey: "concealed-branch"}
	receipt := &report.Receipt{Facts: report.Facts{Summary: "A report", Body: "Its own words", Commit: privateHead,
		PullRequest: &report.ResultPullRequest{Repository: hidden.Repository, Number: hidden.Number, MergeCommit: privateMerge}}}
	input := report.TaskDependencyResult{Issue: "AAA-2", Repository: hidden.Repository, Revision: privateMerge}
	workflow := report.TaskWorkflow{
		Issue: "AAA-1", Project: "AAA", Open: true,
		Tasks: []report.TaskSlot{{ID: "work", Key: "work", Ready: true, LaunchReady: true, DeliveryReady: new(true),
			Archive: &report.TaskArchive{Repository: hidden.Repository, Commit: privateHead, Tag: "concealed-tag"}, DependencyInputs: []report.TaskDependencyResult{input}, DelegatedResult: &input}},
		Attempts: []report.TaskAttempt{{ID: "attempt", TaskKey: "work", Current: true, Delivered: true, PassStands: true,
			Definition: report.AttemptPlanTask{Repository: hidden.Repository, PullRequest: hidden.Number, DependencyInputs: []report.TaskDependencyResult{input}},
			Launches:   []report.AttemptLaunch{{Placement: placement}}, PreparedPlacement: placement, Report: receipt,
			ReviewChecks: []report.ReviewCheckReadiness{{Repository: hidden.Repository, Number: hidden.Number, Head: privateHead, Checks: []string{"concealed-job"}}},
			Step:         &report.StepRecord{Repo: &hidden.Repository, PullRequest: &hidden.Number, StartCommit: &privateHead, EndCommit: &privateMerge}}},
		PullRequests: []report.TaskPull{{Repository: visible.Repository, Number: visible.Number, Head: shared},
			{Repository: hidden.Repository, Number: hidden.Number, Head: privateHead, Merge: privateMerge, OriginalBranch: "concealed-branch"}},
		Checks:                 []report.TaskCheckSet{{Repository: hidden.Repository, Head: privateHead}, {Repository: visible.Repository, Head: shared}},
		CIFailures:             []report.TaskCIFailure{{Repository: hidden.Repository, Head: privateHead, JobName: new("concealed-job"), LogURL: new("https://example.invalid/concealed-log")}},
		OpeningGitHubReference: &report.OpeningGitHubReference{Repository: hidden.Repository, Number: hidden.Number, Kind: "pull_request"},
	}
	observations := []PullCutObservation{{PullReference: visible, Commits: []string{shared}}, {PullReference: hidden, Commits: []string{privateHead, privateMerge, shared}, Branch: "concealed-branch", TaskBound: true}}
	original, _ := json.Marshal(workflow)
	cut := NewPullCut([]PullReference{hidden}, observations, func(string) bool { return true })
	answer := cut.Workflow(workflow, func(*report.TaskAttempt) bool { return false })
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{hidden.Repository, "931847", privateHead, privateMerge, "concealed-branch", "concealed-tag", "concealed-job", "concealed-log"} {
		if strings.Contains(string(encoded), secret) {
			t.Errorf("cut answer still contains %q: %s", secret, encoded)
		}
	}
	if !answer.Tasks[0].Ready || !answer.Tasks[0].LaunchReady || !*answer.Tasks[0].DeliveryReady || !answer.Attempts[0].Delivered || !answer.Attempts[0].PassStands {
		t.Fatal("the cut changed task state")
	}
	if len(answer.PullRequests) != 1 || len(answer.Checks) != 1 || answer.Checks[0].Head != shared {
		t.Fatalf("visible evidence changed: %+v", answer)
	}
	if answer.Attempts[0].Report.Summary != receipt.Summary || answer.Attempts[0].Report.Body != receipt.Body {
		t.Fatal("the cut changed the report's words")
	}
	after, _ := json.Marshal(workflow)
	if !bytes.Equal(original, after) {
		t.Fatal("cut mutated the input")
	}
	uncut, _ := json.Marshal(NewPullCut(nil, observations, nil).Workflow(workflow, nil))
	if !bytes.Equal(original, uncut) {
		t.Fatal("an empty cut changes the JSON")
	}
}

func TestWorkflowPullCutDaemonKeepsOnlyTaskPulls(t *testing.T) {
	bound := PullReference{Repository: "example/repo", Number: 11}
	branch := PullReference{Repository: "example/repo", Number: 12}
	linked := PullReference{Repository: "example/repo", Number: 13}
	pulls := []report.TaskPull{
		{Repository: bound.Repository, Number: bound.Number, Head: "bound-head", Base: "main", BaseCommit: "base", State: "merged", Merge: "merge", Protected: true, RepositoryID: 1, PullID: 2, OriginalAuthor: "author", OriginalBranch: "legion/HHH-1", HeadRepository: "head-repo", GitHubReadiness: &report.GitHubReadiness{}},
		{Repository: branch.Repository, Number: branch.Number, Head: "branch-head", OriginalBranch: "legion/AAA-1.work"},
		{Repository: linked.Repository, Number: linked.Number, Head: "linked-head"},
	}
	observations := []PullCutObservation{{PullReference: bound, Commits: []string{"bound-head", "merge"}, TaskBound: true},
		{PullReference: branch, Commits: []string{"branch-head"}, Branch: "legion/AAA-1.work", TaskBound: true},
		{PullReference: linked, Commits: []string{"linked-head"}}}
	cut := NewPullCut([]PullReference{bound, branch, linked}, observations, func(value string) bool { return !strings.Contains(value, "HHH-1") })
	placement := &report.Placement{Repository: bound.Repository, PullRequest: bound.Number, Revision: "bound-head"}
	workflow := report.TaskWorkflow{Issue: "AAA-1", PullRequests: pulls, Checks: []report.TaskCheckSet{{Head: "bound-head"}, {Head: "linked-head"}},
		Attempts: []report.TaskAttempt{{Definition: report.AttemptPlanTask{Repository: bound.Repository, PullRequest: bound.Number},
			Launches: []report.AttemptLaunch{{Placement: placement}}, PreparedPlacement: placement,
			Report: &report.Receipt{Facts: report.Facts{Commit: "bound-head", PullRequest: &report.ResultPullRequest{Repository: bound.Repository, Number: bound.Number}}}}}}
	answer := cut.Workflow(workflow, func(*report.TaskAttempt) bool { return true })
	if len(answer.PullRequests) != 2 || len(answer.Checks) != 1 {
		t.Fatalf("daemon pull bounds: %+v", answer)
	}
	got := answer.PullRequests[0]
	want := pulls[0]
	want.HiddenFromProject = true
	want.OriginalAuthor, want.OriginalBranch, want.HeadRepository, want.GitHubReadiness = "", "", "", nil
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("marked pull = %+v, want %+v", got, want)
	}
	if !answer.PullRequests[1].HiddenFromProject || answer.PullRequests[1].OriginalBranch != pulls[1].OriginalBranch {
		t.Fatal("safe branch was not retained and marked")
	}
	a := answer.Attempts[0]
	if a.Definition.PullRequest != bound.Number || a.Launches[0].Placement == nil || a.PreparedPlacement == nil || a.Report.PullRequest == nil || a.Report.Commit != "bound-head" {
		t.Fatal("daemon lost launch or delivery evidence")
	}
	if ordinary := cut.Workflow(workflow, func(*report.TaskAttempt) bool { return false }); len(ordinary.PullRequests) != 0 {
		t.Fatal("ordinary reader got a hidden pull")
	}
}

func TestWorkflowPullCutKeepsCommitsSharedWithVisiblePulls(t *testing.T) {
	hidden := PullReference{Repository: "example/repo", Number: 1}
	visible := PullReference{Repository: "example/repo", Number: 2}
	cut := NewPullCut([]PullReference{hidden}, []PullCutObservation{{PullReference: hidden, Commits: []string{"shared"}}, {PullReference: visible, Commits: []string{"shared"}}}, nil)
	receipt := report.Receipt{Facts: report.Facts{Commit: "shared", Summary: "example/repo#1 is the author's own text"}}
	if got := cut.Receipt(receipt, false); !reflect.DeepEqual(got, receipt) {
		t.Fatalf("shared commit or own words changed: %+v", got)
	}
}

func TestWorkflowDependencyEchoRequiresVisibleEntriesInOrder(t *testing.T) {
	first := report.TaskDependencyResult{Issue: "AAA-1", Revision: "first"}
	hidden := report.TaskDependencyResult{Issue: "HHH-1", Revision: "concealed"}
	last := report.TaskDependencyResult{Issue: "AAA-2", Revision: "last"}
	full := []report.TaskDependencyResult{first, hidden, last}
	sees := func(input report.TaskDependencyResult) bool { return input.Issue != "HHH-1" }
	for _, test := range []struct {
		name                     string
		sent                     []report.TaskDependencyResult
		replay, restricted, want bool
	}{
		{"full", full, false, true, true},
		{"hidden omitted", []report.TaskDependencyResult{first, last}, false, true, true},
		{"visible omitted", []report.TaskDependencyResult{last}, false, true, false},
		{"changed evidence", []report.TaskDependencyResult{first, {Issue: last.Issue, Revision: "changed"}}, false, true, false},
		{"reordered", []report.TaskDependencyResult{last, first}, false, true, false},
		{"replay after sight changed", []report.TaskDependencyResult{first, last}, true, true, true},
		{"replay invented", []report.TaskDependencyResult{{Issue: "AAA-9"}}, true, true, false},
		{"public exact", full, true, false, true},
		{"public omission", []report.TaskDependencyResult{first, last}, true, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			visible := sees
			if test.replay {
				visible = func(report.TaskDependencyResult) bool { return true }
			}
			if got := dependencyInputsMatch(full, test.sent, test.replay, test.restricted, visible); got != test.want {
				t.Fatalf("match = %t, want %t", got, test.want)
			}
		})
	}
}

func TestWorkflowPullCutForeignDaemonIsTaskLocal(t *testing.T) {
	pull := PullReference{Repository: "example/hidden", Number: 41}
	joiner := PullReference{Repository: "example/hidden", Number: 42}
	cut := NewPullCut([]PullReference{pull, joiner}, []PullCutObservation{
		{PullReference: pull, TaskBound: true, Commits: []string{"head"}},
		{PullReference: joiner, Commits: []string{"joined-merge"}},
	}, nil)
	placement := &report.Placement{Repository: pull.Repository, PullRequest: pull.Number, Revision: "joined-merge"}
	attempt := report.TaskAttempt{ID: "held", Task: "work", TaskKey: "default/work", Current: true, TeamProject: "BBB",
		Definition: report.AttemptPlanTask{Repository: pull.Repository, PullRequest: pull.Number},
		Launches:   []report.AttemptLaunch{{Placement: placement, Retired: true}}, PreparedPlacement: placement,
		Inputs:       []report.AttemptInput{{Attempt: "input"}},
		Report:       &report.Receipt{Facts: report.Facts{Commit: "joined-merge", PullRequest: &report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number}}},
		Step:         &report.StepRecord{Repo: &pull.Repository, PullRequest: &pull.Number},
		ReviewChecks: []report.ReviewCheckReadiness{{Repository: pull.Repository, Number: pull.Number, Head: "head"}}}
	other := attempt
	other.ID, other.Task, other.TaskKey, other.TeamProject = "other", "second", "default/second", "CCC"
	input := attempt
	input.ID, input.Task, input.TaskKey, input.TeamProject = "input", "input", "default/input", "CCC"
	workflow := &TaskWorkflow{TaskWorkflow: report.TaskWorkflow{Issue: "AAA-1", Project: "AAA", Open: true,
		Tasks:                  []report.TaskSlot{{ID: "work", Key: "default/work", Attempt: "held"}},
		Attempts:               []report.TaskAttempt{attempt, other, input},
		PullRequests:           []report.TaskPull{{Repository: pull.Repository, Number: pull.Number, Head: "head"}},
		Checks:                 []report.TaskCheckSet{{Repository: pull.Repository, Head: "head"}},
		CIFailures:             []report.TaskCIFailure{{Repository: pull.Repository, Head: "head"}},
		OpeningGitHubReference: &report.OpeningGitHubReference{Repository: pull.Repository, Number: pull.Number, Kind: "pull_request"}},
		byTaskKey: map[string]taskSlotState{"default/work": {index: 0}}}
	holds := func(a *report.TaskAttempt) bool { return workflow.DaemonHoldsAttempt("BBB", a) }
	got := cut.Workflow(workflow.TaskWorkflow, holds)
	if len(got.PullRequests) != 1 || !got.PullRequests[0].HiddenFromProject {
		t.Fatalf("taking daemon lost its marked pull: %+v", got.PullRequests)
	}
	held, second, source := got.Attempts[0], got.Attempts[1], got.Attempts[2]
	if held.Definition.PullRequest != pull.Number || held.PreparedPlacement == nil || held.Launches[0].Placement == nil ||
		held.Report.PullRequest == nil || held.Report.Commit != "joined-merge" || source.Report.PullRequest == nil {
		t.Fatalf("taking daemon lost launch addresses or input report: %+v", got.Attempts)
	}
	if second.Definition.PullRequest != 0 || second.PreparedPlacement != nil || second.Launches[0].Placement != nil || second.Report.PullRequest != nil {
		t.Fatalf("taking daemon got the second task's addresses: %+v", second)
	}
	if len(got.Checks) != 0 || len(got.CIFailures) != 0 || got.OpeningGitHubReference != nil ||
		held.Step.PullRequest != nil || len(held.ReviewChecks) != 0 || source.Definition.PullRequest != 0 {
		t.Fatalf("taking daemon got evidence beyond its launch fields: %+v", got)
	}
	for _, test := range []struct {
		name   string
		change func(*TaskWorkflow)
	}{
		{"released", func(w *TaskWorkflow) { w.Tasks[0].Attempt = "" }},
		{"closed", func(w *TaskWorkflow) { w.Tasks[0].ClosedAt = new(time.Now()) }},
		{"cancelled", func(w *TaskWorkflow) { w.Tasks[0].Cancelled = true }},
		{"taken again", func(w *TaskWorkflow) { w.Tasks[0].Attempt = "replacement" }},
		{"not current", func(w *TaskWorkflow) { w.Attempts[0].Current = false }},
		{"another team", func(w *TaskWorkflow) { w.Attempts[0].TeamProject = "CCC" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			copy := *workflow
			copy.Tasks, copy.Attempts = append([]report.TaskSlot(nil), workflow.Tasks...), append([]report.TaskAttempt(nil), workflow.Attempts...)
			test.change(&copy)
			if copy.DaemonHoldsAttempt("BBB", &copy.Attempts[0]) {
				t.Fatal("daemon kept an attempt it no longer holds")
			}
		})
	}
}

func TestWorkflowPullCutReadsDependencyAndJoinerPulls(t *testing.T) {
	pool := storetest.Open(t).Pool
	const issue = "AAA-1"
	seedIssues(t, pool, "AAA", seededIssue{issue, "todo", nil})
	_, err := pool.Exec(t.Context(), `insert into pull_request_heads
		(repo, number, issue_key, head_sha, head_ref, base_ref, state, merge_commit_sha)
		values ('example/repo', 41, $1, 'own-head', $2, 'main', 'open', ''),
		       ('example/repo', 42, $1, 'joiner-head', 'unrelated', 'main', 'merged', 'joined-merge'),
		       ('example/dependency', 43, $1, 'input-head', 'unrelated', 'main', 'merged', 'input-merge')`, issue, "legion/"+issue+".work")
	if err != nil {
		t.Fatal(err)
	}
	w := &TaskWorkflow{TaskWorkflow: report.TaskWorkflow{Issue: issue,
		PullRequests: []report.TaskPull{{Repository: "example/repo", Number: 41, Head: "own-head"}},
		Tasks:        []report.TaskSlot{{DependencyInputs: []report.TaskDependencyResult{{Issue: issue, Repository: "example/dependency", Revision: "input-merge"}}}}},
		pullState: map[taskPullID]taskPullState{{"example/repo", 41}: {joinedMerge: "joined-merge"}}}
	observations, err := w.ReadAnswerPullObservations(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	var own, joined, dependency bool
	for _, p := range observations {
		if p.Number == 41 && p.TaskBound {
			own = true
		}
		if p.Number == 42 && slices.Contains(p.Commits, "joined-merge") {
			joined = true
		}
		if p.Number == 43 && slices.Contains(p.Commits, "input-merge") {
			dependency = true
		}
	}
	if !own || !joined || !dependency {
		t.Fatalf("missing resolved pull: own=%t joined=%t dependency=%t: %+v", own, joined, dependency, observations)
	}
	cut := NewPullCut([]PullReference{{"example/repo", 42}, {"example/dependency", 43}}, observations, nil)
	got := cut.Workflow(w.TaskWorkflow, nil)
	if len(got.PullRequests) != 1 || len(got.Tasks[0].DependencyInputs) != 0 {
		t.Fatalf("joiner's identity was assigned to the task's own pull or input escaped the cut: %+v", got)
	}
}
