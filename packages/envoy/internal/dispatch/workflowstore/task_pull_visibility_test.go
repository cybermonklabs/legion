package workflowstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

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
	observations := []PullCutObservation{{PullReference: bound, Commits: []string{"bound-head", "merge"}, TaskBound: true, CheckRepository: bound.Repository},
		{PullReference: branch, Commits: []string{"branch-head"}, Branch: "legion/AAA-1.work", TaskBound: true},
		{PullReference: linked, Commits: []string{"linked-head"}, CheckRepository: linked.Repository}}
	cut := NewPullCut([]PullReference{bound, branch, linked}, observations, func(value string) bool { return !strings.Contains(value, "HHH-1") })
	placement := &report.Placement{Repository: bound.Repository, PullRequest: bound.Number, Revision: "bound-head"}
	workflow := report.TaskWorkflow{Issue: "AAA-1", PullRequests: pulls,
		Checks: []report.TaskCheckSet{{Repository: bound.Repository, Head: "bound-head"}, {Repository: linked.Repository, Head: "linked-head"}},
		Attempts: []report.TaskAttempt{{Definition: report.AttemptPlanTask{Repository: bound.Repository, PullRequest: bound.Number},
			Launches: []report.AttemptLaunch{{Placement: placement}}, PreparedPlacement: placement,
			Report: &report.Receipt{Facts: report.Facts{Commit: "bound-head", PullRequest: &report.ResultPullRequest{Repository: bound.Repository, Number: bound.Number}}}}}}
	workflow.Attempts = append(workflow.Attempts, report.TaskAttempt{
		Definition: report.AttemptPlanTask{Repository: linked.Repository, PullRequest: linked.Number},
	})
	failed := report.TaskCIFailure{Source: "source", Fix: "fix", Round: "round", Repository: "Example/Repo", Head: "bound-head",
		Check: "build", Serial: 3, JobName: new("Linux / build"), LogURL: new("https://example.invalid/job/456")}
	merelyLinked, elsewhere := failed, failed
	merelyLinked.Head, elsewhere.Repository = "linked-head", "example/elsewhere"
	workflow.CIFailures = []report.TaskCIFailure{failed, merelyLinked, elsewhere}
	answer := cut.Workflow(workflow, func(*report.TaskAttempt) bool { return true })
	if !reflect.DeepEqual(answer.CIFailures, []report.TaskCIFailure{failed}) {
		t.Fatalf("daemon's failures = %+v, want only the task pull's, whole", answer.CIFailures)
	}
	if denied := cut.WithSourceHidden([]PullReference{bound}, observations).Workflow(workflow, func(*report.TaskAttempt) bool { return true }); len(denied.CIFailures) != 0 {
		t.Fatalf("daemon got failures of a repository its project may not see: %+v", denied.CIFailures)
	}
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
	if answer.Attempts[1].Definition.PullRequest != 0 {
		t.Fatal("daemon got an address for a merely linked pull")
	}
	if ordinary := cut.Workflow(workflow, func(*report.TaskAttempt) bool { return false }); len(ordinary.PullRequests) != 0 || len(ordinary.CIFailures) != 0 {
		t.Fatal("ordinary reader got a hidden pull or its failure")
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
		{PullReference: pull, TaskBound: true, Commits: []string{"head"}, CheckRepository: pull.Repository},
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
	repaired := report.TaskCIFailure{Source: "earlier", Fix: "held", Round: "round", Repository: pull.Repository, Head: "head",
		Check: "build", Serial: 3, JobName: new("Linux / build"), LogURL: new("https://example.invalid/job/456")}
	second := repaired
	second.Fix = "other"
	workflow := &TaskWorkflow{TaskWorkflow: report.TaskWorkflow{Issue: "AAA-1", Project: "AAA", Open: true,
		Tasks:                  []report.TaskSlot{{ID: "work", Key: "default/work", Attempt: "held"}},
		Attempts:               []report.TaskAttempt{attempt, other, input},
		PullRequests:           []report.TaskPull{{Repository: pull.Repository, Number: pull.Number, Head: "head"}},
		Checks:                 []report.TaskCheckSet{{Repository: pull.Repository, Head: "head"}},
		CIFailures:             []report.TaskCIFailure{repaired, second},
		OpeningGitHubReference: &report.OpeningGitHubReference{Repository: pull.Repository, Number: pull.Number, Kind: "pull_request"}},
		byTaskKey: map[string]taskSlotState{"default/work": {index: 0}}}
	holds := func(a *report.TaskAttempt) bool { return workflow.DaemonHoldsAttempt("BBB", a) }
	got := cut.Workflow(workflow.TaskWorkflow, holds)
	if len(got.PullRequests) != 1 || !got.PullRequests[0].HiddenFromProject {
		t.Fatalf("taking daemon lost its marked pull: %+v", got.PullRequests)
	}
	if !reflect.DeepEqual(got.CIFailures, []report.TaskCIFailure{repaired}) {
		t.Fatalf("taking daemon's failures = %+v, want only the one its attempt repairs, whole", got.CIFailures)
	}
	held, elsewhere, source := got.Attempts[0], got.Attempts[1], got.Attempts[2]
	if held.Definition.PullRequest != pull.Number || held.PreparedPlacement == nil || held.Launches[0].Placement == nil ||
		held.Report.PullRequest == nil || held.Report.Commit != "joined-merge" || source.Report.PullRequest == nil {
		t.Fatalf("taking daemon lost launch addresses or input report: %+v", got.Attempts)
	}
	if elsewhere.Definition.PullRequest != 0 || elsewhere.PreparedPlacement != nil || elsewhere.Launches[0].Placement != nil || elsewhere.Report.PullRequest != nil {
		t.Fatalf("taking daemon got the second task's addresses: %+v", elsewhere)
	}
	if len(got.Checks) != 1 || got.OpeningGitHubReference == nil ||
		*got.OpeningGitHubReference != (report.OpeningGitHubReference{Kind: "pull_request"}) ||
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
		{"release required", func(w *TaskWorkflow) { w.Tasks[0].ReleaseRequired = true }},
		{"missing slot", func(w *TaskWorkflow) { w.Attempts[0].TaskKey = "default/missing" }},
		{"folded", func(w *TaskWorkflow) {
			w.byAttempt = map[string]taskAttemptState{"held": {revokedByFold: true}}
		}},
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
	if workflow.DaemonHoldsAttempt("", &workflow.Attempts[0]) || workflow.DaemonHoldsAttempt("BBB", nil) {
		t.Fatal("an unnamed project or missing attempt acquired daemon access")
	}
}

