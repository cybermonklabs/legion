package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// A tree check land started and left in flight reaches done once the repository moves to drain:
// drain finishes the persisted check as land would. GitHub lists no run of the push while land
// holds the repository, so the check waits for its run across the move.
func TestMergeBotDrainFinishesATreeCheckLandStarted(t *testing.T) {
	h := newTreeHarness(t)
	h.w.visible = false
	h.group(treeQueue())
	h.step()
	if c := h.row(); c.State == mergebot.TreeDone {
		t.Fatalf("control: land finished the tree check in one pass: %+v", c)
	}
	h.bot.Modes[treeRepo] = mergebot.ModeDrain
	h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 700, Attempt: 1, Completed: true}}}
	h.step()
	if c := h.row(); c.State != mergebot.TreeDone || c.Conclusion != "success" {
		t.Fatalf("drain left the tree check land started at %+v", c)
	}
}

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

// A landing land started finishes after the repository moves to drain, and moving on to off
// afterwards loses nothing: the staging ends landed, its queue entries confirmed, with no landing
// failure.
func TestMergeBotLandThenDrainThenOffLosesNoLanding(t *testing.T) {
	r, read, _ := newLandingRig(t)
	r.step(t)
	if len(read.queue) != len(r.group.Members) {
		t.Fatalf("control: land queued %+v, want every tested member", read.queue)
	}
	r.b.Modes[stagingRepo] = mergebot.ModeDrain
	for _, entry := range read.queue {
		p := read.pull[entry.Number]
		p.Merged = true
		read.pull[entry.Number] = p
	}
	read.queue = nil
	r.step(t)
	landed := r.first(t)
	if landed.EndedAt.IsZero() || landed.Verdict != mergebot.StagingPassed {
		t.Fatalf("drain left the landing in flight: %+v, logs: %s", landed, r.logs.String())
	}
	r.b.Modes[stagingRepo] = mergebot.ModeOff
	r.step(t)
	if after := r.first(t); after.EndedAt != landed.EndedAt || after.Verdict != mergebot.StagingPassed {
		t.Fatalf("off changed a finished landing: %+v, was %+v", after, landed)
	}
}

// drainingStaging is a landing rig whose staging started under start and is still running when the
// repository moves to drain: its run reports ci-ok in progress until release lets it pass.
func drainingStaging(t *testing.T, start string) (r *stagingRig, read *landingGitHub, release func()) {
	t.Helper()
	r = newStagingRig(t)
	read, _ = wireLandingRig(r)
	r.b.Modes[stagingRepo] = start
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	if s := r.first(t); s.Verdict != "" || !s.EndedAt.IsZero() {
		t.Fatalf("control: the staging started under %s ended before the move to drain: %+v", start, s)
	}
	r.b.Modes[stagingRepo] = mergebot.ModeDrain
	return r, read, func() { delete(r.g.jobs, 100) }
}

// passInDrain lets r's staging pass in drain and gives drain the steps a landing needs: the pass,
// the head checks, and the landing step.
func passInDrain(t *testing.T, r *stagingRig, release func()) mergebot.Staging {
	t.Helper()
	release()
	r.step(t)
	r.b.TreeStepForTest(t.Context(), stagingRepo)
	r.step(t)
	return r.first(t)
}

// Drain lands only a staging started under land. One started under stage that passes in drain ends
// with its passing verdict and lands nothing, recorded as ended in drain; one started under land
// lands.
func TestMergeBotDrainLandsOnlyAStagingStartedUnderLand(t *testing.T) {
	for _, tc := range []struct {
		start string
		lands bool
	}{{mergebot.ModeStage, false}, {mergebot.ModeLand, true}} {
		t.Run(tc.start, func(t *testing.T) {
			r, read, release := drainingStaging(t, tc.start)
			s := passInDrain(t, r, release)
			if s.Verdict != mergebot.StagingPassed {
				t.Fatalf("the staging did not pass in drain: %+v, logs: %s", s, r.logs.String())
			}
			if landed := len(read.queue) == len(r.group.Members); landed != tc.lands {
				t.Fatalf("a staging started under %s landed %t (queue %+v), want %t", tc.start, landed, read.queue, tc.lands)
			}
			if !tc.lands {
				var ended string
				if err := r.p.QueryRow(t.Context(), `select coalesce(ended_mode,'') from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, s.ID).Scan(&ended); err != nil || s.EndedAt.IsZero() || ended != mergebot.ModeDrain {
					t.Fatalf("a staging started under stage that passed in drain: ended at %v in mode %q (%v); want ended, in drain", s.EndedAt, ended, err)
				}
			}
		})
	}
}

// A staging whose start mode is unknown, a row from before the mode was recorded, does not land in
// drain: it may have started under stage.
func TestMergeBotDrainDoesNotLandAStagingOfUnknownStartMode(t *testing.T) {
	r, read, release := drainingStaging(t, mergebot.ModeLand)
	if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_mode=null where repo=$1`, stagingRepo); err != nil {
		t.Fatal(err)
	}
	s := passInDrain(t, r, release)
	if s.Verdict != mergebot.StagingPassed || s.EndedAt.IsZero() || len(read.queue) != 0 {
		t.Fatalf("a staging of unknown start mode in drain: %+v, queue %+v; want passed, ended, nothing queued", s, read.queue)
	}
}
