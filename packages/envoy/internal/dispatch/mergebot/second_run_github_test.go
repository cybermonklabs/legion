//go:build testhooks

package mergebot_test

import (
	"context"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// gitHubReruns stands in for GitHub's reruns of a run's failed jobs (mergebot.StagingReruns). A
// run is at attempt 1 until the bot reruns it or the test advances it. A rerun starts the next
// attempt, which runs until the test ends it (finish); the jobs of the ended attempt are then the
// run's jobs, with check runs newer than the earlier attempt's, as GitHub makes them.
type gitHubReruns struct {
	g  *stagingReads
	mu sync.Mutex
	// runs is each Actions run at the staging commit that behind answers for.
	runs []int64
	// attempts is the newest attempt of each run, 1 where unset; running says it has not ended.
	attempts map[int64]int
	running  map[int64]bool
	// jobsAttempt is the attempt whose jobs stagingReads holds for each run, 1 where unset.
	jobsAttempt map[int64]int
	reran       []int64
}

func newGitHubReruns(g *stagingReads, runs ...int64) *gitHubReruns {
	return &gitHubReruns{g: g, runs: runs, attempts: map[int64]int{}, running: map[int64]bool{}, jobsAttempt: map[int64]int{}}
}

func (f *gitHubReruns) ActionsRun(_ context.Context, _ string, run int64) (mergebot.GroupRun, error) {
	f.mu.Lock()
	out := mergebot.GroupRun{ID: run, Attempt: max(f.attempts[run], 1), HeadSHA: "sha", Completed: !f.running[run]}
	f.mu.Unlock()
	if out.Completed {
		_, out.Conclusion = f.g.runState(run)
	}
	return out, nil
}

func (f *gitHubReruns) RerunFailedJobs(_ context.Context, _ string, run int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reran = append(f.reran, run)
	f.attempts[run] = max(f.attempts[run], 1) + 1
	f.running[run] = true
	return nil
}

// advance makes someone else's rerun of run: its attempt 2 runs.
func (f *gitHubReruns) advance(run int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempts[run] = max(f.attempts[run], 1) + 1
	f.running[run] = true
}

// finish ends the newest attempt of run with jobs, each with a check run of that attempt.
func (f *gitHubReruns) finish(run int64, jobs []mergebot.RunJob) {
	f.mu.Lock()
	attempt := max(f.attempts[run], 1)
	f.running[run] = false
	f.jobsAttempt[run] = attempt
	f.mu.Unlock()
	jobs = slices.Clone(jobs)
	for i := range jobs {
		jobs[i].CheckRunID = run*1000 + int64(attempt)*50 + int64(i) + 1
	}
	f.g.mu.Lock()
	f.g.jobs[run] = jobs
	f.g.mu.Unlock()
}

func (f *gitHubReruns) reranRuns() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reran)
}

// behind answers ActionsRunsOfChecks: the run and attempt of each of the rig's Actions runs whose
// jobs made one of ids.
func (f *gitHubReruns) behind(ids []int64) []mergebot.GroupRun {
	f.mu.Lock()
	runs, attempts := slices.Clone(f.runs), maps.Clone(f.jobsAttempt)
	f.mu.Unlock()
	f.g.mu.Lock()
	defer f.g.mu.Unlock()
	var out []mergebot.GroupRun
	for _, run := range runs {
		for i, job := range f.g.jobsOf(run) {
			if slices.Contains(ids, jobCheckRun(run, i, job)) {
				out = append(out, mergebot.GroupRun{ID: run, Attempt: max(attempts[run], 1), HeadSHA: "sha"})
				break
			}
		}
	}
	return out
}

// gitHubRerunRig is a GitHub-tested staging in mode whose push run 100 failed ci-ok, with a failed
// test that member #2's change reaches, and second runs on (Bot.Reruns).
func gitHubRerunRig(t *testing.T, mode string) (*stagingRig, *landingGitHub, *gitHubReruns) {
	t.Helper()
	r := newStagingRig(t)
	g := wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = mode
	r.b.NewStagingTester = mergebot.TesterGitHub
	r.g.jobs[100] = redStagingJobs()
	r.g.failures[100] = wholeTreeFailures(stagingTestLeg, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
	f := newGitHubReruns(r.g, 100)
	r.g.actionsRuns = f.behind
	r.b.Reruns = f
	return r, g, f
}

// requireRerunPending requires s to have run the failed jobs of want again with no verdict yet: one
// push, no departure, each rerun journaled at the staging commit with the attempt behind its failed
// check.
func requireRerunPending(t *testing.T, r *stagingRig, f *gitHubReruns, want ...mergebot.StagingRerun) mergebot.Staging {
	t.Helper()
	s := r.first(t)
	if s.Verdict != "" || len(s.Pushes) != 1 || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("staging = %+v, departures %+v; want its failed jobs run once more before any verdict", s, recoveryLeft(t, r))
	}
	got := s.Pushes[0].Reruns
	if len(got) != len(want) {
		t.Fatalf("the push journals the reruns %+v; want %+v", got, want)
	}
	for i, rerun := range got {
		w := want[i]
		if rerun.Run != w.Run || rerun.Attempt != w.Attempt || rerun.Commit != s.SHA || rerun.IntendedAt.IsZero() || rerun.Advanced != w.Advanced ||
			rerun.RerunAttempt != w.RerunAttempt || w.Advanced != rerun.RequestedAt.IsZero() || !rerun.RequestedAt.IsZero() && rerun.RequestedAt.Before(rerun.IntendedAt) {
			t.Fatalf("rerun %d = %+v; want run %d attempt %d at %s, advanced %t, journaled before GitHub took it", i, rerun, w.Run, w.Attempt, s.SHA, w.Advanced)
		}
	}
	return s
}

