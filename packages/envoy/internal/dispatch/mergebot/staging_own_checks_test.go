package mergebot_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// failedOutsideThePushRun is pr-title failed in Actions run 700, a workflow other than the push's,
// beside ci-ok passed: the run of the failure ends as end.
func failedOutsideThePushRun(r *stagingRig, end string, statuses ...mergewindow.CommitStatus) {
	r.atStagingCommit([]mergebot.StagingCheck{check(1, mergebot.CIOKCheck, actionsApp, "success"), check(700001, "pr-title", actionsApp, "failure")}, statuses...)
	r.g.mu.Lock()
	defer r.g.mu.Unlock()
	r.g.actionsRuns = func([]int64) []mergebot.GroupRun {
		return []mergebot.GroupRun{{ID: 700, Attempt: 1, Completed: true, Conclusion: end}}
	}
}

// A listed check that failed in another Actions run than the push's is no job of the push's run: a
// cancelled job of the push's run neither explains it nor gives it no result (spec R3), whether the
// push's run then ended cancelled or passed, and the group fails on it. A failed ci-ok of the
// push's own run beside the same cancelled job is explained by it, and the bot tests the commit
// again (TestStagingAFailureNoJobOfTheRunMadeFailsTheGroup).
func TestStagingAListedFailureOutsideThePushRunStandsBesideACancelledJob(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"cancelled", "success"} {
		t.Run("push_run_"+end, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			holdRecoveryPushes(r)
			r.d.ended = map[int64]string{100: end}
			r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
				{Name: "report", HeadSHA: "sha", Status: "completed", Conclusion: "cancelled"}}
			failedOutsideThePushRun(r, "failure", verdictStatus)
			requireRed(t, r.steps(t, 4))
		})
	}
}

// A failed check of a later attempt of the push's run, which someone ran again, is a job of that
// run though the run's first attempt, whose jobs the bot reads, lists another check run for it: its
// check suite is the run's, which holds the run's jobs at each attempt. The run's cancelled job
// explains it, and the bot tests the commit again. A failed check of the same name in another run's
// check suite is no job of the push's run, whatever its name, and the group fails on it (spec R3).
func TestStagingAJobOfThePushRunIsKnownByItsCheckSuite(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		check, suite int64
		recovers     bool
	}{
		{"a_later_attempt_of_the_push_run", 100051, 100, true},
		{"the_same_name_in_another_run", 700001, 700, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			holdRecoveryPushes(r)
			s := r.steps(t, 1)
			failed := check(row.check, mergebot.CIOKCheck, actionsApp, "failure")
			failed.Suite = row.suite
			r.atStagingCommit([]mergebot.StagingCheck{failed, check(2, "pr-title", actionsApp, "success")}, verdictStatus)
			r.g.mu.Lock()
			r.g.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 100, Attempt: 1, Completed: true, Conclusion: "failure"}, Branch: s.Pushes[0].Ref, Suite: 100}}
			r.g.jobs[100] = []mergebot.RunJob{
				{CheckRunID: 100001, Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
				{CheckRunID: 100002, Name: "shard", HeadSHA: "sha", Status: "completed", Conclusion: "cancelled"}}
			r.g.actionsRuns = func([]int64) []mergebot.GroupRun {
				return []mergebot.GroupRun{{ID: row.suite, Attempt: 1, Completed: true, Conclusion: "failure"}}
			}
			r.g.mu.Unlock()
			if !row.recovers {
				requireRed(t, r.steps(t, 4))
				return
			}
			if s = r.steps(t, 1); len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || s.Cancels["shard"] != 1 || s.Verdict != "" {
				t.Fatalf("staging = %+v; want the cancelled job to explain the later attempt's failure; %s", s, r.logs.String())
			}
		})
	}
}

