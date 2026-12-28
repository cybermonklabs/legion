package cireconcile

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cistore"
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
	startLost      bool
	namesNoPull    bool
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

func (a rerunAttempt) withoutStart() rerunAttempt {
	a.startLost = true
	return a
}

func (a rerunAttempt) ofAFork() rerunAttempt {
	a.startLost, a.namesNoPull = true, true
	return a
}

func lostJob(j *rerunJob) { j.noteLost, j.runLost = true, true }

func (a rerunAttempt) jobsLost() rerunAttempt {
	a.jobs = slices.Clone(a.jobs)
	for i := range a.jobs {
		lostJob(&a.jobs[i])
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

func (a rerunAttempt) conclusion() string {
	for _, job := range a.jobs {
		if job.conclusion == "failure" {
			return "failure"
		}
	}
	return "success"
}

func (h *harness) rerunListed(a rerunAttempt) {
	h.t.Helper()
	var runs, jobs []object
	for _, job := range a.jobs {
		url := fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", gitHubRepository, rerunRun, job.id)
		status := "completed"
		if job.ended == "" {
			status = "in_progress"
		}
		run := checkRun(job.id, job.name, status, job.conclusion, githubActionsApp, job.started)
		run["completed_at"], run["html_url"], run["check_suite"] = job.ended, url, object{"id": rerunSuite}
		if job.ended == "" {
			delete(run, "completed_at")
			delete(run, "conclusion")
		}
		runs = append(runs, listsPulls(run, gitHubRepository, 7))
		if job.unlisted {
			continue
		}
		jobs = append(jobs, object{
			"id": job.id, "name": job.name, "run_attempt": a.number, "status": status, "head_sha": headSHA,
			"check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", gitHubRepository, job.id),
		})
	}
	status := "completed"
	if a.ended == "" {
		status = "in_progress"
	}
	suite := checkSuite(rerunSuite, status, a.conclusion(), githubActionsApp, a.ended)
	suite["app"] = object{"id": githubActionsApp, "slug": "github-actions"}
	suite["latest_check_runs_count"] = len(a.jobs)
	if a.ended == "" {
		delete(suite, "conclusion")
		suite["updated_at"] = a.started
	}
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read", "actions": "read"})
	h.github.setCheckRuns(gitHubRepository, headSHA, runs...)
	h.github.setCheckSuites(gitHubRepository, headSHA, listsPulls(suite, gitHubRepository, 7))
	h.github.setWorkflowRuns(gitHubRepository, headSHA, workflowRun(rerunRun, rerunSuite, "pull_request", rerunWorkflow, a.number, a.started))
	h.github.setRunJobs(gitHubRepository, rerunRun, jobs...)
}

func (h *harness) rerunDelivered(a rerunAttempt) {
	h.t.Helper()
	if !a.startLost {
		if err := h.listener.RecordSuiteEvent(h.ctx, contracts.SuiteEventObservation{
			Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, SuiteID: fmt.Sprint(rerunSuite),
			Event: "pull_request", Path: rerunWorkflow, RunID: fmt.Sprint(rerunRun), Attempt: a.number, RunStartedAt: a.started,
		}); err != nil {
			h.t.Fatalf("record the start of attempt %d: %v", a.number, err)
		}
	}
	for _, job := range a.jobs {
		if !job.copied {
			h.rerunJobDelivered(a, job)
		}
	}
	if a.ended == "" {
		return
	}
	end := contracts.CIObservation{
		Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA, SuiteID: fmt.Sprint(rerunSuite), AppID: contracts.GithubActionsAppID,
		Status: "completed", Conclusion: a.conclusion(), ObservedAt: a.ended, SuiteLatestRuns: len(a.jobs),
	}
	record := h.listener.RecordSuite
	if a.namesNoPull {
		record = h.recordHeld
	} else {
		end.Number = pullNumber
	}
	if err := record(h.ctx, end); err != nil {
		h.t.Fatalf("record the end of attempt %d: %v", a.number, err)
	}
}

func (h *harness) recordHeld(ctx context.Context, observation contracts.CIObservation) error {
	_, err := h.listener.RecordHeld(ctx, observation)
	return err
}

func (j rerunJob) observation(namesPull bool) contracts.CIObservation {
	observation := contracts.CIObservation{
		Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA, AppID: contracts.GithubActionsAppID,
		CheckName: j.name, CheckRunID: uint64(j.id), SuiteID: fmt.Sprint(rerunSuite),
		URL:    fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", gitHubRepository, rerunRun, j.id),
		Status: "in_progress", StartedAt: j.started, ObservedAt: j.started,
	}
	if namesPull {
		observation.Number = pullNumber
	}
	if j.ended != "" {
		observation.Status, observation.Conclusion, observation.CompletedAt, observation.ObservedAt = "completed", j.conclusion, j.ended, j.ended
	}
	return observation
}

func (h *harness) rerunJobDelivered(a rerunAttempt, job rerunJob) {
	h.t.Helper()
	if !job.noteLost {
		if err := h.listener.NoteJobAttempt(h.ctx, contracts.JobAttempt{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA, JobID: uint64(job.id), Attempt: a.number}); err != nil {
			h.t.Fatalf("note %s in attempt %d: %v", job.name, a.number, err)
		}
	}
	if job.runLost {
		return
	}
	record := h.listener.Record
	if a.namesNoPull {
		record = h.recordHeld
	}
	if err := record(h.ctx, job.observation(!a.namesNoPull)); err != nil {
		h.t.Fatalf("record %s of attempt %d: %v", job.name, a.number, err)
	}
}

func newRerunHarness(t *testing.T, verify bool) (*harness, *nats.Subscription) {
	t.Helper()
	h := newHarnessBeforeTheListener(t, verdictAppID)
	h.verify = verify
	h.startListener()
	h.pass()
	h.listHead()
	return h, h.subscribe()
}

func newSettledRerunHarness(t *testing.T, verify bool, attempt rerunAttempt) (*harness, *nats.Subscription) {
	t.Helper()
	h, settlements := newRerunHarness(t, verify)
	h.rerunListed(attempt)
	h.rerunDelivered(attempt)
	first, _, published := h.rerunSettlement(settlements, time.Minute)
	if !published || first.Failed.Count != 1 {
		t.Fatalf("attempt 1 settled: %t with %+v, want 1 failed check", published, first.Failed)
	}
	if asked := h.readRequests(); len(asked) != 0 || h.github.countPath(rerunJobsPath) != 0 {
		t.Fatalf("attempt 1 asked %d reads and %d job lists, want none", len(asked), h.github.countPath(rerunJobsPath))
	}
	return h, settlements
}

func (h *harness) rerunSettlement(settlements *nats.Subscription, within time.Duration) (cistore.Summary, time.Duration, bool) {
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
	return cistore.Summary{}, within, false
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
			h, settlements := newSettledRerunHarness(t, verify, rerunFirst())
			test(t, h, settlements)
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
		{"the failed jobs ran again and the webhook of their start was lost", rerunFailedJobs("success").withoutStart(), 2, 0, 2, 1},
		{"every job ran again and one job's attempt was lost", rerunAllJobs("success").but("build", func(j *rerunJob) { j.noteLost = true }), 2, 0, 2, 1},
		{"every job ran again and the failed one's run was lost", rerunAllJobs("failure").but("test", lostJob), 1, 1, 2, 1},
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

func TestARerunOfMoreJobsThanAPageHoldsSettles(t *testing.T) {
	t.Parallel()
	const more = runJobsPerPage + 20
	h, settlements := newSettledRerunHarness(t, true, rerunFirst().withMoreJobs(more, false))
	rerun := rerunFailedJobs("success").withMoreJobs(more, true)
	h.rerunListed(rerun)
	h.rerunDelivered(rerun)
	h.wantRerunSettled(settlements, rerunSettlesIn, 2+more, 0, 2)
	if pages := h.github.countPath(rerunJobsPath); pages != 2 {
		t.Fatalf("GitHub was asked for %d pages of the run's jobs, want 2", pages)
	}
}

func TestAFirstAttemptThatIsShortSettlesAfterTenQuietMinutes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		deliver func(h *harness)
	}{
		{"jobs that ended before the commit was the pull request's head", func(h *harness) {
			first := rerunFirst()
			for _, job := range first.jobs[:3] {
				if heads, err := h.listener.RecordHeld(h.ctx, job.observation(false)); err != nil || len(heads) != 0 {
					h.t.Fatalf("%s before any record: %d records written (%v), want none", job.name, len(heads), err)
				}
			}
			h.rerunDelivered(first.but("build", lostJob).but("docs", lostJob).but("deploy", lostJob))
		}},
		{"the webhook of a job was lost", func(h *harness) { h.rerunDelivered(rerunFirst().but("build", lostJob)) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, verify := range []bool{true, false} {
				t.Run(fmt.Sprintf("verification %t", verify), func(t *testing.T) {
					t.Parallel()
					h, settlements := newRerunHarness(t, verify)
					h.rerunListed(rerunFirst())
					row.deliver(h)
					h.wantRerunHeld(settlements, 9*time.Minute)
					if asked := h.readRequests(); len(asked) != 0 {
						t.Fatalf("a first attempt short for 9 minutes asked %d reads, want none", len(asked))
					}
					h.wantRerunSettled(settlements, 3*time.Minute, 1, 1, 2)
					if listed := h.github.countPath(rerunJobsPath); listed != 0 {
						t.Fatalf("GitHub was asked for a first attempt's jobs %d times, want none", listed)
					}
				})
			}
		})
	}
}

