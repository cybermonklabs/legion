package mergebot_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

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

func passInDrain(t *testing.T, r *stagingRig, release func()) mergebot.Staging {
	t.Helper()
	release()
	r.step(t)
	r.b.TreeStepForTest(t.Context(), stagingRepo)
	r.step(t)
	return r.first(t)
}

// Drain enters nothing new (spec "The handover"): a staging that passes in drain ends with its
// passing verdict and lands nothing, recorded as ended in drain, whether it started under stage or
// under land.
func TestMergeBotDrainEntersNoStagingThatPassesInDrain(t *testing.T) {
	for _, start := range []string{mergebot.ModeStage, mergebot.ModeLand} {
		t.Run(start, func(t *testing.T) {
			r, read, release := drainingStaging(t, start)
			s := passInDrain(t, r, release)
			if s.Verdict != mergebot.StagingPassed {
				t.Fatalf("the staging did not pass in drain: %+v, logs: %s", s, r.logs.String())
			}
			if len(read.queue) != 0 {
				t.Fatalf("a staging started under %s that passed in drain entered the queue: %+v", start, read.queue)
			}
			var ended string
			if err := r.p.QueryRow(t.Context(), `select coalesce(ended_mode,'') from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, s.ID).Scan(&ended); err != nil || s.EndedAt.IsZero() || ended != mergebot.ModeDrain {
				t.Fatalf("a staging started under %s that passed in drain: ended at %v in mode %q (%v); want ended, in drain", start, s.EndedAt, ended, err)
			}
		})
	}
}

// The handover's drain (spec "The handover"): the bot enters nothing new and keeps its landing's
// checks posted, so GitHub may still merge the head, and removes its own entries from the tail, one
// per queue read, the next only after a read shows the last removal done.
func TestMergeBotDrainRemovesItsEntriesFromTheTail(t *testing.T) {
	drained := func(t *testing.T) (*stagingRig, *landingGitHub, *landingWrites, map[int]int) {
		t.Helper()
		r, read, writes := queueWholeGroup(t)
		if len(r.group.Members) < 3 {
			t.Fatalf("the rig's group has %d members, want three or more", len(r.group.Members))
		}
		sends := maps.Clone(writes.sends)
		r.b.Modes[stagingRepo] = mergebot.ModeDrain
		return r, read, writes, sends
	}
	queued := func(read *landingGitHub) []int {
		numbers := []int{}
		for _, e := range read.queue {
			numbers = append(numbers, e.Number)
		}
		return numbers
	}
	t.Run("last, middle, first", func(t *testing.T) {
		r, read, writes, sends := drained(t)
		members := r.group.Members
		for k := len(members) - 1; k >= 0; k-- {
			r.step(t)
			want := []int{}
			for _, m := range members[:k] {
				want = append(want, m.Number)
			}
			if got := queued(read); !slices.Equal(got, want) {
				t.Fatalf("after %d drain reads the queue holds %v, want %v", len(members)-k, got, want)
			}
			for j, m := range members {
				if removed := writes.dequeues[m.Number]; removed != map[bool]int{false: 0, true: 1}[j >= k] {
					t.Fatalf("after %d drain reads #%d was removed %d times (dequeues %v)", len(members)-k, m.Number, removed, writes.dequeues)
				}
			}
		}
		r.step(t)
		if s := r.first(t); s.EndedAt.IsZero() {
			t.Fatalf("the landing stayed in flight after its last entry left: %+v", s)
		}
		if !maps.Equal(writes.sends, sends) {
			t.Fatalf("drain entered an entry: sends %v, before the drain %v", writes.sends, sends)
		}
	})
	t.Run("no entry is entered", func(t *testing.T) {
		r, read, writes := newLandingRig(t)
		r.b.Modes[stagingRepo] = mergebot.ModeDrain
		r.step(t)
		if len(writes.sends) != 0 || len(read.queue) != 0 {
			t.Fatalf("drain entered a passed landing's group: sends %v queue %+v", writes.sends, read.queue)
		}
		if s := r.first(t); s.EndedAt.IsZero() {
			t.Fatalf("a landing that entered nothing stayed in flight in drain: %+v", s)
		}
	})
	t.Run("merge-bot stays posted", func(t *testing.T) {
		r, read, writes, _ := drained(t)
		r.step(t)
		if writes.dequeues[r.group.Members[len(r.group.Members)-1].Number] != 1 || len(read.queue) != len(r.group.Members)-1 {
			t.Fatalf("setup: the first drain read removed %v, queue %+v", writes.dequeues, read.queue)
		}
		var checks, revoked int
		if err := r.p.QueryRow(t.Context(), `select count(*), count(*) filter (where revoked_at is not null) from merge_bot_tree_checks where repo=$1 and staging=$2`, stagingRepo, r.first(t).ID).Scan(&checks, &revoked); err != nil || checks == 0 || revoked != 0 {
			t.Fatalf("the landing's checks: %d, revoked %d (%v); want its checks still posted", checks, revoked, err)
		}
	})
	t.Run("an unshown removal blocks the next", func(t *testing.T) {
		r, read, writes, _ := drained(t)
		members := r.group.Members
		last, middle := members[len(members)-1], members[len(members)-2]
		writes.lagDequeue = last.Number
		r.step(t)
		r.step(t)
		if writes.dequeues[last.Number] != 1 || writes.dequeues[middle.Number] != 0 {
			t.Fatalf("while a read still lists #%d, dequeues are %v; want #%d removed once and #%d not yet", last.Number, writes.dequeues, last.Number, middle.Number)
		}
		read.queue = slices.DeleteFunc(read.queue, func(e mergebot.QueueEntry) bool { return e.Number == last.Number })
		r.step(t)
		if writes.dequeues[middle.Number] != 1 {
			t.Fatalf("after a read shows #%d gone, dequeues are %v; want #%d removed", last.Number, writes.dequeues, middle.Number)
		}
	})
	t.Run("a merge of the head", func(t *testing.T) {
		r, read, writes, _ := drained(t)
		for _, m := range r.group.Members {
			p := read.pull[m.Number]
			p.Merged, p.Closed = true, true
			read.pull[m.Number] = p
		}
		read.queue = nil
		r.step(t)
		if len(writes.dequeues) != 0 {
			t.Fatalf("drain removed a merged entry: dequeues %v", writes.dequeues)
		}
		if s := r.first(t); s.EndedAt.IsZero() {
			t.Fatalf("a landing whose head merged in drain stayed in flight: %+v", s)
		}
	})
}

// timelineRemovals answers QueueRemovalObservation as mergebotgithub.Reads does: every removal on
// the pull request's timeline since the given time counts, and more than one is ambiguous.
type timelineRemovals struct{ *landingGitHub }

func (g *timelineRemovals) QueueRemovalObservation(_ context.Context, repo string, number int, since time.Time) (mergebot.RemovalEvent, bool, error) {
	matches := 0
	var event mergebot.RemovalEvent
	for _, e := range g.timeline[number] {
		if e.Added || e.At.Before(since) {
			continue
		}
		matches++
		event = mergebot.RemovalEvent{At: e.At, Reason: "MANUAL", Actor: "alice"}
	}
	if matches > 1 {
		return mergebot.RemovalEvent{}, false, fmt.Errorf("multiple removals of %s#%d are ambiguous", repo, number)
	}
	return event, matches == 1, nil
}

// A person removes the landing's tail entry during the drain and enters it again at the same head;
// the sweep removes the new entry as foreign, so GitHub's timeline then shows two removals. The
// first is already journalled, and neither the drain nor a later rollback in stage mode reads it
// again, so both still empty the queue and end the landing. A reader that shows the one journalled
// removal is the control.
func TestMergeBotDrainAndRollbackEndAfterARemovedEntryIsEnteredAgain(t *testing.T) {
	for _, end := range []string{mergebot.ModeDrain, mergebot.ModeStage} {
		for _, timeline := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/timeline_reader=%t", end, timeline), func(t *testing.T) {
				r, read, writes := queueWholeGroup(t)
				if timeline {
					r.b.StagingGitHub = &timelineRemovals{read}
				}
				r.b.Modes[stagingRepo] = mergebot.ModeDrain
				members := r.group.Members
				subject := members[len(members)-1]
				read.queue = read.queue[:len(read.queue)-1]
				read.removals[subject.Number] = mergebot.RemovalEvent{Reason: "MANUAL", Actor: "alice", At: recordEvent(t, read, subject.Number, mergebot.QueueEvent{})}
				r.step(t)
				if removedRows(t, r, subject.Number) != 1 {
					t.Fatalf("setup: removed rows of #%d = %d, want 1; logs: %s", subject.Number, removedRows(t, r, subject.Number), r.logs.String())
				}
				read.queue = append(read.queue, mergebot.QueueEntry{Number: subject.Number, Head: subject.Head, Position: len(read.queue) + 1})
				recordEvent(t, read, subject.Number, mergebot.QueueEvent{Added: true})
				r.step(t)
				if writes.dequeues[subject.Number] != 1 {
					t.Fatalf("setup: the sweep removed #%d %d times, want once as foreign; queue %+v", subject.Number, writes.dequeues[subject.Number], read.queue)
				}
				r.b.Modes[stagingRepo] = end
				for range len(members) + 1 {
					r.step(t)
				}
				if s := r.first(t); s.EndedAt.IsZero() || len(read.queue) != 0 {
					t.Fatalf("%s after a same-head entry was removed as foreign: staging ended %t, queue %+v, dequeues %v; logs: %s",
						end, !s.EndedAt.IsZero(), read.queue, writes.dequeues, r.logs.String())
				}
			})
		}
	}
}

// A person removes the landing's tail entry and enters it again at the same head within the minute
// before the bot removes it, so GitHub's timeline from that removal's intent holds two removals.
// Drain journals the person's removal instead of taking the entry as its own, and the sweep removes
// the new entry as foreign and tells its issue; a rollback in stage mode whose removal answer is
// lost journals it the same way before it removes the entry. Both still empty the queue and end the
// landing. The rows with no hand removal are the controls.
func TestMergeBotDrainAndRollbackEndAfterAHandReentryJustBeforeTheirRemoval(t *testing.T) {
	for _, end := range []string{mergebot.ModeDrain, mergebot.ModeStage} {
		for _, hand := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/hand_reentry=%t", end, hand), func(t *testing.T) {
				r, read, writes := queueWholeGroup(t)
				teller := &foreignTeller{stagingTeller: stagingTeller{r.p}}
				r.b.Teller = teller
				r.b.StagingGitHub = &timelineRemovals{read}
				members := r.group.Members
				tail := members[len(members)-1]
				if hand {
					recordEvent(t, read, tail.Number, mergebot.QueueEvent{})
					recordEvent(t, read, tail.Number, mergebot.QueueEvent{Added: true})
				}
				r.b.Modes[stagingRepo] = end
				if end == mergebot.ModeStage {
					writes.loseDequeue = tail.Number
				}
				for range len(members) + 2 {
					r.step(t)
				}
				if s := r.first(t); s.EndedAt.IsZero() || len(read.queue) != 0 {
					t.Fatalf("%s with hand re-entry %t: staging ended %t, queue %+v, dequeues %v; logs: %s",
						end, hand, !s.EndedAt.IsZero(), read.queue, writes.dequeues, r.logs.String())
				}
				if want := map[bool]int{false: 0, true: 1}[hand]; removedRows(t, r, tail.Number) != want {
					t.Fatalf("%s journalled %d removals of #%d, want %d", end, removedRows(t, r, tail.Number), tail.Number, want)
				}
				if told, want := len(teller.toldOf(tail.Number)) > 0, hand && end == mergebot.ModeDrain; told != want {
					t.Fatalf("%s told #%d's issue of a foreign removal: %t, want %t", end, tail.Number, told, want)
				}
			})
		}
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
