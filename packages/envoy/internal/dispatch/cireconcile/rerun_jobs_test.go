package cireconcile

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	rerunSuite     = 23201
	rerunRun       = 48668130
	rerunWorkflow  = ".github/workflows/ci.yaml"
	rerunSettlesIn = 90 * time.Second
	rerunJobsPath  = "/repos/" + gitHubRepository + "/actions/runs/48668130/jobs"
)

type rerunJob struct {
	name           string
	id             int64
	conclusion     string
	started, ended string
	copied         bool
	noteLost       bool
	runLost        bool
	unlisted       bool
}

type rerunAttempt struct {
	number         int
	started, ended string
	jobs           []rerunJob
	runLost        bool
	endLost        bool
}

func rerunFirst() rerunAttempt {
	return rerunAttempt{number: 1, started: "2026-11-05T02:30:00Z", ended: "2026-11-05T02:36:00Z", jobs: []rerunJob{
		{name: "build", id: 101, conclusion: "success", started: "2026-11-05T02:31:00Z", ended: "2026-11-05T02:34:00Z"},
		{name: "docs", id: 102, conclusion: "skipped", started: "2026-11-05T02:31:00Z", ended: "2026-11-05T02:31:00Z"},
		{name: "deploy", id: 103, conclusion: "skipped", started: "2026-11-05T02:35:00Z", ended: "2026-11-05T02:35:00Z"},
		{name: "test", id: 104, conclusion: "failure", started: "2026-11-05T02:31:00Z", ended: "2026-11-05T02:35:00Z"},
	}}
}

func rerunFailedJobs(conclusion string) rerunAttempt {
	return rerunAttempt{number: 2, started: "2026-11-05T02:50:00Z", ended: "2026-11-05T02:56:00Z", jobs: []rerunJob{
		{name: "build", id: 201, conclusion: "success", started: "2026-11-05T02:31:00Z", ended: "2026-11-05T02:34:00Z", copied: true},
		{name: "docs", id: 202, conclusion: "skipped", started: "2026-11-05T02:50:01Z", ended: "2026-11-05T02:31:00Z", copied: true},
		{name: "deploy", id: 203, conclusion: "skipped", started: "2026-11-05T02:50:01Z", ended: "2026-11-05T02:50:01Z"},
		{name: "test", id: 204, conclusion: conclusion, started: "2026-11-05T02:51:00Z", ended: "2026-11-05T02:55:00Z"},
	}}
}

func rerunAllJobs(conclusion string) rerunAttempt {
	attempt := rerunFailedJobs(conclusion)
	for i := range attempt.jobs {
		if attempt.jobs[i].copied {
			attempt.jobs[i].copied = false
			attempt.jobs[i].started, attempt.jobs[i].ended = "2026-11-05T02:51:00Z", "2026-11-05T02:54:00Z"
		}
	}
	return attempt
}

func (a rerunAttempt) but(name string, change func(*rerunJob)) rerunAttempt {
	for i := range a.jobs {
		if a.jobs[i].name == name {
			change(&a.jobs[i])
		}
	}
	return a
}

func (a rerunAttempt) withoutRun() rerunAttempt {
	a.runLost, a.endLost = true, true
	return a
}

func (a rerunAttempt) withoutEnd() rerunAttempt {
	a.endLost = true
	return a
}

func (a rerunAttempt) jobsLost() rerunAttempt {
	a.jobs = slices.Clone(a.jobs)
	for i := range a.jobs {
		a.jobs[i].noteLost, a.jobs[i].runLost = true, true
	}
	return a
}

func (a rerunAttempt) withMoreJobs(n int, copied bool) rerunAttempt {
	for i := range n {
		a.jobs = append(a.jobs, rerunJob{
			name: fmt.Sprintf("shard %d", i+1), id: int64(1000*a.number + i), conclusion: "success",
			started: "2026-11-05T02:31:00Z", ended: "2026-11-05T02:34:00Z", copied: copied,
		})
	}
	return a
}

func (a rerunAttempt) withTester(copied bool) rerunAttempt {
	a.jobs = append(a.jobs, rerunJob{
		name: "tester", id: int64(100*a.number + 5), conclusion: "success",
		started: "2026-11-05T02:31:00Z", ended: "2026-11-05T02:34:00Z", copied: copied,
	})
	return a
}

func (a rerunAttempt) conclusion() string {
	conclusion := "success"
	for _, job := range a.jobs {
		switch job.conclusion {
		case "failure":
			return "failure"
		case "cancelled":
			conclusion = "cancelled"
		}
	}
	return conclusion
}

func rerunOf(a rerunAttempt) listedWorkflow {
	return listedWorkflow{run: rerunRun, suite: rerunSuite, path: rerunWorkflow, attempt: a}
}

func (h *harness) rerunListed(a rerunAttempt, earlier ...rerunAttempt) {
	h.t.Helper()
	runs, suite, listed, jobs := workflowListing(rerunOf(a), earlier...)
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read", "actions": "read"})
	h.github.setCheckRuns(gitHubRepository, headSHA, runs...)
	h.github.setCheckSuites(gitHubRepository, headSHA, suite)
	h.github.setWorkflowRuns(gitHubRepository, headSHA, listed)
	h.github.setRunJobs(gitHubRepository, rerunRun, jobs...)
}

