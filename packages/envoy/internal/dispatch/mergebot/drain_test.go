package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// Drain begins nothing: a window pass with eligible members records no group, and a recorded group
// starts no staging. The controls are print, which records the group, and land, which stages it.
func TestMergeBotDrainStartsNoGroupOrStaging(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]int{mergebot.ModePrint: 1, mergebot.ModeDrain: 0} {
		w := newBotWindow(t, mode)
		w.h.Pass()
		w.bot.Step(t.Context())
		if groups := w.groups(t); len(groups) != want {
			t.Errorf("%s recorded %d groups, want %d: %+v", mode, len(groups), want, groups)
		}
	}
	for mode, want := range map[string]int{mergebot.ModeLand: 1, mergebot.ModeDrain: 0} {
		r := newStagingRig(t)
		r.b.Modes[stagingRepo] = mode
		r.step(t)
		if got := len(r.all(t)); got != want {
			t.Errorf("%s started %d stagings from a recorded group, want %d", mode, got, want)
		}
	}
}

// A landing land finished stays landed through drain and off.
func TestMergeBotLandThenDrainThenOffLosesNoLanding(t *testing.T) {
	r, g := newLandingRig(t)
	r.step(t)
	if !landed(t, r) {
		t.Fatalf("control: land did not land the group: merges=%v staging=%+v", g.merges(), r.first(t))
	}
	finished := r.first(t)
	for _, mode := range []string{mergebot.ModeDrain, mergebot.ModeOff} {
		r.b.Modes[stagingRepo] = mode
		r.step(t)
		if after := r.first(t); after.EndedAt != finished.EndedAt || after.Verdict != mergebot.StagingPassed {
			t.Fatalf("%s changed a finished landing: %+v, was %+v", mode, after, finished)
		}
	}
}

// drainingStaging is a staging started under start whose run has not passed, in a repository the
// bot then drains.
func drainingStaging(t *testing.T, start string) (r *stagingRig, g *landingGitHub, release func()) {
	t.Helper()
	r = newStagingRig(t)
	g = wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = start
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	if s := r.first(t); s.Verdict != "" || !s.EndedAt.IsZero() {
		t.Fatalf("control: the staging started under %s ended before the move to drain: %+v", start, s)
	}
	r.b.Modes[stagingRepo] = mergebot.ModeDrain
	return r, g, func() { delete(r.g.jobs, 100) }
}

// Drain merges nothing new (spec "The handover"): a staging that passes in drain ends with its
// passing verdict and lands nothing, recorded as ended in drain, whether it started under stage, under
// land, or under a mode no row recorded.
func TestMergeBotDrainMergesNoStagingThatPassesInDrain(t *testing.T) {
	for _, start := range []string{mergebot.ModeStage, mergebot.ModeLand, "unrecorded"} {
		t.Run(start, func(t *testing.T) {
			mode := start
			if start == "unrecorded" {
				mode = mergebot.ModeLand
			}
			r, g, release := drainingStaging(t, mode)
			if start == "unrecorded" {
				if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_mode=null where repo=$1`, stagingRepo); err != nil {
					t.Fatal(err)
				}
			}
			release()
			r.step(t)
			r.step(t)
			s := r.first(t)
			if s.Verdict != mergebot.StagingPassed || len(g.calls) != 0 {
				t.Fatalf("the staging did not pass in drain, or reached GitHub: %+v calls=%v logs: %s", s, g.calls, r.logs.String())
			}
			var ended string
			if err := r.p.QueryRow(t.Context(), `select coalesce(ended_mode,'') from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, s.ID).Scan(&ended); err != nil || s.EndedAt.IsZero() || ended != mergebot.ModeDrain {
				t.Fatalf("a staging started under %s that passed in drain: ended at %v in mode %q (%v); want ended, in drain", start, s.EndedAt, ended, err)
			}
		})
	}
}