// A listed check that failed in another run's check suite is known as no job of the push's run
// before the bot reads that run's jobs: where the push's run ended cancelled and GitHub refuses its
// jobs, the failure still fails the group, read from its own run and attempt (spec R3). The bot does
// not test the commit again for the push run's unread jobs.
func TestStagingAFailureInAnotherSuiteNeedsNoJobsOfThePushRun(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		t.Run(map[bool]string{false: "control_jobs_read", true: "jobs_refused"}[refused], func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			holdRecoveryPushes(r)
			s := r.steps(t, 1)
			failed := check(700001, "pr-title", actionsApp, "failure")
			failed.Suite = 700
			r.atStagingCommit([]mergebot.StagingCheck{check(100001, mergebot.CIOKCheck, actionsApp, "success"), failed}, verdictStatus)
			r.g.mu.Lock()
			r.g.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 100, Attempt: 1, Completed: true, Conclusion: "cancelled"}, Branch: s.Pushes[0].Ref, Suite: 100}}
			r.g.jobs[100] = []mergebot.RunJob{
				{CheckRunID: 100001, Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
				{CheckRunID: 100002, Name: "shard", HeadSHA: "sha", Status: "completed", Conclusion: "cancelled"}}
			r.g.actionsRuns = func([]int64) []mergebot.GroupRun {
				return []mergebot.GroupRun{{ID: 700, Attempt: 1, Completed: true, Conclusion: "failure"}}
			}
			r.g.mu.Unlock()
			if refused {
				r.b.StagingGitHub = &unreadableCompletedJobs{StagingReads: r.g}
			}
			requireRed(t, r.steps(t, 4))
		})
	}
}

// A failed status, or a failed check run of another App, is a definite failure: a listed Actions
// check whose run ended cancelled beside it has no result, and the group still fails (spec R3). A
// failure of another App has no Actions run, so the bot does not wait to find one; where it cannot
// read the Actions runs behind the other failed checks, the failure of the other App still fails
// the group once both waits end.
func TestStagingAFailureOfAnotherAppStandsBesideAFailureWithNoResult(t *testing.T) {
	t.Parallel()
	failedVerdict := mergewindow.CommitStatus{Context: "review-status", State: "failure"}
	t.Run("a_failed_status_beside_a_check_of_a_cancelled_run", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		holdRecoveryPushes(r)
		r.d.ended = map[int64]string{100: "success"}
		failedOutsideThePushRun(r, "cancelled", failedVerdict)
		requireRed(t, r.steps(t, 4))
	})
	t.Run("a_lone_failed_check_of_another_app", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		holdRecoveryPushes(r)
		r.d.ended = map[int64]string{100: "success"}
		r.atStagingCommit(append(passingChecks(), check(9, "review-status", otherCheckApp, "failure")))
		r.b.StagingGitHub = actionsRunsRefused{r.g}
		requireRed(t, r.steps(t, 4))
	})
	t.Run("a_failed_status_beside_unreadable_actions_runs", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		holdRecoveryPushes(r)
		r.d.ended = map[int64]string{100: "success"}
		failedOutsideThePushRun(r, "failure", failedVerdict)
		r.b.StagingGitHub = actionsRunsRefused{r.g}
		s := r.steps(t, 3)
		if s.Verdict != "" || len(s.Pushes) != 1 || s.Pushes[0].CompletedAt.IsZero() {
			t.Fatalf("staging = %+v; want the completed run to wait for the failure's evidence", s)
		}
		r.ageCompletion(t, s, 21)
		requireRed(t, r.steps(t, 1))
	})
	t.Run("a_failed_status_beside_unreadable_failed_test_files", func(t *testing.T) {
		// The Actions runs behind the failed checks are listed, but their failed-test files cannot be
		// read: the failed status still fails the group once both waits end, as where the runs
		// cannot be listed.
		t.Parallel()
		r := newStagingRig(t)
		holdRecoveryPushes(r)
		r.d.ended = map[int64]string{100: "success"}
		failedOutsideThePushRun(r, "failure", failedVerdict)
		r.b.StagingGitHub = unreadableStagingCause{r.g}
		s := r.steps(t, 3)
		if s.Verdict != "" || len(s.Pushes) != 1 || s.Pushes[0].CompletedAt.IsZero() {
			t.Fatalf("staging = %+v; want the completed run to wait for the failure's evidence", s)
		}
		r.ageCompletion(t, s, 21)
		requireRed(t, r.steps(t, 1))
	})
}

