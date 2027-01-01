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
