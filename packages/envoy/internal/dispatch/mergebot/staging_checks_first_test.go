package mergebot_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The checks of a staging's list at its commit decide it before anything the bot reads of its push
// run (spec R21): a job no list names, still running or cancelled, holds up or cancels no group
// whose listed checks passed, and a listed check that failed fails the group while such a job
// still runs. The run feeds only recovery, a failure's evidence and the clock of a wait.
func TestMergeBotListedChecksDecideBeforeTheWorkflowRun(t *testing.T) {
	t.Parallel()
	unlisted := func(status, conclusion string) mergebot.RunJob {
		return mergebot.RunJob{Name: "report", HeadSHA: "sha", Status: status, Conclusion: conclusion}
	}
	t.Run("a_running_unlisted_job_does_not_hold_passed_checks", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		r.g.everyRun(append(greenStagingJobs(), unlisted("in_progress", "")))
		requirePassed(t, r.steps(t, 4))
		if asked, _ := r.g.asked(); len(asked) == 0 {
			t.Fatal("the bot passed the staging without a read of its listed checks")
		}
	})
	t.Run("a_cancelled_unlisted_job_does_not_cancel_passed_checks", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		r.g.everyRun(append(greenStagingJobs(), unlisted("completed", "cancelled")))
		s := r.steps(t, 4)
		requirePassed(t, s)
		if len(s.Cancels) != 0 {
			t.Fatalf("staging = %+v; want no run with no result where each listed check passed", s)
		}
	})
	t.Run("a_failed_listed_check_fails_while_an_unlisted_job_runs", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		r.g.everyRun(append(redStagingJobs(), unlisted("in_progress", "")))
		requireRed(t, r.steps(t, 4))
	})
	t.Run("control_a_cancelled_listed_check_has_no_result", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		jobs := greenStagingJobs()
		jobs[0].Conclusion = "cancelled"
		r.g.everyRun(jobs)
		requireNoResult(t, r.steps(t, 4))
	})
}

// A push whose run the bot bound, and whose runs GitHub then cannot list, is a started run whose
// reads fail: it does not end when the start grace and both waits for a check end, as a push whose
// run the bot never saw does, but waits for its test limit, 6 hours 30 minutes after its send. Then
// the run is lost with no result (UnendedRunWork), and the bot tests the same commit again
// (TestStagingStartedGitHubRunWhoseReadsFailRunsAgainAtItsLimit).
func TestStagingAnUnreadableBoundRunWaitsForItsTestLimit(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.everyRun([]mergebot.RunJob{{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "in_progress"}})
	s := r.steps(t, 4)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || !s.Pushes[0].CompletedAt.IsZero() || s.Verdict != "" {
		t.Fatalf("staging = %+v; want a bound run that runs", s)
	}
	r.b.StagingGitHub = &unreadableRunListing{StagingReads: r.g, listingErr: errors.New("listing unavailable")}
	for _, minutes := range []int{31, 6*60 + 29} {
		sentAgo(t, r, s, minutes)
		if got := r.steps(t, 2); got.Verdict != "" || len(got.Pushes) != 1 || len(got.Cancels) != 0 {
			t.Fatalf("staging = %+v; want the push to wait %d minutes after its send, before its test limit", got, minutes)
		}
	}
	sentAgo(t, r, s, 6*60+31)
	got := r.steps(t, 1)
	if got.Verdict != "" || len(got.Pushes) != 2 || got.Pushes[1].Reason != mergebot.PushOutsideCancel || got.Cancels[mergebot.UnendedRunWork] != 1 {
		t.Fatalf("staging = %+v; want the run lost at its test limit as %q, and the same commit tested again", got, mergebot.UnendedRunWork)
	}
}