func TestARerunWhoseEndsWereAllLostSettlesAfterTenQuietMinutes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		rerun rerunAttempt
	}{
		{"every job ran again", rerunAllJobs("failure")},
		{"the failed jobs ran again", rerunFailedJobs("failure")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
				h.rerunListed(row.rerun)
				lost := row.rerun.jobsLost().but("test", func(j *rerunJob) { j.noteLost, j.runLost, j.ended = false, false, "" })
				lost.ended = ""
				h.rerunDelivered(lost)
				h.wantRerunSettled(settlements, 13*time.Minute, 1, 1, 2)
			})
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

func TestARerunWhoseListStaysShortIsAskedForSixHoursAtMost(t *testing.T) {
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
		if more := h.github.countPath(rerunJobsPath); more != listed {
			t.Fatalf("a list that stays short was read %d more times after 6 hours, want none", more-listed)
		}
	})
}

func TestAReadThatFindsAJobRunningAsksAgainAtItsEnd(t *testing.T) {
	t.Parallel()
	eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
		whole := rerunFailedJobs("success")
		running := rerunFailedJobs("success").but("test", func(j *rerunJob) { j.ended = "" })
		delivered := rerunFailedJobs("success").but("test", lostJob)
		h.rerunListed(running)
		h.rerunDelivered(delivered)
		h.wantRerunHeld(settlements, 5*time.Minute)
		if listed := h.github.countPath(rerunJobsPath); listed != 1 {
			t.Fatalf("GitHub was asked for the run's jobs %d times while one runs, want once", listed)
		}
		h.rerunListed(whole)
		h.rerunJobDelivered(whole, whole.jobs[3])
		h.wantRerunSettled(settlements, rerunSettlesIn, 2, 0, 2)
	})
}