// requireReranAfterItsEnd requires each rerun of s to name its newer attempt, read at or before
// the staging's end at, and journaled before it.
func requireReranAfterItsEnd(t *testing.T, s mergebot.Staging, push int, attempts map[int64]int) {
	t.Helper()
	end := s.EndedAt
	if s.Verdict == mergebot.StagingPassed && !s.TestedAt.IsZero() {
		end = s.TestedAt
	}
	reruns := s.Pushes[push].Reruns
	if len(reruns) != len(attempts) || end.IsZero() {
		t.Fatalf("staging = %+v; want an end after the reruns %v", s, attempts)
	}
	for _, rerun := range reruns {
		if rerun.RerunAttempt != attempts[rerun.Run] || rerun.Commit != s.SHA || rerun.CompletedAt.IsZero() ||
			!rerun.IntendedAt.Before(end) || rerun.CompletedAt.After(end) {
			t.Fatalf("rerun = %+v, staging end %s; want attempt %d of run %d at %s, journaled before the end and read by it",
				rerun, end, attempts[rerun.Run], rerun.Run, s.SHA)
		}
	}
}

// R5 for a GitHub-tested group: before the bot judges a cause, it runs once more the failed jobs of
// the Actions run and attempt behind each failed check of the staging's list, at the same commit,
// and journals both attempts with the commit. The rerun's result decides; there is no third run.
func TestMergeBotRerunsTheRunsBehindFailedChecks(t *testing.T) {
	requireDatabaseInCI(t)

	t.Run("second_runs_off_judge_at_once", func(t *testing.T) {
		r, _, _ := gitHubRerunRig(t, mergebot.ModeStage)
		r.b.Reruns = nil
		r.steps(t, 4)
		requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, testerReachedTarget, 2)
		if s := r.first(t); len(s.Pushes) != 1 || len(s.Pushes[0].Reruns) != 0 {
			t.Fatalf("staging = %+v; want the failure judged at once, with no rerun, while second runs are off", s)
		}
	})

	t.Run("fails_again_reads_its_newer_attempt", func(t *testing.T) {
		// Attempt 1 failed a test no member reaches; attempt 2 fails the one member #2 reaches. The
		// verdict is attempt 2's.
		r, _, f := gitHubRerunRig(t, mergebot.ModeStage)
		r.g.failures[100] = wholeTreeFailures(stagingTestLeg, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
		r.g.attemptFailures = map[int]map[int64]mergebot.RunFailures{2: {100: wholeTreeFailures(stagingTestLeg, testerBuildFailure(testerReachedTarget, "pkg/x.go"))}}
		r.steps(t, 4)
		requireRerunPending(t, r, f, mergebot.StagingRerun{Run: 100, Attempt: 1})
		f.finish(100, redStagingJobs())
		r.steps(t, 4)
		requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, testerReachedTarget, 2)
		s := r.first(t)
		requireReranAfterItsEnd(t, s, 0, map[int64]int{100: 2})
		if got := f.reranRuns(); !slices.Equal(got, []int64{100}) || len(s.Pushes) != 1 || s.Pushes[0].Attempt != 2 {
			t.Fatalf("reran %v, pushes %+v; want run 100 rerun once, no third run, and the push at the attempt it judged, 2", got, s.Pushes)
		}
	})

	t.Run("a_flaky_test_goes_on_mains_record_with_its_run_and_attempt", func(t *testing.T) {
		// Run 100's attempt 1 failed //pkg:x_test, and its rerun passed: the test is flaky. It goes
		// on main's failure document once, at the staging commit, with the failed attempt as its
		// evidence and an owner read at the staging's base.
		r, _, f := gitHubRerunRig(t, mergebot.ModeStage)
		var written []writtenMainFailures
		r.b.Stagings = r.s.WithMainFailureWriter(func(_ context.Context, repo string, batch mergebot.MainFailureBatch, failures map[string]string) error {
			written = append(written, writtenMainFailures{repo: repo, batch: batch, failures: maps.Clone(failures)})
			return nil
		})
		r.steps(t, 4)
		requireRerunPending(t, r, f, mergebot.StagingRerun{Run: 100, Attempt: 1})
		if err := finishFailureRecords(t, r); err != nil || len(written) != 0 {
			t.Fatalf("main failure writes before the rerun ended = %+v, %v; want none", written, err)
		}
		f.finish(100, greenStagingJobs())
		s := r.steps(t, 4)
		if s.Verdict != mergebot.StagingPassed || len(recoveryLeft(t, r)) != 0 {
			t.Fatalf("staging = %+v; want a pass with no departure after the flaky test passed", s)
		}
		for range 2 {
			if err := finishFailureRecords(t, r); err != nil {
				t.Fatal(err)
			}
		}
		evidence := "https://github.com/" + stagingRepo + "/actions/runs/100/attempts/1"
		wrong := func(w writtenMainFailures) bool {
			b := w.batch
			return w.repo != stagingRepo || !b.Flaky || b.Actions != (mergebot.GroupRun{ID: 100, Attempt: 1}) || b.Run.Staging != s.ID || b.Run.Push != 1 ||
				b.Commit != s.SHA || b.BaseSHA != s.BaseSHA || b.Group != s.Group || !maps.Equal(w.failures, map[string]string{testerReachedTarget: evidence})
		}
		if len(written) != 1 || slices.ContainsFunc(written, wrong) {
			t.Fatalf("writes to main's failure document = %+v; want one flaky batch of run 100 attempt 1 at the staging commit %s, base %s, with %s for %s",
				written, s.SHA, s.BaseSHA, evidence, testerReachedTarget)
		}
	})

	t.Run("fails_again_splits_after_its_journal", func(t *testing.T) {
		r, _, f := gitHubRerunRig(t, mergebot.ModeStage)
		r.g.failures[100] = testerGitHubFailure(t, testerUnrelatedTarget)
		r.g.attemptFailures = map[int]map[int64]mergebot.RunFailures{2: {100: testerGitHubFailure(t, testerUnrelatedTarget)}}
		r.steps(t, 4)
		requireRerunPending(t, r, f, mergebot.StagingRerun{Run: 100, Attempt: 1})
		f.finish(100, redStagingJobs())
		s := r.steps(t, 4)
		if s.Verdict != mergebot.StagingSplits {
			t.Fatalf("staging = %+v; want a split after the rerun failed again", s)
		}
		requireReranAfterItsEnd(t, s, 0, map[int64]int{100: 2})
	})

	t.Run("the_run_behind_the_failed_check_not_the_push_run", func(t *testing.T) {
		// The push's own run 100 passed; ci-ok failed in run 700, another Actions run at the staging
		// commit. The bot reruns 700 alone.
		r, _, f := gitHubRerunRig(t, mergebot.ModeStage)
		r.g.jobs[100] = greenStagingJobs()
		r.g.jobs[700] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, CheckRunID: 700001, HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1}}
		r.g.failures[700] = wholeTreeFailures(stagingTestLeg, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
		f.runs = []int64{100, 700}
		r.atStagingCommit([]mergebot.StagingCheck{check(700001, mergebot.CIOKCheck, actionsApp, "failure"), check(2, "pr-title", actionsApp, "success")}, verdictStatus)
		r.steps(t, 4)
		requireRerunPending(t, r, f, mergebot.StagingRerun{Run: 700, Attempt: 1})
		if got := f.reranRuns(); !slices.Equal(got, []int64{700}) {
			t.Fatalf("reran %v; want run 700 alone, whose job is the failed ci-ok, not the push's run 100", got)
		}
		f.finish(700, greenStagingJobs()[:1])
		r.atStagingCommit([]mergebot.StagingCheck{check(700101, mergebot.CIOKCheck, actionsApp, "success"), check(2, "pr-title", actionsApp, "success")}, verdictStatus)
		if s := r.steps(t, 4); s.Verdict != mergebot.StagingPassed || len(recoveryLeft(t, r)) != 0 {
			t.Fatalf("staging = %+v; want a pass once run 700's rerun passed", s)
		}
		requireReranAfterItsEnd(t, r.first(t), 0, map[int64]int{700: 2})
	})

	t.Run("two_runs_each_once_an_advanced_attempt_read", func(t *testing.T) {
		// ci-ok failed in the push's run 100 and pr-title in run 700. Someone already reran 700:
		// the bot reads its attempt 2 and does not rerun it; it reruns 100 once.
		r, _, f := gitHubRerunRig(t, mergebot.ModeStage)
		r.g.failures[700] = wholeTreeFailures(stagingTestLeg, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
		r.atStagingCommit([]mergebot.StagingCheck{check(100001, mergebot.CIOKCheck, actionsApp, "failure"), check(700001, "pr-title", actionsApp, "failure")}, verdictStatus)
		r.g.actionsRuns = func(ids []int64) []mergebot.GroupRun {
			var out []mergebot.GroupRun
			for _, run := range []int64{100, 700} {
				if slices.Contains(ids, run*1000+1) {
					out = append(out, mergebot.GroupRun{ID: run, Attempt: 1, HeadSHA: "sha"})
				}
			}
			return out
		}
		f.advance(700)
		r.steps(t, 4)
		requireRerunPending(t, r, f, mergebot.StagingRerun{Run: 100, Attempt: 1}, mergebot.StagingRerun{Run: 700, Attempt: 1, Advanced: true, RerunAttempt: 2})
		if got := f.reranRuns(); !slices.Equal(got, []int64{100}) {
			t.Fatalf("reran %v; want run 100 once, and run 700's newer attempt read, not rerun", got)
		}
		f.finish(100, greenStagingJobs())
		f.finish(700, greenStagingJobs()[:1])
		r.atStagingCommit([]mergebot.StagingCheck{check(100101, mergebot.CIOKCheck, actionsApp, "success"), check(700101, "pr-title", actionsApp, "success")}, verdictStatus)
		if s := r.steps(t, 4); s.Verdict != mergebot.StagingPassed {
			t.Fatalf("staging = %+v; want a pass once both runs' newer attempts passed", s)
		}
		requireReranAfterItsEnd(t, r.first(t), 0, map[int64]int{100: 2, 700: 2})
		if got := f.reranRuns(); !slices.Equal(got, []int64{100}) {
			t.Fatalf("reran %v; want run 100 once", got)
		}
	})

	t.Run("a_failed_check_with_no_actions_run_tests_the_commit_again", func(t *testing.T) {
		// A failed status of ci-ok has no Actions run to rerun: the bot pushes the same commit to a
		// new test branch, and that run decides, with no third run.
		r, _, f := gitHubRerunRig(t, mergebot.ModeStage)
		r.g.everyRun(greenStagingJobs())
		r.atStagingCommit(passingChecks(), verdictStatus, mergewindow.CommitStatus{Context: mergebot.CIOKCheck, State: "failure"})
		s := r.steps(t, 4)
		if s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushSecondRun || s.Pushes[1].NamedOf != 1 || len(f.reranRuns()) != 0 {
			t.Fatalf("staging = %+v, reran %v; want the commit pushed again as its second run, and no rerun", s, f.reranRuns())
		}
		s = r.steps(t, 4)
		if s.Verdict == "" || len(s.Pushes) != 2 || len(f.reranRuns()) != 0 {
			t.Fatalf("staging = %+v, reran %v; want the second run judged, with no third run", s, f.reranRuns())
		}
	})

	t.Run("a_rerun_waits_past_the_first_runs_stall_then_has_no_result_at_its_limit", func(t *testing.T) {
		// The wait for a rerun runs from its journal: the first run's 30-minute stall does not end
		// it. A rerun that has not ended at the run limit is a run whose checks never ended, which
		// has no result (spec v190, what must pass on a test branch): the bot tests the same commit
		// again, and the group does not stall.
		r, _, f := gitHubRerunRig(t, mergebot.ModeStage)
		s := r.steps(t, 4)
		requireRerunPending(t, r, f, mergebot.StagingRerun{Run: 100, Attempt: 1})
		r.ageCompletion(t, s, 31)
		requireRerunPending(t, r, f, mergebot.StagingRerun{Run: 100, Attempt: 1})
		r.steps(t, 2)
		requireRerunPending(t, r, f, mergebot.StagingRerun{Run: 100, Attempt: 1})
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_reruns set intended_at=intended_at-interval '6 hours 1 minute', requested_at=requested_at-interval '6 hours 1 minute' where staging=$1`, s.ID); err != nil {
			t.Fatal(err)
		}
		s = r.steps(t, 2)
		if s.Verdict == mergebot.StagingStalled || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || len(s.Pushes[1].Reruns) != 0 ||
			!slices.Equal(s.Pushes[0].Cancelled, []string{"the rerun of the failed jobs of Actions run 100 attempt 1"}) {
			t.Fatalf("staging = %+v; want no result once the rerun did not end within 6 hours, and the same commit tested again", s)
		}
		if got := f.reranRuns(); !slices.Equal(got, []int64{100}) {
			t.Fatalf("reran %v; want run 100 once", got)
		}
	})
}
