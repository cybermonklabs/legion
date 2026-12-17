package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// landingGitHub stands in for GitHub's merge queue as the landing reads it: each add makes a new
// entry, with its own id and enqueuedAt, and records an event on the pull request's timeline at
// GitHub's whole-second resolution; a removal takes out whatever entry the pull request has.
type landingGitHub struct {
	*stagingReads
	pool       *store.Pool
	queue      []mergebot.QueueEntry
	timeline   map[int][]mergebot.QueueEvent
	unreadable map[int]bool
	// lagging is a pull request whose timeline read shows nothing after an entry's own add yet.
	lagging map[int]bool
	// mergeOnRemoval is a pull request that reads as merged once a timeline read names its removal.
	mergeOnRemoval map[int]bool
	entries        int
	// spacing is how far GitHub's clock moves on after each recorded event; 0 records the next
	// event in the same second. offset is how far it has moved past the database clock.
	spacing, offset time.Duration
}

// rigApp is the login of the App that writes the bot's queue entries.
const rigApp = "merge-bot-app"

// record appends event to a pull request's timeline at GitHub's whole-second resolution. The
// time comes from the database clock that stamps the journal's intents, moved on by spacing after
// each event, so the adoption window compares the two as it would compare GitHub's clock with
// Dispatch's.
func (g *landingGitHub) record(ctx context.Context, number int, event mergebot.QueueEvent) (time.Time, error) {
	if err := g.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&event.At); err != nil {
		return time.Time{}, err
	}
	event.At = event.At.UTC().Add(g.offset).Truncate(time.Second)
	g.offset += g.spacing
	g.timeline[number] = append(g.timeline[number], event)
	return event.At, nil
}

// enter adds a new entry of number at head to the tail of the queue, entered by the App or by
// actor, and records its add.
func (g *landingGitHub) enter(ctx context.Context, number int, head string, byApp bool, actor string) (mergebot.QueueEntry, error) {
	at, err := g.record(ctx, number, mergebot.QueueEvent{Added: true, ByApp: byApp, Actor: actor})
	if err != nil {
		return mergebot.QueueEntry{}, err
	}
	g.entries++
	entry := mergebot.QueueEntry{Number: number, Head: head, Position: len(g.queue) + 1, ID: fmt.Sprintf("MQE_%d", g.entries), EnqueuedAt: at, ByApp: byApp}
	g.queue = append(g.queue, entry)
	return entry, nil
}

// take removes the entry of number, whichever it is, and records its removal as event; keepListed
// leaves it in the queue's reads, a removal GitHub applied that its reads do not show yet.
func (g *landingGitHub) take(ctx context.Context, number int, event mergebot.QueueEvent, keepListed bool) (mergebot.QueueEntry, bool, error) {
	i := slices.IndexFunc(g.queue, func(e mergebot.QueueEntry) bool { return e.Number == number })
	if i < 0 {
		return mergebot.QueueEntry{}, false, nil
	}
	entry := g.queue[i]
	if _, err := g.record(ctx, number, event); err != nil {
		return mergebot.QueueEntry{}, false, err
	}
	if !keepListed {
		g.queue = slices.Delete(g.queue, i, i+1)
		for j := range g.queue {
			g.queue[j].Position = j + 1
		}
	}
	return entry, true, nil
}