// secondPush is a rig at the staging's second push, whose run 200 the bot bound while it runs: the
// first push's ci-ok failed beside a cancelled job, which explains the failure, and the commit still
// holds that failed check run of run 100.
func secondPush(t *testing.T) *stagingRig {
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
	if s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Run != 200 || !s.Pushes[1].CompletedAt.IsZero() {
		t.Fatalf("staging = %+v; want the second push's run bound while it runs", s)
	}
	return r
}

// A later push tests the same commit again, which still holds the earlier push's checks and
// statuses (spec R21, what must pass on a test branch): only the push's own pass it. An earlier
// push's status, set before the push, is not the push's; nor is a check run of the earlier push's
// Actions run, though it ends after the push was sent; nor a check run of another App that started
// before the push. Each waits for the push's own, and the push's own passes it. A newer check run of
// the earlier push's run, which someone ran again, does not hide the push's own: the bot keeps the
// push's check runs first, and then the newest of each name.
func TestStagingALaterPushPassesOnlyOnItsOwnChecks(t *testing.T) {
	t.Parallel()
	// A time GitHub gives after the push: a subtest may start well after its parent.
	later := func() time.Time { return time.Now().Add(time.Minute) }
	earlier := time.Now().Add(-7 * time.Hour)
	own := check(200001, mergebot.CIOKCheck, actionsApp, "success")
	t.Run("an_earlier_status", func(t *testing.T) {
		t.Parallel()
		r := secondPush(t)
		r.atStagingCommit([]mergebot.StagingCheck{own, check(2, "pr-title", actionsApp, "success")},
			mergewindow.CommitStatus{Context: "review-status", State: "success", At: earlier})
		if s := r.steps(t, 3); s.Verdict != "" || len(s.Pushes) != 2 {
			t.Fatalf("staging = %+v; want the second push to wait for its own review-status", s)
		}
		r.atStagingCommit([]mergebot.StagingCheck{own, check(2, "pr-title", actionsApp, "success")},
			mergewindow.CommitStatus{Context: "review-status", State: "success", At: later()})
		if s := r.steps(t, 2); s.Verdict != mergebot.StagingPassed || len(s.Pushes) != 2 {
			t.Fatalf("staging = %+v; want the second push passed on its own review-status", s)
		}
	})
	t.Run("an_earlier_runs_check_that_ends_after_the_send", func(t *testing.T) {
		t.Parallel()
		r := secondPush(t)
		stale := check(100001, mergebot.CIOKCheck, actionsApp, "success")
		stale.CompletedAt = later()
		r.atStagingCommit([]mergebot.StagingCheck{stale, check(2, "pr-title", actionsApp, "success")}, verdictStatus)
		if s := r.steps(t, 3); s.Verdict != "" || len(s.Pushes) != 2 {
			t.Fatalf("staging = %+v; want the second push to wait for its own ci-ok", s)
		}
		r.atStagingCommit([]mergebot.StagingCheck{stale, own, check(2, "pr-title", actionsApp, "success")}, verdictStatus)
		if s := r.steps(t, 2); s.Verdict != mergebot.StagingPassed || len(s.Pushes) != 2 {
			t.Fatalf("staging = %+v; want the second push passed on its own ci-ok", s)
		}
	})
	t.Run("another_apps_check_that_started_before_the_push", func(t *testing.T) {
		t.Parallel()
		r := secondPush(t)
		stale := check(9, "review-status", otherCheckApp, "success")
		stale.StartedAt, stale.CompletedAt = earlier, later()
		r.atStagingCommit([]mergebot.StagingCheck{own, check(2, "pr-title", actionsApp, "success"), stale})
		if s := r.steps(t, 3); s.Verdict != "" || len(s.Pushes) != 2 {
			t.Fatalf("staging = %+v; want the second push to wait for its own review-status", s)
		}
		fresh := check(10, "review-status", otherCheckApp, "success")
		fresh.StartedAt, fresh.CompletedAt = later(), later()
		r.atStagingCommit([]mergebot.StagingCheck{own, check(2, "pr-title", actionsApp, "success"), fresh})
		if s := r.steps(t, 2); s.Verdict != mergebot.StagingPassed || len(s.Pushes) != 2 {
			t.Fatalf("staging = %+v; want the second push passed on its own review-status", s)
		}
	})
	t.Run("a_newer_rerun_of_the_earlier_runs_check", func(t *testing.T) {
		t.Parallel()
		r := secondPush(t)
		rerun := check(300001, mergebot.CIOKCheck, actionsApp, "failure")
		rerun.Suite = 100
		r.atStagingCommit([]mergebot.StagingCheck{own, rerun, check(2, "pr-title", actionsApp, "success")}, verdictStatus)
		if s := r.steps(t, 2); s.Verdict != mergebot.StagingPassed || len(s.Pushes) != 2 {
			t.Fatalf("staging = %+v; want the second push passed on its own ci-ok, beside a newer rerun of the first push's run", s)
		}
	})
}

