package mergebot_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// foreignTeller is the rig's teller, which also records each foreign removal it is told of.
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

const foreignHead = "foreign-head-9"

// enterForeign puts #9 at foreignHead in GitHub's queue, as an agent or a person who can merge
// would, and names its issue FOREIGN-9 in the window's read.
func enterForeign(r *stagingRig, read *landingGitHub) {
	r.g.pull[9] = mergebot.PullRequestState{Head: foreignHead}
	read.queue = append(read.queue, mergebot.QueueEntry{Number: 9, Head: foreignHead, Position: len(read.queue) + 1})
	pr := readyPull(9, 1)
	pr.Head, pr.FactsHead, pr.ChecksHead = foreignHead, foreignHead, foreignHead
	pr.Rank.IssueKey = "FOREIGN-9"
	r.readiness.Snapshot.PullRequests = append(r.readiness.Snapshot.PullRequests, pr)
}

// foreignJournal is the bot's journal of its removals of #9 at foreignHead: the issue each names
// and whether GitHub confirmed it.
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

// The bot is the queue's one writer: at its queue read before a landing's entries it removes at
// once the entry its journal did not write, journals the removal before it sends it, tells that pull
// request's issue why, and enters its tested group as if the entry had never been there.
func TestMergeBotDequeuesAForeignEntryAtItsQueueRead(t *testing.T) {
	r, read, writes := newLandingRig(t)
	teller := &foreignTeller{stagingTeller: stagingTeller{r.p}}
	r.b.Teller = teller
	enterForeign(r, read)
	r.step(t)
	issues, confirmed := foreignJournal(t, r)
	if writes.dequeues[9] != 1 || len(issues) != 1 || issues[0] != "FOREIGN-9" || confirmed != 1 {
		t.Fatalf("dequeues=%v journal=%v confirmed=%d, want #9 removed once, journalled for FOREIGN-9 and confirmed", writes.dequeues, issues, confirmed)
	}
	if told := teller.toldOf(9); len(told) != 1 || told[0].IssueKey != "FOREIGN-9" || told[0].Head != foreignHead {
		t.Fatalf("told=%+v, want FOREIGN-9 told once of #9's removal", told)
	}
	if len(read.queue) != len(r.group.Members) {
		t.Fatalf("queue=%+v, want the tested group alone, entered in order", read.queue)
	}
	for i, entry := range read.queue {
		if want := r.group.Members[i]; entry.Number != want.Number || entry.Head != want.Head || entry.Position != i+1 {
			t.Fatalf("queue[%d]=%+v, want %+v at %d", i, entry, want, i+1)
		}
	}
}

// The bot removes a foreign entry with no landing in flight too, in land and in drain, which
// finishes what land started; in stage mode the agents still enter the queue, and the bot touches
// no entry (the control).
func TestMergeBotDequeuesAForeignEntryWithNoLandingInFlight(t *testing.T) {
	for _, mode := range []string{mergebot.ModeLand, mergebot.ModeDrain, mergebot.ModeStage} {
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
			enterForeign(r, read)
			r.step(t)
			removed := mode != mergebot.ModeStage
			if got := writes.dequeues[9] == 1; got != removed || (len(teller.toldOf(9)) == 1) != removed {
				t.Fatalf("%s: dequeues=%v told=%+v queue=%+v, want #9 removed and told %t", mode, writes.dequeues, teller.toldOf(9), read.queue, removed)
			}
			if removed && len(read.queue) != 0 {
				t.Fatalf("queue=%+v, want #9 gone", read.queue)
			}
			if !removed && fmt.Sprint(read.queue) != fmt.Sprint([]mergebot.QueueEntry{{Number: 9, Head: foreignHead, Position: 1}}) {
				t.Fatalf("stage mode moved the queue: %+v", read.queue)
			}
		})
	}
}

// A landing's own entry stays the bot's while a removal of it is pending (H2: the rollback settles
// that removal from GitHub's timeline, and the sweep leaves the entry alone); once the rollback's
// removal is confirmed, the same pull request entered again at the same head is an entry the
// journal did not write, and the bot removes it and tells its issue.
func TestMergeBotRemovesAnEntryEnteredAgainAfterItsLandingRolledBack(t *testing.T) {
	r, read, writes := newLandingRig(t)
	teller := &foreignTeller{stagingTeller: stagingTeller{r.p}}
	r.b.Teller = teller
	writes.refuse = 2
	r.step(t)
	if got := r.first(t); len(read.queue) != 0 || writes.dequeues[1] != 1 || got.Verdict != mergebot.StagingNotReady || got.EndedAt.IsZero() {
		t.Fatalf("rollback setup: queue=%+v dequeues=%v staging=%+v", read.queue, writes.dequeues, got)
	}
	read.queue = []mergebot.QueueEntry{{Number: 1, Head: "head-1", Position: 1}}
	recordEvent(t, read, 1, mergebot.QueueEvent{Added: true, ByApp: true})
	r.step(t)
	if writes.dequeues[1] != 2 || len(teller.toldOf(1)) != 1 {
		t.Fatalf("dequeues=%v told=%+v queue=%+v, want #1 removed again and told", writes.dequeues, teller.toldOf(1), read.queue)
	}
}