func workflowListing(w listedWorkflow, earlier ...rerunAttempt) (runs []object, suite, listed object, jobs []object) {
	a := w.attempt
	for i, listed := range append(slices.Clone(earlier), a) {
		for _, job := range listed.jobs {
			url := fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", gitHubRepository, w.run, job.id)
			status := "completed"
			if job.ended == "" {
				status = "in_progress"
			}
			run := checkRun(job.id, job.name, status, job.conclusion, githubActionsApp, job.started)
			run["completed_at"], run["html_url"], run["check_suite"] = job.ended, url, object{"id": w.suite}
			if job.ended == "" {
				delete(run, "completed_at")
				delete(run, "conclusion")
			}
			runs = append(runs, listsPulls(run, gitHubRepository, 7))
			if job.unlisted || i < len(earlier) {
				continue
			}
			jobs = append(jobs, object{
				"id": job.id, "name": job.name, "run_attempt": a.number, "status": status, "head_sha": headSHA,
				"check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", gitHubRepository, job.id),
			})
		}
	}
	status := "completed"
	if a.ended == "" {
		status = "in_progress"
	}
	suite = checkSuite(w.suite, status, a.conclusion(), githubActionsApp, a.ended)
	suite["app"] = object{"id": githubActionsApp, "slug": "github-actions"}
	suite["latest_check_runs_count"] = len(a.jobs)
	if a.ended == "" {
		delete(suite, "conclusion")
		suite["updated_at"] = a.started
	}
	listed = workflowRun(w.run, w.suite, "pull_request", w.path, a.number, a.started)
	listed["status"], listed["updated_at"] = status, suite["updated_at"]
	return runs, listsPulls(suite, gitHubRepository, 7), listed, jobs
}

func (h *harness) rerunDelivered(a rerunAttempt) {
	h.t.Helper()
	h.workflowDelivered(rerunOf(a))
}

func (h *harness) workflowDelivered(w listedWorkflow) {
	h.t.Helper()
	a := w.attempt
	fold := func(what string, err error) {
		h.t.Helper()
		if err != nil {
			h.t.Fatalf("record %s of attempt %d of run %d: %v", what, a.number, w.run, err)
		}
	}
	run := startOfWorkflow(w)
	if !a.runLost {
		_, err := h.listener.RecordSuiteEvent(h.ctx, run)
		fold("the start", err)
	}
	for _, job := range a.jobs {
		if !job.copied {
			h.jobDelivered(w, job)
		}
	}
	if a.ended == "" {
		return
	}
	_, err := h.listener.RecordSuite(h.ctx, contracts.CIObservation{
		Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, SuiteID: fmt.Sprint(w.suite), AppID: contracts.GithubActionsAppID,
		Status: "completed", Conclusion: a.conclusion(), ObservedAt: a.ended, SuiteLatestRuns: len(a.jobs),
	})
	fold("the end", err)
	if run.RunEndedAt = a.ended; !a.endLost {
		_, err := h.listener.RecordSuiteEvent(h.ctx, run)
		fold("the end of the workflow run", err)
	}
}

func (h *harness) jobDelivered(w listedWorkflow, job rerunJob) {
	h.t.Helper()
	attempt := w.attempt.number
	if !job.noteLost {
		if _, err := h.listener.NoteJobAttempt(h.ctx, contracts.JobAttempt{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA, JobID: uint64(job.id), Attempt: attempt}); err != nil {
			h.t.Fatalf("note %s in attempt %d of run %d: %v", job.name, attempt, w.run, err)
		}
	}
	if job.runLost {
		return
	}
	observation := contracts.CIObservation{
		Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, AppID: contracts.GithubActionsAppID,
		CheckName: job.name, CheckRunID: uint64(job.id), SuiteID: fmt.Sprint(w.suite),
		URL:    fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", gitHubRepository, w.run, job.id),
		Status: "in_progress", StartedAt: job.started, ObservedAt: job.started,
	}
	if job.ended != "" {
		observation.Status, observation.Conclusion, observation.CompletedAt, observation.ObservedAt = "completed", job.conclusion, job.ended, job.ended
	}
	record := h.listener.Record
	if job.name == "tester" {
		record = h.listener.NoteDroppedRun
	}
	if _, err := record(h.ctx, observation); err != nil {
		h.t.Fatalf("record %s of attempt %d of run %d: %v", job.name, attempt, w.run, err)
	}
}

func (h *harness) rerunHarnessSettled(verify bool, attempt rerunAttempt) *nats.Subscription {
	h.t.Helper()
	h.verify = verify
	h.startListener()
	h.pass()
	h.listHead()
	settlements := h.subscribe()
	h.rerunListed(attempt)
	h.rerunDelivered(attempt)
	failed := map[string]bool{}
	for _, job := range attempt.jobs {
		if job.conclusion == "failure" {
			failed[job.name] = true
		}
	}
	first, _, published := h.rerunSettlement(settlements, time.Minute)
	if !published || first.Failed.Count != len(failed) {
		h.t.Fatalf("attempt 1 settled: %t with %+v, want %d failed checks", published, first.Failed, len(failed))
	}
	if asked := h.readRequests(); len(asked) != 0 || h.github.countPath(rerunJobsPath) != 0 {
		h.t.Fatalf("attempt 1 asked %d reads and %d job lists, want none", len(asked), h.github.countPath(rerunJobsPath))
	}
	return settlements
}

func (h *harness) rerunSettlement(settlements *nats.Subscription, within time.Duration) (cirecord.Summary, time.Duration, bool) {
	h.t.Helper()
	began, step := h.ciClock.Now(), max(listenerTick, within/120)
	for h.ciClock.Now().Before(began.Add(within)) {
		if waiting, _, err := settlements.Pending(); err != nil {
			h.t.Fatalf("read the settlements waiting: %v", err)
		} else if waiting > 0 {
			return h.settlement(settlements, "the re-run head"), h.ciClock.Now().Sub(began), true
		}
		h.verifyPass()
		if !h.driveLoop(h.ciClock.Now().Add(max(listenerDebounce+listenerTick, step))) {
			h.ciClock.Advance(step)
		}
	}
	return cirecord.Summary{}, within, false
}