// A listed status that is pending at the commit holds a push whose run GitHub does not list past
// the start grace, as a running listed check run does: the push waits the grace and both waits for
// a check from its send, and then the run has no result, naming that status.
func TestStagingAPendingListedStatusHoldsTheStartGrace(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.atStagingCommit(passingChecks(), mergewindow.CommitStatus{Context: "review-status", State: "pending"})
	s := r.steps(t, 1)
	sentAgo(t, r, s, 11)
	if s = r.steps(t, 1); s.Verdict != "" || len(s.Pushes) != 1 || len(s.Cancels) != 0 {
		t.Fatalf("staging = %+v; want the push to wait for its pending listed status past the start grace", s)
	}
	sentAgo(t, r, s, 31)
	if s = r.steps(t, 1); s.Verdict != "" || len(s.Pushes) != 2 || s.Cancels["review-status"] != 1 {
		t.Fatalf("staging = %+v; want no result naming review-status after the grace and both waits", s)
	}
}

// A cancelled job that no list names, in a push run that still runs, does not cut the wait for a
// listed check that runs (spec R21, what must pass on a test branch): the push waits, and the
// listed check's pass passes it.
func TestStagingACancelledUnlistedJobDoesNotCutAListedChecksWait(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
		{Name: "report", HeadSHA: "sha", Status: "completed", Conclusion: "cancelled"},
		{Name: "shard", HeadSHA: "sha", Status: "in_progress"}}
	r.atStagingCommit(passingChecks(), mergewindow.CommitStatus{Context: "review-status", State: "pending"})
	if s := r.steps(t, 4); s.Verdict != "" || len(s.Pushes) != 1 || len(s.Cancels) != 0 {
		t.Fatalf("staging = %+v; want the push to wait for its running listed status", s)
	}
	r.atStagingCommit(passingChecks(), verdictStatus)
	requirePassed(t, r.steps(t, 2))
}

// Both waits for a listed check run from the push run's own completion, as GitHub gives it, not
// from when the bot first saw the run completed (spec, what must pass on a test branch): a run that
// GitHub says ended 25 minutes ago, first seen now, has no result at once where its listed check
// still runs. Where GitHub gives no completion, the waits run from the bot's sight of it.
func TestStagingTheCheckWaitRunsFromTheRunsOwnCompletion(t *testing.T) {
	t.Parallel()
	for _, given := range []bool{true, false} {
		name := "completion_given"
		if !given {
			name = "control_no_completion_given"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.atStagingCommit(stillRunningChecks(), verdictStatus)
			s := r.steps(t, 1)
			sentAgo(t, r, s, 40)
			r.d.ended = map[int64]string{100: "success"}
			if given {
				r.d.endedAt = map[int64]time.Time{100: time.Now().Add(-25 * time.Minute)}
			}
			s = r.steps(t, 3)
			if !given {
				requireWaits(t, s)
				return
			}
			if s.Verdict != "" || len(s.Pushes) != 2 || s.Cancels[mergebot.CIOKCheck] != 1 {
				t.Fatalf("staging = %+v; want no result naming %s, both waits over since the run's own completion", s, mergebot.CIOKCheck)
			}
		})
	}
}

type checkWaitsSeen struct {
	mergebot.StagingStore
	mu    sync.Mutex
	waits []time.Duration
}