// A later push tests the same commit again, whose checks still hold the earlier push's ends: a
// check run that completed before the push was sent is not the push's, so the earlier push's
// failure neither fails nor holds the later push. A failure that ends after the send decides it,
// also while its run still runs. A listed check that the later push never gets has no result at
// the push's test limit while its run runs, or both waits (CheckWait) after the run completed.
func TestStagingALaterPushWaitsForItsOwnFailure(t *testing.T) {
	t.Parallel()
	// laterPush fails ci-ok on the first push's run beside a cancelled job, which explains the
	// failure and restarts the staging (spec R3), and binds the second push's run while it runs.
	// The commit still holds the first run's failed ci-ok, which completed before the second push,
	// also where a case puts that send 6 hours 31 minutes back.
	laterPush := func(t *testing.T) *stagingRig {
		t.Helper()
		r := newStagingRig(t)
		r.d.ended = map[int64]string{100: "failure"}
		r.g.jobs[100] = []mergebot.RunJob{{CheckRunID: 100001, Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
			{Name: "test-arm64 (1)", HeadSHA: "sha", Status: "completed", Conclusion: "cancelled"}}
		for _, run := range []int64{200, 300} {
			r.g.jobs[run] = []mergebot.RunJob{{CheckRunID: run*1000 + 1, Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "in_progress"}}
		}
		earlier := check(100001, mergebot.CIOKCheck, actionsApp, "failure")
		earlier.CompletedAt = time.Now().Add(-7 * time.Hour)
		r.atStagingCommit([]mergebot.StagingCheck{earlier, check(2, "pr-title", actionsApp, "success")}, verdictStatus)
		s := r.steps(t, 4)
		if s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Run != 200 || !s.Pushes[1].CompletedAt.IsZero() || s.Cancels["test-arm64 (1)"] != 1 {
			t.Fatalf("staging = %+v; want the second push's run bound while it runs, and no verdict from the first run's failure", s)
		}
		return r
	}
	t.Run("the_earlier_push's_failure_waits_for_the_push's_own_checks", func(t *testing.T) {
		t.Parallel()
		r := laterPush(t)
		r.g.jobs[200] = []mergebot.RunJob{{CheckRunID: 200001, Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"}}
		r.atStagingCommit([]mergebot.StagingCheck{check(200001, mergebot.CIOKCheck, actionsApp, "success"), check(2, "pr-title", actionsApp, "success")}, verdictStatus)
		if s := r.steps(t, 4); s.Verdict != mergebot.StagingPassed || len(s.Pushes) != 2 {
			t.Fatalf("staging = %+v; want the second push passed on its own ci-ok", s)
		}
	})
	t.Run("a_failure_after_the_send_decides_while_the_run_runs", func(t *testing.T) {
		t.Parallel()
		r := laterPush(t)
		r.g.jobs[200] = []mergebot.RunJob{{CheckRunID: 200001, Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
			{Name: "report", HeadSHA: "sha", Status: "in_progress"}}
		own := check(200001, mergebot.CIOKCheck, actionsApp, "failure")
		own.CompletedAt = time.Now().Add(time.Minute)
		r.atStagingCommit([]mergebot.StagingCheck{own, check(2, "pr-title", actionsApp, "success")}, verdictStatus)
		if s := r.steps(t, 2); s.Verdict == "" || s.Verdict == mergebot.StagingPassed || s.Verdict == mergebot.StagingCancelledThrice || len(s.Pushes) != 2 {
			t.Fatalf("staging = %+v; want the second push failed on its own ci-ok while its run runs", s)
		}
	})
	t.Run("a_check_the_push_never_gets_has_no_result_at_the_run_limit", func(t *testing.T) {
		t.Parallel()
		r := laterPush(t)
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '6 hours 31 minutes' where n=2`); err != nil {
			t.Fatal(err)
		}
		s := r.steps(t, 1)
		if s.Verdict != "" || len(s.Pushes) != 3 || s.Pushes[2].Reason != mergebot.PushOutsideCancel || s.Cancels[mergebot.CIOKCheck] != 1 {
			t.Fatalf("staging = %+v; want no result naming %s at the run limit, and the same commit tested again", s, mergebot.CIOKCheck)
		}
	})
	t.Run("a_check_a_completed_run_never_gives_has_no_result_after_both_waits", func(t *testing.T) {
		t.Parallel()
		r := laterPush(t)
		r.g.jobs[200] = []mergebot.RunJob{{CheckRunID: 200001, Name: "shard", HeadSHA: "sha", Status: "completed", Conclusion: "success"}}
		s := r.steps(t, 2)
		if s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].CompletedAt.IsZero() {
			t.Fatalf("staging = %+v; want the completed second push to wait for its own ci-ok", s)
		}
		r.ageCompletion(t, s, 21)
		s = r.steps(t, 1)
		if s.Verdict != "" || len(s.Pushes) != 3 || s.Cancels[mergebot.CIOKCheck] != 1 {
			t.Fatalf("staging = %+v; want no result naming %s after both waits, and the same commit tested again", s, mergebot.CIOKCheck)
		}
	})
}

// sentAgo puts the send of each push of s by minutes into the past.
func sentAgo(t *testing.T, r *stagingRig, s mergebot.Staging, minutes int) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-make_interval(mins => $2) where staging=$1`, s.ID, minutes); err != nil {
		t.Fatal(err)
	}
}

// A failed status, or a failed check run of another App, is no job of the push's Actions run: a
// cancelled job of that run does not explain it, and the group fails (spec R3, R21). A failed
// check of GitHub Actions beside a cancelled job is no result, and the bot tests the commit again.
func TestStagingAFailureNoJobOfTheRunMadeFailsTheGroup(t *testing.T) {
	t.Parallel()
	cancelled := mergebot.RunJob{Name: "test-arm64 (1)", HeadSHA: "sha", Status: "completed", Conclusion: "cancelled"}
	t.Run("a_failed_status", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		holdRecoveryPushes(r)
		r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"}, cancelled}
		r.atStagingCommit(passingChecks(), mergewindow.CommitStatus{Context: "pr-title", State: "failure"})
		requireRed(t, r.steps(t, 4))
	})
	t.Run("control_a_failed_actions_check", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		holdRecoveryPushes(r)
		r.g.jobs[100] = []mergebot.RunJob{{CheckRunID: 100001, Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1}, cancelled}
		failed := check(100001, mergebot.CIOKCheck, actionsApp, "failure")
		failed.CompletedAt = time.Now().Add(-time.Minute)
		r.atStagingCommit([]mergebot.StagingCheck{failed, check(2, "pr-title", actionsApp, "success")}, verdictStatus)
		if s := r.steps(t, 4); s.Verdict != "" || len(s.Pushes) != 2 || s.Cancels["test-arm64 (1)"] != 1 {
			t.Fatalf("staging = %+v; want the cancelled job to explain the failed Actions check, and the commit tested again", s)
		}
	})
}

// A failed check whose own Actions run ended cancelled, stale or startup_failure is no result
// (spec R3), also where that run is not the push's: no member is blamed, and the bot tests the
// commit again. The same failure of a run that ended failure fails the group.
func TestStagingAFailureOfARunWithNoResultHasNoResult(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"cancelled", "failure"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			holdRecoveryPushes(r)
			r.d.ended = map[int64]string{100: "success"}
			r.g.jobs[100] = greenStagingJobs()
			failed := check(700001, mergebot.CIOKCheck, actionsApp, "failure")
			failed.CompletedAt = time.Now().Add(-time.Minute)
			r.atStagingCommit([]mergebot.StagingCheck{failed, check(2, "pr-title", actionsApp, "success")}, verdictStatus)
			r.g.mu.Lock()
			r.g.actionsRuns = func([]int64) []mergebot.GroupRun {
				return []mergebot.GroupRun{{ID: 700, Attempt: 1, Completed: true, Conclusion: end}}
			}
			r.g.mu.Unlock()
			s := r.steps(t, 3)
			if end == "failure" {
				requireRed(t, s)
				return
			}
			if s.Verdict != "" || len(s.Pushes) != 2 || s.Cancels["workflow (cancelled)"] != 1 || runCauses(t, r) != 0 {
				t.Fatalf("staging = %+v; want no result naming the cancelled run, no cause, and the commit tested again", s)
			}
		})
	}
}

