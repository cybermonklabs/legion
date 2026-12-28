package cireconcile

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

type listedWorkflow struct {
	run, suite int64
	path       string
	attempt    rerunAttempt
}

func (h *harness) workflowsListed(workflows ...listedWorkflow) {
	h.t.Helper()
	var checkRuns, suites, runs []object
	for _, w := range workflows {
		var jobs []object
		for _, job := range w.attempt.jobs {
			run := checkRun(job.id, job.name, "completed", job.conclusion, githubActionsApp, job.started)
			run["completed_at"], run["check_suite"] = job.ended, object{"id": w.suite}
			run["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", gitHubRepository, w.run, job.id)
			checkRuns = append(checkRuns, listsPulls(run, gitHubRepository, 7))
			jobs = append(jobs, object{
				"id": job.id, "name": job.name, "run_attempt": w.attempt.number, "status": "completed", "head_sha": headSHA,
				"check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", gitHubRepository, job.id),
			})
		}
		suite := checkSuite(w.suite, "completed", w.attempt.conclusion(), githubActionsApp, w.attempt.ended)
		suite["app"], suite["latest_check_runs_count"] = object{"id": githubActionsApp, "slug": "github-actions"}, len(w.attempt.jobs)
		suites = append(suites, listsPulls(suite, gitHubRepository, 7))
		runs = append(runs, workflowRun(w.run, w.suite, "pull_request", w.path, w.attempt.number, w.attempt.started))
		h.github.setRunJobs(gitHubRepository, w.run, jobs...)
	}
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read", "actions": "read"})
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRuns...)
	h.github.setCheckSuites(gitHubRepository, headSHA, suites...)
	h.github.setWorkflowRuns(gitHubRepository, headSHA, runs...)
}

func (h *harness) workflowDelivered(w listedWorkflow) {
	h.t.Helper()
	require := func(what string, err error) {
		h.t.Helper()
		if err != nil {
			h.t.Fatalf("record %s of run %d: %v", what, w.run, err)
		}
	}
	require("the start", h.listener.RecordSuiteEvent(h.ctx, contracts.SuiteEventObservation{
		Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, SuiteID: fmt.Sprint(w.suite),
		Event: "pull_request", Path: w.path, RunID: fmt.Sprint(w.run), Attempt: w.attempt.number, RunStartedAt: w.attempt.started,
	}))
	for _, job := range w.attempt.jobs {
		if job.copied {
			continue
		}
		require(job.name, h.listener.NoteJobAttempt(h.ctx, contracts.JobAttempt{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA, JobID: uint64(job.id), Attempt: w.attempt.number}))
		require(job.name, h.listener.Record(h.ctx, contracts.CIObservation{
			Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, AppID: contracts.GithubActionsAppID,
			CheckName: job.name, CheckRunID: uint64(job.id), SuiteID: fmt.Sprint(w.suite), Status: "completed", Conclusion: job.conclusion,
			URL:       fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", gitHubRepository, w.run, job.id),
			StartedAt: job.started, CompletedAt: job.ended, ObservedAt: job.ended,
		}))
	}
	require("the end", h.listener.RecordSuite(h.ctx, contracts.CIObservation{
		Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, SuiteID: fmt.Sprint(w.suite), AppID: contracts.GithubActionsAppID,
		Status: "completed", Conclusion: w.attempt.conclusion(), ObservedAt: w.attempt.ended, SuiteLatestRuns: len(w.attempt.jobs),
	}))
}

func TestTheEventOfARerunKeepsAFailureBesideAnotherWorkflowsJobOfItsName(t *testing.T) {
	t.Parallel()
	job := func(id int64, name, conclusion, started, ended string, copied bool) rerunJob {
		return rerunJob{name: name, id: id, conclusion: conclusion, started: "2026-11-05T02:" + started + ":00Z", ended: "2026-11-05T02:" + ended + ":00Z", copied: copied}
	}
	attempt := func(number int, started, ended string, jobs ...rerunJob) rerunAttempt {
		return rerunAttempt{number: number, started: "2026-11-05T02:" + started + ":00Z", ended: "2026-11-05T02:" + ended + ":00Z", jobs: jobs}
	}
	for _, verify := range []bool{true, false} {
		t.Run(fmt.Sprintf("verification %t", verify), func(t *testing.T) {
			t.Parallel()
			one := listedWorkflow{rerunRun, rerunSuite, rerunWorkflow, attempt(1, "30", "36", job(101, "build", "failure", "31", "33", false), job(102, "test", "failure", "31", "33", false))}
			two := listedWorkflow{rerunRun + 1, rerunSuite + 1, ".github/workflows/lint.yaml", attempt(1, "30", "36", job(111, "test", "failure", "31", "34", false))}
			h := newHarnessBeforeTheListener(t, verdictAppID)
			h.verify = verify
			h.startListener()
			h.pass()
			h.listHead()
			settlements := h.subscribe()
			h.workflowsListed(one, two)
			h.workflowDelivered(one)
			h.workflowDelivered(two)
			if _, _, published := h.rerunSettlement(settlements, rerunSettlesIn); !published {
				t.Fatal("the first attempts were not published")
			}
			one.attempt = attempt(2, "50", "56", job(201, "build", "success", "51", "55", false), job(202, "test", "failure", "31", "33", true))
			two.attempt = attempt(2, "50", "57", job(211, "test", "success", "51", "56", false))
			h.workflowsListed(one, two)
			h.workflowDelivered(one)
			h.workflowDelivered(two)
			both := func(a, b rerunAttempt) rerunAttempt {
				return rerunAttempt{jobs: append(append([]rerunJob{}, a.jobs...), b.jobs...)}
			}
			first := rerunAttempt{jobs: []rerunJob{job(101, "build", "failure", "31", "33", false), job(102, "test", "failure", "31", "33", false), job(111, "test", "failure", "31", "34", false)}}
			sum := h.wantRerunEvent(settlements, first, both(one.attempt, two.attempt), cistore.RunCounts{Passed: 2, Failed: 1}, []string{"test"})
			if sum.Passed.Count != 2 || sum.Failed.Count != 0 {
				t.Errorf("the groups by check name count %d passed and %d failed, want 2 and 0: they keep one run of a name, so only the runs and failing_checks show the kept failure", sum.Passed.Count, sum.Failed.Count)
			}
		})
	}
}
