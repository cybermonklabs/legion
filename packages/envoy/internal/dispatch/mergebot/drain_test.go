package mergebot_test

import (
	"fmt"
	"maps"
	"slices"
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

// removalOrder is one order of queue events around a landing's tail entry, E: the architect's
// matrix of #10011's removal-attribution design, cases 0 to 7.
type removalOrder struct {
	name string
	// beforeLanding is a hand entry of E's pull request in the queue when the landing reads it.
	beforeLanding bool
	// queued runs once the group is queued, before the first step in the mode under test, and
	// afterFirst after that step.
	queued, afterFirst func(t *testing.T, read *landingGitHub, writes *landingWrites, tail mergebot.Member)
	// reentered is that a re-entry of E's pull request is queued once E is gone: the sweep removes
	// it in land and drain, and stage keeps it.
	reentered bool
	// ownDequeue is that the bot sends its own removal of E.
	ownDequeue bool
	// removedBy and reason name the removal of E the journal holds, "" for none.
	removedBy, reason string
}

var removalOrders = []removalOrder{
	{name: "0 control", ownDequeue: true},
	{name: "1 a foreign entry swept, then E entered", beforeLanding: true, ownDequeue: true},
	{name: "1 then E's removal applied, its answer lost", beforeLanding: true, ownDequeue: true,
		queued: func(_ *testing.T, _ *landingGitHub, writes *landingWrites, tail mergebot.Member) {
			writes.loseDequeue = tail.Number
		}},
	{name: "2 a person removes E", removedBy: "alice", reason: "MANUAL",
		queued: func(t *testing.T, read *landingGitHub, _ *landingWrites, tail mergebot.Member) {
			handRemove(t, read, tail.Number, "alice", "MANUAL")
		}},
	{name: "2 a person removes E, timeline unreadable", removedBy: "unknown", reason: "unattributed",
		queued: func(t *testing.T, read *landingGitHub, _ *landingWrites, tail mergebot.Member) {
			handRemove(t, read, tail.Number, "alice", "MANUAL")
			read.unreadable[tail.Number] = true
		}},
	{name: "2 a person removes E, timeline lagging", removedBy: "unknown", reason: "unattributed",
		queued: func(t *testing.T, read *landingGitHub, _ *landingWrites, tail mergebot.Member) {
			handRemove(t, read, tail.Number, "alice", "MANUAL")
			read.lagging[tail.Number] = true
		}},
	{name: "3 a person removes and enters E again in one second", reentered: true, removedBy: "alice", reason: "MANUAL",
		queued: func(t *testing.T, read *landingGitHub, _ *landingWrites, tail mergebot.Member) {
			spacing := read.spacing
			read.spacing = 0
			handRemove(t, read, tail.Number, "alice", "MANUAL")
			handEnter(t, read, tail.Number, tail.Head)
			read.spacing = spacing
		}},
	{name: "4 the removal answered, then a re-entry", reentered: true, ownDequeue: true,
		queued: func(_ *testing.T, _ *landingGitHub, writes *landingWrites, tail mergebot.Member) {
			writes.reenterAfterDequeue = tail.Number
		}},
	{name: "5 the removal applied, its answer lost, then a re-entry", reentered: true, ownDequeue: true,
		queued: func(_ *testing.T, _ *landingGitHub, writes *landingWrites, tail mergebot.Member) {
			writes.reenterAfterDequeue, writes.loseDequeue = tail.Number, tail.Number
		}},
	{name: "6 the removal request lost, then a removal and re-entry", reentered: true, ownDequeue: true, removedBy: "alice", reason: "MANUAL",
		queued: func(_ *testing.T, _ *landingGitHub, writes *landingWrites, tail mergebot.Member) {
			writes.dropDequeue = tail.Number
		},
		afterFirst: func(t *testing.T, read *landingGitHub, _ *landingWrites, tail mergebot.Member) {
			handRemove(t, read, tail.Number, "alice", "MANUAL")
			handEnter(t, read, tail.Number, tail.Head)
		}},
	{name: "7 case 3, then the re-entry removed", removedBy: "alice", reason: "MANUAL",
		queued: func(t *testing.T, read *landingGitHub, _ *landingWrites, tail mergebot.Member) {
			handRemove(t, read, tail.Number, "alice", "MANUAL")
			handEnter(t, read, tail.Number, tail.Head)
			handRemove(t, read, tail.Number, "bob", "MANUAL")
		}},
}

// endAfterRemovalOrder runs order in mode: land ends the landing by failing it (a member closes,
// and the rollback removes the landing's entries, with the sweep beside it), drain removes them
// from the tail, and stage rolls the landing back with no sweep. Each run ends the staging; leaves
// queued only a re-entry stage keeps; sends exactly the expected removals; journals exactly the
// expected removal of E, by its actor; and tells E's issue of a removal exactly when the sweep
// removed a re-entry.
func endAfterRemovalOrder(t *testing.T, mode string, order removalOrder) {
	t.Helper()
	r, read, writes := newLandingRig(t)
	teller := &foreignTeller{stagingTeller: stagingTeller{r.p}}
	r.b.Teller = teller
	members := r.group.Members
	tail := members[len(members)-1]
	if order.beforeLanding {
		handEnter(t, read, tail.Number, tail.Head)
	}
	r.step(t)
	if len(read.queue) != len(members) || slices.ContainsFunc(read.queue, func(e mergebot.QueueEntry) bool { return !e.ByApp }) {
		t.Fatalf("setup: the landing did not enter its group: queue %+v", read.queue)
	}
	if order.queued != nil {
		order.queued(t, read, writes, tail)
	}
	r.b.Modes[stagingRepo] = mode
	if mode == mergebot.ModeLand {
		p := read.pull[members[0].Number]
		p.Closed = true
		read.pull[members[0].Number] = p
	}
	r.step(t)
	if order.afterFirst != nil {
		order.afterFirst(t, read, writes, tail)
	}
	for range len(members) + 3 {
		r.step(t)
	}
	swept := order.reentered && mode != mergebot.ModeStage
	count := func(b bool) int { return map[bool]int{false: 0, true: 1}[b] }
	if s := r.first(t); s.EndedAt.IsZero() {
		t.Fatalf("%s left the landing in flight: queue %+v dequeues %v; logs: %s", mode, read.queue, writes.dequeues, r.logs.String())
	}
	if keep := order.reentered && !swept; len(read.queue) != count(keep) || keep && (read.queue[0].Number != tail.Number || read.queue[0].ByApp) {
		t.Fatalf("%s left queued %+v, want a re-entry of #%d: %t", mode, read.queue, tail.Number, keep)
	}
	for _, m := range members[:len(members)-1] {
		if writes.dequeues[m.Number] != 1 {
			t.Fatalf("%s removed #%d %d times, want once; dequeues %v", mode, m.Number, writes.dequeues[m.Number], writes.dequeues)
		}
	}
	if want := count(order.beforeLanding) + count(order.ownDequeue) + count(swept); writes.dequeues[tail.Number] != want {
		t.Fatalf("%s removed #%d %d times, want %d; dequeues %v; logs: %s", mode, tail.Number, writes.dequeues[tail.Number], want, writes.dequeues, r.logs.String())
	}
	var removals []string
	rows, err := r.p.Query(t.Context(), `select reason || ' by ' || coalesce(response->>'actor','') from merge_bot_queue_actions where repo=$1 and number=$2 and action='removed'`, stagingRepo, tail.Number)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var removal string
		if err := rows.Scan(&removal); err != nil {
			t.Fatal(err)
		}
		removals = append(removals, removal)
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	if want := order.reason + " by " + order.removedBy; (order.removedBy == "" && len(removals) != 0) || (order.removedBy != "" && (len(removals) != 1 || removals[0] != want)) {
		t.Fatalf("%s journalled removals of #%d %q, want %q", mode, tail.Number, removals, map[bool]string{true: want}[order.removedBy != ""])
	}
	if want := count(order.beforeLanding) + count(swept); teller.removalsToldOf(tail.Number) != want {
		t.Fatalf("%s told #%d's issue of %d foreign removals, want %d", mode, tail.Number, teller.removalsToldOf(tail.Number), want)
	}
}

// Drain and a stage rollback end the landing after every order of removals and re-entries around
// its tail entry, settling each entry by GitHub's identity of it.
func TestMergeBotDrainEndsAfterEachRemovalOrder(t *testing.T) {
	for _, mode := range []string{mergebot.ModeDrain, mergebot.ModeStage} {
		for _, order := range removalOrders {
			t.Run(mode+"/"+order.name, func(t *testing.T) { endAfterRemovalOrder(t, mode, order) })
		}
	}
}

// A hand entry of a member's pull request swept just before the landing enters that member is not
// the bot's entry; the bot's own entry, which nobody touches after, stays its own through a drain
// or a rollback: no removal of it is journalled and its issue hears of no foreign removal of it.
// The rows with no hand entry are the controls.
func TestMergeBotDrainAndRollbackKeepTheirOwnEntryAfterSweepingAForeignOneJustBefore(t *testing.T) {
	for _, end := range []string{mergebot.ModeDrain, mergebot.ModeStage} {
		for _, foreignFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/foreign_entry_before_enqueue=%t", end, foreignFirst), func(t *testing.T) {
				r, read, writes := newLandingRig(t)
				teller := &foreignTeller{stagingTeller: stagingTeller{r.p}}
				r.b.Teller = teller
				members := r.group.Members
				tail := members[len(members)-1]
				if foreignFirst {
					handEnter(t, read, tail.Number, tail.Head)
				}
				r.step(t)
				if len(read.queue) != len(members) {
					t.Fatalf("setup: the landing did not enter its group: queue %+v dequeues %v logs %s", read.queue, writes.dequeues, r.logs.String())
				}
				toldBefore := teller.removalsToldOf(tail.Number)
				r.b.Modes[stagingRepo] = end
				for range len(members) + 2 {
					r.step(t)
				}
				if s := r.first(t); s.EndedAt.IsZero() || len(read.queue) != 0 {
					t.Fatalf("setup: %s did not finish: queue %+v", end, read.queue)
				}
				if removed, told := removedRows(t, r, tail.Number), teller.removalsToldOf(tail.Number)-toldBefore; removed != 0 || told != 0 {
					t.Fatalf("%s journalled %d removals of the bot's own entry of #%d that nobody made, and told its issue of %d foreign removals", end, removed, tail.Number, told)
				}
			})
		}
	}
}