// A job that timed out in a run that ended cancelled does not fail a listed check that still runs
// (spec, what must pass on a test branch): the bot stores no timeout, the check waits both waits
// from the run's completion, and then the run has no result.
func TestStagingAJobTimeoutDoesNotFailARunningListedCheck(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	holdRecoveryPushes(r)
	r.d.ended = map[int64]string{100: "cancelled"}
	r.g.jobs[100] = []mergebot.RunJob{{Name: "report", HeadSHA: "sha", Status: "completed", Conclusion: "timed_out"}}
	r.atStagingCommit(stillRunningChecks(), verdictStatus)
	s := r.steps(t, 3)
	if s.Verdict != "" || len(s.Pushes) != 1 || len(s.Pushes[0].TimedOut) != 0 || s.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("staging = %+v; want the completion stored, no timeout, and the running listed check waited for", s)
	}
	r.ageCompletion(t, s, 21)
	if s = r.steps(t, 1); s.Verdict != "" || len(s.Pushes) != 2 || s.Cancels[mergebot.CIOKCheck] != 1 {
		t.Fatalf("staging = %+v; want no result naming %s after both waits", s, mergebot.CIOKCheck)
	}
}

// A commit status is not the check of the App the rules take the check from: its success gives no
// App-pinned listed check the list's success (spec R21), and a list whose only success is such a
// status has no result. The App's own success passes.
func TestStagingAStatusGivesAPinnedCheckNoSuccess(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"neutral", "success"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.StagingChecks = mergebot.StagingCheckLists{stagingRepo: {mergebot.CIOKCheck}}
			r.atStagingCommit([]mergebot.StagingCheck{check(1, mergebot.CIOKCheck, actionsApp, end)},
				mergewindow.CommitStatus{Context: mergebot.CIOKCheck, State: "success"})
			s := r.steps(t, 4)
			if end == "success" {
				requirePassed(t, s)
				return
			}
			requireNoResult(t, s)
		})
	}
}

