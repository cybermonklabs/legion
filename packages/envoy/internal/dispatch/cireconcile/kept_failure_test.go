package cireconcile

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

type listedWorkflow struct {
	run, suite int64
	path       string
	attempt    rerunAttempt
	unended    int64
	untold     bool
}

func jobAt(id int64, name, conclusion, started, ended string, copied bool) rerunJob {
	return rerunJob{name: name, id: id, conclusion: conclusion, started: "2026-11-05T02:" + started + ":00Z", ended: "2026-11-05T02:" + ended + ":00Z", copied: copied}
}

func attemptAt(number int, started, ended string, jobs ...rerunJob) rerunAttempt {
	return rerunAttempt{number: number, started: "2026-11-05T02:" + started + ":00Z", ended: "2026-11-05T02:" + ended + ":00Z", jobs: jobs}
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
		listed := workflowRun(w.run, w.suite, "pull_request", w.path, w.attempt.number, w.attempt.started)
		listed["updated_at"] = w.attempt.ended
		runs = append(runs, listed)
		h.github.setRunJobs(gitHubRepository, w.run, jobs...)
	}
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read", "actions": "read"})
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRuns...)
	h.github.setCheckSuites(gitHubRepository, headSHA, suites...)
	h.github.setWorkflowRuns(gitHubRepository, headSHA, runs...)
}

func startOfWorkflow(w listedWorkflow) contracts.SuiteEventObservation {
	return contracts.SuiteEventObservation{
		Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, SuiteID: fmt.Sprint(w.suite),
		Event: "pull_request", Path: w.path, RunID: fmt.Sprint(w.run), Attempt: w.attempt.number, RunStartedAt: w.attempt.started,
	}
}

func errorOf(_ cirecord.Decision, err error) error { return err }

func (h *harness) workflowDelivered(w listedWorkflow) {
	h.t.Helper()
	require := func(what string, err error) {
		h.t.Helper()
		if err != nil {
			h.t.Fatalf("record %s of run %d: %v", what, w.run, err)
		}
	}
	run := startOfWorkflow(w)
	if !w.untold {
		require("the start", errorOf(h.listener.RecordSuiteEvent(h.ctx, run)))
	}
	for _, job := range w.attempt.jobs {
		if job.copied {
			continue
		}
		if !w.untold {
			require(job.name, errorOf(h.listener.NoteJobAttempt(h.ctx, contracts.JobAttempt{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA, JobID: uint64(job.id), Attempt: w.attempt.number})))
		}
		run := contracts.CIObservation{
			Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, AppID: contracts.GithubActionsAppID,
			CheckName: job.name, CheckRunID: uint64(job.id), SuiteID: fmt.Sprint(w.suite), Status: "in_progress",
			URL:       fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", gitHubRepository, w.run, job.id),
			StartedAt: job.started, ObservedAt: job.started,
		}
		if job.id != w.unended {
			run.Status, run.Conclusion, run.CompletedAt, run.ObservedAt = "completed", job.conclusion, job.ended, job.ended
		}
		require(job.name, errorOf(h.listener.Record(h.ctx, run)))
	}
	require("the end", errorOf(h.listener.RecordSuite(h.ctx, contracts.CIObservation{
		Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, SuiteID: fmt.Sprint(w.suite), AppID: contracts.GithubActionsAppID,
		Status: "completed", Conclusion: w.attempt.conclusion(), ObservedAt: w.attempt.ended, SuiteLatestRuns: len(w.attempt.jobs),
	})))
	if !w.untold {
		run.RunEndedAt = w.attempt.ended
		require("the end of the run", errorOf(h.listener.RecordSuiteEvent(h.ctx, run)))
	}
}