func TestWorkflowPullCutRepairKeepsTheTasksPullForItsDaemon(t *testing.T) {
	pull := PullReference{Repository: "example/hidden", Number: 41}
	second := PullReference{Repository: "example/hidden", Number: 42}
	reported := func(id, key string, p PullReference, head string) report.TaskAttempt {
		return report.TaskAttempt{ID: id, TaskKey: key, Report: &report.Receipt{Facts: report.Facts{Commit: head,
			PullRequest: &report.ResultPullRequest{Repository: p.Repository, Number: p.Number}}}}
	}
	workflow := report.TaskWorkflow{Issue: "AAA-1", Project: "AAA",
		PullRequests: []report.TaskPull{{Repository: pull.Repository, Number: pull.Number, Head: "head"}, {Repository: second.Repository, Number: second.Number, Head: "second-head"}},
		Attempts: []report.TaskAttempt{reported("earlier", "default/work", pull, "head"), reported("elsewhere", "default/second", second, "second-head"),
			{ID: "repair", TaskKey: "default/work", Previous: "earlier", FixCheck: "build"}}}
	cut := NewPullCut([]PullReference{pull, second}, []PullCutObservation{
		{PullReference: pull, TaskBound: true, Commits: []string{"head"}}, {PullReference: second, TaskBound: true, Commits: []string{"second-head"}},
	}, nil)
	got := cut.Workflow(workflow, func(a *report.TaskAttempt) bool { return a != nil && a.ID == "repair" })
	if len(got.PullRequests) != 1 || got.PullRequests[0].Number != pull.Number || !got.PullRequests[0].HiddenFromProject {
		t.Fatalf("repairing daemon's pulls = %+v, want only its task's, marked", got.PullRequests)
	}
	if !reflect.DeepEqual(got.Attempts[0].Report, workflow.Attempts[0].Report) {
		t.Fatalf("repairing daemon lost the report that its task's earlier attempt left: %+v", got.Attempts[0].Report)
	}
	if other := got.Attempts[1].Report; other.PullRequest != nil || other.Commit != "" {
		t.Fatalf("repairing daemon got another task's pull: %+v", other)
	}
}

