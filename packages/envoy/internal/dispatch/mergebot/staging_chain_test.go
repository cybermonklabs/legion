package mergebot_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// holdChainRuns leaves every staging run in progress until a test ends it.
func holdChainRuns(r *stagingRig) {
	r.g.everyRun([]mergebot.RunJob{{Name: "shard", Status: "in_progress"}})
}

// newChainRig is a stage-mode staging rig at chain depth 2: group A, #1 and #2, staged on main with
// its run unfinished, and group B, members, staged on A's staging commit while A runs.
func newChainRig(t *testing.T, members []mergebot.Member) (r *stagingRig, a, b mergebot.Staging) {
	t.Helper()
	r = newStagingRig(t)
	r.b.ChainDepths = mergebot.ChainDepths{stagingRepo: 2}
	holdChainRuns(r)
	r.group.Members = []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}}
	r.recordGroup(t)
	r.step(t)
	r.group.Members = members
	r.recordGroup(t)
	r.step(t)
	a, b = chainPair(t, r)
	if len(a.Pushes) != 1 || a.Pushes[0].Run == 0 || !a.Pushes[0].CompletedAt.IsZero() || a.Verdict != "" {
		t.Fatalf("group A's run is not unfinished while B is staged: %+v", a)
	}
	if b.Ahead != a.ID || b.BaseSHA != a.SHA || b.SHA == "" || len(b.Pushes) != 1 || b.Pushes[0].Run == 0 || !slices.EqualFunc(b.Members, members, sameMember) {
		t.Fatalf("group B is not staged on A's staging commit %s: %+v", a.SHA, b)
	}
	return r, a, b
}

func sameMember(x, y mergebot.Member) bool { return x.Number == y.Number && x.Head == y.Head }

// chainPair is the repository's two unended stagings, in chain order.
func chainPair(t *testing.T, r *stagingRig) (mergebot.Staging, mergebot.Staging) {
	t.Helper()
	chain, _, err := r.s.InFlightStagings(t.Context(), stagingRepo)
	if err != nil || len(chain) != 2 {
		t.Fatalf("in flight = %+v, %v; want two stagings; %s", chain, err, r.logs.String())
	}
	return chain[0], chain[1]
}

func stagingOf(t *testing.T, r *stagingRig, id uuid.UUID) mergebot.Staging {
	t.Helper()
	s, found, err := r.s.Staging(t.Context(), stagingRepo, id)
	if err != nil || !found {
		t.Fatalf("staging %s: %t %v", id, found, err)
	}
	return s
}

// runOf is the run GitHub started for push n of s: the worker's pushes start runs 100, 200, … in
// the order it sent them (stagingReads.EventRuns).
func runOf(t *testing.T, r *stagingRig, s mergebot.Staging, n int) int64 {
	t.Helper()
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	for i, call := range r.builder.runs.calls {
		if n <= len(s.Pushes) && call.ref == s.Pushes[n-1].Ref {
			return int64(i+1) * 100
		}
	}
	t.Fatalf("push %d of %s was not sent", n, s.ID)
	return 0
}