func (h *harness) wantRerunSettled(settlements *nats.Subscription, within time.Duration, passed, failed, skipped int) {
	h.t.Helper()
	sum, after, published := h.rerunSettlement(settlements, within)
	if !published {
		h.t.Fatalf("nothing was published within %s, want %d passed, %d failed, %d skipped", within, passed, failed, skipped)
	}
	if sum.Passed.Count != passed || sum.Failed.Count != failed || sum.Skipped.Count != skipped {
		h.t.Fatalf("settled after %s with %d passed, %d failed, %d skipped, want %d, %d, %d",
			after, sum.Passed.Count, sum.Failed.Count, sum.Skipped.Count, passed, failed, skipped)
	}
}

func (h *harness) wantRerunToldRunning(settlements *nats.Subscription, within time.Duration, name string) {
	h.t.Helper()
	sum, after, published := h.rerunSettlement(settlements, within)
	if !published {
		h.t.Fatalf("nothing was published within %s, want the ended re-run told with %s still running", within, name)
	}
	var told []cirecord.CheckRunRef
	for _, run := range sum.CheckRuns {
		if run.Name == name {
			told = append(told, run)
		}
	}
	want := cirecord.RunCounts{Passed: 1, Skipped: 2, Running: 1}
	if len(told) != 1 || told[0].Conclusion != "" || sum.RunCounts == nil || *sum.RunCounts != want || slices.Contains(sum.Passed.Checks, name) {
		h.t.Fatalf("settled after %s with the runs %+v of %s, the counts %+v and %v passed, want one run of %s with no conclusion, the counts %+v and no pass of it",
			after, told, name, sum.RunCounts, sum.Passed.Checks, name, want)
	}
}

func (h *harness) rerunSettledAfterToldRunning(settlements *nats.Subscription, within time.Duration, times int, name string) (cirecord.Summary, time.Duration) {
	h.t.Helper()
	began := h.ciClock.Now()
	for range times {
		h.wantRerunToldRunning(settlements, within-h.ciClock.Now().Sub(began), name)
	}
	sum, _, published := h.rerunSettlement(settlements, within-h.ciClock.Now().Sub(began))
	after := h.ciClock.Now().Sub(began)
	if !published {
		h.t.Fatalf("no result of every job was published within %s, after %d settlements with %s still running", within, times, name)
	}
	if sum.RunCounts == nil || sum.RunCounts.Running+sum.RunCounts.Queued != 0 {
		h.t.Fatalf("settlement %d after %s has the runs %+v, want a result of every job", times+1, after, sum.RunCounts)
	}
	h.wantRerunHeld(settlements, 13*time.Minute)
	return sum, after
}

func (h *harness) wantRerunHeld(settlements *nats.Subscription, span time.Duration) {
	h.t.Helper()
	if sum, after, published := h.rerunSettlement(settlements, span); published {
		h.t.Fatalf("settled after %s with %d passed, %d failed, want the head held for %s", after, sum.Passed.Count, sum.Failed.Count, span)
	}
}

func eachVerification(t *testing.T, test func(t *testing.T, h *harness, settlements *nats.Subscription)) {
	t.Helper()
	for _, verify := range []bool{true, false} {
		t.Run(fmt.Sprintf("verification %t", verify), func(t *testing.T) {
			t.Parallel()
			h := newHarnessBeforeTheListener(t, verdictAppID)
			test(t, h, h.rerunHarnessSettled(verify, rerunFirst()))
		})
	}
}

func TestARerunSettlesWithTheJobsItKept(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		rerun           rerunAttempt
		passed, failed  int
		skipped, listed int
	}{
		{"every job ran again, green", rerunAllJobs("success"), 2, 0, 2, 0},
		{"every job ran again, red", rerunAllJobs("failure"), 1, 1, 2, 0},
		{"the failed jobs ran again, green", rerunFailedJobs("success"), 2, 0, 2, 1},
		{"the failed jobs ran again, red", rerunFailedJobs("failure"), 1, 1, 2, 1},
		{"every job ran again and one job's attempt was lost", rerunAllJobs("success").but("build", func(j *rerunJob) { j.noteLost = true }), 2, 0, 2, 1},
		{"every job ran again and the failed one's run was lost", rerunAllJobs("failure").but("test", func(j *rerunJob) { j.noteLost, j.runLost = true, true }), 1, 1, 2, 1},
		{"every job ran again and no webhook of a job arrived", rerunAllJobs("failure").jobsLost(), 1, 1, 2, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
				h.rerunListed(row.rerun)
				h.rerunDelivered(row.rerun)
				for early := h.ciClock.Now().Add(listenerDebounce - listenerTick); h.driveLoop(early); {
				}
				if asked := h.readRequests(); len(asked) != 0 {
					t.Fatalf("a re-run quiet for less than %s asked %d reads, want none", listenerDebounce, len(asked))
				}
				h.wantRerunSettled(settlements, rerunSettlesIn, row.passed, row.failed, row.skipped)
				if listed := h.github.countPath(rerunJobsPath); listed != row.listed {
					t.Fatalf("GitHub was asked for the run's jobs %d times, want %d", listed, row.listed)
				}
				h.wantRerunHeld(settlements, 7*time.Hour)
				if listed := h.github.countPath(rerunJobsPath); listed != row.listed {
					t.Fatalf("after the settlement GitHub was asked for the run's jobs %d times, want %d", listed, row.listed)
				}
			})
		})
	}
}

