package contracts

import "testing"

// A workflow_job delivery says which attempt of its workflow run its job ran in, at every action:
// each recorded delivery, queued to completed, maps to its job's id and attempt, and the completed
// one to its head commit and repository too. A delivery of another event, or one that names no job
// id, no attempt or no head, maps to nothing.
func TestAWorkflowJobDeliveryPlacesItsJobInItsAttempt(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"queued", "waiting", "in_progress", "completed"} {
		_, body := recordedWorkflowJob(t, action)
		if got, ok := GithubJobAttempt(GithubWorkflowJob, body); !ok || got.JobID != 1000001 || got.Attempt != 1 {
			t.Errorf("%s: GithubJobAttempt = %+v, %t; want job 1000001 in attempt 1", action, got, ok)
		}
	}
	want := JobAttempt{Owner: "scrubbed-login-2", Repo: "Hello-World", SHA: "3484a3fb816e0859fd6e1cea078d76385ff50625", RunID: "456", JobID: 1000001, Attempt: 1}
	_, completed := recordedWorkflowJob(t, "completed")
	completed[GithubWorkflowJob].(map[string]any)["run_id"] = float64(456)
	if got, ok := GithubJobAttempt(GithubWorkflowJob, completed); !ok || got != want {
		t.Errorf("completed: GithubJobAttempt = %+v, %t; want %+v", got, ok, want)
	}
	_, rerun := recordedWorkflowJob(t, "completed")
	rerun[GithubWorkflowJob].(map[string]any)["run_attempt"] = float64(3)
	if got, ok := GithubJobAttempt(GithubWorkflowJob, rerun); !ok || got.Attempt != 3 {
		t.Errorf("a re-run's job: GithubJobAttempt = %+v, %t; want attempt 3", got, ok)
	}
	for _, field := range []string{"id", "run_attempt", "head_sha"} {
		_, body := recordedWorkflowJob(t, "completed")
		delete(body[GithubWorkflowJob].(map[string]any), field)
		if got, ok := GithubJobAttempt(GithubWorkflowJob, body); ok {
			t.Errorf("a job with no %s: GithubJobAttempt = %+v, want nothing", field, got)
		}
	}
	_, body := recordedWorkflowJob(t, "completed")
	if got, ok := GithubJobAttempt(GithubWorkflowRun, body); ok {
		t.Errorf("a workflow_run: GithubJobAttempt = %+v, want nothing", got)
	}
}