func TestARerunIsHeldWhileGitHubDoesNotListItsJobs(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadGateway, http.StatusNotFound, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
				h.github.answerStatus(rerunJobsPath, status)
				h.rerunListed(rerunFailedJobs("success"))
				h.rerunDelivered(rerunFailedJobs("success"))
				h.wantRerunHeld(settlements, 19*time.Minute)
				if listed := h.github.countPath(rerunJobsPath); listed == 0 || listed > 2 {
					t.Fatalf("a list GitHub does not give was asked for %d times in 19 minutes, want 1, or 2 where the first changed the record", listed)
				}
				if asked := h.readRequests(); len(asked) != 0 {
					t.Errorf("%d read requests are left, want none: the listener asks again on its own waits", len(asked))
				}
				h.github.answerStatus(rerunJobsPath, 0)
				h.wantRerunSettled(settlements, 4*time.Minute, 2, 0, 2)
				if !strings.Contains(h.logs.String(), "did not read the jobs of a head's re-run") {
					t.Fatal("the list GitHub did not give is not logged")
				}
			})
		})
	}
	t.Run("a rate limit", func(t *testing.T) {
		t.Parallel()
		eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
			h.github.rateLimitNext(rerunJobsPath)
			h.rerunListed(rerunFailedJobs("success"))
			h.rerunDelivered(rerunFailedJobs("success"))
			h.wantRerunHeld(settlements, rerunSettlesIn)
			if asked := h.readRequests(); len(asked) != 1 {
				t.Fatalf("%d read requests wait for the limit's end, want 1", len(asked))
			}
		})
	})
}