func TestARerunSettlesWhereWebhooksOfItsWorkflowRunWereLost(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		first, rerun rerunAttempt
		within       time.Duration
	}{
		{"the re-run's", rerunFirst(), rerunFailedJobs("failure").withoutRun(), rerunSettlesIn},
		{"the end of the re-run's", rerunFirst(), rerunFailedJobs("failure").withoutEnd(), rerunSettlesIn},
		{"the end of a re-run of every job", rerunFirst(), rerunAllJobs("failure").withoutEnd(), 13 * time.Minute},
		{"both attempts'", rerunFirst().withoutRun(), rerunFailedJobs("failure").withoutRun(), 3 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, verify := range []bool{true, false} {
				t.Run(fmt.Sprintf("verification %t", verify), func(t *testing.T) {
					t.Parallel()
					h := newHarnessBeforeTheListener(t, verdictAppID)
					settlements := h.rerunHarnessSettled(verify, row.first)
					h.rerunListed(row.rerun)
					h.rerunDelivered(row.rerun)
					h.wantRerunSettled(settlements, row.within, 1, 1, 2)
				})
			}
		})
	}
}

func TestARerunSettlesAfterEveryJobPassed(t *testing.T) {
	t.Parallel()
	alone := func(conclusion string) rerunAttempt {
		return rerunFailedJobs(conclusion).but("deploy", func(j *rerunJob) { j.copied = true })
	}
	for _, row := range []struct {
		name              string
		rerun, delivered  rerunAttempt
		within            time.Duration
		failed, cancelled int
		toldRunning       map[bool]int
	}{
		{"one job ran again alone and failed", alone("failure"), alone("failure"), rerunSettlesIn, 1, 0, nil},
		{"one job ran again alone and was cancelled", alone("cancelled"), alone("cancelled"), rerunSettlesIn, 0, 1, nil},
		{"every job ran again and one was cancelled", rerunAllJobs("cancelled"), rerunAllJobs("cancelled"), rerunSettlesIn, 0, 1, nil},
		{"every job ran again, one failed and the webhook of its end was lost", rerunAllJobs("failure"),
			rerunAllJobs("failure").but("test", func(j *rerunJob) { j.ended = "" }), 13 * time.Minute, 1, 0, map[bool]int{false: 1}},
		{"every job ran again, one failed and no webhook of it arrived", rerunAllJobs("failure"),
			rerunAllJobs("failure").but("test", func(j *rerunJob) { j.noteLost, j.runLost = true, true }), rerunSettlesIn, 1, 0, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, verify := range []bool{true, false} {
				t.Run(fmt.Sprintf("verification %t", verify), func(t *testing.T) {
					t.Parallel()
					h := newHarnessBeforeTheListener(t, verdictAppID)
					settlements := h.rerunHarnessSettled(verify, rerunFirst().but("test", func(j *rerunJob) { j.conclusion = "success" }))
					h.rerunListed(row.rerun)
					h.rerunDelivered(row.delivered)
					sum, after := h.rerunSettledAfterToldRunning(settlements, row.within, row.toldRunning[verify], "test")
					if sum.Passed.Count != 1 || sum.Failed.Count != row.failed || sum.Cancelled.Count != row.cancelled || sum.Skipped.Count != 2 {
						t.Fatalf("settled after %s with %d passed, %d failed, %d cancelled, %d skipped, want 1, %d, %d, 2",
							after, sum.Passed.Count, sum.Failed.Count, sum.Cancelled.Count, sum.Skipped.Count, row.failed, row.cancelled)
					}
				})
			}
		})
	}
}

func TestARerunOfMoreJobsThanAPageHoldsSettles(t *testing.T) {
	t.Parallel()
	const more = runJobsPerPage + 20
	h := newHarnessBeforeTheListener(t, verdictAppID)
	settlements := h.rerunHarnessSettled(true, rerunFirst().withMoreJobs(more, false))
	rerun := rerunFailedJobs("success").withMoreJobs(more, true)
	h.rerunListed(rerun)
	h.rerunDelivered(rerun)
	h.wantRerunSettled(settlements, rerunSettlesIn, 2+more, 0, 2)
	if pages := h.github.countPath(rerunJobsPath); pages != 2 {
		t.Fatalf("GitHub was asked for %d pages of the run's jobs, want 2", pages)
	}
}

func TestARerunSettlesWhereGitHubListsTheRunsOfBothAttempts(t *testing.T) {
	t.Parallel()
	const more = 60
	for _, conclusion := range []string{"success", "failure"} {
		t.Run("the failed job ran again, "+conclusion, func(t *testing.T) {
			t.Parallel()
			h := newHarnessBeforeTheListener(t, verdictAppID)
			first, rerun := rerunFirst().withMoreJobs(more, false), rerunFailedJobs(conclusion).withMoreJobs(more, true)
			settlements := h.rerunHarnessSettled(true, first)
			before := h.github.countPath(checkRunsPath)
			h.rerunListed(rerun, first)
			h.rerunDelivered(rerun)
			passed, failed := 2+more, 0
			if conclusion == "failure" {
				passed, failed = 1+more, 1
			}
			h.wantRerunSettled(settlements, rerunSettlesIn, passed, failed, 2)
			if pages := h.github.countPath(checkRunsPath) - before; pages < 2 || pages%2 != 0 {
				t.Fatalf("GitHub was asked for %d pages of the commit's check runs, want 2 at each read", pages)
			}
			if pages := h.github.countPath(rerunJobsPath); pages != 2 {
				t.Fatalf("GitHub was asked for %d pages of the run's jobs, want 2", pages)
			}
		})
	}
}

func TestARerunThatKeepsARunTheVerdictRuleDropsSettles(t *testing.T) {
	t.Parallel()
	for _, verify := range []bool{true, false} {
		t.Run(fmt.Sprintf("verification %t", verify), func(t *testing.T) {
			t.Parallel()
			h := newHarnessBeforeTheListener(t, verdictAppID)
			settlements := h.rerunHarnessSettled(verify, rerunFirst().withTester(false))
			h.rerunListed(rerunFailedJobs("success").withTester(true))
			h.rerunDelivered(rerunFailedJobs("success").withTester(true))
			h.wantRerunSettled(settlements, rerunSettlesIn, 2, 0, 2)
		})
	}
}