func TestTheEventOfARerunKeepsAFailureBesideAnotherWorkflowsJobOfItsName(t *testing.T) {
	t.Parallel()
	for _, verify := range []bool{true, false} {
		t.Run(fmt.Sprintf("verification %t", verify), func(t *testing.T) {
			t.Parallel()
			one := listedWorkflow{run: rerunRun, suite: rerunSuite, path: rerunWorkflow, attempt: attemptAt(1, "30", "36", jobAt(101, "build", "failure", "31", "33", false), jobAt(102, "test", "failure", "31", "33", false))}
			two := listedWorkflow{run: rerunRun + 1, suite: rerunSuite + 1, path: ".github/workflows/lint.yaml", attempt: attemptAt(1, "30", "36", jobAt(111, "test", "failure", "31", "34", false))}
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
			one.attempt = attemptAt(2, "50", "56", jobAt(201, "build", "success", "51", "55", false), jobAt(202, "test", "failure", "31", "33", true))
			two.attempt = attemptAt(2, "50", "57", jobAt(211, "test", "success", "51", "56", false))
			h.workflowsListed(one, two)
			h.workflowDelivered(one)
			h.workflowDelivered(two)
			sum, _, published := h.rerunSettlement(settlements, rerunSettlesIn)
			if !published {
				t.Fatal("the re-runs were not published")
			}
			if want := (cistore.RunCounts{Passed: 2, Failed: 1}); sum.RunCounts == nil || *sum.RunCounts != want {
				t.Fatalf("the event counts runs %+v, want %+v: the failure that the re-run kept stands beside the other workflow's green job of its name", sum.RunCounts, want)
			}
			for _, run := range sum.CheckRunDetails {
				if failed := run.Conclusion == "failure"; failed != (run.ID == 202) {
					t.Fatalf("the event lists run %d as %q, want run 202 alone failed", run.ID, run.Conclusion)
				}
			}
		})
	}
}

func TestTwoWorkflowsRerunInPartSettleWhereAnEarlierJobsEndWasLost(t *testing.T) {
	t.Parallel()
	for _, verify := range []bool{true, false} {
		t.Run(fmt.Sprintf("verification %t", verify), func(t *testing.T) {
			t.Parallel()
			ci := listedWorkflow{run: rerunRun, suite: rerunSuite, path: rerunWorkflow, attempt: attemptAt(1, "30", "36", jobAt(101, "build", "success", "31", "33", false), jobAt(102, "test", "failure", "31", "33", false))}
			deploy := listedWorkflow{run: rerunRun + 1, suite: rerunSuite + 1, path: ".github/workflows/deploy.yaml", unended: 401,
				attempt: attemptAt(1, "30", "36", jobAt(401, "pack", "success", "31", "35", false), jobAt(402, "deploy", "failure", "31", "35", false))}
			h := newHarnessBeforeTheListener(t, verdictAppID)
			h.verify = verify
			h.startListener()
			h.pass()
			h.listHead()
			settlements := h.subscribe()
			h.workflowDelivered(ci)
			h.workflowDelivered(deploy)
			ci.attempt = attemptAt(2, "50", "56", jobAt(201, "build", "success", "31", "33", true), jobAt(202, "test", "success", "51", "55", false))
			deploy.attempt = attemptAt(2, "50", "57", jobAt(501, "pack", "success", "31", "35", true), jobAt(502, "deploy", "failure", "51", "56", false))
			h.workflowsListed(ci, deploy)
			h.workflowDelivered(ci)
			h.workflowDelivered(deploy)
			sum, _, published := h.rerunSettlement(settlements, rerunSettlesIn)
			if want := (cistore.RunCounts{Passed: 3, Failed: 1}); !published || sum.RunCounts == nil || *sum.RunCounts != want {
				t.Fatalf("published %t, counting %+v; want %+v once the read placed the jobs that both re-runs kept", published, sum.RunCounts, want)
			}
		})
	}
}

