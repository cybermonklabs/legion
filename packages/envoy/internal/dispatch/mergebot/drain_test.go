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
