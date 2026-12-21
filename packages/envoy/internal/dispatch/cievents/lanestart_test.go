package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The lane's first start (INFRA-7179 spec v23): the heads open when the CI intake first stores its
// position read not whole (GapLaneStart) until a complete lane_start_cover answer of a read made after
// that start is applied, and at a merge-group head a status GitHub created before the start leaves its
// context incomplete (GapStatusBeforeLaneStart).

// startLane records the lane's first start at (testEpoch, seq), in a transaction of its own, and
// answers whether it recorded it.
func startLane(t *testing.T, pool *store.Pool, seq uint64) bool {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	started, err := RecordLaneStart(t.Context(), tx, "dispatch-ci", testEpoch, seq)
	if err != nil {
		_ = tx.Rollback(t.Context())
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return started
}

// startSet is the heads of the lane's start set, uncovered or not, as "repo@sha".
func startSet(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select repo || '@' || head_sha from ci_lane_start_heads order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	var heads []string
	for rows.Next() {
		var head string
		if err := rows.Scan(&head); err != nil {
			t.Fatal(err)
		}
		heads = append(heads, head)
	}
	return heads
}

// reasonsAt is the reasons of the gaps Read answers at sha, in order.
func reasonsAt(t *testing.T, pool *store.Pool, sha string) []string {
	t.Helper()
	head, err := Read(t.Context(), pool, testRepo, sha)
	if err != nil {
		t.Fatal(err)
	}
	var reasons []string
	for _, gap := range head.Missing {
		reasons = append(reasons, gap.Reason)
	}
	return reasons
}

// The start set is each open pull request's current head and former heads and each pull request
// merged in the 30 days before the start, by coalesce(merged_at, event_at), the repository lower
// case; a head merged 31 days before, a former head of a merged pull request and a merge-group
// head are not in it. A second start records nothing, and a head opened after the start is not
// added. Mutants: no former heads (fails); merged heads by merged_at alone (the head with no
// merged_at is left out; fails); a later start that records again (the late head is in; fails).
func TestTheLaneStartRecordsTheHeadsTheBackfillMayReadOnce(t *testing.T) {
	w := newWorld(t)
	w.openHead("Octo-Org/Octo-Repo", 1, headSHA(1))
	w.formerHead("Octo-Org/Octo-Repo", 1, headSHA(2))
	w.mergedHead(testRepo, 3, headSHA(3), time.Now().Add(-29*24*time.Hour))
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, event_at) values ($1, 4, $2, 'merged', now() - interval '2 days')`, testRepo, headSHA(4))
	w.mergedHead(testRepo, 5, headSHA(5), time.Now().Add(-31*24*time.Hour))
	w.formerHead(testRepo, 5, headSHA(6))
	w.attempt(attemptSeed{run: 70, attempt: 1, suite: 70, sha: headSHA(7), status: "completed", event: "merge_group"})

	if !startLane(t, w.pool, 40) {
		t.Fatal("the first start recorded nothing")
	}
	want := []string{testRepo + "@" + headSHA(1), testRepo + "@" + headSHA(2), testRepo + "@" + headSHA(3), testRepo + "@" + headSHA(4)}
	if got := startSet(t, w.pool); !slices.Equal(got, want) {
		t.Errorf("the start set is %v, want %v", got, want)
	}
	w.openHead(testRepo, 8, headSHA(8))
	if startLane(t, w.pool, 90) {
		t.Error("a second start recorded the lane's start again")
	}
	if got := startSet(t, w.pool); !slices.Equal(got, want) {
		t.Errorf("after a second start the set is %v, want %v still", got, want)
	}
}

// A head of the start set reads not whole by GapLaneStart, last, and the gap touches every name,
// even one whose own rows are whole; a head outside the set reads no such gap.
func TestAStartHeadReadsNotWholeForEveryName(t *testing.T) {
	w := newWorld(t)
	sha := headSHA(10)
	w.openHead(testRepo, 10, sha)
	startLane(t, w.pool, 40)
	w.openHead(testRepo, 11, headSHA(11))

	head, err := Read(t.Context(), w.pool, testRepo, sha)
	if err != nil {
		t.Fatal(err)
	}
	if head.Whole() || len(head.Missing) == 0 || head.Missing[len(head.Missing)-1].Reason != GapLaneStart {
		t.Fatalf("the start head reads %+v, want not whole with the lane start's gap last", head.Missing)
	}
	for _, name := range []string{"ci/x", "build", "anything"} {
		if gap, ok := head.Touched(name); !ok || gap.Reason != GapLaneStart {
			t.Errorf("%s is touched by %+v (%t), want the lane start's gap", name, gap, ok)
		}
	}
	if reasons := reasonsAt(t, w.pool, headSHA(11)); slices.Contains(reasons, GapLaneStart) {
		t.Errorf("a head opened after the start reads %v", reasons)
	}
}

// coverOf is the lane_start_cover answer of sha read with the stream's boundary (epoch, seq),
// complete or not, naming components, published at (testEpoch, at).
func coverOf(t *testing.T, sha string, epoch int64, seq uint64, complete bool, components []string, at uint64) Message {
	t.Helper()
	body, err := json.Marshal(contracts.LaneStartCover{Complete: complete, Components: components})
	if err != nil {
		t.Fatal(err)
	}
	return repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubLaneStartCoverKind, Repo: testRepo, HeadSHA: sha, ObjectName: sha, Reason: contracts.RepairColdStart,
		Boundary: seq, BoundaryEpoch: epoch, ReadAt: time.Now(), Status: 200, Phase: contracts.RepairPhaseObject, Body: body,
	}, at)
}

// staleEpoch is msg published on the stream's next epoch: its read began on the epoch before, after
// the lane's start, and the stream was made again before the answer was published.
func staleEpoch(msg Message) Message {
	msg.StreamEpoch = testEpoch + 1
	return msg
}

// applyCover applies msg with the lane_start_cover handler in a transaction of its own and answers
// its result and error; it commits only where the handler did not fail.
func applyCover(t *testing.T, pool *store.Pool, msg Message) (Applied, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	applied, applyErr := LaneStartCoverHandler().Apply(ctx, tx, msg)
	if applyErr != nil {
		_ = tx.Rollback(ctx)
		return applied, applyErr
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return applied, nil
}

// A cover clears the head's mark only where it is complete, of a read whose boundary is on the
// message's epoch and at or after the start, and every answer it names is applied with no hold
// pending: an incomplete cover, a stale epoch and a read from before the start write nothing; an
// answer not yet applied hands the cover back (RetryLater), and a parked one makes it cover nothing.
// Mutants: complete not checked; the epoch not checked; the boundary not checked; components not
// checked (each clears the head; fails).
func TestACoverClearsTheMarkOnlyWhenCompleteAfterTheStartAndEveryAnswerIsApplied(t *testing.T) {
	w := newWorld(t)
	sha := headSHA(20)
	w.openHead(testRepo, 20, sha)
	startLane(t, w.pool, 40)
	marked := func() bool { return slices.Contains(reasonsAt(t, w.pool, sha), GapLaneStart) }
	w.exec(`insert into applied_deliveries (delivery_id, effect) values ('answer-1', 'ci_commit_status'), ('answer-held', 'ci_commit_status')`)
	w.exec(`insert into ci_event_held (delivery_id, effect) values ('answer-held', 'ci_commit_status')`)
	w.exec(`insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
		values ($1, 7, 'status', 's', 'answer-parked', 'poison', '{}', now())`, testEpoch)

	for _, tc := range []struct {
		name  string
		msg   Message
		retry bool
	}{
		{name: "incomplete", msg: coverOf(t, sha, testEpoch, 50, false, []string{"answer-1"}, 60)},
		{name: "a stale epoch", msg: staleEpoch(coverOf(t, sha, testEpoch, 50, true, []string{"answer-1"}, 61))},
		{name: "a read from before the start", msg: coverOf(t, sha, testEpoch, 39, true, []string{"answer-1"}, 62)},
		{name: "a parked answer", msg: coverOf(t, sha, testEpoch, 50, true, []string{"answer-1", "answer-parked"}, 63)},
		{name: "an answer not yet applied", msg: coverOf(t, sha, testEpoch, 50, true, []string{"answer-1", "answer-2"}, 64), retry: true},
		{name: "an answer still held", msg: coverOf(t, sha, testEpoch, 50, true, []string{"answer-held"}, 65), retry: true},
	} {
		_, err := applyCover(t, w.pool, tc.msg)
		if tc.retry != errors.Is(err, RetryLater) || (!tc.retry && err != nil) {
			t.Errorf("%s: the cover answered %v, want RetryLater %t", tc.name, err, tc.retry)
		}
		if !marked() {
			t.Fatalf("%s: the cover cleared the head's mark", tc.name)
		}
	}
	applied, err := applyCover(t, w.pool, coverOf(t, sha, testEpoch, 50, true, []string{"answer-1", "answer-1"}, 66))
	if err != nil || !applied.Changed || marked() {
		t.Errorf("a complete cover after the start whose answer is applied answered %+v, %v; the head is marked %t, want cleared", applied, err, marked())
	}
}

// At a merge-group head, a status context whose newest stored status GitHub created before the
// lane's start reads incomplete, and one GitHub created after it reads whole; at an open pull
// request's head, a merge-group rule does not apply (the head's start mark covers it), and before
// any start the rule is off. Mutant: the rule at every head (the open head reads the gap; fails).
func TestAMergeGroupStatusCreatedBeforeTheLaneStartReadsIncomplete(t *testing.T) {
	w := newWorld(t)
	group, open := headSHA(30), headSHA(31)
	w.attempt(attemptSeed{run: 300, attempt: 1, suite: 300, sha: group, status: "completed", event: "merge_group"})
	// A merge-group head is one whose merge_group run was stored in the last 30 days; the seed's
	// clock (t0) is older.
	w.exec(`update ci_workflow_runs set first_stored_at = now() where head_sha = $1`, group)
	w.openHead(testRepo, 31, open)
	seq := sequence{next: 100}
	status := func(sha, context string, created time.Time) {
		applyEach(t, w.pool, statusAnswer(t, sha, context, []testStatus{{sha: sha, context: context, state: "success", id: int64(seq.next) + 1, created: created}},
			1, time.Now(), seq.take()))
	}
	status(group, "ci/early", time.Now().Add(-time.Hour))
	if reasons := reasonsAt(t, w.pool, group); slices.Contains(reasons, GapStatusBeforeLaneStart) {
		t.Fatalf("before any start the merge-group head reads %v", reasons)
	}
	startLane(t, w.pool, 40)
	status(group, "ci/late", time.Now().Add(time.Hour))
	status(open, "ci/early", time.Now().Add(-time.Hour))
	head, err := Read(t.Context(), w.pool, testRepo, group)
	if err != nil {
		t.Fatal(err)
	}
	if gap, ok := head.Touched("ci/early"); !ok || gap.Reason != GapStatusBeforeLaneStart {
		t.Errorf("ci/early at the merge-group head is touched by %+v (%t), want %s", gap, ok, GapStatusBeforeLaneStart)
	}
	if gap, ok := head.Touched("ci/late"); ok {
		t.Errorf("ci/late, created after the start, is touched by %+v", gap)
	}
	if reasons := reasonsAt(t, w.pool, open); slices.Contains(reasons, GapStatusBeforeLaneStart) {
		t.Errorf("the open head reads %v", reasons)
	}
}