func TestARerunOfEveryJobSettlesAtOnceAfterARefusedJobList(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
				h.github.answerStatus(rerunJobsPath, status)
				h.rerunListed(rerunFailedJobs("failure"))
				h.rerunDelivered(rerunFailedJobs("failure"))
				h.wantRerunHeld(settlements, rerunSettlesIn)
				if listed := h.github.countPath(rerunJobsPath); listed != 1 {
					t.Fatalf("GitHub was asked for the run's jobs %d times, want once", listed)
				}

				third := rerunAllJobs("success")
				third.number, third.started, third.ended = 3, "2026-11-05T03:10:00Z", "2026-11-05T03:16:00Z"
				for i := range third.jobs {
					third.jobs[i].id += 100
					third.jobs[i].started, third.jobs[i].ended = "2026-11-05T03:11:00Z", "2026-11-05T03:15:00Z"
				}
				h.rerunListed(third)
				h.rerunDelivered(third)
				h.wantRerunSettled(settlements, 20*time.Second, 2, 0, 2)
			})
		})
	}
}

func TestAForkHeadsRerunSettlesAtThePassesNextRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	settlements := h.subscribe()
	h.rerunListed(rerunFirst())
	h.pass()
	h.rerunDelivered(rerunFirst().ofAFork())
	h.wantRerunSettled(settlements, rerunSettlesIn, 1, 1, 2)

	h.rerunListed(rerunFailedJobs("success"))
	h.rerunDelivered(rerunFailedJobs("success").ofAFork())
	h.wantRerunHeld(settlements, 9*time.Minute)
	if listed := h.github.countPath(rerunJobsPath); listed != 0 {
		t.Fatalf("GitHub was asked for the run's jobs %d times before the pass, want none", listed)
	}
	advance(UnrecordedRetry)
	h.pass()
	h.wantRerunSettled(settlements, rerunSettlesIn, 2, 0, 2)
}

func TestAThirdAttemptThatStartsDuringTheReadIsNotTakenForTheSecond(t *testing.T) {
	t.Parallel()
	for _, path := range []string{checkRunsPath, rerunJobsPath} {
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
			h.github.onRequest(path, func() { h.rerunListed(begun) })
			h.rerunDelivered(rerunFailedJobs("success"))
			h.wantRerunHeld(settlements, 5*time.Minute)

			h.rerunListed(third)
			h.rerunDelivered(third)
			h.wantRerunSettled(settlements, rerunSettlesIn, 1, 1, 2)
		})
	}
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

func TestAListenerThatStartsAsksForNoRerunThatEndedLongAgo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		age  time.Duration
		asks bool
	}{
		{"ended 5 hours ago", 5 * time.Hour, true},
		{"ended 7 hours ago", 7 * time.Hour, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
				h.stopLoop()
				h.rerunListed(rerunFailedJobs("success"))
				h.rerunDelivered(rerunFailedJobs("success"))
				h.ciClock.Advance(row.age)
				h.startListener()
				if row.asks {
					h.wantRerunSettled(settlements, rerunSettlesIn, 2, 0, 2)
					return
				}
				h.wantRerunHeld(settlements, 24*time.Hour)
				if listed := h.github.countPath(rerunJobsPath); listed != 0 {
					t.Fatalf("GitHub was asked for the jobs of an old re-run %d times, want none", listed)
				}
			})
		})
	}
}