func TestAFirstAttemptThatIsShortSettlesWithoutTheListOfJobs(t *testing.T) {
	t.Parallel()
	for _, verify := range []bool{true, false} {
		t.Run(fmt.Sprintf("verification %t", verify), func(t *testing.T) {
			t.Parallel()
			h := newHarnessBeforeTheListener(t, verdictAppID)
			h.verify = verify
			h.startListener()
			h.pass()
			h.listHead()
			settlements := h.subscribe()
			h.rerunListed(rerunFirst())
			h.rerunDelivered(rerunFirst().but("build", func(j *rerunJob) { j.noteLost, j.runLost = true, true }))
			h.wantRerunHeld(settlements, 9*time.Minute)
			h.wantRerunSettled(settlements, 3*time.Minute, 1, 1, 2)
			if listed := h.github.countPath(rerunJobsPath); listed != 0 {
				t.Fatalf("GitHub was asked for a first attempt's jobs %d times, want none", listed)
			}
		})
	}
}

func TestARerunIsHeldWhileItsJobsAreNotAllKnown(t *testing.T) {
	t.Parallel()
	eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
		short := rerunFailedJobs("success").but("build", func(j *rerunJob) { j.unlisted = true })
		h.rerunListed(short)
		h.rerunDelivered(short)
		h.wantRerunHeld(settlements, 11*time.Minute)
		if !strings.Contains(h.loopLogs.String(), "checks held a head") {
			t.Fatal("a re-run held for 11 minutes has no held line")
		}
		h.wantRerunHeld(settlements, 8*time.Minute)
		if listed := h.github.countPath(rerunJobsPath); listed == 0 || listed > 2 {
			t.Fatalf("a list that stays short was read %d times in 19 minutes, want 1, or 2 where the first changed the record", listed)
		}
		h.rerunListed(rerunFailedJobs("success"))
		h.wantRerunSettled(settlements, 21*time.Minute, 2, 0, 2)
	})
}

func TestARerunWhoseListStaysShortIsAskedForUntilItSettles(t *testing.T) {
	t.Parallel()
	eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
		short := rerunFailedJobs("success").but("build", func(j *rerunJob) { j.unlisted = true })
		h.rerunListed(short)
		h.rerunDelivered(short)
		h.wantRerunHeld(settlements, 6*time.Hour)
		listed := h.github.countPath(rerunJobsPath)
		if listed < 4 || listed > 7 {
			t.Fatalf("a list that stays short was read %d times in 6 hours, want 4 to 7", listed)
		}
		h.wantRerunHeld(settlements, 24*time.Hour)
		if more := h.github.countPath(rerunJobsPath) - listed; more < 2 || more > 5 {
			t.Fatalf("a list that stays short was read %d more times in the next 24 hours, want 2 to 5", more)
		}
		h.rerunListed(rerunFailedJobs("success"))
		h.wantRerunSettled(settlements, 7*time.Hour, 2, 0, 2)
	})
}

func TestAReadThatFindsAJobRunningAsksAgainAtItsEnd(t *testing.T) {
	t.Parallel()
	eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
		whole := rerunFailedJobs("success")
		running := rerunFailedJobs("success").but("test", func(j *rerunJob) { j.ended = "" })
		delivered := rerunFailedJobs("success").but("test", func(j *rerunJob) { j.noteLost, j.runLost = true, true })
		h.rerunListed(running)
		h.rerunDelivered(delivered)
		h.wantRerunToldRunning(settlements, rerunSettlesIn, "test")
		h.wantRerunHeld(settlements, 5*time.Minute)
		if listed := h.github.countPath(rerunJobsPath); listed != 1 {
			t.Fatalf("GitHub was asked for the run's jobs %d times while one runs, want once", listed)
		}
		h.rerunListed(whole)
		h.jobDelivered(rerunOf(whole), whole.jobs[3])
		h.wantRerunSettled(settlements, rerunSettlesIn, 2, 0, 2)
	})
}