// handEnter enters number at head again as a person would: a new entry at the tail.
func handEnter(t *testing.T, g *landingGitHub, number int, head string) mergebot.QueueEntry {
	t.Helper()
	entry, err := g.enter(t.Context(), number, head, false, "alice")
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

// handRemove takes number's entry out of the queue as actor would, with GitHub's reason.
func handRemove(t *testing.T, g *landingGitHub, number int, actor, reason string) {
	t.Helper()
	if _, found, err := g.take(t.Context(), number, mergebot.QueueEvent{Actor: actor, Reason: reason}, false); err != nil || !found {
		t.Fatalf("remove #%d by hand: found=%t %v", number, found, err)
	}
}

// vanish takes number's entry out of the queue's reads with no event on its timeline: a removal
// GitHub's timeline does not show yet.
func vanish(g *landingGitHub, number int) {
	g.queue = slices.DeleteFunc(g.queue, func(e mergebot.QueueEntry) bool { return e.Number == number })
	for i := range g.queue {
		g.queue[i].Position = i + 1
	}
}

func (g *landingGitHub) QueueSnapshot(context.Context, string) ([]mergebot.QueueEntry, error) {
	return append([]mergebot.QueueEntry(nil), g.queue...), nil
}
func (g *landingGitHub) QueuePull(_ context.Context, _ string, number int) (string, string, string, bool, bool, error) {
	p := g.pull[number]
	return fmt.Sprintf("PR_%d", number), p.Head, "main", p.Closed, p.Merged, nil
}
func (g *landingGitHub) EntryRemoval(_ context.Context, _ string, number int, enqueuedAt time.Time) (mergebot.EntryRemoval, error) {
	if g.unreadable[number] {
		return mergebot.EntryRemoval{}, errors.New("incomplete timeline")
	}
	events := g.timeline[number]
	if g.lagging[number] {
		events = slices.DeleteFunc(slices.Clone(events), func(e mergebot.QueueEvent) bool { return e.At.After(enqueuedAt.Add(2 * time.Second)) })
	}
	removal := mergebot.EntryRemovalOf(events, enqueuedAt)
	if g.mergeOnRemoval[number] && removal.State == "removed" {
		p := g.pull[number]
		p.Merged, p.Closed = true, true
		g.pull[number] = p
	}
	return removal, nil
}

type landingWrites struct {
	*treeWrites
	pool                                                                       *store.Pool
	github                                                                     *landingGitHub
	refuse, loseAnswer, wrongPosition, refuseDequeue, loseDequeue, dropDequeue int
	// lagDequeue is a pull request whose removal GitHub applies and records while its queue reads
	// keep listing the entry, until the test drops it from the queue.
	lagDequeue int
	// reenterAfterDequeue is a pull request a person enters again at its head just after GitHub
	// applies a removal of it.
	reenterAfterDequeue int
	// reenterBeforeDequeue is a pull request a person removes and enters again at its head just
	// before GitHub applies the bot's removal, so the removal takes out and answers the new entry;
	// with reenterReusesID the new entry has the old one's id at a new enqueuedAt.
	reenterBeforeDequeue int
	reenterReusesID      bool
	sends, dequeues      map[int]int
}

func (w *landingWrites) Enqueue(ctx context.Context, repo, node, head, intent string, _ bool) (mergebot.QueueEntry, error) {
	id, err := strconv.ParseInt(intent, 10, 64)
	if err != nil {
		return mergebot.QueueEntry{}, err
	}
	var persisted bool
	if err := w.pool.QueryRow(ctx, `select confirmed_at is null from merge_bot_queue_actions where id=$1 and repo=$2 and head=$3 and action='enqueue'`, id, repo, head).Scan(&persisted); err != nil || !persisted {
		return mergebot.QueueEntry{}, fmt.Errorf("enqueue had no preceding durable intent: %v", err)
	}
	number, err := strconv.Atoi(strings.TrimPrefix(node, "PR_"))
	if err != nil {
		return mergebot.QueueEntry{}, err
	}
	w.sends[number]++
	if w.refuse == number {
		return mergebot.QueueEntry{}, &mergebot.QueueRefusal{Reason: "GitHub refused entry"}
	}
	entry, err := w.github.enter(ctx, number, head, true, rigApp)
	if err != nil {
		return mergebot.QueueEntry{}, err
	}
	if w.loseAnswer == number {
		w.loseAnswer = 0
		return mergebot.QueueEntry{}, errors.New("lost answer")
	}
	if w.wrongPosition == number {
		entry.Position++
	}
	return entry, nil
}

// Dequeue requires the durable intent the bot journals before it: a rollback's dequeue in
// merge_bot_queue_actions, or a removal of an entry its journal did not write ("foreign-<id>") in
// merge_bot_foreign_dequeues. As GitHub's mutation does, it removes whatever entry the pull request
// has and answers that entry.
func (w *landingWrites) Dequeue(ctx context.Context, repo, node, head, intent string) (mergebot.QueueEntry, error) {
	query := `select confirmed_at is null from merge_bot_queue_actions where id=$1 and repo=$2 and head=$3 and action='dequeue'`
	if foreign, ok := strings.CutPrefix(intent, "foreign-"); ok {
		intent, query = foreign, `select confirmed_at is null and failure='' from merge_bot_foreign_dequeues where id=$1 and repo=$2 and head=$3`
	}
	id, err := strconv.ParseInt(intent, 10, 64)
	if err != nil {
		return mergebot.QueueEntry{}, err
	}
	var persisted bool
	if err := w.pool.QueryRow(ctx, query, id, repo, head).Scan(&persisted); err != nil || !persisted {
		return mergebot.QueueEntry{}, fmt.Errorf("dequeue had no preceding durable intent: %v", err)
	}
	number, err := strconv.Atoi(strings.TrimPrefix(node, "PR_"))
	if err != nil {
		return mergebot.QueueEntry{}, err
	}
	w.dequeues[number]++
	if w.refuseDequeue == number {
		return mergebot.QueueEntry{}, &mergebot.QueueRefusal{Reason: "GitHub refused removal"}
	}
	if w.dropDequeue == number {
		w.dropDequeue = 0
		return mergebot.QueueEntry{}, errors.New("dequeue never reached GitHub")
	}
	if w.reenterBeforeDequeue == number {
		w.reenterBeforeDequeue = 0
		old, found, err := w.github.take(ctx, number, mergebot.QueueEvent{Actor: "alice", Reason: "MANUAL"}, false)
		if err != nil || !found {
			return mergebot.QueueEntry{}, fmt.Errorf("re-entry setup: found=%t %v", found, err)
		}
		if _, err := w.github.enter(ctx, number, head, false, "alice"); err != nil {
			return mergebot.QueueEntry{}, err
		}
		if w.reenterReusesID {
			w.github.queue[len(w.github.queue)-1].ID = old.ID
		}
	}
	entry, found, err := w.github.take(ctx, number, mergebot.QueueEvent{ByApp: true, Actor: rigApp, Reason: "MANUAL"}, w.lagDequeue == number)
	if err != nil {
		return mergebot.QueueEntry{}, err
	}
	if !found {
		return mergebot.QueueEntry{}, &mergebot.QueueRefusal{Reason: "entry not in queue"}
	}
	if w.reenterAfterDequeue == number {
		w.reenterAfterDequeue = 0
		if _, err := w.github.enter(ctx, number, head, false, "alice"); err != nil {
			return mergebot.QueueEntry{}, err
		}
	}
	if w.loseDequeue == number {
		w.loseDequeue = 0
		return mergebot.QueueEntry{}, errors.New("lost dequeue answer")
	}
	return entry, nil
}

func newLandingRig(t *testing.T) (*stagingRig, *landingGitHub, *landingWrites) {
	t.Helper()
	return newLandingRigWithChecks(t, true)
}

func newLandingRigWithChecks(t *testing.T, posted bool) (*stagingRig, *landingGitHub, *landingWrites) {
	t.Helper()
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	read, writes := wireLandingRig(r)
	r.step(t)
	if got := r.first(t).Verdict; got != mergebot.StagingPassed {
		t.Fatalf("staging verdict = %s", got)
	}
	if posted {
		r.b.TreeStepForTest(t.Context(), stagingRepo)
	}
	return r, read, writes
}

func wireLandingRig(r *stagingRig) (*landingGitHub, *landingWrites) {
	read := &landingGitHub{stagingReads: r.g, pool: r.p, timeline: map[int][]mergebot.QueueEvent{}, unreadable: map[int]bool{}, lagging: map[int]bool{}, mergeOnRemoval: map[int]bool{}, spacing: 3 * time.Second}
	gh := &treeGitHub{checks: map[string][]int64{}, checkRuns: map[int64]githubapp.CheckRun{}, hidden: map[int64]bool{}, heads: map[int]string{}, closed: map[int]bool{}, jobsByRun: map[int64][]mergebot.RunJob{}}
	for _, member := range r.group.Members {
		r.g.pull[member.Number] = mergebot.PullRequestState{Head: member.Head}
		gh.heads[member.Number] = member.Head
	}
	writes := &landingWrites{treeWrites: &treeWrites{gh: gh}, pool: r.p, github: read, sends: map[int]int{}, dequeues: map[int]int{}}
	r.b.StagingGitHub, r.b.TreeGitHub, r.b.TreeChecks, r.b.Writes = read, gh, r.s, writes
	r.b.QueueLease = func(ctx context.Context, fn func(context.Context) error) (bool, error) {
		var callErr error
		ran := duty.Exclusive(ctx, slog.Default(), r.p, "merge-window", time.Time{}, 0, func(ctx context.Context) { callErr = fn(ctx) })
		return ran, callErr
	}
	return read, writes
}

func TestMergeBotLandingQueuesThePassedGroupAtTestedHeads(t *testing.T) {
	r, read, _ := newLandingRig(t)
	r.step(t)
	if len(read.queue) != len(r.group.Members) {
		t.Fatalf("queue = %+v, want all tested members", read.queue)
	}
	for i, entry := range read.queue {
		want := r.group.Members[i]
		if entry.Number != want.Number || entry.Head != want.Head || entry.Position != i+1 {
			t.Fatalf("queue[%d] = %+v, want %+v", i, entry, want)
		}
	}
}

func TestLandingRetiresChangedMemberBeforeOrAfterHeadCheck(t *testing.T) {
	for _, posted := range []bool{false, true} {
		for _, change := range []string{"moved", "closed", "merged"} {
			t.Run(fmt.Sprintf("posted=%t/%s", posted, change), func(t *testing.T) {
				r, read, writes := newLandingRigWithChecks(t, posted)
				p := read.pull[2]
				switch change {
				case "moved":
					p.Head = "moved"
				case "closed":
					p.Closed = true
				case "merged":
					p.Merged = true
				}
				read.pull[2] = p
				tree := r.b.TreeGitHub.(*treeGitHub)
				tree.heads[2] = p.Head
				tree.closed[2] = p.Closed || p.Merged
				for range 5 {
					r.step(t)
					r.b.TreeStepForTest(t.Context(), stagingRepo)
				}
				got := r.first(t)
				if got.Verdict != mergebot.StagingNotReady || got.EndedAt.IsZero() || len(read.queue) != 0 || len(writes.sends) != 0 {
					t.Fatalf("changed member held staging: verdict=%s ended=%v queue=%+v sends=%v logs=%s", got.Verdict, got.EndedAt, read.queue, writes.sends, r.logs.String())
				}
			})
		}
	}
}

func TestLandingRetiresReopenedOrRestoredHeadWithRetiredCheck(t *testing.T) {
	for _, change := range []string{"reopened", "pushed-back", "unchanged", "posted-and-inactive"} {
		t.Run(change, func(t *testing.T) {
			r, read, writes := newLandingRigWithChecks(t, false)
			staging := r.first(t)
			tree := r.b.TreeGitHub.(*treeGitHub)
			switch change {
			case "reopened":
				tree.closed[2] = true
			case "pushed-back":
				tree.heads[2] = "moved"
			}
			r.b.TreeStepForTest(t.Context(), stagingRepo)
			if change == "posted-and-inactive" {
				if _, err := r.p.Exec(t.Context(), `update merge_bot_tree_checks set reconcile_active=false where repo=$1 and staging=$2 and kind='head' and number=2 and state='done'`, stagingRepo, staging.ID); err != nil {
					t.Fatal(err)
				}
			}
			var retired int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tree_checks where repo=$1 and staging=$2 and kind='head' and number=2 and not reconcile_active and state <> 'done'`, stagingRepo, staging.ID).Scan(&retired); err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{true: 1, false: 0}[change == "reopened" || change == "pushed-back"]; retired != want {
				t.Fatalf("retired unposted checks=%d, want %d", retired, want)
			}
			tree.closed[2], tree.heads[2] = false, staging.Members[1].Head
			r.step(t)
			got := r.first(t)
			if change == "unchanged" || change == "posted-and-inactive" {
				if len(read.queue) != len(staging.Members) || len(writes.sends) != len(staging.Members) {
					t.Fatalf("unchanged staging did not enter queue: queue=%+v sends=%v logs=%s", read.queue, writes.sends, r.logs.String())
				}
			} else if got.Verdict != mergebot.StagingNotReady || got.EndedAt.IsZero() || len(read.queue) != 0 || len(writes.sends) != 0 {
				t.Fatalf("retired check held staging: verdict=%s ended=%v queue=%+v sends=%v logs=%s", got.Verdict, got.EndedAt, read.queue, writes.sends, r.logs.String())
			}
		})
	}
}

func TestMergeBotLandingRejectsChangedOrUnreadyMembersBeforeAnyEntry(t *testing.T) {
	for _, kind := range []string{"moved", "private-names"} {
		t.Run(kind, func(t *testing.T) {
			r, read, _ := newLandingRig(t)
			if kind == "moved" {
				read.pull[2] = mergebot.PullRequestState{Head: "moved"}
			} else {
				r.readiness.Snapshot.RequiredChecks = append(r.readiness.Snapshot.RequiredChecks, "private-names")
				r.readiness.Snapshot.PullRequests[1].SuccessfulChecks = []string{"ci-ok", "pr-title", "legion-verdict"}
			}
			r.step(t)
			if len(read.queue) != 0 || r.first(t).Verdict != mergebot.StagingNotReady {
				t.Fatalf("unready group entered queue=%+v staging=%+v", read.queue, r.first(t))
			}
		})
	}
}

func TestMergeBotLandingRollsBackAfterARefusal(t *testing.T) {
	r, read, writes := newLandingRig(t)
	writes.refuse = 2
	r.step(t)
	if len(read.queue) != 0 || r.first(t).Verdict != mergebot.StagingNotReady || writes.sends[1] != 1 || writes.sends[2] != 1 || writes.sends[3] != 0 {
		t.Fatalf("refusal did not stop and roll back: queue=%+v sends=%v staging=%+v", read.queue, writes.sends, r.first(t))
	}
}

func TestMergeBotLandingRecoversAcceptedEnqueueWithoutRepeatingIt(t *testing.T) {
	r, read, writes := newLandingRig(t)
	writes.loseAnswer = 1
	r.step(t)
	if len(read.queue) != 1 || writes.sends[1] != 1 {
		t.Fatalf("lost-answer control did not enqueue once: %+v %v", read.queue, writes.sends)
	}
	r.step(t)
	if len(read.queue) != len(r.group.Members) || writes.sends[1] != 1 {
		t.Fatalf("recovery repeated or lost entry: %+v %v", read.queue, writes.sends)
	}
}

// An enqueue whose answer the bot never read, and whose entry no queue read shows as the App's
// since its intent, fails the landing and is never sent again: the bot cannot tell whether GitHub
// applied it, and a second send could enter the pull request twice. Each row leaves no adoptable
// entry: the App's entry was removed before the read, another account entered the pull request,
// the App's entry is older than the intent less a minute, or there is no entry at all.
func TestMergeBotLandingStopsOnAnUnansweredEnqueueItCannotAdopt(t *testing.T) {
	for _, state := range []string{"removed", "another account's entry", "older than the intent", "no entry"} {
		t.Run(state, func(t *testing.T) {
			r, read, writes := newLandingRig(t)
			staging := r.first(t)
			id, err := r.s.IntendQueueAction(t.Context(), stagingRepo, staging.ID, 1, "head-1", "enqueue")
			if err != nil {
				t.Fatal(err)
			}
			queued := 0
			switch state {
			case "removed":
				if _, err := read.enter(t.Context(), 1, "head-1", true, rigApp); err != nil {
					t.Fatal(err)
				}
				handRemove(t, read, 1, "github-merge-queue", "FAILED_CHECKS")
			case "another account's entry":
				handEnter(t, read, 1, "head-1")
				queued = 1
			case "older than the intent":
				var intended time.Time
				if err := r.p.QueryRow(t.Context(), `select intended_at from merge_bot_queue_actions where id=$1`, id).Scan(&intended); err != nil {
					t.Fatal(err)
				}
				if _, err := read.enter(t.Context(), 1, "head-1", true, rigApp); err != nil {
					t.Fatal(err)
				}
				read.queue[0].EnqueuedAt = intended.Add(-time.Minute - time.Second).UTC().Truncate(time.Second)
				queued = 1
			}
			r.step(t)
			if len(read.queue) != queued || len(writes.sends) != 0 || r.first(t).Verdict != mergebot.StagingNotReady {
				t.Fatalf("an unanswered enqueue the bot could not adopt continued the landing: queue=%+v sends=%v staging=%+v", read.queue, writes.sends, r.first(t))
			}
			var reason string
			if err := r.p.QueryRow(t.Context(), `select landing_failure from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, staging.ID).Scan(&reason); err != nil || reason == "" {
				t.Fatalf("stopped landing has no recorded reason: %q %v", reason, err)
			}
		})
	}
}

