package mergebot_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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

// A push whose run the bot bound, and whose runs GitHub then cannot list, waits for the start
// grace (StagingRunGrace) and both waits for a check (CheckWait) from its push, as a push whose run
// it never saw. Then the run has no result, and the bot tests the same commit again, naming the
// listed check it waited for.
func TestStagingAnUnreadableBoundRunHasNoResultAfterBothWaits(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.everyRun([]mergebot.RunJob{{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "in_progress"}})
	s := r.steps(t, 4)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || !s.Pushes[0].CompletedAt.IsZero() || s.Verdict != "" {
		t.Fatalf("staging = %+v; want a bound run that runs", s)
	}
	r.b.StagingGitHub = &unreadableRunListing{StagingReads: r.g, listingErr: errors.New("listing unavailable")}
	age := func(minutes int) {
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-make_interval(mins => $2) where staging=$1`, s.ID, minutes); err != nil {
			t.Fatal(err)
		}
	}
	age(29)
	if got := r.steps(t, 2); got.Verdict != "" || len(got.Pushes) != 1 || len(got.Cancels) != 0 {
		t.Fatalf("staging = %+v; want the push to wait within the grace and both waits", got)
	}
	age(31)
	got := r.steps(t, 1)
	if got.Verdict != "" || len(got.Pushes) != 2 || got.Pushes[1].Reason != mergebot.PushOutsideCancel || got.Cancels[mergebot.CIOKCheck] != 1 {
		t.Fatalf("staging = %+v; want no result naming %s, and the same commit tested again", got, mergebot.CIOKCheck)
	}
}

// A later push tests the same commit again, whose checks still hold the earlier push's ends: a
// failed listed check decides the later push only where it is a job of that push's run, or once
// that run completed. A failure that is not the push's own when the run reaches its limit
// (StagingRunLimit) has no result, and the bot tests the same commit again.
func TestStagingALaterPushWaitsForItsOwnFailure(t *testing.T) {
	t.Parallel()
	// laterPush fails ci-ok on the first push's run beside a cancelled job, which explains the
	// failure and restarts the staging (spec R3), and binds the second push's run while it runs.
	// The commit still holds the first run's failed ci-ok.
	laterPush := func(t *testing.T) *stagingRig {
		t.Helper()
		r := newStagingRig(t)
		r.d.ended = map[int64]string{100: "failure"}
		r.g.jobs[100] = []mergebot.RunJob{{CheckRunID: 100001, Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
			{Name: "test-arm64 (1)", HeadSHA: "sha", Status: "completed", Conclusion: "cancelled"}}
		for _, run := range []int64{200, 300} {
			r.g.jobs[run] = []mergebot.RunJob{{CheckRunID: run*1000 + 1, Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "in_progress"}}
		}
		r.atStagingCommit([]mergebot.StagingCheck{check(100001, mergebot.CIOKCheck, actionsApp, "failure"), check(2, "pr-title", actionsApp, "success")}, verdictStatus)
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
	t.Run("a_failure_of_the_push's_own_run_decides_while_it_runs", func(t *testing.T) {
		t.Parallel()
		r := laterPush(t)
		r.g.jobs[200] = []mergebot.RunJob{{CheckRunID: 200001, Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
			{Name: "report", HeadSHA: "sha", Status: "in_progress"}}
		r.atStagingCommit([]mergebot.StagingCheck{check(200001, mergebot.CIOKCheck, actionsApp, "failure"), check(2, "pr-title", actionsApp, "success")}, verdictStatus)
		if s := r.steps(t, 2); s.Verdict == "" || s.Verdict == mergebot.StagingPassed || s.Verdict == mergebot.StagingCancelledThrice || len(s.Pushes) != 2 {
			t.Fatalf("staging = %+v; want the second push failed on its own ci-ok while its run runs", s)
		}
	})
	t.Run("a_failure_not_the_push's_own_has_no_result_at_the_run_limit", func(t *testing.T) {
		t.Parallel()
		r := laterPush(t)
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '6 hours 1 minute' where n=2`); err != nil {
			t.Fatal(err)
		}
		s := r.steps(t, 1)
		if s.Verdict != "" || len(s.Pushes) != 3 || s.Pushes[2].Reason != mergebot.PushOutsideCancel || s.Cancels[mergebot.CIOKCheck] != 1 {
			t.Fatalf("staging = %+v; want no result naming %s at the run limit, and the same commit tested again", s, mergebot.CIOKCheck)
		}
	})
}