// Drain's removal of E reaches GitHub after a person removed E and entered the pull request again
// at its head: GitHub's answer names the re-entry, with a new id or with E's id at a new
// enqueuedAt, and neither is E. That removal is journalled as a foreign removal, the bot's own
// removal of E stays unconfirmed, and E's removal is journalled as the person's; the drain still
// ends. The control row has no re-entry.
func TestMergeBotDrainJournalsARemovalThatTookAReentryInstead(t *testing.T) {
	for _, tc := range []struct {
		name             string
		reenter, reuseID bool
	}{
		{name: "a re-entry with a new id", reenter: true},
		{name: "a re-entry with E's id at a new enqueuedAt", reenter: true, reuseID: true},
		{name: "control: no re-entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, read, writes := queueWholeGroup(t)
			r.b.Teller = &foreignTeller{stagingTeller: stagingTeller{r.p}}
			r.b.Modes[stagingRepo] = mergebot.ModeDrain
			members := r.group.Members
			tail := members[len(members)-1]
			if tc.reenter {
				writes.reenterBeforeDequeue, writes.reenterReusesID = tail.Number, tc.reuseID
			}
			r.step(t)
			var confirmed bool
			var foreign int
			if err := r.p.QueryRow(t.Context(), `select coalesce((select bool_or(confirmed_at is not null) from merge_bot_queue_actions where repo=$1 and number=$2 and action='dequeue'),false),
				(select count(*) from merge_bot_foreign_dequeues where repo=$1 and number=$2 and confirmed_at is not null)`, stagingRepo, tail.Number).Scan(&confirmed, &foreign); err != nil {
				t.Fatal(err)
			}
			var removed []string
			rows, err := r.p.Query(t.Context(), `select reason || ' by ' || coalesce(response->>'actor','') from merge_bot_queue_actions where repo=$1 and number=$2 and action='removed'`, stagingRepo, tail.Number)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var removal string
				if err := rows.Scan(&removal); err != nil {
					t.Fatal(err)
				}
				removed = append(removed, removal)
			}
			if rows.Err() != nil {
				t.Fatal(rows.Err())
			}
			if wantRemoved := map[bool][]string{true: {"MANUAL by alice"}}[tc.reenter]; confirmed == tc.reenter || foreign != map[bool]int{false: 0, true: 1}[tc.reenter] || !slices.Equal(removed, wantRemoved) {
				t.Fatalf("%s: own dequeue confirmed %t, foreign removals %d, removals of E %q; want confirmed %t, foreign %d, removals %q; dequeues %v",
					tc.name, confirmed, foreign, removed, !tc.reenter, map[bool]int{false: 0, true: 1}[tc.reenter], wantRemoved, writes.dequeues)
			}
			for range len(members) + 3 {
				r.step(t)
			}
			if s := r.first(t); s.EndedAt.IsZero() || len(read.queue) != 0 {
				t.Fatalf("%s: the drain did not end: staging ended %t, queue %+v", tc.name, !s.EndedAt.IsZero(), read.queue)
			}
		})
	}
}

