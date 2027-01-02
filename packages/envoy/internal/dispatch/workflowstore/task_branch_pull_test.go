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
// launches count in the order Dispatch confirmed them, so an attempt taken with the id a before the
// rename that launches after the new task a gets the branch of its key, and the new task gets
// legion/LEG-1.a; a launch confirmed before Dispatch kept the time counts first. A tester with the
// id a holds no branch, as the daemon names none for it. The control is the task before the rename.
// No report takes a pull request while nobody knows for its present commit whose branch it is.
func TestAReportThatNamesNoPullRequestBindsTheBranchThatItsTaskGotFirst(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const issue, repository, head, pull = "LEG-1", "acme/widgets", "0123456789abcdef0123456789abcdef01234567", 70
	seedIssues(t, pool, "LEG", seededIssue{issue, "todo", nil})
	if _, err := pool.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, pull_repository_id, pull_request_id)
		values ($1, $2, $3, 'legion/LEG-1.a', 'main', 'open', $4, now(), now(), 7, 1)`, repository, pull, head, issue); err != nil {
		t.Fatalf("store the pull request of legion/LEG-1.a: %v", err)
	}
	storetest.StoreHeadRepository(t, pool, repository, pull, repository)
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
	confirmed := func(a TaskAttempt, after time.Duration) TaskAttempt {
		at := reported.Add(after)
		a.Launches[0].ConfirmedAt = &at
		return a
	}
	tester := attempt("tester", "a", "default/check", true, false)
	tester.Definition.Role = "tester"
	const key, added = "default/a", "default/a-added"
	for _, row := range []struct {
		name     string
		attempts []TaskAttempt
		want     map[string]int
		known    string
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
		{name: "a taken with the id a before its rename launches after the new task a", attempts: []TaskAttempt{
			confirmed(attempt("waiting", "a", key, true, true), 2*time.Minute), confirmed(attempt("new-a", "a", added, true, true), time.Minute)},
			want: map[string]int{"waiting": 0, "new-a": pull}},
		{name: "a launch with no time came before one with a time", attempts: []TaskAttempt{
			confirmed(attempt("new-a", "a", added, true, true), time.Minute), attempt("first", "a", key, true, true)},
			want: map[string]int{"first": pull, "new-a": 0}},
		{name: "a tester with the id a launched first", attempts: []TaskAttempt{tester, attempt("first", "a", key, true, true)},
			want: map[string]int{"first": pull}},
		{name: "an answer without GitHub's ids says that the branch is in the repository", attempts: []TaskAttempt{attempt("first", "a", key, true, true)},
			want: map[string]int{"first": pull}, known: `verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null`},
		{name: "the branch was in another repository at the commit before", attempts: []TaskAttempt{attempt("first", "a", key, true, true)},
			want: map[string]int{"first": 0}, known: `verified_head_repository = 'fork/widgets', verified_repository_head_sha = 'before'`},
		{name: "nobody knows the repository of the branch", attempts: []TaskAttempt{attempt("first", "a", key, true, true)},
			want: map[string]int{"first": 0}, known: `verified_head_repository = null, verified_repository_head_sha = null, verified_repository_event_at = null`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.known != "" {
				if _, err := pool.Exec(t.Context(), `update pull_request_heads set `+row.known+` where repo = $1 and number = $2`, repository, pull); err != nil {
					t.Fatalf("store what is known of the branch: %v", err)
				}
			}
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

func TestAReportAtACommitThatAPushReplacedBindsThePullRequestOfItsBranch(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const issue, repository, reported, pushed, pull = "LEG-1", "acme/widgets", "0123456789abcdef0123456789abcdef01234567", "1123456789abcdef0123456789abcdef01234567", 70
	seedIssues(t, pool, "LEG", seededIssue{issue, "todo", nil})
	if _, err := pool.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
		values ($1, $2, $3, 'legion/LEG-1.a', 'main', 'open', $4, now(), now())`, repository, pull, pushed, issue); err != nil {
		t.Fatalf("store the pull request at the pushed commit: %v", err)
	}
	requireBound := func(when string, want int) {
		t.Helper()
		at := time.Now()
		attempt := TaskAttempt{ID: "first", Task: "a", TaskKey: "default/a", PlanID: "plan", Definition: report.AttemptPlanTask{ID: "a", Role: "implementer"},
			Launches: []report.AttemptLaunch{{Number: 1, Placement: &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: repository}}},
			Report:   &report.Receipt{ID: "report-first", Launch: 1, ReceivedAt: &at, Facts: report.Facts{Summary: "Done", Commit: reported}}}
		w := &TaskWorkflow{byAttempt: map[string]taskAttemptState{"first": {index: 0}}}
		w.Issue, w.Attempts = issue, []TaskAttempt{attempt}
		if err := w.bindBranchPulls(t.Context(), pool, []*TaskAttempt{&w.Attempts[0]}); err != nil {
			t.Fatal(err)
		}
		got := 0
		if bound := w.Attempt("first").BranchPull; bound != nil {
			got = bound.Number
		}
		if got != want {
			t.Errorf("%s, the report takes pull request %d, want %d", when, got, want)
		}
	}
	requireBound("with no push from the reported commit on record", 0)
	if _, err := pool.Exec(t.Context(), `select pull_request_commit_left($1, $2, $3, now(), now())`, repository, pull, reported); err != nil {
		t.Fatalf("record the push that replaced the reported commit: %v", err)
	}
	requireBound("once a push replaced the reported commit", pull)
}
