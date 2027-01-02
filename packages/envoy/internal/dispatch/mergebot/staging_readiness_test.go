package mergebot_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

func TestStagingDropsMembersHeldOrDraftAtTheNextStep(t *testing.T) {
	t.Parallel()
	for _, reason := range []mergebot.LeftOutReason{mergebot.LeftOutHeld, mergebot.LeftOutDraft} {
		t.Run(string(reason), func(t *testing.T) {
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			r.group.Members = r.group.Members[1:]
			r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Reason: reason}}
			r.recordGroup(t)
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			first := r.first(t)
			if string(first.Verdict) != "not_ready" || len(first.Cancels) != 0 {
				t.Fatalf("withdrawn readiness still authorized the old staging: %+v", first)
			}
			excluded, err := r.s.ExcludedHeads(t.Context(), stagingRepo, first.Members)
			if err != nil || len(excluded) != 0 {
				t.Fatalf("readiness removal invented exclusions: %+v %v", excluded, err)
			}
			r.step(t)
			all := r.all(t)
			if len(all) != 2 || len(all[1].Members) != 3 {
				t.Fatalf("remaining ready members were not rebuilt: %+v; %s", all, r.logs.String())
			}
			for _, m := range all[1].Members {
				if m.Number == 1 {
					t.Fatalf("held/draft member remained in the rebuilt staging: %+v", all[1])
				}
			}
		})
	}
}

func TestBuildWatchForgetsAStagingThatEndsWhileItsBuildRuns(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	tester, _ := mergebot.NewBuildLandingRigForTest(t, r.s, nil, "//pkg:core_test")
	r.b.BuildTester, r.b.NewStagingTester = tester, mergebot.TesterBuild
	r.step(t)
	if s := r.first(t); s.Tester != mergebot.TesterBuild || s.Verdict != "" || len(s.Pushes) != 1 {
		t.Fatalf("control: the staging = %+v; want a build staging in flight; logs %s", s, r.logs.String())
	}
	if tokens, _ := mergebot.BuildWatchForTest(t, tester); tokens == 0 {
		t.Fatalf("control: the build watch reads no run token of the staging in flight; logs %s", r.logs.String())
	}
	r.group.Members = r.group.Members[1:]
	r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Reason: mergebot.LeftOutHeld}}
	r.recordGroup(t)
	r.step(t)
	if s := r.first(t); s.Verdict != mergebot.StagingNotReady || s.EndedAt.IsZero() {
		t.Fatalf("the staging after its member was held = %+v; want it ended not_ready; logs %s", s, r.logs.String())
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

// A new staging takes the tester its repository's entry names, over the value for every other
// repository: build over github, and github over build, as production gives Legion build and the
// proof repository github (plan task t-tester-per-repo).
func TestNewStagingTakesItsRepositorysTester(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		all    string
		byRepo map[string]string
		want   string
	}{
		{name: "entry_build_over_github", all: mergebot.TesterGitHub,
			byRepo: map[string]string{stagingRepo: mergebot.TesterBuild, "acme/spike": mergebot.TesterGitHub}, want: mergebot.TesterBuild},
		{name: "entry_github_over_build", all: mergebot.TesterBuild,
			byRepo: map[string]string{stagingRepo: mergebot.TesterGitHub, "acme/legion": mergebot.TesterBuild}, want: mergebot.TesterGitHub},
		{name: "control_build_for_every_repository", all: mergebot.TesterBuild, want: mergebot.TesterBuild},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			tester, _ := mergebot.NewBuildLandingRigForTest(t, r.s, nil, "//pkg:core_test")
			r.b.BuildTester, r.b.NewStagingTester, r.b.NewStagingTesters = tester, row.all, row.byRepo
			r.step(t)
			if s := r.first(t); s.Tester != row.want || s.Verdict != "" || len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() {
				t.Fatalf("the new staging = %+v; want one sent push tested by %s; logs %s", s, row.want, r.logs.String())
			}
		})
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
			tester, _ := mergebot.NewBuildLandingRigForTest(t, journal, nil, "//pkg:core_test")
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
			r.group.Members = r.group.Members[1:]
			r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Reason: mergebot.LeftOutHeld}}
			r.recordGroup(t)
			r.step(t)
			if s := r.first(t); s.Verdict != mergebot.StagingNotReady || s.EndedAt.IsZero() {
				t.Fatalf("the staging after its member was held = %+v; want it ended not_ready; logs %s", s, r.logs.String())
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