func TestARerunSettlesOnceGitHubListsItsJobsAgain(t *testing.T) {
	t.Parallel()
	for failures, within := range map[int]time.Duration{1: 3 * time.Minute, 2: 5 * time.Minute} {
		t.Run(fmt.Sprintf("%d failed answers in a row", failures), func(t *testing.T) {
			t.Parallel()
			eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
				for range failures {
					h.github.failNext(rerunJobsPath)
				}
				h.rerunListed(rerunFailedJobs("success"))
				h.rerunDelivered(rerunFailedJobs("success"))
				h.wantRerunSettled(settlements, within, 2, 0, 2)
				if listed := h.github.countPath(rerunJobsPath); listed != failures+1 {
					t.Fatalf("GitHub was asked for the run's jobs %d times, want %d", listed, failures+1)
				}
				if strings.Contains(h.logs.String(), "did not read the jobs of a head's re-run") {
					t.Fatalf("the list was passed over after %d failures in a row, want it tried %d times", failures, rerunJobsTries)
				}
			})
		})
	}
	t.Run("a failed answer after two failures of another list", func(t *testing.T) {
		t.Parallel()
		eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
			h.rerunListed(rerunFailedJobs("success"))
			h.rerunDelivered(rerunFailedJobs("success"))
			h.github.failNext(checkRunsPath)
			h.github.failNext(checkRunsPath)
			h.github.failNext(rerunJobsPath)
			h.wantRerunSettled(settlements, 16*time.Minute, 2, 0, 2)
			if listed := h.github.countPath(rerunJobsPath); listed != 2 {
				t.Fatalf("GitHub was asked for the run's jobs %d times, want 2", listed)
			}
			if !strings.Contains(h.logs.String(), "did not read the jobs of a head's re-run") {
				t.Fatal("the job list was not passed over at the third failed answer in a row, want each failure counted to the three tries")
			}
		})
	})
	t.Run("an outage of half an hour", func(t *testing.T) {
		t.Parallel()
		eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
			h.github.answerStatus(rerunJobsPath, http.StatusBadGateway)
			h.rerunListed(rerunFailedJobs("success"))
			h.rerunDelivered(rerunFailedJobs("success"))
			h.wantRerunHeld(settlements, 30*time.Minute)
			if asked := h.readRequests(); len(asked) != 0 {
				t.Fatalf("%d read requests wait for a list that failed %d times in a row, want none until the listener's next ask", len(asked), rerunJobsTries)
			}
			h.github.answerStatus(rerunJobsPath, 0)
			h.wantRerunSettled(settlements, 40*time.Minute, 2, 0, 2)
		})
	})
	t.Run("a rate limit after two failed answers", func(t *testing.T) {
		t.Parallel()
		eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
			h.github.failNext(rerunJobsPath)
			h.github.failNext(rerunJobsPath)
			h.rerunListed(rerunFailedJobs("success"))
			h.rerunDelivered(rerunFailedJobs("success"))
			h.wantRerunHeld(settlements, 2*time.Minute)
			if listed := h.github.countPath(rerunJobsPath); listed != rerunJobsTries-1 {
				t.Fatalf("GitHub was asked for the run's jobs %d times in 2 minutes, want %d", listed, rerunJobsTries-1)
			}
			h.github.rateLimitNext(rerunJobsPath)
			h.wantRerunHeld(settlements, 3*time.Minute)
			if asked, listed := h.readRequests(), h.github.countPath(rerunJobsPath); len(asked) != 1 || listed != rerunJobsTries {
				t.Fatalf("%d read requests wait for the end of the limit after %d reads of the list, want 1 after %d", len(asked), listed, rerunJobsTries)
			}
			if strings.Contains(h.logs.String(), "did not read the jobs of a head's re-run") {
				t.Fatal("a rate limit after two failures passed the list over")
			}
			if _, err := h.pool.Exec(h.ctx, `update github_rate_limits set until = now() - interval '1 second'`); err != nil {
				t.Fatalf("end the rate limit: %v", err)
			}
			h.wantRerunSettled(settlements, 3*time.Minute, 2, 0, 2)
		})
	})
	t.Run("two rate limits in a row", func(t *testing.T) {
		t.Parallel()
		eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
			h.github.rateLimitNext(rerunJobsPath)
			h.github.rateLimitNext(rerunJobsPath)
			h.rerunListed(rerunFailedJobs("success"))
			h.rerunDelivered(rerunFailedJobs("success"))
			for limit := 1; limit <= 2; limit++ {
				h.wantRerunHeld(settlements, rerunSettlesIn)
				if asked := h.readRequests(); len(asked) != 1 {
					t.Fatalf("%d read requests wait for the end of limit %d, want 1", len(asked), limit)
				}
				if listed := h.github.countPath(rerunJobsPath); listed != limit {
					t.Fatalf("GitHub was asked for the run's jobs %d times by limit %d, want %d", listed, limit, limit)
				}
				if _, err := h.pool.Exec(h.ctx, `update github_rate_limits set until = now() - interval '1 second'`); err != nil {
					t.Fatalf("end rate limit %d: %v", limit, err)
				}
			}
			h.wantRerunSettled(settlements, 3*time.Minute, 2, 0, 2)
		})
	})
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
				h.github.answerStatus(rerunJobsPath, status)
				h.rerunListed(rerunFailedJobs("success"))
				h.rerunDelivered(rerunFailedJobs("success"))
				h.wantRerunHeld(settlements, 19*time.Minute)
				if listed := h.github.countPath(rerunJobsPath); listed == 0 || listed > 2 {
					t.Fatalf("a refused list was asked for %d times in 19 minutes, want 1, or 2 where the first changed the record", listed)
				}
				h.github.answerStatus(rerunJobsPath, 0)
				h.wantRerunSettled(settlements, 4*time.Minute, 2, 0, 2)
				if !strings.Contains(h.logs.String(), "did not read the jobs of a head's re-run") {
					t.Fatal("the refused list is not logged")
				}
			})
		})
	}
}

func TestAJobListThatFailsForADayIsReadThreeTimesAtEachAskUntilItAnswers(t *testing.T) {
	t.Parallel()
	eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
		h.github.answerStatus(rerunJobsPath, http.StatusBadGateway)
		h.rerunListed(rerunFailedJobs("success"))
		h.rerunDelivered(rerunFailedJobs("success"))
		h.wantRerunHeld(settlements, 10*time.Minute)
		if !strings.Contains(h.logs.String(), "did not read the jobs of a head's re-run") {
			t.Fatal("the list that keeps failing is not logged as passed over")
		}
		if state, _, _ := h.record(); state.Checks["build"].CheckRunID != 201 {
			t.Fatalf("the record holds build as %+v, want the kept run 201: the rest of the read is written", state.Checks["build"])
		}
		h.wantRerunHeld(settlements, 6*time.Hour)
		listed := h.github.countPath(rerunJobsPath)
		if listed < 4*rerunJobsTries || listed > 7*rerunJobsTries {
			t.Fatalf("a list that keeps failing was read %d times in 6 hours, want %d times at each of 4 to 7 asks", listed, rerunJobsTries)
		}
		h.wantRerunHeld(settlements, 24*time.Hour)
		if more := h.github.countPath(rerunJobsPath) - listed; more < 2*rerunJobsTries || more > 5*rerunJobsTries {
			t.Fatalf("a list that keeps failing was read %d more times in the next 24 hours, want %d times at each of 2 to 5 asks", more, rerunJobsTries)
		}
		h.github.answerStatus(rerunJobsPath, 0)
		h.wantRerunSettled(settlements, 7*time.Hour, 2, 0, 2)
	})
}