func (s *checkWaitsSeen) ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string, named []int, reason string, checkWait time.Duration) (map[string]int, bool, error) {
	s.mu.Lock()
	s.waits = append(s.waits, checkWait)
	s.mu.Unlock()
	return s.StagingStore.ObserveCancels(ctx, repo, id, n, run, works, named, reason, checkWait)
}

func (s *checkWaitsSeen) seen() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.waits)
}

func checkWaitText(wait *time.Duration) string {
	if wait == nil {
		return "none"
	}
	return wait.String()
}

// A push that the bot gives up keeps the wait for a listed check that the bot was under: the
// deployment's DISPATCH_MERGE_BOT_CHECK_WAIT (Bot.CheckWait), or CheckWait where that is zero. A
// reader can then judge whether both waits ended before the bot gave the push up. Here the push's
// run ended 25 minutes ago and ci-ok still runs, so both waits are over under either wait.
func TestStagingAGivenUpPushKeepsTheBotsCheckWait(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		wait, want time.Duration
	}{
		{name: "set", wait: 4 * time.Minute, want: 4 * time.Minute},
		{name: "zero", want: mergebot.CheckWait},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.CheckWait = row.wait
			seen := &checkWaitsSeen{StagingStore: r.s}
			r.b.Stagings = seen
			r.atStagingCommit(stillRunningChecks(), verdictStatus)
			s := r.steps(t, 1)
			sentAgo(t, r, s, 40)
			r.d.ended = map[int64]string{100: "success"}
			r.d.endedAt = map[int64]time.Time{100: time.Now().Add(-25 * time.Minute)}
			s = r.steps(t, 3)
			if s.Verdict != "" || len(s.Pushes) < 2 || s.Cancels[mergebot.CIOKCheck] != 1 {
				t.Fatalf("staging = %+v; want the first push given up, naming %s", s, mergebot.CIOKCheck)
			}
			if waits := seen.seen(); len(waits) == 0 || slices.ContainsFunc(waits, func(w time.Duration) bool { return w != row.want }) {
				t.Errorf("the bot stored its lost work under check waits %v; want %s", waits, row.want)
			}
			if got := s.Pushes[0].CancelCheckWait; got == nil || *got != row.want {
				t.Errorf("the given-up push reads check wait %s; want %s", checkWaitText(got), row.want)
			}
			if got := s.Pushes[1].CancelCheckWait; got != nil {
				t.Errorf("the next push, with no lost work, reads check wait %s; want none", checkWaitText(got))
			}
		})
	}
}

// A recovery that stopped after it stored its lost work is no new cancel when the next step
// resumes it: the push keeps the wait it was stored under, though the deployment changed the wait
// in between and the resume passes the new one.
func TestStagingAResumedRecoveryKeepsItsFirstCheckWait(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.CheckWait = 4 * time.Minute
	r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.d.ended = map[int64]string{100: "startup_failure"}
	r.g.jobs[100] = []mergebot.RunJob{}
	stop := &stagingStop{at: "after_observe_cancels"}
	seen := &checkWaitsSeen{StagingStore: &stoppingStagingStore{StagingStore: r.s, stop: stop}}
	r.b.Stagings = seen
	for range 3 {
		if r.step(t); stop.hit {
			break
		}
	}
	if s := r.first(t); !stop.hit || len(s.Pushes) != 1 || s.Pushes[0].CancelCheckWait == nil || *s.Pushes[0].CancelCheckWait != 4*time.Minute {
		t.Fatalf("the recovery did not stop after it stored its work under 4m0s: hit=%t %+v", stop.hit, s)
	}
	r.b.CheckWait = 7 * time.Minute
	r.g.noRuns = true
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes'`); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	s := r.first(t)
	if s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel {
		t.Fatalf("the next step did not finish the stored recovery: %+v", s)
	}
	if waits := seen.seen(); !slices.Equal(waits, []time.Duration{4 * time.Minute, 7 * time.Minute}) {
		t.Errorf("control: the stores passed check waits %v; want the first store's 4m0s, then the resume's 7m0s", waits)
	}
	if got := s.Pushes[0].CancelCheckWait; got == nil || *got != 4*time.Minute {
		t.Errorf("the resumed recovery's push reads check wait %s; want the first store's 4m0s", checkWaitText(got))
	}
}