func TestWorkflowPullCutCoversACheckSetStoredUnderAFork(t *testing.T) {
	pull := PullReference{Repository: "example/parent", Number: 41}
	other := PullReference{Repository: "example/elsewhere", Number: 7}
	set := report.TaskCheckSet{Repository: "example/fork", Head: "head", Checks: []report.TaskCheck{{ID: "build", State: "no"}}}
	w := &TaskWorkflow{TaskWorkflow: report.TaskWorkflow{Issue: "AAA-1", Project: "AAA",
		PullRequests: []report.TaskPull{{Repository: pull.Repository, Number: pull.Number, Head: "head"}},
		Attempts: []report.TaskAttempt{{ID: "held", Definition: report.AttemptPlanTask{Repository: pull.Repository, PullRequest: pull.Number},
			Report: &report.Receipt{Facts: report.Facts{Commit: "head"}}}},
		Checks: []report.TaskCheckSet{set, {Repository: other.Repository, Head: "head"}}},
		pullState: map[taskPullID]taskPullState{{pull.Repository, pull.Number}: {applicabilityRepository: set.Repository}},
		checkState: map[taskCheckHead]taskCheckState{{set.Repository, "head"}: {pullRequests: []int{pull.Number}},
			{other.Repository, "head"}: {pullRequests: []int{other.Number}}}}
	observations := w.AnswerPullObservations(PullCutObservation{PullReference: pull, TaskBound: true})
	cut := NewPullCut([]PullReference{pull, other}, observations, nil)
	if got := cut.Workflow(w.TaskWorkflow, nil); len(got.Checks) != 0 || got.Attempts[0].Report.Commit != "" {
		t.Errorf("a reader without the pull got its checks or its commit: %+v, commit %q", got.Checks, got.Attempts[0].Report.Commit)
	}
	for name, holds := range map[string]func(*report.TaskAttempt) bool{
		"own daemon":     func(*report.TaskAttempt) bool { return true },
		"holding daemon": func(a *report.TaskAttempt) bool { return a != nil && a.ID == "held" },
	} {
		if got := cut.Workflow(w.TaskWorkflow, holds); !reflect.DeepEqual(got.Checks, []report.TaskCheckSet{set}) {
			t.Errorf("%s's checks = %+v, want only the task pull's", name, got.Checks)
		}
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
		       ('example/dependency', 40, $1, 'input-merge', 'unrelated', 'main', 'open', ''),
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
	hidden := []PullReference{{"example/repo", 42}, {"example/dependency", 40}}
	if got := NewPullCut(hidden, observations, nil).Workflow(w.TaskWorkflow, nil); len(got.Tasks[0].DependencyInputs) != 1 {
		t.Fatalf("the input was cut although a visible pull holds its commit: %+v", got.Tasks[0])
	}
	cut := NewPullCut(append(hidden, PullReference{"example/dependency", 43}), observations, nil)
	got := cut.Workflow(w.TaskWorkflow, nil)
	if len(got.PullRequests) != 1 || len(got.Tasks[0].DependencyInputs) != 0 {
		t.Fatalf("joiner's identity was assigned to the task's own pull or input escaped the cut: %+v", got)
	}
}

func TestWorkflowPullCutCancelledArchiveUsesReleaseOwner(t *testing.T) {
	pull := PullReference{Repository: "example/hidden", Number: 73}
	w := &TaskWorkflow{TaskWorkflow: report.TaskWorkflow{
		Tasks: []report.TaskSlot{{Key: "default/removed", Cancelled: true,
			Archive: &report.TaskArchive{Repository: pull.Repository, Commit: "archived-commit", Tag: "archived-tag"}}},
		Attempts: []report.TaskAttempt{{ID: "released", TaskKey: "default/removed",
			Report: &report.Receipt{Facts: report.Facts{PullRequest: &report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number}}}}},
	}}
	cut := NewPullCut([]PullReference{pull}, w.AnswerPullObservations(), nil)
	if got := cut.Workflow(w.TaskWorkflow, nil); got.Tasks[0].Archive != nil {
		t.Fatalf("cancelled task disclosed its archive: %+v", got.Tasks[0].Archive)
	}
}

