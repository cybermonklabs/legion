package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type landingGitHub struct {
	*stagingReads
	pool           *store.Pool
	queue          []mergebot.QueueEntry
	timeline       map[int][]mergebot.QueueEvent
	unreadable     map[int]bool
	removals       map[int]mergebot.RemovalEvent
	since          []time.Time
	mergeOnRemoval map[int]bool
	// workflow holds the members whose change touches .github/workflows/ci.yaml.
	workflow map[int]bool
}

func (g *landingGitHub) Changes(ctx context.Context, repo string, number int, head string) (mergebot.MemberChange, error) {
	if g.workflow[number] {
		return mergebot.MemberChange{Number: number, Files: []string{".github/workflows/ci.yaml"}}, nil
	}
	return g.stagingReads.Changes(ctx, repo, number, head)
}

// record appends event to a pull request's timeline at GitHub's whole-second resolution. The
// time comes from the database clock that stamps the journal's intents, so a reader's since
// window compares the two as it would compare GitHub's clock with Dispatch's.
func (g *landingGitHub) record(ctx context.Context, number int, event mergebot.QueueEvent) (time.Time, error) {
	if err := g.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&event.At); err != nil {
		return time.Time{}, err
	}
	event.At = event.At.UTC().Truncate(time.Second)
	g.timeline[number] = append(g.timeline[number], event)
	return event.At, nil
}