// A started test that the bot ends as lost at its limit keeps the bot's check wait with its lost
// work, as each other lost work does: the wait configured when the bot stored it (Bot.CheckWait),
// though the bot did not wait for a listed check there. Here the wait is 4 minutes, not the default
// CheckWait, for a GitHub run whose reads fail and for a build that no bot can read.
func TestStagingAnUnendedTestKeepsTheBotsCheckWait(t *testing.T) {
	t.Parallel()
	t.Run("github", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		r.b.CheckWait = 4 * time.Minute
		r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
		// The push that runs again has listed checks that have not ended, so it waits.
		r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
		r.step(t)
		s := r.first(t)
		r.b.StagingGitHub = &failingRunReads{StagingReads: r.g, failing: true, reads: map[int64]int{}}
		r.ageSend(t, s, 1, "6 hours 31 minutes")
		r.step(t)
		wantRanAgain(t, r, unendedRunWork, mergebot.PushOutsideCancel)
		if got := r.first(t).Pushes[0].CancelCheckWait; got == nil || *got != 4*time.Minute {
			t.Errorf("the lost run's push reads check wait %s; want the bot's 4m0s", checkWaitText(got))
		}
	})
	t.Run("build", func(t *testing.T) {
		t.Parallel()
		r, s := startedLongAgoBuildRig(t, nil, noBuildTester, "9 hours 30 minutes")
		r.b.CheckWait = 4 * time.Minute
		r.ageSend(t, s, 1, "9 hours 31 minutes")
		r.step(t)
		wantRanAgain(t, r, mergebot.BuildServiceWork, mergebot.PushRunsAgain)
		if got := r.first(t).Pushes[0].CancelCheckWait; got == nil || *got != 4*time.Minute {
			t.Errorf("the lost build's push reads check wait %s; want the bot's 4m0s", checkWaitText(got))
		}
	})
}

// The landing's read of the checks at the staging commit keeps the checks of the push that passed,
// as the staging's judgment did (spec R21): an end of another App's check that the first push left
// there, which the second push's pass did not count, does not stop the landing.
func TestMergeBotTheLandingReadKeepsThePassingPushsChecks(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	requireExternalCheck(r, externalCheck)
	earlier := time.Now().Add(-7 * time.Hour)
	cancelled := check(9, externalCheck, otherCheckApp, "cancelled")
	cancelled.StartedAt, cancelled.CompletedAt = earlier, earlier
	r.atStagingCommit(append(passingChecks(), cancelled), verdictStatus)
	g := wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	lease := r.b.WindowLease
	r.b.WindowLease = func(context.Context, func(context.Context) error) (bool, error) { return false, nil }
	s := r.steps(t, 1)
	for i := 0; i < 8 && len(s.Pushes) < 2; i++ {
		s = r.steps(t, 1)
	}
	if s.Verdict != "" || len(s.Pushes) != 2 || s.Cancels[externalCheck] != 1 {
		t.Fatalf("staging = %+v; want the first push's cancelled %s to give it no result", s, externalCheck)
	}
	passed := check(10, externalCheck, otherCheckApp+1, "success")
	passed.StartedAt, passed.CompletedAt = time.Now().Add(time.Minute), time.Now().Add(time.Minute)
	r.atStagingCommit(append(passingChecks(), cancelled, passed), verdictStatus)
	for i := 0; i < 8 && s.Verdict == ""; i++ {
		s = r.steps(t, 1)
	}
	if s.Verdict != mergebot.StagingPassed || len(s.Pushes) != 2 {
		t.Fatalf("staging = %+v; want the second push passed on its own %s", s, externalCheck)
	}
	r.b.WindowLease = lease
	r.landSteps(t, g, 6)
	if s = r.first(t); len(g.merges()) != 4 {
		t.Fatalf("staging = %+v, merges %v; want the landing to merge the four members on the second push's checks", s, g.merges())
	}
}
