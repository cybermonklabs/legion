package workflowstore

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A report that names no pull request takes the pull request of its task's branch (bindBranchPulls).
// The daemon keeps a task on the branch that the task's first launch in the plan got
// (packages/daemon/internal/taskbranch.Choose): a rename from a to alpha keeps legion/LEG-1.a, and a
// new task that takes the id a after the rename gets the branch of its key. So the renamed task's
// report binds the pull request of legion/LEG-1.a, and a report that bound it keeps it after the new
// task a starts. The new task's own report takes no pull request of the old task's branch. The
// control is the task before the rename.
func TestAReportThatNamesNoPullRequestBindsTheBranchThatItsTaskGotFirst(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const issue, repository, head, pull = "LEG-1", "acme/widgets", "0123456789abcdef0123456789abcdef01234567", 70
	seedIssues(t, pool, "LEG", seededIssue{issue, "todo", nil})
	if _, err := pool.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
		values ($1, $2, $3, 'legion/LEG-1.a', 'main', 'open', $4, now(), now())`, repository, pull, head, issue); err != nil {
		t.Fatalf("store the pull request of legion/LEG-1.a: %v", err)
	}
	reported := time.Now()
	attempt := func(id, task, key string, launched, reports bool) TaskAttempt {
		a := TaskAttempt{ID: id, Task: task, TaskKey: key, PlanID: "plan",
			Definition: report.AttemptPlanTask{ID: task, Role: "implementer"}}
		if launched {
			a.Launches = []report.AttemptLaunch{{Number: 1, Placement: &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: repository}}}
		}
		if reports {
			a.Report = &report.Receipt{ID: "report-" + id, Launch: 1, ReceivedAt: &reported, Facts: report.Facts{Summary: "Done", Commit: head}}
		}
		return a
	}
	const key, added = "default/a", "default/a-added"
	for _, row := range []struct {
		name     string
		attempts []TaskAttempt
		want     map[string]int
	}{
		{name: "control: task a reports", attempts: []TaskAttempt{attempt("first", "a", key, true, true)},
			want: map[string]int{"first": pull}},
		{name: "a renamed to alpha: its second attempt reports", attempts: []TaskAttempt{
			attempt("first", "a", key, true, false), attempt("renamed", "alpha", key, true, true)},
			want: map[string]int{"renamed": pull}},
		{name: "a renamed; a new task a is in the plan, not started", attempts: []TaskAttempt{
			attempt("first", "a", key, true, true), attempt("renamed", "alpha", key, true, true), attempt("new-a", "a", added, false, false)},
			want: map[string]int{"first": pull, "renamed": pull}},
		{name: "a renamed; the new task a started and reported", attempts: []TaskAttempt{
			attempt("first", "a", key, true, true), attempt("renamed", "alpha", key, true, true), attempt("new-a", "a", added, true, true)},
			want: map[string]int{"first": pull, "renamed": pull, "new-a": 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := &TaskWorkflow{byAttempt: map[string]taskAttemptState{}}
			w.Issue = issue
			w.Attempts = row.attempts
			var subjects []*TaskAttempt
			for i := range w.Attempts {
				w.byAttempt[w.Attempts[i].ID] = taskAttemptState{index: i}
				subjects = append(subjects, &w.Attempts[i])
			}
			if err := w.bindBranchPulls(t.Context(), pool, subjects); err != nil {
				t.Fatal(err)
			}
			for id, want := range row.want {
				got := 0
				if bound := w.Attempt(id).BranchPull; bound != nil {
					got = bound.Number
				}
				if got != want {
					t.Errorf("the report of attempt %s takes pull request %d, want %d", id, got, want)
				}
			}
		})
	}
}
