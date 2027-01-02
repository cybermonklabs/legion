package mergebot_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func notReadyInWindow(r *stagingRig, number int, reason mergebot.LeftOutReason) {
	if reason == mergebot.LeftOutDraft {
		r.readiness.Snapshot.PullRequests[slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == number })].Draft = true
		return
	}
	r.readiness.Evaluation.Admissions[slices.IndexFunc(r.readiness.Evaluation.Admissions, func(a mergewindow.Admission) bool { return a.Number == number })].Kind = mergewindow.Held
}

func TestStagingDropsMembersHeldOrDraftAtTheNextStep(t *testing.T) {
	t.Parallel()
	for _, reason := range []mergebot.LeftOutReason{mergebot.LeftOutHeld, mergebot.LeftOutDraft} {
		t.Run(string(reason), func(t *testing.T) {
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			notReadyInWindow(r, 1, reason)
			r.group.Members = r.group.Members[1:]
			r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Reason: reason}}
			r.recordGroup(t)
			r.step(t)
			if running := r.first(t); running.Verdict != "" || !running.EndedAt.IsZero() {
				t.Fatalf("withdrawn readiness ended the run before its end: %+v", running)
			}
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			first := r.first(t)
			left := departures(t, r, first.ID)
			if first.Verdict != mergebot.StagingPassed || len(first.Cancels) != 0 || len(left) != 1 || left[1].reason != mergebot.LeftNotReady || left[1].test != string(reason) {
				t.Fatalf("staging %+v, departures %+v; want a pass of the others with #1 alone gone not_ready for %s", first, left, reason)
			}
			excluded, err := r.s.ExcludedHeads(t.Context(), stagingRepo, first.Members)
			if err != nil || len(excluded) != 0 {
				t.Fatalf("readiness removal invented exclusions: %+v %v", excluded, err)
			}
		})
	}
}

type causeReadCounted struct {
	*stagingReads
	refuseChanges atomic.Bool
	reads         atomic.Int64
}

func (g *causeReadCounted) FailedTargets(context.Context, string, mergebot.GroupRun) (mergebot.RunFailures, error) {
	g.reads.Add(1)
	return mergebot.RunFailures{}, errors.New("GitHub answered 502 for the failed targets of the run")
}

func (g *causeReadCounted) Changes(ctx context.Context, repo string, number int, head string) (mergebot.MemberChange, error) {
	if !g.refuseChanges.Load() {
		return g.stagingReads.Changes(ctx, repo, number, head)
	}
	g.reads.Add(1)
	return mergebot.MemberChange{}, errors.New("GitHub answered 502 for the changes of the member")
}