func TestAJobListThatFailsKeepsNoVerifyAnswerBack(t *testing.T) {
	t.Parallel()
	h := newHarnessBeforeTheListener(t, verdictAppID)
	h.rerunHarnessSettled(true, rerunFirst())
	h.github.answerStatus(rerunJobsPath, http.StatusBadGateway)
	h.rerunListed(rerunFailedJobs("success"))
	h.rerunDelivered(rerunFailedJobs("success"))
	head := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA}
	h.requestVerify(head)
	h.verifyPass()
	if listed := h.github.countPath(rerunJobsPath); listed != 1 {
		t.Fatalf("the verify request read the run's jobs %d times, want 1: the case is not reached", listed)
	}
	h.requireNoVerifyRequest(head, "after a verify pass whose list of the run's jobs failed")
}

func TestALaterRerunSettlesAfterARefusedJobList(t *testing.T) {
	t.Parallel()
	third := func() rerunAttempt {
		a := rerunAllJobs("success")
		a.number, a.started, a.ended = 3, "2026-11-05T03:10:00Z", "2026-11-05T03:16:00Z"
		for i := range a.jobs {
			a.jobs[i].id += 100
			a.jobs[i].started, a.jobs[i].ended = "2026-11-05T03:11:00Z", "2026-11-05T03:15:00Z"
		}
		return a
	}
	for _, row := range []struct {
		name        string
		delivered   rerunAttempt
		within      time.Duration
		toldRunning map[bool]int
	}{
		{"every job's webhook arrived", third(), 20 * time.Second, nil},
		{"the webhook of one job's end was lost", third().but("test", func(j *rerunJob) { j.ended = "" }), 13 * time.Minute, map[bool]int{false: 1}},
	} {
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
			t.Run(row.name+", "+http.StatusText(status), func(t *testing.T) {
				t.Parallel()
				eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
					h.github.answerStatus(rerunJobsPath, status)
					h.rerunListed(rerunFailedJobs("failure"))
					h.rerunDelivered(rerunFailedJobs("failure"))
					h.wantRerunHeld(settlements, rerunSettlesIn)
					if listed := h.github.countPath(rerunJobsPath); listed == 0 || listed > 2 {
						t.Fatalf("GitHub was asked for the run's jobs %d times, want 1, or 2 where the first changed the record", listed)
					}
					h.rerunListed(third())
					h.rerunDelivered(row.delivered)
					sum, after := h.rerunSettledAfterToldRunning(settlements, row.within, row.toldRunning[h.verify], "test")
					if sum.Passed.Count != 2 || sum.Failed.Count != 0 || sum.Skipped.Count != 2 {
						t.Fatalf("settled after %s with %d passed, %d failed, %d skipped, want 2, 0, 2", after, sum.Passed.Count, sum.Failed.Count, sum.Skipped.Count)
					}
				})
			})
		}
	}
}

func TestAThirdAttemptThatStartsDuringTheReadIsNotTakenForTheSecond(t *testing.T) {
	t.Parallel()
	eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
		third := rerunFailedJobs("failure")
		third.number, third.started, third.ended = 3, "2026-11-05T03:10:00Z", "2026-11-05T03:16:00Z"
		for i := range third.jobs {
			third.jobs[i].id += 100
			if third.jobs[i].name == "test" {
				third.jobs[i].started, third.jobs[i].ended = "2026-11-05T03:11:00Z", "2026-11-05T03:15:00Z"
			}
		}
		begun := third
		begun.ended = ""
		h.rerunListed(rerunFailedJobs("success"))
		h.github.onRequest(rerunJobsPath, func() { h.rerunListed(begun) })
		h.rerunDelivered(rerunFailedJobs("success"))
		h.wantRerunHeld(settlements, 5*time.Minute)

		h.rerunListed(third)
		h.rerunDelivered(third)
		h.wantRerunSettled(settlements, rerunSettlesIn, 1, 1, 2)
	})
}

func TestARerunNobodyWaitsForIsNotReadFromGitHub(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		leave func(h *harness)
	}{
		{"its pull request closed", func(h *harness) { h.seedHead(gitHubRepository, 7, headSHA, "closed", time.Now()) }},
		{"a push replaced it", func(h *harness) { h.seedHead(gitHubRepository, 7, head(84).sha, "open", time.Now().Add(time.Hour)) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
				row.leave(h)
				before := h.github.countPath(checkRunsPath)
				h.rerunListed(rerunFailedJobs("success"))
				h.rerunDelivered(rerunFailedJobs("success"))
				h.wantRerunHeld(settlements, time.Hour)
				if listed, runs := h.github.countPath(rerunJobsPath), h.github.countPath(checkRunsPath)-before; listed != 0 || runs != 0 {
					t.Fatalf("GitHub was asked for %d job lists and %d check-run lists, want none", listed, runs)
				}
			})
		})
	}
}