func TestMergeBotLandingNeverWritesWithoutTheWindowLease(t *testing.T) {
	r, read, writes := newLandingRig(t)
	r.b.QueueLease = func(context.Context, func(context.Context) error) (bool, error) { return false, nil }
	r.step(t)
	if len(read.queue) != 0 || len(writes.sends) != 0 || r.first(t).Verdict != mergebot.StagingPassed {
		t.Fatalf("landing ran without its lease: queue=%+v sends=%v staging=%+v", read.queue, writes.sends, r.first(t))
	}
}

func TestMergeBotLandingNeverQueuesOutsideLandMode(t *testing.T) {
	for _, mode := range []string{mergebot.ModeOff, mergebot.ModePrint, mergebot.ModeStage} {
		t.Run(mode, func(t *testing.T) {
			r, read, writes := newLandingRig(t)
			r.b.Modes[stagingRepo] = mode
			r.step(t)
			if len(read.queue) != 0 || len(writes.sends) != 0 {
				t.Fatalf("%s mode wrote a queue entry: queue=%+v sends=%v", mode, read.queue, writes.sends)
			}
		})
	}
}

func TestLandingModeSwitchRollsBackOnlyInStage(t *testing.T) {
	for _, mode := range []string{mergebot.ModeStage, mergebot.ModePrint, mergebot.ModeOff} {
		t.Run(mode, func(t *testing.T) {
			r, read, writes := queueWholeGroup(t)
			staging := r.first(t)
			beforeSends := 0
			for _, n := range writes.sends {
				beforeSends += n
			}
			r.b.Modes[stagingRepo] = mode
			r.step(t)
			got := r.first(t)
			var dequeued, confirmed int
			if err := r.p.QueryRow(t.Context(), `select count(*), count(confirmed_at) from merge_bot_queue_actions where repo=$1 and staging=$2 and action='dequeue'`, stagingRepo, staging.ID).Scan(&dequeued, &confirmed); err != nil {
				t.Fatal(err)
			}
			if mode == mergebot.ModeStage {
				if len(read.queue) != 0 || got.EndedAt.IsZero() || got.Verdict != mergebot.StagingNotReady || dequeued != len(staging.Members) || confirmed != len(staging.Members) {
					t.Fatalf("stage did not roll back landing: queue=%+v staging=%+v dequeues=%d confirmed=%d logs=%s", read.queue, got, dequeued, confirmed, r.logs.String())
				}
			} else if len(read.queue) != len(staging.Members) || !got.EndedAt.IsZero() || dequeued != 0 {
				t.Fatalf("%s changed a landing: queue=%+v staging=%+v dequeues=%d", mode, read.queue, got, dequeued)
			}
			afterSends := 0
			for _, n := range writes.sends {
				afterSends += n
			}
			if afterSends != beforeSends {
				t.Fatalf("%s enqueued while leaving land mode: before=%d after=%d", mode, beforeSends, afterSends)
			}
		})
	}
}