func TestWorkflowPullCutKeepsDefaultBranchHead(t *testing.T) {
	pool := storetest.Open(t).Pool
	seedIssues(t, pool, "AAA", seededIssue{"AAA-1", "todo", nil})
	_, err := pool.Exec(t.Context(), `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at) values ('example/repo', 'main', 'trunk-head', '{}', now())`)
	if err != nil {
		t.Fatal(err)
	}
	w := &TaskWorkflow{TaskWorkflow: report.TaskWorkflow{Issue: "AAA-1",
		PullRequests: []report.TaskPull{{Repository: "example/repo", Number: 91, Head: "trunk-head"}},
		Attempts:     []report.TaskAttempt{{Report: &report.Receipt{Facts: report.Facts{Commit: "trunk-head"}}}},
	}}
	observations, err := w.ReadAnswerPullObservations(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	cut := NewPullCut([]PullReference{{"example/repo", 91}}, observations, nil)
	got := cut.Workflow(w.TaskWorkflow, nil)
	if len(got.PullRequests) != 0 || got.Attempts[0].Report.Commit != "trunk-head" {
		t.Fatalf("default head was hidden with the PR: %+v", got)
	}
}

func TestWorkflowPullCutSourceDenialBeatsOwnDaemon(t *testing.T) {
	pull := PullReference{Repository: "example/hidden", Number: 85}
	opening := report.TaskPull{Repository: pull.Repository, Number: pull.Number, Head: "head"}
	observations := []PullCutObservation{{PullReference: pull, TaskBound: true, Commits: []string{"head"}, OpeningPull: &opening}}
	cut := NewPullCut([]PullReference{pull}, observations, nil).WithSourceHidden([]PullReference{pull}, observations).ForOwnDaemon()
	workflow := report.TaskWorkflow{PullRequests: []report.TaskPull{{Repository: pull.Repository, Number: pull.Number, Head: "head"}},
		OpeningGitHubReference: &report.OpeningGitHubReference{Repository: pull.Repository, Number: pull.Number, Kind: "pull_request"}}
	got := cut.Workflow(workflow, func(*report.TaskAttempt) bool { return true })
	if len(got.PullRequests) != 0 || got.OpeningGitHubReference == nil || *got.OpeningGitHubReference != (report.OpeningGitHubReference{Kind: "pull_request"}) {
		t.Fatalf("source denial gave the daemon an address: %+v", got)
	}
}

func TestWorkflowPullCutOpeningExceptionEndsWithFirstPlan(t *testing.T) {
	pull := PullReference{Repository: "example/hidden", Number: 86}
	opening := report.OpeningGitHubReference{Repository: pull.Repository, Number: pull.Number, Kind: "pull_request"}
	w := &TaskWorkflow{TaskWorkflow: report.TaskWorkflow{OpeningGitHubReference: &opening}}
	read := func(own bool) report.OpeningGitHubReference {
		t.Helper()
		cut := NewPullCut([]PullReference{pull}, w.AnswerPullObservations(), nil)
		if own {
			cut = cut.ForOwnDaemon()
		}
		got := cut.Workflow(w.TaskWorkflow, func(*report.TaskAttempt) bool { return own })
		if got.OpeningGitHubReference == nil {
			t.Fatal("the answer no longer says that GitHub opened the issue")
		}
		return *got.OpeningGitHubReference
	}
	bare := report.OpeningGitHubReference{Kind: "pull_request"}
	if got := read(true); got != opening {
		t.Fatalf("own daemon before the first plan got %+v, want %+v", got, opening)
	}
	if got := read(false); got != bare {
		t.Fatalf("another reader before the first plan got %+v, want %+v", got, bare)
	}
	w.Plan = &Plan{ID: "first", Tasks: []PlanTask{{ID: "work"}}}
	if got := read(true); got != bare {
		t.Fatalf("own daemon after the first plan got %+v, want %+v", got, bare)
	}
}

func TestWorkflowPullCutKeepsAnOlderDefaultStart(t *testing.T) {
	pull := PullReference{Repository: "example/repo", Number: 87}
	w := &TaskWorkflow{positionalSteps: []StepRead{{Step: Step{
		StartCommit: "older-default-head", EndCommit: "pull-head", PullRequest: &StepPullRequest{Repo: pull.Repository, Number: pull.Number},
	}}}}
	cut := NewPullCut([]PullReference{pull}, w.AnswerPullObservations(), nil)
	answer := cut.Receipt(report.Receipt{Facts: report.Facts{Commit: "older-default-head"}}, false)
	if answer.Commit != "older-default-head" {
		t.Fatalf("a positional input became private evidence of its later pull: %+v", answer)
	}
}

func TestTakeKeepsTheFullDependencyListAndItsReplay(t *testing.T) {
	pool := storetest.Open(t).Pool
	const issue, visibleIssue, hiddenIssue = "AAA-1", "AAA-2", "HHH-1"
	seedIssues(t, pool, "AAA", seededIssue{issue, "in_progress", nil}, seededIssue{visibleIssue, "todo", nil})
	seedIssues(t, pool, "HHH", seededIssue{hiddenIssue, "todo", nil})
	needs := []string{"dispatch://" + visibleIssue, "dispatch://" + hiddenIssue}
	task := PlanTask{ID: "work", Role: "implementer", Needs: &needs,
		QualifiedNeeds: []TaskNeed{{Reference: needs[0], Issue: visibleIssue}, {Reference: needs[1], Issue: hiddenIssue}}}
	plan := &Plan{Issue: issue, Tasks: []PlanTask{task}}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := SyncTaskPlan(t.Context(), tx, issue, nil, plan, nil); err != nil {
		t.Fatal(err)
	}
	var revision int64
	if err := tx.QueryRow(t.Context(), `select readiness_revision from workflow_task_slots where issue_key = $1 and task_key = $2`,
		issue, task.TaskKey()).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	var evidence string
	if err := tx.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, coalesce(max(seq), 0) + 1, 'pull_request.finalized', '{"kind":"user","id":"reader"}'::jsonb, '{}'::jsonb, false
		from events where issue_key = $1 returning id::text`, hiddenIssue).Scan(&evidence); err != nil {
		t.Fatal(err)
	}
	full := []TaskDependencyResult{{Issue: visibleIssue, Repository: "example/visible", Revision: "visible"},
		{Issue: hiddenIssue, Repository: "example/hidden", Revision: "hidden"},
		{Issue: visibleIssue, Repository: "example/hidden", Revision: "hidden-evidence", Evidence: evidence}}
	w := &TaskWorkflow{TaskWorkflow: report.TaskWorkflow{Issue: issue, Project: "AAA", Open: true,
		Tasks: []report.TaskSlot{{ID: task.ID, Key: task.TaskKey(), Ready: true, ReadinessRevision: revision, DependencyInputs: full}}},
		Plan: plan, byTaskKey: map[string]taskSlotState{task.TaskKey(): {}}, bySlug: map[string]int{task.ID: 0},
		byAttempt: map[string]taskAttemptState{}, dependencies: map[string]resolvedTaskDependencies{task.TaskKey(): {inputs: full, ready: true}}}
	team, request := uuid.NewString(), uuid.NewString()
	take := func(request string, sees func(project string) bool, inputs []TaskDependencyResult) (report.TaskGrant, bool, error) {
		t.Helper()
		visibility, err := w.TaskDependencyEvidenceVisibility(WithDependencyVisibility(t.Context(), func(project string, _ bool) bool { return sees(project) }), tx)
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithDependencyInputMatcher(t.Context(), func(full, sent []report.TaskDependencyResult, replay bool) bool {
			return PullCut{}.MatchesDependencyEcho(full, sent, replay, true, visibility.Visible)
		})
		return w.Take(ctx, tx, task.TaskKey(), "BBB", TaskTake{TeamRun: team, RequestID: request, ReadinessRevision: revision, DependencyInputs: inputs},
			TaskAuthority{}, func() error { return nil })
	}
	limited := func(project string) bool { return project != "HHH" }
	everything := func(string) bool { return true }
	answer := *w
	answer.Tasks = slices.Clone(w.Tasks)
	answerPlan := *w.Plan
	answerPlan.Tasks = slices.Clone(w.Plan.Tasks)
	answer.Plan = &answerPlan
	if err := answer.FilterTaskDependencyEvidence(WithDependencyVisibility(t.Context(), func(project string, _ bool) bool {
		return limited(project)
	}), tx); err != nil {
		t.Fatal(err)
	}
	echo := answer.Tasks[0].DependencyInputs
	if !reflect.DeepEqual(echo, full[:1]) {
		t.Fatalf("limited answer = %+v, want only %+v", echo, full[:1])
	}
	changed := full[0]
	changed.Revision = "changed"
	for name, inputs := range map[string][]TaskDependencyResult{"changed visible entry": {changed}, "omitted visible entry": nil} {
		if _, _, err := take(uuid.NewString(), limited, inputs); !errors.Is(err, ErrTaskStale) {
			t.Fatalf("%s: error %v, want %v", name, err, ErrTaskStale)
		}
	}
	if _, _, err := take(uuid.NewString(), everything, full[:1]); !errors.Is(err, ErrTaskStale) {
		t.Fatalf("a new take left out an entry its caller sees: error %v, want %v", err, ErrTaskStale)
	}
	grant, granted, err := take(request, limited, echo)
	if err != nil || !granted || grant.Attempt == "" {
		t.Fatalf("take without the hidden entry = %+v, changed %t, error %v", grant, granted, err)
	}
	var saved []TaskDependencyResult
	if err := tx.QueryRow(t.Context(), `select task->'dependency_inputs' from workflow_task_attempts where issue_key = $1 and id = $2`,
		issue, grant.Attempt).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved, full) {
		t.Fatalf("saved inputs = %+v, want the full list %+v", saved, full)
	}
	w.Tasks[0].Attempt = grant.Attempt
	w.addAttempt(TaskAttempt{ID: grant.Attempt, Task: task.ID, TaskKey: task.TaskKey(), TeamRun: team, TeamProject: "BBB",
		Definition: report.AttemptPlanTask{DependencyInputs: full}})
	if again, moved, err := take(request, everything, echo); err != nil || moved || again.Attempt != grant.Attempt {
		t.Fatalf("repeat after the entry became visible = %+v, changed %t, error %v", again, moved, err)
	}
	if again, moved, err := take(request, everything, full); err != nil || moved || again.Attempt != grant.Attempt {
		t.Fatalf("repeat with the saved full list = %+v, changed %t, error %v", again, moved, err)
	}
	if _, _, err := take(request, limited, []TaskDependencyResult{{Issue: "EEE-1"}}); !errors.Is(err, ErrTaskStale) {
		t.Fatalf("a repeat with an entry that was never saved: error %v, want %v", err, ErrTaskStale)
	}
}
