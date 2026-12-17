package mergebot_test

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type foreignTeller struct {
	stagingTeller
	mu   sync.Mutex
	told []mergebot.ForeignDequeue
}

func (t *foreignTeller) TellForeignDequeue(_ context.Context, d mergebot.ForeignDequeue) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.told = append(t.told, d)
	return true, nil
}

func (t *foreignTeller) toldOf(number int) []mergebot.ForeignDequeue {
	t.mu.Lock()
	defer t.mu.Unlock()
	var told []mergebot.ForeignDequeue
	for _, d := range t.told {
		if d.Number == number {
			told = append(told, d)
		}
	}
	return told
}

// removalsToldOf is how many of number's foreign removals the teller was told of, each once
// however often it was told.
func (t *foreignTeller) removalsToldOf(number int) int {
	ids := map[int64]bool{}
	for _, d := range t.toldOf(number) {
		ids[d.ID] = true
	}
	return len(ids)
}

const foreignHead = "foreign-head-9"

func enterForeign(t *testing.T, r *stagingRig, read *landingGitHub) {
	t.Helper()
	r.g.pull[9] = mergebot.PullRequestState{Head: foreignHead}
	handEnter(t, read, 9, foreignHead)
	pr := readyPull(9, 1)
	pr.Head, pr.FactsHead, pr.ChecksHead = foreignHead, foreignHead, foreignHead
	pr.Rank.IssueKey = "FOREIGN-9"
	r.readiness.Snapshot.PullRequests = append(r.readiness.Snapshot.PullRequests, pr)
}