// Drain removes the landing's tail entry, and before its next queue read a person enters the same
// pull request again at the same head. That read still lets the drain go on: the person's entry is
// foreign, and the bot's removal is done. The control row has no re-entry.
func TestMergeBotDrainGoesOnAfterAReentryRightAfterItsRemoval(t *testing.T) {
	for _, reenter := range []bool{true, false} {
		t.Run(fmt.Sprintf("reentry=%t", reenter), func(t *testing.T) {
			r, read, writes := queueWholeGroup(t)
			r.b.Teller = &foreignTeller{stagingTeller: stagingTeller{r.p}}
			r.b.Modes[stagingRepo] = mergebot.ModeDrain
			members := r.group.Members
			tail := members[len(members)-1]
			r.step(t)
			if writes.dequeues[tail.Number] != 1 {
				t.Fatalf("setup: the first drain read removed %v, want #%d", writes.dequeues, tail.Number)
			}
			if reenter {
				handEnter(t, read, tail.Number, tail.Head)
			}
			for range len(members) + 2 {
				r.step(t)
			}
			if s := r.first(t); s.EndedAt.IsZero() || len(read.queue) != 0 {
				t.Fatalf("drain with re-entry %t: staging ended %t, queue %+v, dequeues %v; logs: %s", reenter, !s.EndedAt.IsZero(), read.queue, writes.dequeues, r.logs.String())
			}
		})
	}
}

