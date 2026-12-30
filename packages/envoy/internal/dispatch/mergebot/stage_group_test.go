package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// TestMergeBotStageGroup is part of c-no-early-writes (INFRA-7964's Verification). A stage group
// gives its place to the next group when its verdict is recorded, and only a group that started
// in land mode merges.
func TestMergeBotStageGroup(t *testing.T) {
	t.Parallel()
	t.Run("verdict_frees_place", func(t *testing.T) {
		t.Parallel()
		r, g, release := pendingStaging(t, mergebot.ModeStage)
		holdNewStagings(r)
		release()
		r.step(t)
		first := r.first(t)
		if first.Verdict != mergebot.StagingPassed || first.EndedAt.IsZero() {
			t.Fatalf("the stage group's verdict left %+v; want it passed and ended; logs %s", first, r.logs.String())
		}
		r.group.BaseSHA = "next-base"
		r.recordGroup(t)
		r.step(t)
		all := r.all(t)
		if len(all) != 2 || all[1].StartedMode != mergebot.ModeStage || !all[1].EndedAt.IsZero() || len(g.merges()) != 0 {
			t.Fatalf("after the verdict the stagings are %+v and the merges %v; want a second stage group in flight and no merge; logs %s",
				all, g.merges(), r.logs.String())
		}
	})
	t.Run("passed_group_merges_nothing_after_land", func(t *testing.T) {
		t.Parallel()
		r, g, release := pendingStaging(t, mergebot.ModeStage)
		holdNewStagings(r)
		r.b.Modes[stagingRepo] = mergebot.ModeLand
		release()
		r.step(t)
		r.step(t)
		first := r.first(t)
		if first.Verdict != mergebot.StagingPassed || first.EndedAt.IsZero() || len(g.merges()) != 0 || len(g.posts()) != 0 {
			t.Fatalf("a stage group that passed in land: %+v, merges %v, posts %v; want it ended with no merge and no post; logs %s",
				first, g.merges(), g.posts(), r.logs.String())
		}
	})
	t.Run("land_group_merges", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		r.step(t)
		if len(g.merges()) != len(r.group.Members) || !landed(t, r) {
			t.Fatalf("the land group that passed merged %v and landed %t; want each member merged; logs %s", g.merges(), landed(t, r), r.logs.String())
		}
	})
}

// pendingStaging starts one staging in mode whose GitHub run stays in progress until release.
func pendingStaging(t *testing.T, mode string) (r *stagingRig, g *landingGitHub, release func()) {
	t.Helper()
	r = newStagingRig(t)
	g = wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = mode
	r.g.mu.Lock()
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.g.mu.Unlock()
	r.step(t)
	if s := r.first(t); s.Verdict != "" || !s.EndedAt.IsZero() || s.StartedMode != mode {
		t.Fatalf("control: the staging started under %s is not in flight: %+v", mode, s)
	}
	return r, g, func() {
		r.g.mu.Lock()
		defer r.g.mu.Unlock()
		delete(r.g.jobs, 100)
	}
}