func foreignJournal(t *testing.T, r *stagingRig) (issues []string, confirmed int) {
	t.Helper()
	rows, err := r.p.Query(t.Context(), `select issue_key, confirmed_at is not null from merge_bot_foreign_dequeues where repo=$1 and number=9 and head=$2`, stagingRepo, foreignHead)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var issue string
		var done bool
		if err := rows.Scan(&issue, &done); err != nil {
			t.Fatal(err)
		}
		issues = append(issues, issue)
		if done {
			confirmed++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return issues, confirmed
}

// The bot is the queue's one writer: at a queue read it removes at once the entry its journal did
// not write, journals the removal before it sends it, and tells that pull request's issue why. It
// keeps every entry its journal wrote: before a landing's entries it enters the tested group as if
// the foreign entry had never been there, and beside the entries it already entered it removes the
// foreign one alone.
func TestMergeBotRemovesForeignEntryAtItsQueueRead(t *testing.T) {
	removedAndTold := func(t *testing.T, r *stagingRig, writes *landingWrites, teller *foreignTeller) {
		t.Helper()
		issues, confirmed := foreignJournal(t, r)
		if writes.dequeues[9] != 1 || len(issues) != 1 || issues[0] != "FOREIGN-9" || confirmed != 1 {
			t.Fatalf("dequeues=%v journal=%v confirmed=%d, want #9 removed once, journalled for FOREIGN-9 and confirmed", writes.dequeues, issues, confirmed)
		}
		if told := teller.toldOf(9); len(told) != 1 || told[0].IssueKey != "FOREIGN-9" || told[0].Head != foreignHead {
			t.Fatalf("told=%+v, want FOREIGN-9 told once of #9's removal", told)
		}
	}
	groupInOrder := func(t *testing.T, r *stagingRig, read *landingGitHub, writes *landingWrites) {
		t.Helper()
		if len(read.queue) != len(r.group.Members) {
			t.Fatalf("queue=%+v, want the tested group alone, in order", read.queue)
		}
		for i, entry := range read.queue {
			if want := r.group.Members[i]; entry.Number != want.Number || entry.Head != want.Head || entry.Position != i+1 || writes.dequeues[want.Number] != 0 {
				t.Fatalf("queue[%d]=%+v dequeues=%v, want %+v at %d and never removed", i, entry, writes.dequeues, want, i+1)
			}
		}
	}
	t.Run("before the landing's entries", func(t *testing.T) {
		r, read, writes := newLandingRig(t)
		teller := &foreignTeller{stagingTeller: stagingTeller{r.p}}
		r.b.Teller = teller
		enterForeign(t, r, read)
		r.step(t)
		removedAndTold(t, r, writes, teller)
		groupInOrder(t, r, read, writes)
	})
	t.Run("beside the bot's own entries", func(t *testing.T) {
		r, read, writes := queueWholeGroup(t)
		teller := &foreignTeller{stagingTeller: stagingTeller{r.p}}
		r.b.Teller = teller
		enterForeign(t, r, read)
		r.step(t)
		removedAndTold(t, r, writes, teller)
		groupInOrder(t, r, read, writes)
	})
}

// The bot removes a foreign entry with no landing in flight too, in land and in drain, which
// finishes what land started; in stage mode the agents still enter the queue, and print writes to
// GitHub not at all, so neither touches an entry (the controls).
func TestMergeBotRemovesForeignEntryWithNoLandingInFlight(t *testing.T) {
	for _, mode := range []string{mergebot.ModeLand, mergebot.ModeDrain, mergebot.ModeStage, mergebot.ModePrint} {
		t.Run(mode, func(t *testing.T) {
			r, read, writes := newLandingRig(t)
			teller := &foreignTeller{stagingTeller: stagingTeller{r.p}}
			r.b.Teller = teller
			r.step(t)
			if len(read.queue) != len(r.group.Members) {
				t.Fatalf("queue=%+v, want the tested group entered", read.queue)
			}
			for _, m := range r.group.Members {
				p := read.pull[m.Number]
				p.Merged, p.Closed = true, true
				read.pull[m.Number] = p
			}
			read.queue = nil
			r.step(t)
			if _, _, inFlight, err := r.s.InFlightStaging(t.Context(), stagingRepo); err != nil || inFlight {
				t.Fatalf("landing still in flight after every member merged: %t %v", inFlight, err)
			}
			r.b.Modes[stagingRepo] = mode
			enterForeign(t, r, read)
			r.step(t)
			removed := mode == mergebot.ModeLand || mode == mergebot.ModeDrain
			if got := writes.dequeues[9] == 1; got != removed || (len(teller.toldOf(9)) == 1) != removed {
				t.Fatalf("%s: dequeues=%v told=%+v queue=%+v, want #9 removed and told %t", mode, writes.dequeues, teller.toldOf(9), read.queue, removed)
			}
			if removed && len(read.queue) != 0 {
				t.Fatalf("queue=%+v, want #9 gone", read.queue)
			}
			if !removed && (len(read.queue) != 1 || read.queue[0].Number != 9 || read.queue[0].Head != foreignHead || read.queue[0].Position != 1) {
				t.Fatalf("%s mode moved the queue: %+v", mode, read.queue)
			}
		})
	}
}

// A landing's own entry stays the bot's while a removal of it is pending (H2: the rollback settles
// that removal from GitHub's timeline, and the sweep leaves the entry alone); once the rollback's
// removal is confirmed, the same pull request entered again at the same head is an entry the
// journal did not write, and the bot removes it and tells its issue.
func TestMergeBotRemovesForeignEntryEnteredAgainAfterItsLandingRolledBack(t *testing.T) {
	r, read, writes := newLandingRig(t)
	teller := &foreignTeller{stagingTeller: stagingTeller{r.p}}
	r.b.Teller = teller
	writes.refuse = 2
	r.step(t)
	if got := r.first(t); len(read.queue) != 0 || writes.dequeues[1] != 1 || got.Verdict != mergebot.StagingNotReady || got.EndedAt.IsZero() {
		t.Fatalf("rollback setup: queue=%+v dequeues=%v staging=%+v", read.queue, writes.dequeues, got)
	}
	handEnter(t, read, 1, "head-1")
	r.step(t)
	if writes.dequeues[1] != 2 || len(teller.toldOf(1)) != 1 {
		t.Fatalf("dequeues=%v told=%+v queue=%+v, want #1 removed again and told", writes.dequeues, teller.toldOf(1), read.queue)
	}
}

// A person who removes one of the bot's confirmed entries by hand and then enters the same pull
// request again at the same head leaves an entry the journal did not write: the bot journals the
// person's removal when it reads it, so the next queue read removes the new entry and tells its
// issue (R7).
func TestMergeBotRemovesForeignEntryEnteredAgainAfterAManualRemoval(t *testing.T) {
	r, read, writes := queueWholeGroup(t)
	teller := &foreignTeller{stagingTeller: stagingTeller{r.p}}
	r.b.Teller = teller
	first := r.group.Members[0]
	handRemove(t, read, first.Number, "alice", "MANUAL")
	r.step(t)
	if got := r.first(t); got.EndedAt.IsZero() || len(read.queue) != 0 {
		t.Fatalf("setup: the landing did not roll back after the manual removal: staging=%+v queue=%+v", got, read.queue)
	}
	handEnter(t, read, first.Number, first.Head)
	before := writes.dequeues[first.Number]
	r.step(t)
	if writes.dequeues[first.Number] != before+1 || len(teller.toldOf(first.Number)) != 1 || len(read.queue) != 0 {
		t.Fatalf("#%d entered again by hand at %s after a manual removal of the bot's entry: dequeues %d -> %d, told=%d, queue=%+v",
			first.Number, first.Head, before, writes.dequeues[first.Number], len(teller.toldOf(first.Number)), read.queue)
	}
}

func removedRows(t *testing.T, r *stagingRig, number int) int {
	t.Helper()
	var rows int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_queue_actions where repo=$1 and number=$2 and action='removed'`, stagingRepo, number).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// During drain, an entry of the landing that someone else removes, a person by hand or GitHub, is
// journalled as removed, and the same pull request entered again at the same head after the drain
// is an entry the journal did not write: the bot removes it and tells its issue (R7). The entry the
// drain itself removed is the control.
func TestMergeBotRemovesForeignEntryEnteredAgainAfterTheDrain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string // "" is the control: the drain itself removes the entry
	}{
		{name: "removed by hand during the drain", reason: "MANUAL"},
		{name: "removed by GitHub during the drain", reason: "FAILED_CHECKS"},
		{name: "drained by the bot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, read, writes := queueWholeGroup(t)
			teller := &foreignTeller{stagingTeller: stagingTeller{r.p}}
			r.b.Teller = teller
			r.b.Modes[stagingRepo] = mergebot.ModeDrain
			members := r.group.Members
			subject := members[len(members)-1]
			if tc.reason != "" {
				// Someone else removes the head entry before the drain reaches it.
				subject = members[0]
				handRemove(t, read, subject.Number, "alice", tc.reason)
			}
			for range len(members) + 2 {
				r.step(t)
			}
			if s := r.first(t); s.EndedAt.IsZero() || len(read.queue) != 0 {
				t.Fatalf("setup: the drain did not finish: staging=%+v queue=%+v dequeues=%v", s, read.queue, writes.dequeues)
			}
			if tc.reason != "" && removedRows(t, r, subject.Number) != 1 {
				t.Fatalf("the drain journalled %d removals of #%d, which %s removed; want one", removedRows(t, r, subject.Number), subject.Number, tc.reason)
			}
			handEnter(t, read, subject.Number, subject.Head)
			before := writes.dequeues[subject.Number]
			r.step(t)
			if writes.dequeues[subject.Number] != before+1 || len(teller.toldOf(subject.Number)) != 1 || len(read.queue) != 0 {
				t.Fatalf("#%d entered again by hand at %s after the drain: dequeues %d -> %d, told=%d, queue=%+v",
					subject.Number, subject.Head, before, writes.dequeues[subject.Number], len(teller.toldOf(subject.Number)), read.queue)
			}
		})
	}
}

// A rollback that finds one of its confirmed entries gone with no removal GitHub's timeline shows
// yet ends the staging all the same, journalling the removal as unattributed; the enqueue of a
// staging that ended is no longer the bot's, so the same pull request entered again at the same
// head afterwards is removed and its issue told (R7).
func TestMergeBotRemovesForeignEntryEnteredAgainAfterAnUnseenRemoval(t *testing.T) {
	r, read, writes := queueWholeGroup(t)
	teller := &foreignTeller{stagingTeller: stagingTeller{r.p}}
	r.b.Teller = teller
	first := r.group.Members[0]
	// The entry leaves the queue, and neither the timeline nor a removal event shows it yet.
	vanish(read, first.Number)
	r.b.Modes[stagingRepo] = mergebot.ModeStage
	r.step(t)
	var reasons []string
	rows, err := r.p.Query(t.Context(), `select reason from merge_bot_queue_actions where repo=$1 and number=$2 and action='removed'`, stagingRepo, first.Number)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var reason string
		if err := rows.Scan(&reason); err != nil {
			t.Fatal(err)
		}
		reasons = append(reasons, reason)
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	if got := r.first(t); got.EndedAt.IsZero() || len(read.queue) != 0 || len(reasons) != 1 || reasons[0] != "unattributed" {
		t.Fatalf("setup: staging=%+v queue=%+v removed rows=%v; want the rollback ended with #%d's removal journalled as unattributed", got, read.queue, reasons, first.Number)
	}
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	handEnter(t, read, first.Number, first.Head)
	before := writes.dequeues[first.Number]
	r.step(t)
	if writes.dequeues[first.Number] != before+1 || len(teller.toldOf(first.Number)) != 1 {
		t.Fatalf("#%d entered again at %s after its landing ended: dequeues %d -> %d, told=%d, queue=%+v",
			first.Number, first.Head, before, writes.dequeues[first.Number], len(teller.toldOf(first.Number)), read.queue)
	}
}

// The sweep, in land beside a failed landing's rollback and in drain, removes every re-entry of a
// landing's pull request and tells its issue, and nothing else, after every order of removals and
// re-entries around the landing's tail entry (endAfterRemovalOrder).
func TestMergeBotRemovesForeignEntryAfterEachRemovalOrder(t *testing.T) {
	for _, mode := range []string{mergebot.ModeLand, mergebot.ModeDrain} {
		for _, order := range removalOrders {
			t.Run(mode+"/"+order.name, func(t *testing.T) { endAfterRemovalOrder(t, mode, order) })
		}
	}
}

// A person removes a landing's tail entry, E, and enters the same pull request again at the same
// head while the landing is in flight. The re-entry is another GitHub entry (its own id and
// enqueuedAt), so the queue read that first shows it removes it and tells its issue, before the
// landing ends (R7: at each read of the queue). In drain this also keeps the queue's tail the
// bot's, so drain's own removal builds no new merge group.
func TestMergeBotRemovesForeignEntryAtTheSameHeadWhileItsLandingIsInFlight(t *testing.T) {
	for _, mode := range []string{mergebot.ModeLand, mergebot.ModeDrain} {
		t.Run(mode, func(t *testing.T) {
			r, read, writes := queueWholeGroup(t)
			teller := &foreignTeller{stagingTeller: stagingTeller{r.p}}
			r.b.Teller = teller
			r.b.Modes[stagingRepo] = mode
			tail := r.group.Members[len(r.group.Members)-1]
			handRemove(t, read, tail.Number, "alice", "MANUAL")
			handEnter(t, read, tail.Number, tail.Head)
			r.step(t)
			for _, e := range read.queue {
				if e.Number == tail.Number {
					t.Fatalf("%s: one read after a same-head re-entry of #%d, the queue still holds it: %+v; dequeues %v", mode, tail.Number, read.queue, writes.dequeues)
				}
			}
			if writes.dequeues[tail.Number] != 1 || teller.removalsToldOf(tail.Number) != 1 {
				t.Fatalf("%s: removed #%d %d times and told its issue %d times, want once each", mode, tail.Number, writes.dequeues[tail.Number], teller.removalsToldOf(tail.Number))
			}
		})
	}
}