// A listed check that runs at the commit holds a push whose run GitHub does not list on its ref past
// the start grace: the push waits the grace and both waits for a check from its send, and then the
// run has no result, naming that check.
func TestStagingARunningListedCheckHoldsTheStartGrace(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.atStagingCommit(stillRunningChecks(), verdictStatus)
	s := r.steps(t, 1)
	sentAgo(t, r, s, 11)
	if s = r.steps(t, 1); s.Verdict != "" || len(s.Pushes) != 1 || len(s.Cancels) != 0 {
		t.Fatalf("staging = %+v; want the push to wait for its running listed check past the start grace", s)
	}
	sentAgo(t, r, s, 31)
	if s = r.steps(t, 1); s.Verdict != "" || len(s.Pushes) != 2 || s.Cancels[mergebot.CIOKCheck] != 1 {
		t.Fatalf("staging = %+v; want no result naming %s after the grace and both waits", s, mergebot.CIOKCheck)
	}
}

// A completed run that a readable listing no longer shows is no lost start: its listed checks
// decide, with both waits from its completion.
func TestStagingACompletedRunThatLeavesTheListingIsJudgedByItsChecks(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.d.ended = map[int64]string{100: "success"}
	r.g.jobs[100] = greenStagingJobs()
	r.atStagingCommit(stillRunningChecks(), verdictStatus)
	s := r.steps(t, 2)
	if s.Verdict != "" || len(s.Pushes) != 1 || s.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("staging = %+v; want a completed run that waits for its listed check", s)
	}
	r.g.noRuns = true
	sentAgo(t, r, s, 11)
	if s = r.steps(t, 1); s.Verdict != "" || len(s.Pushes) != 1 || len(s.Cancels) != 0 {
		t.Fatalf("staging = %+v; want no lost start for a completed run", s)
	}
	r.atStagingCommit(passingChecks(), verdictStatus)
	requirePassed(t, r.steps(t, 2))
}

// checksRefused is GitHub refusing every read of the checks at a commit.
type checksRefused struct{ mergebot.StagingReads }