// A failed run whose every member is not ready at its end ends not_ready, under either tester, and
// the bot reads no cause of it: no member is left for a cause to name, and the read goes to GitHub.
// While a cause read fails, a bot that reads one keeps the staging open, so no other group starts:
// the build service's tester read the changes of the members before it read their readiness, and
// the GitHub tester read the failed targets of a job that failed in a setup step before it.
func TestStagingReadsNoCauseOfAFailedRunWithNoReadyMemberLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, tester string
		setupStep    bool
	}{
		{mergebot.TesterGitHub, mergebot.TesterGitHub, false},
		{mergebot.TesterBuild, mergebot.TesterBuild, false},
		{"github_setup_step_failure", mergebot.TesterGitHub, true},
	} {
		tester := tc.tester
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			reads := &causeReadCounted{stagingReads: r.g}
			r.b.StagingGitHub = reads
			var finish func(mergebot.Staging, *mergebot.FailedTargetsFile)
			if tester == mergebot.TesterBuild {
				r.b.BuildTester, finish = mergebot.NewBuildLandingRigForTest(t, r.s, []string{"--config=ci"}, testerReachedTarget)
				r.b.NewStagingTester = mergebot.TesterBuild
			}
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			running := r.first(t)
			if running.Tester != tester || running.Verdict != "" || !running.EndedAt.IsZero() || len(running.Members) == 0 {
				t.Fatalf("control: the staging = %+v; want a %s run in flight; logs %s", running, tester, r.logs.String())
			}
			reads.refuseChanges.Store(true)
			for _, m := range running.Members {
				notReadyInWindow(r, m.Number, mergebot.LeftOutDraft)
			}
			switch {
			case finish != nil:
				finish(running, testerBuildFailure(testerReachedTarget, "pkg/x.go"))
			case tc.setupStep:
				r.g.jobs[100] = append(greenStagingJobs(), mergebot.RunJob{CheckRunID: 501, Name: "setup shard", HeadSHA: "sha", Status: "completed",
					Conclusion: "failure", Steps: 2, FailedSteps: 1, FailedInSetupStep: true})
			default:
				r.g.jobs[100] = redStagingJobs()
			}
			r.step(t)
			s := r.first(t)
			left := departures(t, r, s.ID)
			if s.Verdict != mergebot.StagingNotReady || s.EndedAt.IsZero() || len(left) != len(running.Members) || reads.reads.Load() != 0 {
				t.Fatalf("staging %+v, departures %+v, cause reads %d; want not_ready with every member gone and no cause read; logs %s",
					s, left, reads.reads.Load(), r.logs.String())
			}
			for number, l := range left {
				if l.reason != mergebot.LeftNotReady {
					t.Fatalf("departure of #%d = %+v; want not_ready", number, l)
				}
			}
			reads.refuseChanges.Store(false)
			members := r.group.Members
			r.group.Members, r.group.LeftOut = nil, nil
			for _, m := range members {
				r.group.LeftOut = append(r.group.LeftOut, mergebot.LeftOut{Number: m.Number, Reason: mergebot.LeftOutDraft})
			}
			r.recordGroup(t)
			r.group.Members, r.group.LeftOut = members, nil
			for i := range r.readiness.Snapshot.PullRequests {
				r.readiness.Snapshot.PullRequests[i].Draft = false
			}
			r.recordGroup(t)
			for range 2 {
				if len(r.all(t)) < 2 {
					r.step(t)
				}
			}
			if all := r.all(t); len(all) != 2 || all[1].ID == s.ID || all[1].Tester != tester || len(all[1].Members) != len(running.Members) {
				t.Fatalf("stagings = %+v; want the ready group to start a new %s staging after the not_ready end; logs %s", all, tester, r.logs.String())
			}
		})
	}
}

func holdEveryMemberToTheBuildsEnd(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, finish func(mergebot.Staging, *mergebot.FailedTargetsFile)) {
	t.Helper()
	for _, m := range r.first(t).Members {
		notReadyInWindow(r, m.Number, mergebot.LeftOutHeld)
	}
	r.step(t)
	if s := r.first(t); s.Verdict != "" || !s.EndedAt.IsZero() {
		t.Fatalf("held members ended the staging while its build runs: %+v; want it in flight to the run's end; logs %s", s, r.logs.String())
	}
	if tokens, _ := mergebot.BuildWatchForTest(t, tester); tokens == 0 {
		t.Fatalf("control: the build watch stopped reading the run of a staging in flight; logs %s", r.logs.String())
	}
	finish(r.first(t), nil)
	r.step(t)
}

func TestBuildWatchForgetsAStagingWhoseMembersAreHeldWhileItsBuildRuns(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	tester, finish := mergebot.NewBuildLandingRigForTest(t, r.s, nil, "//pkg:core_test")
	r.b.BuildTester, r.b.NewStagingTester = tester, mergebot.TesterBuild
	r.step(t)
	if s := r.first(t); s.Tester != mergebot.TesterBuild || s.Verdict != "" || len(s.Pushes) != 1 {
		t.Fatalf("control: the staging = %+v; want a build staging in flight; logs %s", s, r.logs.String())
	}
	if tokens, _ := mergebot.BuildWatchForTest(t, tester); tokens == 0 {
		t.Fatalf("control: the build watch reads no run token of the staging in flight; logs %s", r.logs.String())
	}
	holdEveryMemberToTheBuildsEnd(t, r, tester, finish)
	if s := r.first(t); s.Verdict != mergebot.StagingNotReady || s.EndedAt.IsZero() {
		t.Fatalf("the staging after its members were held = %+v; want it ended not_ready; logs %s", s, r.logs.String())
	}
	tokens, wakes := mergebot.BuildWatchForTest(t, tester)
	if tokens != 0 {
		t.Fatalf("after its staging ended, the build watch still reads %d run tokens; want none", tokens)
	}
	mergebot.RemoveBuildJobsForTest(t, tester)
	if _, after := mergebot.BuildWatchForTest(t, tester); after != wakes {
		t.Fatalf("deleting the Job of an ended staging woke the bot %d times; want none", after-wakes)
	}
}