func TestAPassOfAnotherWorkflowRunHidesNoFailureOfARerunThatNothingTold(t *testing.T) {
	t.Parallel()
	for _, verify := range []bool{true, false} {
		t.Run(fmt.Sprintf("verification %t", verify), func(t *testing.T) {
			t.Parallel()
			older := listedWorkflow{run: rerunRun, suite: rerunSuite, path: rerunWorkflow, attempt: attemptAt(1, "10", "13", jobAt(101, "test", "failure", "11", "13", false))}
			newer := listedWorkflow{run: rerunRun + 1, suite: rerunSuite + 1, path: rerunWorkflow, attempt: attemptAt(1, "15", "42", jobAt(201, "test", "success", "40", "42", false))}
			h := newHarnessBeforeTheListener(t, verdictAppID)
			h.verify = verify
			h.startListener()
			h.pass()
			h.listHead()
			settlements := h.subscribe()
			h.workflowDelivered(older)
			older.attempt, older.untold = attemptAt(2, "20", "23", jobAt(102, "test", "failure", "21", "23", false)), true
			h.workflowDelivered(older)
			h.workflowDelivered(newer)
			h.workflowsListed(older, newer)
			told := cistore.RunCounts{Passed: 1, Failed: 1}
			if !verify {
				sum, _, published := h.rerunSettlement(settlements, rerunSettlesIn)
				if want := (cistore.RunCounts{Passed: 1, Failed: 2}); !published || sum.RunCounts == nil || *sum.RunCounts != want {
					t.Fatalf("published %t, counting %+v with %v replaced; want %+v while nothing told of the older run's second attempt", published, sum.RunCounts, sum.SupersededRunIDs, want)
				}
				h.askWholeRead(fakePull{number: 7, sha: headSHA})
				h.pass()
			}
			sum, _, published := h.rerunSettlement(settlements, rerunSettlesIn)
			if !published || sum.RunCounts == nil || *sum.RunCounts != told {
				t.Fatalf("published %t, counting %+v with %v replaced; want %+v once a read brought the second attempt", published, sum.RunCounts, sum.SupersededRunIDs, told)
			}
		})
	}
}

func TestAReadEndsTheWaitForAWorkflowWithNoJobWhoseEndWasLost(t *testing.T) {
	t.Parallel()
	for _, verify := range []bool{true, false} {
		t.Run(fmt.Sprintf("verification %t", verify), func(t *testing.T) {
			t.Parallel()
			ci := listedWorkflow{run: rerunRun, suite: rerunSuite, path: rerunWorkflow, attempt: attemptAt(1, "30", "36", jobAt(101, "test", "success", "31", "33", false))}
			h := newHarnessBeforeTheListener(t, verdictAppID)
			h.verify = verify
			h.startListener()
			h.pass()
			h.listHead()
			settlements := h.subscribe()
			h.workflowsListed(ci)
			ended := workflowRun(rerunRun, rerunSuite, "pull_request", rerunWorkflow, 1, "2026-11-05T02:30:00Z")
			ended["updated_at"] = "2026-11-05T02:36:00Z"
			cancelled := workflowRun(rerunRun+1, rerunSuite+1, "pull_request", ".github/workflows/lint.yaml", 1, "2026-11-05T02:30:00Z")
			cancelled["conclusion"], cancelled["updated_at"] = "cancelled", "2026-11-05T02:32:00Z"
			h.github.setWorkflowRuns(gitHubRepository, headSHA, ended, cancelled)
			if _, err := h.listener.RecordSuiteEvent(h.ctx, startOfWorkflow(listedWorkflow{run: rerunRun + 1, suite: rerunSuite + 1, path: ".github/workflows/lint.yaml", attempt: attemptAt(1, "30", "32")})); err != nil {
				t.Fatal(err)
			}
			h.workflowDelivered(ci)
			h.wantRerunHeld(settlements, 9*time.Minute)
			sum, _, published := h.rerunSettlement(settlements, 6*time.Minute)
			if want := (cistore.RunCounts{Passed: 1}); !published || sum.RunCounts == nil || *sum.RunCounts != want {
				t.Fatalf("published %t, counting %+v; want %+v once the read brought the end of the workflow with no job", published, sum.RunCounts, want)
			}
		})
	}
}