func (checksRefused) ChecksAt(context.Context, string, string, []string) ([]mergebot.StagingCheck, []mergewindow.CommitStatus, error) {
	return nil, nil, errors.New("check runs unreadable")
}

// After a run's completion, checks that cannot be read, or a list that cannot be derived, have no
// result after both waits (spec, what must pass on a test branch): the bot tests the same commit
// again, and the staging does not stall on its first run.
func TestStagingUnreadableChecksAfterCompletionHaveNoResult(t *testing.T) {
	t.Parallel()
	for _, lost := range []string{"checks_refused", "no_list"} {
		t.Run(lost, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.d.ended = map[int64]string{100: "success"}
			r.g.jobs[100] = greenStagingJobs()
			r.atStagingCommit(stillRunningChecks(), verdictStatus)
			s := r.steps(t, 2)
			if s.Verdict != "" || s.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("staging = %+v; want a completed run that waits", s)
			}
			r.ageCompletion(t, s, 21)
			if lost == "checks_refused" {
				r.b.StagingGitHub = checksRefused{StagingReads: r.g}
				s = r.steps(t, 1)
			} else {
				mergebot.StagingEvaluationForTest(r.b, stagingRepo, mergewindow.Snapshot{}, mergewindow.Evaluation{})
				mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
				s = r.first(t)
			}
			if s.Verdict != "" || len(s.Pushes) != 2 || s.Cancels["the listed checks could not be read"] != 1 {
				t.Fatalf("staging = %+v; want no result after both waits, and the same commit tested again", s)
			}
		})
	}
}

// actionsRunsRefused is GitHub refusing every read of the Actions runs behind failed checks.
type actionsRunsRefused struct{ mergebot.StagingReads }

func (actionsRunsRefused) ActionsRunsOfChecks(context.Context, string, string, []mergebot.StagingCheck) ([]mergebot.GroupRun, error) {
	return nil, errors.New("the runs of the commit are unreadable")
}

// A failure whose evidence the bot cannot read falls to the push's deadlines: without a run on the
// push's ref, the start grace; with a run that still runs, its test limit, where the pass whose read
// fails loses the run (UnendedRunWork). Then the bot tests the same commit again.
func TestStagingAnUnreadableFailureEvidenceEndsAtTheDeadline(t *testing.T) {
	t.Parallel()
	t.Run("no_run_on_the_ref", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		holdRecoveryPushes(r)
		r.g.noRuns = true
		r.atStagingCommit([]mergebot.StagingCheck{check(100001, mergebot.CIOKCheck, actionsApp, "failure"), check(2, "pr-title", actionsApp, "success")}, verdictStatus)
		r.b.StagingGitHub = actionsRunsRefused{StagingReads: r.g}
		s := r.steps(t, 2)
		if s.Verdict != "" || len(s.Pushes) != 1 {
			t.Fatalf("staging = %+v; want the push to wait for the failure's evidence", s)
		}
		sentAgo(t, r, s, 11)
		if s = r.steps(t, 1); s.Verdict != "" || len(s.Pushes) != 2 || s.Cancels["start"] != 1 {
			t.Fatalf("staging = %+v; want no result after the start grace", s)
		}
	})
	t.Run("a_run_at_its_limit", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		holdRecoveryPushes(r)
		r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
			{Name: "setup shard", HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 2, FailedSteps: 1, FailedInSetupStep: true},
			{Name: "report", HeadSHA: "sha", Status: "in_progress"}}
		r.b.StagingGitHub = unreadablePushRunFailures{r.g}
		s := r.steps(t, 2)
		if s.Verdict != "" || len(s.Pushes) != 1 || s.Pushes[0].Run != 100 {
			t.Fatalf("staging = %+v; want the running push to wait for its failure evidence", s)
		}
		sentAgo(t, r, s, 6*60+29)
		if s = r.steps(t, 1); s.Verdict != "" || len(s.Pushes) != 1 || len(s.Cancels) != 0 {
			t.Fatalf("staging = %+v; want the running push to wait before its test limit", s)
		}
		sentAgo(t, r, s, 6*60+31)
		if s = r.steps(t, 1); s.Verdict != "" || len(s.Pushes) != 2 || s.Cancels[mergebot.UnendedRunWork] != 1 {
			t.Fatalf("staging = %+v; want the run lost at its test limit as %q", s, mergebot.UnendedRunWork)
		}
	})
}