// GitHub merges every entry of a landing: each pull request's timeline has a removal with reason
// MERGED after the entry's own add, and the pull request reads merged. The writer check matches
// each such removal only to a journal row of action removed with the same reason, so the landing
// journals one MERGED removal per member, in land and in drain. The control row merges nothing in
// drain, where the bot removes its own entries and journals no removal.
func TestMergeBotJournalsEachMergedRemovalOfALanding(t *testing.T) {
	for _, tc := range []struct {
		mode   string
		merged bool
	}{{mergebot.ModeLand, true}, {mergebot.ModeDrain, true}, {mergebot.ModeDrain, false}} {
		t.Run(fmt.Sprintf("%s/merged=%t", tc.mode, tc.merged), func(t *testing.T) {
			r, read, _ := queueWholeGroup(t)
			r.b.Modes[stagingRepo] = tc.mode
			members := r.group.Members
			if tc.merged {
				for _, m := range members {
					handRemove(t, read, m.Number, "github-merge-queue", "MERGED")
					p := read.pull[m.Number]
					p.Merged, p.Closed = true, true
					read.pull[m.Number] = p
				}
			}
			for range len(members) + 2 {
				r.step(t)
			}
			var rows int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_queue_actions where repo=$1 and action='removed' and reason='MERGED'`, stagingRepo).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if s := r.first(t); s.EndedAt.IsZero() || rows != map[bool]int{false: 0, true: len(members)}[tc.merged] {
				t.Fatalf("%s merged=%t: landing ended %t, MERGED removal rows %d of %d members; logs: %s", tc.mode, tc.merged, !s.EndedAt.IsZero(), rows, len(members), r.logs.String())
			}
		})
	}
}

// The outcome watcher reads a merge group's removal for its departure evidence and journals no
// removal: who removed one of the bot's entries is the landing's to name, by the first removal
// after that entry's own add, never by the bot's enqueue nearest the event's time.
func TestMergeBotOutcomeWatcherJournalsNoQueueRemoval(t *testing.T) {
	r, read, _ := newLandingRig(t)
	r.step(t)
	if len(read.queue) != len(r.group.Members) {
		t.Fatalf("group was not queued: %+v", read.queue)
	}
	var before, eventAt, after time.Time
	if err := r.p.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	queueRead(t, r.p, stagingRepo, before, mergebot.QueueGroup{GroupSHA: "group-sha", Entries: []mergebot.QueueEntry{{Number: 1, Head: "head-1", Position: 1}}})
	if err := r.p.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&eventAt); err != nil {
		t.Fatal(err)
	}
	queueRead(t, r.p, stagingRepo, eventAt)
	if err := r.p.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	gh := newFakeReads(t)
	gh.pulls[1] = mergebot.PullRequestState{Head: "head-1"}
	gh.removals["1/group-sha"] = mergebot.RemovalEvent{Reason: "failed_checks", At: eventAt}
	r.b.GitHub = gh
	r.b.Now = func() time.Time { return after }
	r.b.OnPass(t.Context(), stagingRepo)
	r.b.Step(t.Context())
	var count int
	var reason string
	if err := r.p.QueryRow(t.Context(), `select count(*),coalesce(min(reason),'') from merge_bot_queue_actions where repo=$1 and number=1 and action='removed'`, stagingRepo).Scan(&count, &reason); err != nil || count != 0 || !slices.Contains(gh.reads(), "removal 1 group-sha") {
		t.Fatalf("the outcome watcher journalled a removal or read none: count=%d reason=%q err=%v reads=%v logs=%s", count, reason, err, gh.reads(), r.logs.String())
	}
}

func TestMergeBotKeepsOneStagingUntilTheWholeGroupLands(t *testing.T) {
	r, read, writes := newLandingRig(t)
	r.step(t)
	if len(read.queue) != len(r.group.Members) {
		t.Fatalf("group did not enter: %+v", read.queue)
	}
	first := r.g.pull[1]
	first.Merged, first.Closed = true, true
	r.g.pull[1] = first
	read.queue = read.queue[1:]
	for i := range read.queue {
		read.queue[i].Position = i + 1
	}
	r.step(t)
	if !r.first(t).EndedAt.IsZero() || r.first(t).Verdict != mergebot.StagingPassed || writes.sends[1] != 1 {
		t.Fatalf("partial landing ended or retried its staging: %+v sends=%v", r.first(t), writes.sends)
	}
	for _, member := range r.group.Members {
		p := r.g.pull[member.Number]
		p.Merged, p.Closed = true, true
		r.g.pull[member.Number] = p
	}
	read.queue = nil
	r.step(t)
	if r.first(t).EndedAt.IsZero() || r.first(t).Verdict != mergebot.StagingPassed {
		t.Fatalf("fully landed staging did not finish: %+v", r.first(t))
	}
}

// An enqueue whose answer was lost and whose entry left the queue before the next read has no entry
// the bot can adopt: the landing fails, the enqueue is not sent again, and the journal confirms
// nothing it did not see.
func TestMergeBotFailsALandingWhoseUnansweredEntryLeftBeforeItsRead(t *testing.T) {
	r, read, writes := newLandingRig(t)
	writes.loseAnswer = 1
	r.step(t)
	if len(read.queue) != 1 {
		t.Fatalf("lost-answer control did not enter: %+v", read.queue)
	}
	handRemove(t, read, 1, "github-merge-queue", "FAILED_CHECKS")
	r.step(t)
	var confirmed, removed int
	if err := r.p.QueryRow(t.Context(), `select count(*) filter (where action='enqueue' and confirmed_at is not null),count(*) filter (where action='removed') from merge_bot_queue_actions where repo=$1 and number=1`, stagingRepo).Scan(&confirmed, &removed); err != nil {
		t.Fatal(err)
	}
	if confirmed != 0 || removed != 0 || writes.sends[1] != 1 || r.first(t).Verdict != mergebot.StagingNotReady {
		t.Fatalf("an unanswered entry that left before its read: confirmed=%d removed=%d sends=%v staging=%+v", confirmed, removed, writes.sends, r.first(t))
	}
}

func TestMergeBotLandingRollsBackAnUnexpectedPosition(t *testing.T) {
	r, read, writes := newLandingRig(t)
	writes.wrongPosition = 2
	r.step(t)
	if len(read.queue) != 0 || r.first(t).Verdict != mergebot.StagingNotReady || writes.sends[1] != 1 || writes.sends[2] != 1 || writes.sends[3] != 0 {
		t.Fatalf("unexpected position did not stop and roll back: queue=%+v sends=%v staging=%+v", read.queue, writes.sends, r.first(t))
	}
}

func TestMergeBotLandingDoesNotRetryARefusedDequeue(t *testing.T) {
	r, read, writes := newLandingRig(t)
	writes.refuse, writes.refuseDequeue = 2, 1
	r.step(t)
	if len(read.queue) != 1 || writes.dequeues[1] != 1 {
		t.Fatalf("refusal setup = queue=%+v dequeues=%v", read.queue, writes.dequeues)
	}
	r.step(t)
	if len(read.queue) != 1 || writes.dequeues[1] != 1 {
		t.Fatalf("a definite dequeue refusal was retried: queue=%+v dequeues=%v", read.queue, writes.dequeues)
	}
}

// A rollback's dequeue whose answer was lost is confirmed from the App's removal on the entry's
// timeline; one that never reached GitHub leaves the entry queued, and the next pass sends it again.
func TestMergeBotLandingSettlesAPendingDequeueFromItsTimeline(t *testing.T) {
	for _, tc := range []struct {
		name     string
		applied  bool
		dequeues int
	}{
		{name: "accepted answer lost", applied: true, dequeues: 1},
		{name: "never reached GitHub", dequeues: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, read, writes := newLandingRig(t)
			writes.refuse = 2
			left := 0
			if tc.applied {
				writes.loseDequeue = 1
			} else {
				writes.dropDequeue, left = 1, 1
			}
			r.step(t)
			if len(read.queue) != left || writes.dequeues[1] != 1 || r.first(t).Verdict != mergebot.StagingPassed {
				t.Fatalf("lost dequeue setup: queue=%+v dequeues=%v staging=%+v", read.queue, writes.dequeues, r.first(t))
			}
			r.step(t)
			got := r.first(t)
			var confirmed int
			if err := r.p.QueryRow(t.Context(), `select count(confirmed_at) from merge_bot_queue_actions where repo=$1 and number=1 and action='dequeue'`, stagingRepo).Scan(&confirmed); err != nil {
				t.Fatal(err)
			}
			if len(read.queue) != 0 || writes.dequeues[1] != tc.dequeues || got.Verdict != mergebot.StagingNotReady || got.EndedAt.IsZero() || confirmed != 1 {
				t.Fatalf("pending dequeue settled wrongly: queue=%+v dequeues=%v verdict=%s ended=%v confirmed=%d logs=%s", read.queue, writes.dequeues, got.Verdict, got.EndedAt, confirmed, r.logs.String())
			}
		})
	}
}

// A pending dequeue whose entry GitHub merged, or anyone removed, is settled from the entry's own
// timeline, so the failed landing ends instead of holding every later landing of the repository.
// Only the App's own removal confirms the bot's dequeue, and a merge confirms it as merged; any
// other removal is journalled with the actor GitHub's timeline names, or unknown, and leaves the
// dequeue unconfirmed, so the writer check still sees a removal the bot did not make. A timeline
// that names no removal is journalled as unattributed, which confirms nothing, and the rollback
// still ends.
func TestMergeBotLandingSettlesADequeueGitHubOvertook(t *testing.T) {
	for _, tc := range []struct {
		name, reason, actor, receipt, journalled string
		refused, unrecorded                      bool
	}{
		{name: "merged after an unconfirmed dequeue", reason: "MERGED", actor: "github-merge-queue", receipt: `{"observed": "merged"}`, journalled: "github-merge-queue"},
		{name: "removed by GitHub after a refused dequeue", refused: true, reason: "FAILED_CHECKS", actor: "github-merge-queue", journalled: "github-merge-queue"},
		{name: "removed by a person after a refused dequeue", refused: true, reason: "MANUAL", actor: "alice", journalled: "alice"},
		{name: "removed by an actor the timeline cannot name after a lost dequeue", reason: "MANUAL", journalled: "unknown"},
		{name: "gone with no removal on the timeline", refused: true, unrecorded: true, reason: "unattributed", journalled: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, read, writes := newLandingRig(t)
			writes.refuse = 2
			if tc.refused {
				writes.refuseDequeue = 1
			} else {
				writes.dropDequeue = 1
			}
			r.step(t)
			if len(read.queue) != 1 || writes.dequeues[1] != 1 || r.first(t).Verdict != mergebot.StagingPassed {
				t.Fatalf("unfinished dequeue setup: queue=%+v dequeues=%v staging=%+v", read.queue, writes.dequeues, r.first(t))
			}
			if tc.unrecorded {
				read.queue = nil
			} else {
				handRemove(t, read, 1, tc.actor, tc.reason)
			}
			if tc.reason == "MERGED" {
				p := read.pull[1]
				p.Merged, p.Closed = true, true
				read.pull[1] = p
			}
			r.step(t)
			got := r.first(t)
			ended := got.Verdict == mergebot.StagingNotReady && !got.EndedAt.IsZero()
			if !ended || writes.dequeues[1] != 1 {
				t.Fatalf("ended=%t dequeues=%v (verdict %s), want ended and no second dequeue; logs=%s", ended, writes.dequeues, got.Verdict, r.logs.String())
			}
			var receipt *string
			if err := r.p.QueryRow(t.Context(), `select response::text from merge_bot_queue_actions where repo=$1 and number=1 and action='dequeue'`, stagingRepo).Scan(&receipt); err != nil {
				t.Fatal(err)
			}
			if got := ""; receipt != nil {
				got = *receipt
				if got != tc.receipt {
					t.Fatalf("dequeue receipt %s, want %q", got, tc.receipt)
				}
			} else if tc.receipt != "" {
				t.Fatalf("dequeue unconfirmed, want receipt %s", tc.receipt)
			}
			var actors []string
			rows, err := r.p.Query(t.Context(), `select coalesce(response->>'actor','') from merge_bot_queue_actions where repo=$1 and number=1 and action='removed' and reason=$2`, stagingRepo, tc.reason)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var actor string
				if err := rows.Scan(&actor); err != nil {
					t.Fatal(err)
				}
				actors = append(actors, actor)
			}
			if rows.Err() != nil {
				t.Fatal(rows.Err())
			}
			if want := tc.journalled; (want == "" && len(actors) != 0) || (want != "" && (len(actors) != 1 || actors[0] != want)) {
				t.Fatalf("journal holds removed rows of reason %q by %q, want one by %q", tc.reason, actors, want)
			}
			if tc.journalled != "" && !tc.unrecorded && tc.reason != "MERGED" {
				for _, want := range []string{"repo=" + stagingRepo, "staging=" + got.ID.String(), "number=1", "actor=" + tc.journalled} {
					if !strings.Contains(r.logs.String(), want) {
						t.Fatalf("no warning names %s: %s", want, r.logs.String())
					}
				}
			}
		})
	}
}

// An enqueue whose answer was lost adopts the App's entry of the pull request at its tested head
// that GitHub enqueued no earlier than a minute before the intent, since GitHub's clock may lag
// Dispatch's; an entry enqueued earlier than that is not this enqueue's, and the landing fails.
func TestMergeBotLandingAdoptsALostEnqueueOnlyWithinTheClockSkew(t *testing.T) {
	for _, tc := range []struct {
		name    string
		before  time.Duration
		adopted bool
	}{
		{name: "enqueued after the intent", adopted: true},
		{name: "enqueued within a minute before the intent", before: 50 * time.Second, adopted: true},
		{name: "enqueued more than a minute before the intent", before: time.Minute + 2*time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, read, writes := newLandingRig(t)
			writes.loseAnswer = 1
			r.step(t)
			if len(read.queue) != 1 || writes.sends[1] != 1 {
				t.Fatalf("lost-answer setup: queue=%+v sends=%v", read.queue, writes.sends)
			}
			if tc.before > 0 {
				var intended time.Time
				if err := r.p.QueryRow(t.Context(), `select intended_at from merge_bot_queue_actions where repo=$1 and number=1 and action='enqueue'`, stagingRepo).Scan(&intended); err != nil {
					t.Fatal(err)
				}
				read.queue[0].EnqueuedAt = intended.Add(-tc.before).UTC().Truncate(time.Second)
			}
			r.step(t)
			got := r.first(t)
			if tc.adopted != (len(read.queue) == len(r.group.Members) && got.Verdict == mergebot.StagingPassed) || writes.sends[1] != 1 {
				t.Fatalf("adopted=%t: queue=%+v sends=%v staging=%+v logs=%s", tc.adopted, read.queue, writes.sends, got, r.logs.String())
			}
		})
	}
}

func queueWholeGroup(t *testing.T) (*stagingRig, *landingGitHub, *landingWrites) {
	t.Helper()
	r, read, writes := newLandingRig(t)
	r.step(t)
	if len(read.queue) != len(r.group.Members) {
		t.Fatalf("group did not enter: %+v", read.queue)
	}
	return r, read, writes
}

func TestMergeBotLandingStopsWhenAConfirmedEntryHasNoHistory(t *testing.T) {
	r, read, _ := queueWholeGroup(t)
	vanish(read, 1)
	delete(read.timeline, 1)
	r.step(t)
	if r.first(t).Verdict != mergebot.StagingNotReady {
		t.Fatalf("an entry that left with no attributable event kept the landing in flight: %+v", r.first(t))
	}
}

// GitHub can report a merged entry's removal before its reason, or the pull request, reads as
// merged: the landing reads the pull request again before it fails.
func TestMergeBotLandingWaitsForAMergeReportedAfterItsRemoval(t *testing.T) {
	r, read, writes := queueWholeGroup(t)
	handRemove(t, read, 1, "github-merge-queue", "")
	read.mergeOnRemoval[1] = true
	r.step(t)
	var failure string
	if err := r.p.QueryRow(t.Context(), `select landing_failure from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, r.first(t).ID).Scan(&failure); err != nil {
		t.Fatal(err)
	}
	if got := r.first(t); got.Verdict != mergebot.StagingPassed || !got.EndedAt.IsZero() || failure != "" || len(writes.dequeues) != 0 {
		t.Fatalf("a merged member's removal event stopped the landing: failure=%q dequeues=%v staging=%+v", failure, writes.dequeues, got)
	}
}