// Someone enters a member of the tested group by hand just before the landing; the landing's sweep
// removes that entry as foreign and then enters the member itself. A later drain still takes the
// bot's own entry as the bot's: it journals no removal of it and tells its issue nothing more. The
// control row has no hand entry before the landing.
func TestMergeBotDrainKeepsItsOwnEntryAfterSweepingAForeignOneOfTheSameMember(t *testing.T) {
	for _, hand := range []bool{true, false} {
		t.Run(fmt.Sprintf("hand_entry=%t", hand), func(t *testing.T) {
			r, read, writes := newLandingRig(t)
			teller := &foreignTeller{stagingTeller: stagingTeller{r.p}}
			r.b.Teller = teller
			first := r.group.Members[0]
			if hand {
				handEnter(t, read, first.Number, first.Head)
			}
			r.step(t)
			if len(read.queue) != len(r.group.Members) {
				t.Fatalf("setup: queue %+v, want the tested group entered; dequeues %v", read.queue, writes.dequeues)
			}
			swept := teller.removalsToldOf(first.Number)
			r.b.Modes[stagingRepo] = mergebot.ModeDrain
			for range len(r.group.Members) + 2 {
				r.step(t)
			}
			if s := r.first(t); s.EndedAt.IsZero() || len(read.queue) != 0 {
				t.Fatalf("setup: the drain did not finish: staging ended %t, queue %+v", !s.EndedAt.IsZero(), read.queue)
			}
			if removed, told := removedRows(t, r, first.Number), teller.removalsToldOf(first.Number)-swept; removed != 0 || told != 0 {
				t.Fatalf("hand entry %t: the drain journalled %d removals of the bot's own entry of #%d and told its issue of %d more foreign removals; dequeues %v", hand, removed, first.Number, told, writes.dequeues)
			}
		})
	}
}

// A stage rollback whose removal of the tail entry is lost, its answer or its request, while a
// person removes that entry and enters the pull request again, still ends; the person's entry is
// not the bot's, so it stays queued.
func TestMergeBotLandingRollbackEndsAfterAHandReentryWhenItsRemovalIsLost(t *testing.T) {
	for _, lose := range []string{"answer", "request"} {
		t.Run(lose, func(t *testing.T) {
			r, read, writes := queueWholeGroup(t)
			members := r.group.Members
			tail := members[len(members)-1]
			r.b.Modes[stagingRepo] = mergebot.ModeStage
			if lose == "answer" {
				writes.loseDequeue = tail.Number
			} else {
				writes.dropDequeue = tail.Number
			}
			r.step(t)
			if lose == "request" {
				handRemove(t, read, tail.Number, "alice", "MANUAL")
			}
			handEnter(t, read, tail.Number, tail.Head)
			for range len(members) + 3 {
				r.step(t)
			}
			if s := r.first(t); s.EndedAt.IsZero() || len(read.queue) != 1 || read.queue[0].Number != tail.Number || read.queue[0].ByApp {
				t.Fatalf("lost %s: staging ended %t, queue %+v, dequeues %v; want ended with the person's entry alone; logs: %s", lose, !s.EndedAt.IsZero(), read.queue, writes.dequeues, r.logs.String())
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