// departuresOf is the departures recorded for staging id.
func departuresOf(t *testing.T, r *stagingRig, id uuid.UUID) []mergebot.StagingLeft {
	t.Helper()
	rows, err := r.p.Query(t.Context(), `select number,head,reason,run,test from merge_bot_staging_left where repo=$1 and staging=$2 order by number`, stagingRepo, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var left []mergebot.StagingLeft
	for rows.Next() {
		var row mergebot.StagingLeft
		if err := rows.Scan(&row.Number, &row.Head, &row.Reason, &row.Run, &row.Test); err != nil {
			t.Fatal(err)
		}
		left = append(left, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return left
}

func groupB() []mergebot.Member {
	return []mergebot.Member{{Number: 3, Head: "head-3"}, {Number: 4, Head: "head-4"}}
}

// A follower's outside cancel restarts its own run within 15 minutes, keeps its members and its
// commit on the group ahead, and leaves the group ahead running.
func TestMergeBotRecoveryRestartsAFollowerOnAnOutsideCancelWhileTheGroupAheadRuns(t *testing.T) {
	t.Parallel()
	r, a, b := newChainRig(t, groupB())
	run := runOf(t, r, b, 1)
	r.g.jobs[run] = cancelledStagingJobs()
	var observed time.Time
	r.g.onJobs = func(read int64) {
		if read == run && observed.IsZero() {
			if err := r.p.QueryRow(t.Context(), `select now()`).Scan(&observed); err != nil {
				t.Error(err)
			}
		}
	}
	r.step(t)
	ahead, follower := chainPair(t, r)
	if follower.ID != b.ID || len(follower.Pushes) != 2 || follower.Pushes[1].Reason != mergebot.PushOutsideCancel ||
		follower.SHA != b.SHA || follower.Ahead != a.ID || follower.BaseSHA != a.SHA || follower.Verdict != "" ||
		!follower.DiscardedAt.IsZero() || follower.Cancels["test-x86_64 (2)"] != 1 || !slices.EqualFunc(follower.Members, b.Members, sameMember) {
		t.Fatalf("the follower's outside cancel did not restart it on its commit: %+v", follower)
	}
	if push := follower.Pushes[1]; observed.IsZero() || push.SentAt.IsZero() || push.SentAt.Sub(observed) >= 15*time.Minute {
		t.Fatalf("the follower's restart was not sent within fifteen minutes of the cancel: observed %v, push %+v", observed, push)
	}
	if ahead.ID != a.ID || len(ahead.Pushes) != 1 || ahead.Verdict != "" || len(ahead.Cancels) != 0 {
		t.Fatalf("the follower's cancel moved the group ahead: %+v", ahead)
	}
	if left := recoveryLeft(t, r); len(left) != 0 {
		t.Fatalf("an outside cancel removed members: %+v", left)
	}
}

// An outside cancel of the group ahead restarts it on the same commit, so the follower built on
// that commit stays valid.
func TestMergeBotRecoveryAnOutsideCancelAheadKeepsTheFollower(t *testing.T) {
	t.Parallel()
	r, a, b := newChainRig(t, groupB())
	r.g.jobs[runOf(t, r, a, 1)] = cancelledStagingJobs()
	r.step(t)
	ahead, follower := chainPair(t, r)
	if ahead.ID != a.ID || len(ahead.Pushes) != 2 || ahead.Pushes[1].Reason != mergebot.PushOutsideCancel || ahead.SHA != a.SHA || ahead.Verdict != "" {
		t.Fatalf("the group ahead did not restart on its commit: %+v", ahead)
	}
	if follower.ID != b.ID || !follower.DiscardedAt.IsZero() || follower.Verdict != "" || follower.Ahead != a.ID || len(follower.Pushes) != 1 {
		t.Fatalf("a restart ahead discarded or moved the follower: %+v", follower)
	}
}

// The third cancel of the group ahead ends it with its cause and discards the follower. The
// follower adds no cancel count, gets no cooldown and no departure, and its late results restart
// nothing: it keeps its slot unended until its run ends, then ends discarded.
func TestMergeBotRecoveryTheThirdCancelAheadDiscardsTheFollower(t *testing.T) {
	t.Parallel()
	r, a, b := newChainRig(t, groupB())
	for n := 1; n <= mergebot.CancelLimit; n++ {
		r.g.jobs[runOf(t, r, stagingOf(t, r, a.ID), n)] = cancelledStagingJobs()
		r.step(t)
	}
	ahead := stagingOf(t, r, a.ID)
	if ahead.Verdict != mergebot.StagingCancelledThrice || ahead.EndedAt.IsZero() || len(departuresOf(t, r, a.ID)) != 2 {
		t.Fatalf("the third cancel did not end the group ahead with its cause: %+v", ahead)
	}
	follower := stagingOf(t, r, b.ID)
	if follower.DiscardedAt.IsZero() || !follower.EndedAt.IsZero() || follower.Verdict != "" || len(follower.Cancels) != 0 || len(follower.Pushes) != 1 {
		t.Fatalf("the follower was not discarded with its run kept unended: %+v", follower)
	}
	if left := departuresOf(t, r, b.ID); len(left) != 0 {
		t.Fatalf("the discarded follower's members got departures: %+v", left)
	}
	if cooldown, err := r.s.StagingCooldown(t.Context(), stagingRepo, b.Members); err != nil || cooldown.Active {
		t.Fatalf("the discarded follower's members cool down: %+v %v", cooldown, err)
	}
	// Its late cancel restarts nothing and counts nothing.
	run := runOf(t, r, follower, 1)
	r.g.jobs[run] = cancelledStagingJobs()
	r.step(t)
	if late := stagingOf(t, r, b.ID); len(late.Pushes) != 1 || len(late.Cancels) != 0 || !late.EndedAt.IsZero() {
		t.Fatalf("a discarded follower's late cancel restarted or ended it: %+v", late)
	}
	// Its run ends, passing: the follower ends discarded, with no pass and no blame.
	r.g.jobs[run] = greenStagingJobs()
	r.step(t)
	ended := stagingOf(t, r, b.ID)
	if ended.EndedAt.IsZero() || ended.Verdict != mergebot.StagingDiscarded || !ended.TestedAt.IsZero() || len(ended.Pushes) != 1 {
		t.Fatalf("a discarded follower's late pass changed its result: %+v", ended)
	}
	if hold, err := r.s.StagingHold(t.Context(), stagingRepo, b.Members); err != nil || hold.Count != 0 {
		t.Fatalf("the discarded follower's members are held: %+v %v", hold, err)
	}
}

// A discarded follower whose run has not ended keeps its chain slot: a new group starts on main
// beside it, but no follower of that group starts until the discarded run ends.
func TestMergeBotStagingADiscardedFollowerKeepsItsSlotUntilItsRunEnds(t *testing.T) {
	t.Parallel()
	r, a, b := newChainRig(t, groupB())
	// #2's own test fails: A ends leaves, with no halves to wait for.
	r.g.jobs[runOf(t, r, a, 1)] = pushRedJobs()
	r.g.failures[runOf(t, r, a, 1)] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
	r.step(t)
	if follower := stagingOf(t, r, b.ID); follower.DiscardedAt.IsZero() || !follower.EndedAt.IsZero() {
		t.Fatalf("the follower of a red group ahead was not discarded with its run unended: %+v", follower)
	}
	r.group.Members = []mergebot.Member{{Number: 5, Head: "head-5"}, {Number: 6, Head: "head-6"}}
	r.recordGroup(t)
	r.step(t)
	chain, _, err := r.s.InFlightStagings(t.Context(), stagingRepo)
	if err != nil || len(chain) != 2 || chain[0].ID != b.ID || chain[1].Ahead != uuid.Nil || chain[1].BaseSHA != r.group.BaseSHA {
		t.Fatalf("in flight = %+v, %v; want the discarded follower and a new group on main", chain, err)
	}
	head := chain[1]
	r.group.Members = []mergebot.Member{{Number: 7, Head: "head-7"}}
	r.recordGroup(t)
	r.step(t)
	if chain, _, err := r.s.InFlightStagings(t.Context(), stagingRepo); err != nil || len(chain) != 2 {
		t.Fatalf("a follower started while a discarded run held its slot: %+v, %v", chain, err)
	}
	r.g.jobs[runOf(t, r, b, 1)] = greenStagingJobs()
	r.step(t)
	chain, _, err = r.s.InFlightStagings(t.Context(), stagingRepo)
	if err != nil || len(chain) != 2 || chain[0].ID != head.ID || chain[1].Ahead != head.ID {
		t.Fatalf("in flight = %+v, %v; want the new group and its follower once the discarded run ended", chain, err)
	}
}

// A one-unit follower whose run fails with an unknown cause ran on a speculative base, which proves
// nothing about it: it is not held, and it runs again alone on the actual main, once no group is
// in flight ahead of it, before any hold.
func TestMergeBotStagingAOneUnitFollowerWithAnUnknownCauseRunsAloneOnMainBeforeAnyHold(t *testing.T) {
	t.Parallel()
	unit := []mergebot.Member{{Number: 3, Head: "head-3"}}
	r, a, b := newChainRig(t, unit)
	r.g.jobs[runOf(t, r, b, 1)] = redStagingJobs()
	r.step(t)
	follower := stagingOf(t, r, b.ID)
	if follower.EndedAt.IsZero() || follower.Verdict == mergebot.StagingUnknown {
		t.Fatalf("the speculative unknown ended as a hold: %+v", follower)
	}
	if hold, err := r.s.StagingHold(t.Context(), stagingRepo, unit); err != nil || hold.Count != 0 {
		t.Fatalf("a one-unit group on a speculative base was held with no run on main: %+v %v", hold, err)
	}
	if chain, _, err := r.s.InFlightStagings(t.Context(), stagingRepo); err != nil || len(chain) != 1 || chain[0].ID != a.ID {
		t.Fatalf("the unit ran again on a speculative base: %+v, %v", chain, err)
	}
	r.g.jobs[runOf(t, r, a, 1)] = greenStagingJobs()
	r.step(t) // A passes and ends.
	r.step(t)
	alone, _, found, err := r.s.InFlightStaging(t.Context(), stagingRepo)
	if err != nil || !found || alone.Ahead != uuid.Nil || alone.BaseSHA != r.group.BaseSHA || !slices.EqualFunc(alone.Members, unit, sameMember) {
		t.Fatalf("the unit did not run alone on the actual main: %+v, %t, %v", alone, found, err)
	}
	r.g.jobs[runOf(t, r, alone, 1)] = redStagingJobs()
	r.step(t)
	if ended := stagingOf(t, r, alone.ID); ended.Verdict != mergebot.StagingUnknown {
		t.Fatalf("the run on main with no member named did not hold the unit: %+v", ended)
	}
	if hold, err := r.s.StagingHold(t.Context(), stagingRepo, unit); err != nil || hold.Count != 1 || !hold.Holds(r.group.BaseSHA) {
		t.Fatalf("the unit is not held after its run on main failed: %+v %v", hold, err)
	}
}

// While a group is in flight at depth 2, the group the bot records is the next one of the chain:
// the ready pull requests the group in flight does not hold. At depth 1 the record stays the whole
// ready group, as before chaining.
func TestMergeBotStagingRecordsTheNextGroupOfTheChain(t *testing.T) {
	t.Parallel()
	for _, depth := range []int{1, 2} {
		r := newStagingRig(t)
		r.b.ChainDepths = mergebot.ChainDepths{stagingRepo: depth}
		r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 2}
		holdChainRuns(r)
		all := r.group.Members
		r.group.Members = all[:2]
		r.recordGroup(t)
		r.step(t)
		var now time.Time
		if err := r.p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		r.readiness.Evaluation.Judgement, r.readiness.Evaluation.PassAt = storetest.Judgement(t, r.p, now), now
		mergebot.StagingEvaluationForTest(r.b, stagingRepo, r.readiness.Snapshot, r.readiness.Evaluation)
		if !mergebot.RecordGroupForTest(t.Context(), r.b, stagingRepo) {
			t.Fatalf("depth %d: the group was not recorded; %s", depth, r.logs.String())
		}
		group, found, err := r.s.LastGroup(t.Context(), stagingRepo)
		if err != nil || !found {
			t.Fatalf("depth %d: last group = %t, %v", depth, found, err)
		}
		wantMembers, wantReason := []int{3, 4}, mergebot.LeftOutInGroupAhead
		if depth == 1 {
			wantMembers, wantReason = []int{1, 2}, mergebot.LeftOutBeyondSize
		}
		if !slices.Equal(botMembers(group), wantMembers) || len(group.LeftOut) != 2 ||
			group.LeftOut[0].Reason != wantReason || group.LeftOut[1].Reason != wantReason {
			t.Fatalf("depth %d: recorded group holds %v and leaves out\n%v\nwant %v and the rest %s", depth, botMembers(group), leftOutText(group.LeftOut), wantMembers, wantReason)
		}
	}
}