func recordEvent(t *testing.T, g *landingGitHub, number int, event mergebot.QueueEvent) time.Time {
	t.Helper()
	at, err := g.record(t.Context(), number, event)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func (g *landingGitHub) QueueSnapshot(context.Context, string) ([]mergebot.QueueEntry, error) {
	return append([]mergebot.QueueEntry(nil), g.queue...), nil
}
func (g *landingGitHub) QueuePull(_ context.Context, _ string, number int) (string, string, string, bool, bool, error) {
	p := g.pull[number]
	return fmt.Sprintf("PR_%d", number), p.Head, "main", p.Closed, p.Merged, nil
}
func (g *landingGitHub) QueueHistory(_ context.Context, _ string, number int, since time.Time) (string, time.Time, error) {
	g.since = append(g.since, since)
	if g.unreadable[number] {
		return "", time.Time{}, errors.New("incomplete timeline")
	}
	state, at := mergebot.QueueTimelineState(g.timeline[number], since, false)
	if g.mergeOnRemoval[number] && state == "removed" {
		p := g.pull[number]
		p.Merged, p.Closed = true, true
		g.pull[number] = p
	}
	return state, at, nil
}
func (g *landingGitHub) QueueRemovalHistory(_ context.Context, _ string, number int, since time.Time) (string, time.Time, error) {
	if g.unreadable[number] {
		return "", time.Time{}, errors.New("incomplete timeline")
	}
	state, at := mergebot.QueueTimelineState(g.timeline[number], since, true)
	return state, at, nil
}
func (g *landingGitHub) QueueRemovalObservation(_ context.Context, _ string, number int, _ time.Time) (mergebot.RemovalEvent, bool, error) {
	event, found := g.removals[number]
	return event, found, nil
}

type landingWrites struct {
	*treeWrites
	pool                                                                       *store.Pool
	github                                                                     *landingGitHub
	refuse, loseAnswer, wrongPosition, refuseDequeue, loseDequeue, dropDequeue int
	sends, dequeues                                                            map[int]int
	// workflows is the last workflows flag each member's enqueue carried.
	workflows map[int]bool
}

func (w *landingWrites) Enqueue(ctx context.Context, repo, node, head, intent string, workflows bool) (int, error) {
	id, err := strconv.ParseInt(intent, 10, 64)
	if err != nil {
		return 0, err
	}
	var persisted bool
	if err := w.pool.QueryRow(ctx, `select confirmed_at is null from merge_bot_queue_actions where id=$1 and repo=$2 and head=$3 and action='enqueue'`, id, repo, head).Scan(&persisted); err != nil || !persisted {
		return 0, fmt.Errorf("enqueue had no preceding durable intent: %v", err)
	}
	number, err := strconv.Atoi(strings.TrimPrefix(node, "PR_"))
	if err != nil {
		return 0, err
	}
	w.sends[number]++
	w.workflows[number] = workflows
	if w.refuse == number {
		return 0, &mergebot.QueueRefusal{Reason: "GitHub refused entry"}
	}
	if _, err := w.github.record(ctx, number, mergebot.QueueEvent{Added: true, ByApp: true}); err != nil {
		return 0, err
	}
	position := len(w.github.queue) + 1
	w.github.queue = append(w.github.queue, mergebot.QueueEntry{Number: number, Head: head, Position: position})
	if w.loseAnswer == number {
		w.loseAnswer = 0
		return 0, errors.New("lost answer")
	}
	if w.wrongPosition == number {
		return position + 1, nil
	}
	return position, nil
}
func (w *landingWrites) Dequeue(ctx context.Context, repo, node, head, intent string) (int, error) {
	id, err := strconv.ParseInt(intent, 10, 64)
	if err != nil {
		return 0, err
	}
	var persisted bool
	if err := w.pool.QueryRow(ctx, `select confirmed_at is null from merge_bot_queue_actions where id=$1 and repo=$2 and head=$3 and action='dequeue'`, id, repo, head).Scan(&persisted); err != nil || !persisted {
		return 0, fmt.Errorf("dequeue had no preceding durable intent: %v", err)
	}
	number, err := strconv.Atoi(strings.TrimPrefix(node, "PR_"))
	if err != nil {
		return 0, err
	}
	w.dequeues[number]++
	if w.refuseDequeue == number {
		return 0, &mergebot.QueueRefusal{Reason: "GitHub refused removal"}
	}
	if w.dropDequeue == number {
		w.dropDequeue = 0
		return 0, errors.New("dequeue never reached GitHub")
	}
	for i, entry := range w.github.queue {
		if entry.Number == number && entry.Head == head {
			if _, err := w.github.record(ctx, number, mergebot.QueueEvent{ByApp: true}); err != nil {
				return 0, err
			}
			w.github.queue = append(w.github.queue[:i], w.github.queue[i+1:]...)
			for j := range w.github.queue {
				w.github.queue[j].Position = j + 1
			}
			if w.loseDequeue == number {
				w.loseDequeue = 0
				return 0, errors.New("lost dequeue answer")
			}
			return entry.Position, nil
		}
	}
	return 0, fmt.Errorf("entry not in queue")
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

// wireLandingRig gives r's bot the queue reads, tree reads and queue writes a landing makes, over
// r's group, with every member's head known and every queue write recorded.
func wireLandingRig(r *stagingRig) (*landingGitHub, *landingWrites) {
	read := &landingGitHub{stagingReads: r.g, pool: r.p, timeline: map[int][]mergebot.QueueEvent{}, unreadable: map[int]bool{}, removals: map[int]mergebot.RemovalEvent{}, mergeOnRemoval: map[int]bool{}}
	gh := &treeGitHub{checks: map[string][]int64{}, checkRuns: map[int64]githubapp.CheckRun{}, hidden: map[int64]bool{}, heads: map[int]string{}, closed: map[int]bool{}, jobsByRun: map[int64][]mergebot.RunJob{}}
	for _, member := range r.group.Members {
		r.g.pull[member.Number] = mergebot.PullRequestState{Head: member.Head}
		gh.heads[member.Number] = member.Head
	}
	writes := &landingWrites{treeWrites: &treeWrites{gh: gh}, pool: r.p, github: read, sends: map[int]int{}, dequeues: map[int]int{}, workflows: map[int]bool{}}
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

// GitHub refuses an App's queue entry of a pull request that changes a workflow file unless its
// token holds Workflows write. So a member whose file list touches .github/workflows/ is enqueued
// asking for it, and every other member is not.
func TestMergeBotLandingEnqueuesAWorkflowChangeWithWorkflowsWrite(t *testing.T) {
	r, read, writes := newLandingRig(t)
	read.workflow = map[int]bool{3: true}
	r.step(t)
	if len(read.queue) != len(r.group.Members) {
		t.Fatalf("queue = %+v, want all tested members", read.queue)
	}
	want := map[int]bool{1: false, 2: false, 3: true, 4: false}
	if !maps.Equal(writes.workflows, want) {
		t.Fatalf("enqueue workflows flags = %v, want %v", writes.workflows, want)
	}
}

// A changed or closed member must end a passed landing even if its head check has not been
// posted: the tree step retires that check, so waiting for it would hold the staging forever.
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

// The tree step permanently retires an unposted check when its member moves or closes. If the
// member returns to its tested head before landing reads it, the retired check cannot appear:
// the landing must end rather than wait forever. An unchanged member is the control.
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

func TestMergeBotLandingResendsOnlyWhenACompleteTimelineHasNoEntry(t *testing.T) {
	r, read, writes := newLandingRig(t)
	staging := r.first(t)
	if _, err := r.s.IntendQueueAction(t.Context(), stagingRepo, staging.ID, 1, "head-1", "enqueue"); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if len(read.queue) != len(r.group.Members) || writes.sends[1] != 1 {
		t.Fatalf("missing request was not sent exactly once: queue=%+v sends=%v", read.queue, writes.sends)
	}
}

func TestMergeBotLandingStopsOnRemovedOrAmbiguousTimeline(t *testing.T) {
	for _, state := range []string{"removed", "ambiguous", "unreadable"} {
		t.Run(state, func(t *testing.T) {
			r, read, writes := newLandingRig(t)
			staging := r.first(t)
			if _, err := r.s.IntendQueueAction(t.Context(), stagingRepo, staging.ID, 1, "head-1", "enqueue"); err != nil {
				t.Fatal(err)
			}
			switch state {
			case "removed":
				recordEvent(t, read, 1, mergebot.QueueEvent{Added: true, ByApp: true})
				read.removals[1] = mergebot.RemovalEvent{Reason: "FAILED_CHECKS", At: recordEvent(t, read, 1, mergebot.QueueEvent{})}
			case "ambiguous":
				recordEvent(t, read, 1, mergebot.QueueEvent{Added: true})
			case "unreadable":
				read.unreadable[1] = true
			}
			r.step(t)
			if len(read.queue) != 0 || len(writes.sends) != 0 || r.first(t).Verdict != mergebot.StagingNotReady {
				t.Fatalf("unsafe timeline continued landing: queue=%+v sends=%v staging=%+v", read.queue, writes.sends, r.first(t))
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

// A passed land staging can have queue entries when its mode changes. Stage mode must remove
// those entries through journalled dequeues and end the staging; print and off remain write-free.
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

func TestMergeBotJournalsAnObservedNonManualRemoval(t *testing.T) {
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
	if err := r.p.QueryRow(t.Context(), `select count(*),coalesce(min(reason),'') from merge_bot_queue_actions where repo=$1 and number=1 and action='removed'`, stagingRepo).Scan(&count, &reason); err != nil || count != 1 || reason != "failed_checks" {
		t.Fatalf("automatic removal was not journalled: count=%d reason=%q err=%v reads=%v logs=%s", count, reason, err, gh.reads(), r.logs.String())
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

func TestMergeBotJournalsAnAcceptedThenRemovedEntryAfterCrash(t *testing.T) {
	r, read, writes := newLandingRig(t)
	writes.loseAnswer = 1
	r.step(t)
	if len(read.queue) != 1 {
		t.Fatalf("lost-answer control did not enter: %+v", read.queue)
	}
	read.queue = nil
	read.removals[1] = mergebot.RemovalEvent{Reason: "FAILED_CHECKS", At: recordEvent(t, read, 1, mergebot.QueueEvent{})}
	r.step(t)
	var confirmed, removed int
	if err := r.p.QueryRow(t.Context(), `select count(*) filter (where action='enqueue' and confirmed_at is not null),count(*) filter (where action='removed' and confirmed_at is not null) from merge_bot_queue_actions where repo=$1 and number=1`, stagingRepo).Scan(&confirmed, &removed); err != nil {
		t.Fatal(err)
	}
	if confirmed != 1 || removed != 1 || writes.sends[1] != 1 || r.first(t).Verdict != mergebot.StagingNotReady {
		t.Fatalf("lost accepted entry was not recorded and stopped: confirmed=%d removed=%d sends=%v staging=%+v", confirmed, removed, writes.sends, r.first(t))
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

func TestMergeBotLandingSettlesAPendingDequeueFromItsTimeline(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		applied, readdedByAnother bool
		queued, dequeues          int
		inFlight                  bool
	}{
		{name: "accepted answer lost", applied: true, dequeues: 1},
		{name: "never reached GitHub", dequeues: 2},
		{name: "re-added by another actor", applied: true, readdedByAnother: true, queued: 1, dequeues: 1, inFlight: true},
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
			if tc.readdedByAnother {
				read.queue = []mergebot.QueueEntry{{Number: 1, Head: "head-1", Position: 1}}
				recordEvent(t, read, 1, mergebot.QueueEvent{Added: true})
			}
			r.step(t)
			got := r.first(t)
			ended := got.Verdict == mergebot.StagingNotReady && !got.EndedAt.IsZero()
			inFlight := got.Verdict == mergebot.StagingPassed && got.EndedAt.IsZero()
			if len(read.queue) != tc.queued || writes.dequeues[1] != tc.dequeues || (tc.inFlight && !inFlight) || (!tc.inFlight && !ended) {
				t.Fatalf("pending dequeue settled wrongly: queue=%+v dequeues=%v verdict=%s ended=%v logs=%s", read.queue, writes.dequeues, got.Verdict, got.EndedAt, r.logs.String())
			}
		})
	}
}

// A pending dequeue whose entry GitHub then merged, or anyone removed, is settled from GitHub's
// state, so the failed landing ends instead of holding every later landing of the repository: the
// rollback wants the entry out of the queue, whoever took it out. A removal the bot did not make
// is journalled with the actor GitHub's timeline names, or unknown, and a manual one leaves the
// bot's dequeue unconfirmed, so the writer check still sees a removal the bot did not make. Only
// a timeline that shows no removal at all keeps the landing in flight.
func TestMergeBotLandingSettlesADequeueGitHubOvertook(t *testing.T) {
	for _, tc := range []struct {
		name, reason, actor, receipt, journalled string
		refused, merged, unrecorded              bool
		ended                                    bool
	}{
		{name: "merged after an unconfirmed dequeue", merged: true, receipt: `{"observed": "merged"}`, ended: true},
		{name: "removed by GitHub after a refused dequeue", refused: true, reason: "FAILED_CHECKS", actor: "github-merge-queue", journalled: "github-merge-queue",
			receipt: `{"reason": "FAILED_CHECKS", "observed": "removed"}`, ended: true},
		{name: "removed by a person after a refused dequeue", refused: true, reason: "MANUAL", actor: "alice", journalled: "alice", ended: true},
		{name: "removed by an actor the timeline cannot name after a lost dequeue", reason: "MANUAL", journalled: "unknown", ended: true},
		{name: "gone with no removal on the timeline", refused: true, unrecorded: true},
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
			read.queue = nil
			switch {
			case tc.merged:
				p := read.pull[1]
				p.Merged, p.Closed = true, true
				read.pull[1] = p
			case !tc.unrecorded:
				read.removals[1] = mergebot.RemovalEvent{Reason: tc.reason, Actor: tc.actor, At: recordEvent(t, read, 1, mergebot.QueueEvent{})}
			}
			r.step(t)
			got := r.first(t)
			ended := got.Verdict == mergebot.StagingNotReady && !got.EndedAt.IsZero()
			if ended != tc.ended || writes.dequeues[1] != 1 {
				t.Fatalf("ended=%t dequeues=%v (verdict %s), want ended=%t and no second dequeue; logs=%s", ended, writes.dequeues, got.Verdict, tc.ended, r.logs.String())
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
			if tc.journalled != "" {
				for _, want := range []string{"repo=" + stagingRepo, "staging=" + got.ID.String(), "number=1", "actor=" + tc.journalled} {
					if !strings.Contains(r.logs.String(), want) {
						t.Fatalf("no warning names %s: %s", want, r.logs.String())
					}
				}
			}
		})
	}
}

func TestMergeBotLandingReadsHistoryPastClockSkew(t *testing.T) {
	r, read, writes := newLandingRig(t)
	writes.loseAnswer = 1
	r.step(t)
	r.step(t)
	var intended time.Time
	if err := r.p.QueryRow(t.Context(), `select intended_at from merge_bot_queue_actions where repo=$1 and number=1 and action='enqueue'`, stagingRepo).Scan(&intended); err != nil {
		t.Fatal(err)
	}
	if len(read.since) == 0 {
		t.Fatal("recovery read no queue history")
	}
	for _, since := range read.since {
		if intended.Sub(since) < time.Minute {
			t.Fatalf("history read from %v, within a minute of the intent at %v: GitHub's clock may lag Dispatch's", since, intended)
		}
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
	read.queue = read.queue[1:]
	delete(read.timeline, 1)
	r.step(t)
	if r.first(t).Verdict != mergebot.StagingNotReady {
		t.Fatalf("an entry that left with no attributable event kept the landing in flight: %+v", r.first(t))
	}
}

func TestMergeBotLandingWaitsForAMergeReportedAfterItsRemoval(t *testing.T) {
	r, read, writes := queueWholeGroup(t)
	read.queue = read.queue[1:]
	recordEvent(t, read, 1, mergebot.QueueEvent{})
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