func TestAListenerThatStartsAsksForAnOldRerunOnlyWhereSomebodyWaits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		age     time.Duration
		rerun   rerunAttempt
		leave   func(h *harness)
		settles bool
	}{
		{"ended 5 hours ago, open and newest", 5 * time.Hour, rerunFailedJobs("success"), func(*harness) {}, true},
		{"ended 7 hours ago, open and newest", 7 * time.Hour, rerunFailedJobs("success"), func(*harness) {}, true},
		{"ended 7 hours ago, the message of its workflow's end lost", 7 * time.Hour, rerunFailedJobs("success").withoutEnd(), func(*harness) {}, true},
		{"ended 7 hours ago, its pull request closed", 7 * time.Hour, rerunFailedJobs("success"), func(h *harness) { h.seedHead(gitHubRepository, 7, headSHA, "closed", time.Now()) }, false},
		{"ended 7 hours ago, a push replaced it", 7 * time.Hour, rerunFailedJobs("success"), func(h *harness) { h.seedHead(gitHubRepository, 7, head(84).sha, "open", time.Now().Add(time.Hour)) }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
				h.stopLoop()
				h.rerunListed(rerunFailedJobs("success"))
				h.rerunDelivered(row.rerun)
				row.leave(h)
				h.ciClock.Advance(row.age)
				before := h.github.countPath(checkRunsPath)
				h.startListener()
				if row.settles {
					h.wantRerunSettled(settlements, rerunSettlesIn, 2, 0, 2)
					return
				}
				for end := h.ciClock.Now().Add(rerunSettlesIn); len(h.readRequests()) == 0; {
					if h.ciClock.Now().After(end) {
						t.Fatalf("the listener that started asked no read in %s, want one", rerunSettlesIn)
					}
					if !h.driveLoop(h.ciClock.Now().Add(listenerDebounce + listenerTick)) {
						h.ciClock.Advance(listenerTick)
					}
				}
				h.wantRerunHeld(settlements, 24*time.Hour)
				if listed, runs := h.github.countPath(rerunJobsPath), h.github.countPath(checkRunsPath)-before; listed != 0 || runs != 0 {
					t.Fatalf("GitHub was asked for %d job lists and %d check-run lists, want none", listed, runs)
				}
				if asked := h.readRequests(); len(asked) != 0 {
					t.Fatalf("%d read requests are left, want none", len(asked))
				}
			})
		})
	}
}

func TestAReadThatLearnsTheRunOfAnOldRerunListsItsJobsToo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		late   bool
		within time.Duration
	}{
		{"one job's attempt lost", false, rerunSettlesIn},
		{"one job's attempt lost, the others' told after the suite's end", true, 21 * time.Minute},
	} {
		for _, verify := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, verification %t", row.name, verify), func(t *testing.T) {
				t.Parallel()
				h := newHarnessBeforeTheListener(t, verdictAppID)
				h.verify = verify
				h.startListener()
				h.pass()
				h.listHead()
				settlements := h.subscribe()
				h.stopLoop()
				again := rerunAllJobs("success").withoutRun().but("test", func(j *rerunJob) { j.noteLost = true })
				told := again
				if row.late {
					told.jobs = slices.Clone(again.jobs)
					for i := range told.jobs {
						told.jobs[i].noteLost = true
					}
				}
				h.rerunListed(again, rerunFirst())
				h.rerunDelivered(rerunFirst().withoutRun())
				h.rerunDelivered(told)
				if row.late {
					for _, job := range again.jobs {
						h.jobDelivered(rerunOf(again), job)
					}
				}
				h.ciClock.Advance(7 * time.Hour)
				h.startListener()
				h.wantRerunSettled(settlements, row.within, 2, 0, 2)
				if listed := h.github.countPath(rerunJobsPath); listed != 1 {
					t.Fatalf("GitHub was asked for the re-run's jobs %d times, want once", listed)
				}
			})
		}
	}
}

func (h *harness) editRecord(change func(*cirecord.State)) {
	h.t.Helper()
	state, _, held := h.record()
	if !held {
		h.t.Fatal("the head has no record to change")
	}
	change(&state)
	h.putProofRecord(state)
}

func TestAReadOfAFullRecordAsksGitHubForNoListItCannotKeep(t *testing.T) {
	t.Parallel()
	const byWholeRead, byVerifyRequest = "whole read", "verify request"
	for _, tc := range []struct {
		name       string
		rerun      rerunAttempt
		asked      string
		runs, jobs int
	}{
		{"an ended re-run with no end on record", rerunAllJobs("success").withoutEnd(), byWholeRead, 1, 0},
		{"an ended re-run with no end on record", rerunAllJobs("success").withoutEnd(), byVerifyRequest, 1, 0},
		{"a re-run short of jobs", rerunFailedJobs("success"), byVerifyRequest, 0, 1},
	} {
		for _, full := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, %s, full %t", tc.name, tc.asked, full), func(t *testing.T) {
				t.Parallel()
				h := newHarness(t, verdictAppID)
				h.listHead()
				h.rerunListed(tc.rerun)
				h.rerunDelivered(rerunFirst())
				h.rerunDelivered(tc.rerun)
				if full {
					h.editRecord(func(st *cirecord.State) { st.Overflowed, st.RunsWhole = true, false })
				}
				pull := fakePull{number: pullOfRerun, sha: headSHA}
				head := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA}
				sent := h.github.count()
				if tc.asked == byWholeRead {
					h.askWholeRead(pull)
					h.pass()
				} else {
					h.requestVerify(head)
					h.verifyPass()
				}
				want := [2]int{tc.runs, tc.jobs}
				if full {
					want = [2]int{}
				}
				if read := len(h.github.sincePath(sent, runsOf(pull))); read != 1 {
					t.Fatalf("GitHub was asked for the head's check runs %d times, want once, or this case tests nothing", read)
				}
				if got := [2]int{h.workflowRunListings(sent, pull), len(h.github.sincePath(sent, rerunJobsPath))}; got != want {
					t.Fatalf("GitHub was asked for %d lists of workflow runs and %d of jobs, want %d and %d", got[0], got[1], want[0], want[1])
				}
				if tc.asked == byVerifyRequest {
					h.requireNoVerifyRequest(head, "after the verify pass")
				} else if left := h.wholeReadAsked(pull); left != "" {
					t.Fatalf("the read left the request for %.7s, want it answered", left)
				}
			})
		}
	}
}