type failAfterEndJournal struct {
	*mergebotstore.Store
	failed        atomic.Bool
	failStaging   bool
	stagingFailed atomic.Bool
}

func (j *failAfterEndJournal) BuildEvents(ctx context.Context, repo string, staging uuid.UUID, push int) ([]mergebot.BuildEvent, error) {
	if s, found, err := j.Store.Staging(ctx, repo, staging); err == nil && found && !s.EndedAt.IsZero() && j.failed.CompareAndSwap(false, true) {
		return nil, errors.New("the journal's database is unreachable")
	}
	return j.Store.BuildEvents(ctx, repo, staging, push)
}

func (j *failAfterEndJournal) Staging(ctx context.Context, repo string, id uuid.UUID) (mergebot.Staging, bool, error) {
	s, found, err := j.Store.Staging(ctx, repo, id)
	if err == nil && found && !s.EndedAt.IsZero() && j.failStaging && j.stagingFailed.CompareAndSwap(false, true) {
		return mergebot.Staging{}, false, errors.New("the staging's database is unreachable")
	}
	return s, found, err
}

func TestBuildWatchForgetsAStagingWhoseJournalFailsAfterItEnds(t *testing.T) {
	t.Parallel()
	for _, failStaging := range []bool{false, true} {
		name := "journal_read"
		if failStaging {
			name = "staging_read"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			journal := &failAfterEndJournal{Store: r.s, failStaging: failStaging}
			tester, finish := mergebot.NewBuildLandingRigForTest(t, journal, nil, "//pkg:core_test")
			r.b.BuildTester, r.b.NewStagingTester = tester, mergebot.TesterBuild
			if failStaging {
				r.b.Stagings = journal
			}
			r.step(t)
			if s := r.first(t); s.Tester != mergebot.TesterBuild || s.Verdict != "" || len(s.Pushes) != 1 {
				t.Fatalf("control: the staging = %+v; want a build staging in flight; logs %s", s, r.logs.String())
			}
			if tokens, _ := mergebot.BuildWatchForTest(t, tester); tokens == 0 {
				t.Fatalf("control: the build watch reads no run token of the staging in flight; logs %s", r.logs.String())
			}
			holdEveryMemberToTheBuildsEnd(t, r, tester, finish)
			if s := r.first(t); s.Verdict != mergebot.StagingNotReady || s.EndedAt.IsZero() {
				t.Fatalf("the staging after its members were held = %+v; want it ended not_ready; logs %s", s, r.logs.String())
			}
			if failStaging && !journal.stagingFailed.Load() {
				t.Fatalf("control: no read of the ended staging failed; logs %s", r.logs.String())
			}
			tokens, wakes := mergebot.BuildWatchForTest(t, tester)
			if tokens != 0 {
				t.Fatalf("after its staging ended and the next read failed, the build watch still reads %d run tokens; want none; logs %s", tokens, r.logs.String())
			}
			mergebot.RemoveBuildJobsForTest(t, tester)
			if _, after := mergebot.BuildWatchForTest(t, tester); after != wakes {
				t.Fatalf("deleting the Job of an ended staging woke the bot %d times; want none", after-wakes)
			}
		})
	}
}

func TestStagingAllHeldMembersNeverReceiveAPass(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	r.group.Members = nil
	r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Reason: mergebot.LeftOutHeld}, {Number: 2, Reason: mergebot.LeftOutDraft}, {Number: 3, Reason: mergebot.LeftOutHeld}, {Number: 4, Reason: mergebot.LeftOutDraft}}
	for _, l := range r.group.LeftOut {
		notReadyInWindow(r, l.Number, l.Reason)
	}
	r.recordGroup(t)
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	if got := string(r.first(t).Verdict); got != "not_ready" {
		t.Fatalf("all held/draft members received %s", got)
	}
}

func TestStagingReadinessRemovalDoesNotPreemptForRankOrNewHeads(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	r.group.Members = []mergebot.Member{{Number: 9, Head: "higher-ranked"}, {Number: 1, Head: "head-1-new"}}
	r.group.LeftOut = []mergebot.LeftOut{{Number: 2, Reason: mergebot.LeftOutBeyondSize}}
	r.recordGroup(t)
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	if s := r.first(t); s.Verdict != mergebot.StagingPassed || len(s.Members) != 4 || s.Members[0].Head != "head-1" {
		t.Fatalf("rank or a moved head interrupted the original staging: %+v", s)
	}
}