// A push whose run has not completed at its test limit, 6 hours 30 minutes after its send, ends
// there whether the bot's reads answer or not. Where they answer, the listed checks decide: a
// listed check that still runs has no result, named as the lost work, and a failed status fails
// the group though the Actions evidence of its other failed check cannot be read. Where the read of
// the run fails, the pass fails, and the run is lost as UnendedRunWork. Each waits 6 hours 29
// minutes after the send.
func TestStagingARunNotCompleteAtItsTestLimit(t *testing.T) {
	t.Parallel()
	failed := mergewindow.CommitStatus{Context: verdictStatus.Context, State: "failure"}
	for _, row := range []struct {
		name   string
		title  string
		status mergewindow.CommitStatus
		// unread refuses the run's listing; evidence refuses the Actions runs behind failed checks.
		unread, evidence bool
		red              bool
		lost             string
	}{
		{name: "a_listed_check_that_runs_has_no_result", status: verdictStatus, lost: "pr-title"},
		{name: "a_failed_status_fails_without_the_actions_evidence", title: "success", status: failed, evidence: true, red: true},
		{name: "control_a_read_that_fails_loses_the_run", status: verdictStatus, unread: true, lost: mergebot.UnendedRunWork},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			holdRecoveryPushes(r)
			r.g.jobs[100] = []mergebot.RunJob{{CheckRunID: 100001, Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
				{Name: "report", HeadSHA: "sha", Status: "in_progress"}}
			ciOK := "success"
			if row.red {
				ciOK = "failure"
				r.g.jobs[100][0].Conclusion, r.g.jobs[100][0].Steps, r.g.jobs[100][0].FailedSteps = "failure", 1, 1
			}
			r.atStagingCommit([]mergebot.StagingCheck{check(100001, mergebot.CIOKCheck, actionsApp, ciOK), check(2, "pr-title", actionsApp, row.title)}, row.status)
			var reads mergebot.StagingReads = r.g
			if row.evidence {
				reads = actionsRunsRefused{StagingReads: r.g}
			}
			r.b.StagingGitHub = reads
			s := r.steps(t, 2)
			if s.Verdict != "" || len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || !s.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("staging = %+v; want one push whose bound run runs", s)
			}
			if row.unread {
				r.b.StagingGitHub = &unreadableRunListing{StagingReads: reads, listingErr: errors.New("listing unavailable")}
			}
			sentAgo(t, r, s, 6*60+29)
			if s = r.steps(t, 1); s.Verdict != "" || len(s.Pushes) != 1 || len(s.Cancels) != 0 {
				t.Fatalf("staging = %+v; want the push to wait before its test limit", s)
			}
			sentAgo(t, r, s, 6*60+31)
			s = r.steps(t, 1)
			if row.red {
				requireRed(t, s)
				return
			}
			if s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || s.Cancels[row.lost] != 1 {
				t.Fatalf("staging = %+v; want no result naming %q at the test limit, and the same commit tested again", s, row.lost)
			}
		})
	}
}

// The second wait for a check doubles the setting, so a setting whose double overflows is refused.
func TestParseCheckWaitRefusesAWaitWhoseSecondWaitOverflows(t *testing.T) {
	t.Parallel()
	if wait, err := mergebot.ParseCheckWait("1500000h"); err == nil {
		t.Fatalf("ParseCheckWait(1500000h) = %s, nil; want a refusal", wait)
	}
	if wait, err := mergebot.ParseCheckWait("14m"); err != nil || wait != 14*time.Minute {
		t.Fatalf("ParseCheckWait(14m) = %s, %v; want 14m0s", wait, err)
	}
}