func TestAReadThatFailsOnceStillBringsTheStartThatAnEventPastItsBoundWaitsFor(t *testing.T) {
	t.Parallel()
	const replaced = 125
	for _, verify := range []bool{true, false} {
		t.Run(fmt.Sprintf("verification %t", verify), func(t *testing.T) {
			t.Parallel()
			at := func(i, minute int) string {
				return time.Date(2026, 11, 4, 0, 10*i+minute, 0, 0, time.UTC).Format(time.RFC3339)
			}
			workflows := make([]listedWorkflow, replaced+1)
			for i := range workflows {
				job := rerunJob{name: strings.Repeat(`"`, 2048), id: int64(1000 + i), conclusion: "success", started: at(i, 1), ended: at(i, 5)}
				if i == replaced {
					job.conclusion = "failure"
				}
				workflows[i] = listedWorkflow{run: int64(rerunRun + i), suite: int64(rerunSuite + i), path: rerunWorkflow,
					attempt: rerunAttempt{number: 1, started: at(i, 0), ended: at(i, 6), jobs: []rerunJob{job}}}
			}
			h := newHarnessBeforeTheListener(t, verdictAppID)
			h.verify = verify
			h.startListener()
			h.pass()
			h.listHead()
			settlements := h.subscribe()
			h.workflowsListed(workflows[:replaced]...)
			h.workflowDelivered(workflows[0])
			h.askWholeRead(fakePull{number: 7, sha: headSHA})
			h.pass()
			if sum, _, published := h.rerunSettlement(settlements, rerunSettlesIn); !published || *sum.RunCounts != (cistore.RunCounts{Passed: 1}) {
				t.Fatalf("published %t, counting %+v; want the newest of %d runs of one name", published, sum.RunCounts, replaced)
			}

			workflows[replaced].untold = true
			h.workflowsListed(workflows...)
			h.workflowDelivered(workflows[replaced])
			h.github.failNext(workflowRunsPath)
			sum, _, published := h.rerunSettlement(settlements, time.Hour)
			if want := (cistore.RunCounts{Failed: 1}); !published || sum.RunCounts == nil || *sum.RunCounts != want || len(sum.SupersededRunIDs) != replaced {
				t.Fatalf("published %t, counting %+v with %d runs replaced; want %+v with %d replaced once a read brought the start", published, sum.RunCounts, len(sum.SupersededRunIDs), want, replaced)
			}
			if refused := strings.Count(h.loopLogs.String(), "checks settlement refused"); refused != 1 {
				t.Fatalf("the listener refused the event %d times, want once while the start was missing", refused)
			}
		})
	}
}

func TestAReadConfirmsAReplacementBetweenWorkflowRunsBeforeTheEvent(t *testing.T) {
	t.Parallel()
	h := newHarnessBeforeTheListener(t, verdictAppID)
	h.verify = true
	h.startListener()
	h.pass()
	h.listHead()
	settlements := h.subscribe()
	older := listedWorkflow{run: rerunRun, suite: rerunSuite, path: rerunWorkflow, attempt: attemptAt(1, "10", "13")}
	newer := listedWorkflow{run: rerunRun + 1, suite: rerunSuite + 1, path: rerunWorkflow, attempt: attemptAt(1, "15", "42", jobAt(201, "test", "success", "40", "42", false))}
	if _, err := h.listener.RecordSuiteEvent(h.ctx, startOfWorkflow(older)); err != nil {
		t.Fatal(err)
	}
	older.attempt, older.untold = attemptAt(2, "20", "23", jobAt(102, "test", "failure", "21", "23", false)), true
	h.workflowDelivered(older)
	h.workflowDelivered(newer)
	h.workflowsListed(older, newer)
	sum, _, published := h.rerunSettlement(settlements, rerunSettlesIn)
	if want := (cistore.RunCounts{Passed: 1, Failed: 1}); !published || sum.RunCounts == nil || *sum.RunCounts != want {
		t.Fatalf("published %t, counting %+v with %v replaced; want %+v, since the older run started again after the newer one", published, sum.RunCounts, sum.SupersededRunIDs, want)
	}
}
