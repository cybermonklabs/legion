package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A member that turns draft or closes after its group passed leaves the landing as not ready, and
// the others merge in the same step: the landing does not wait for that member.
func TestMergeBotLandsTheOthersWhenAMemberStopsBeingReadyAfterThePass(t *testing.T) {
	t.Parallel()
	third := func(p mergewindow.PullRequest) bool { return p.Number == 3 }
	for _, tc := range []struct {
		name, test string
		change     func(t *testing.T, r *stagingRig, g *landingGitHub)
	}{
		{"draft", "member #3 is not ready: draft", func(t *testing.T, r *stagingRig, _ *landingGitHub) {
			r.readiness.Snapshot.PullRequests[slices.IndexFunc(r.readiness.Snapshot.PullRequests, third)].Draft = true
			if _, err := r.p.Exec(t.Context(), `update pull_request_window_facts set draft=true where repo=$1 and number=3`, stagingRepo); err != nil {
				t.Fatal(err)
			}
		}},
		{"closed", "member #3 is absent from the latest window read", func(t *testing.T, r *stagingRig, g *landingGitHub) {
			g.mu.Lock()
			g.pulls[3].closed = true
			g.mu.Unlock()
			r.readiness.Snapshot.PullRequests = slices.DeleteFunc(r.readiness.Snapshot.PullRequests, third)
			r.readiness.Evaluation.Admissions = slices.DeleteFunc(r.readiness.Evaluation.Admissions, func(a mergewindow.Admission) bool { return a.Number == 3 })
			if _, err := r.p.Exec(t.Context(), `update pull_request_heads set state='closed' where repo=$1 and number=3`, stagingRepo); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			withLandingGit(r, g, nil)
			tc.change(t, r, g)
			r.step(t)
			requireLanded(t, r, g, "merge #1 head-1", "merge #2 head-2", "merge #4 head-4")
			d := departures(t, r, r.first(t).ID)
			if len(d) != 1 || d[3].reason != mergebot.LeftNotReady || !strings.Contains(d[3].test, tc.test) {
				t.Fatalf("departures = %+v; want #3 alone, not ready, naming %q", d, tc.test)
			}
		})
	}
}

// A landing whose members all left merged nothing, so its staging does not stand for them: they are
// tested again at the same heads on the same base. After GitHub's refusal they first wait the cooldown
// of a stalled staging, since the merge window still reads them ready.
func TestALandingThatMergedNothingLetsItsMembersBeTestedAgain(t *testing.T) {
	t.Parallel()
	draft := func(t *testing.T, r *stagingRig, on bool) {
		t.Helper()
		r.readiness.Snapshot.PullRequests[slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 1 })].Draft = on
		if _, err := r.p.Exec(t.Context(), `update pull_request_window_facts set draft=$2 where repo=$1 and number=1`, stagingRepo, on); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name          string
		leave, comes  func(*testing.T, *stagingRig, *landingGitHub)
		reason        string
		verdict       mergebot.StagingVerdict
		waitsCooldown bool
	}{
		{"GitHub refused it", func(_ *testing.T, _ *stagingRig, g *landingGitHub) { g.refuse[1] = "Approval withdrawn" },
			func(_ *testing.T, _ *stagingRig, g *landingGitHub) { delete(g.refuse, 1) }, mergebot.LeftNotReady, mergebot.StagingStalled, true},
		{"it was not ready", func(t *testing.T, r *stagingRig, _ *landingGitHub) { draft(t, r, true) },
			func(t *testing.T, r *stagingRig, _ *landingGitHub) { draft(t, r, false) }, mergebot.LeftNotReady, mergebot.StagingNotReady, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRigWithSize(t, 1)
			withLandingGit(r, g, nil)
			row.leave(t, r, g)
			for range 4 {
				if !r.first(t).EndedAt.IsZero() {
					break
				}
				r.step(t)
				moveMergeCallEndsBack(t, r, 16)
			}
			first := r.first(t)
			if d := departures(t, r, first.ID); len(d) != 1 || d[1].reason != row.reason || first.EndedAt.IsZero() || first.Verdict != row.verdict || landed(t, r) {
				t.Fatalf("departures %+v, staging %+v; want #1 out as %s and the staging ended %s\n%s", d, first, row.reason, row.verdict, r.logs.String())
			}
			row.comes(t, r, g)
			r.step(t)
			if row.waitsCooldown {
				if n := len(r.all(t)); n != 1 {
					t.Fatalf("%d stagings before the cooldown ended, want 1", n)
				}
				if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set ended_at=ended_at-interval '31 minutes' where repo=$1`, stagingRepo); err != nil {
					t.Fatal(err)
				}
				r.step(t)
			}
			if again := r.all(t); len(again) != 2 || again[1].BaseSHA != first.BaseSHA || len(again[1].Members) != 1 || again[1].Members[0].Head != "head-1" {
				t.Fatalf("stagings = %+v; want #1 tested again at the same head on the same base\n%s", again, r.logs.String())
			}
		})
	}
}

// A landing whose every member left before the mode changed to stage merged nothing: the stop
// discards it, and it does not end as landed.
func TestALandingThatMergedNothingDoesNotEndAsLandedInStageMode(t *testing.T) {
	t.Parallel()
	r, _ := newLandingRigWithSize(t, 1)
	first := r.first(t)
	if err := r.s.RecordLandingDeparture(t.Context(), []mergebot.StagingLeft{{Repo: stagingRepo, Staging: first.ID, Number: 1, Head: "head-1", Reason: mergebot.LeftNotReady}}...); err != nil {
		t.Fatal(err)
	}
	holdNewStagings(r)
	r.b.Modes[stagingRepo] = mergebot.ModeStage
	r.step(t)
	if landed(t, r) || !discarded(t, r) {
		t.Fatalf("staging %+v, discarded %t; want the landing that merged nothing discarded, not landed\n%s", r.first(t), discarded(t, r), r.logs.String())
	}
}

// A member that leaves a landing as `conflict` conflicted with main as it stood then. Readiness
// keeps a head that conflicts with the current main out of a group, so once main no longer holds
// the conflicting change the member enters the next group at the same head.
func TestMergeBotStagesALandingConflictAgainOnceMainNoLongerConflicts(t *testing.T) {
	t.Parallel()
	r, g := newLandingRig(t)
	conflicting := map[int][]string{2: {"pkg/x.go"}}
	withLandingGit(r, g, conflicting)
	r.step(t)
	requireLanded(t, r, g, "merge #1 head-1", "merge #3 head-3", "merge #4 head-4")
	requireDeparture(t, r, 2, mergebot.LeftConflict, "pkg/x.go")
	landing := r.first(t).ID
	delete(conflicting, 2)
	outsidePush(g)
	r.group.Members, r.group.Size, r.group.BaseSHA = []mergebot.Member{{Number: 2, Head: "head-2"}}, 1, g.main
	r.recordGroup(t)
	r.step(t)
	all := r.all(t)
	if i := slices.IndexFunc(all, func(s mergebot.Staging) bool { return s.ID != landing }); i < 0 || !sameMembers(all[i].Members, r.group.Members) || all[i].BaseSHA != g.main {
		t.Fatalf("stagings = %+v; want a staging of #2 at head-2 on the new main %s after the landing that #2 left as a conflict; logs %s", all, g.main, r.logs.String())
	}
}
