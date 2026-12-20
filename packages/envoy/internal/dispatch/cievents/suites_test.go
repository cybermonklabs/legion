package cievents

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A suite's workflow facts come from its workflow_run deliveries (plan D4): the workflow file, cut to
// 1,000 bytes on a UTF-8 boundary, the event and the run id of the newest attempt, and each attempt
// whose own check_suite_id is the suite's, with the first start any delivery gave it: a later
// delivery of the same attempt with another start keeps the first, and a delivery with no start
// records the attempt with none until one gives it. The repository's default branch marks a run of
// the default branch; a message that lacks the default branch keeps the mark, and an explicit null
// clears a stored conclusion. Mutant: the first start overwritten (attempt 1's start moves; fails).
func TestASuiteKeepsItsWorkflowFileEventRunAndAttemptsWithFirstStarts(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("a", 40)
	long := ".github/workflows/" + strings.Repeat("a", 981) + "é.yaml"
	first := newTestAttempt(9001, 1, 7001, sha, stamp(10))
	first.status, first.conclusion, first.path, first.updated = "in_progress", nil, long, stamp(11)
	later := first
	later.started, later.updated, later.status, later.conclusion = stamp(15), stamp(60), "completed", "failure"
	second := newTestAttempt(9001, 2, 7001, sha, time.Time{})
	second.status, second.conclusion, second.updated, second.path = "queued", nil, stamp(100), long
	applyEach(t, pool, first.delivery(t, seq.take()), later.delivery(t, seq.take()), second.delivery(t, seq.take()),
		runDelivery(t, 70011, 7001, sha, "build", stamp(20), stamp(50), seq.take()),
		newTestSuite(7001, sha, 1, stamp(61)).delivery(t, seq.take()))

	head := readHead(t, pool, testRepo, sha)
	suite := mustSuite(t, head, 7001)
	want := &Workflow{Path: long[:999], Event: "pull_request", RunID: 9001, Attempts: []Attempt{
		{Number: 1, StartedAt: stamp(10), Completed: true}, {Number: 2},
	}}
	if !reflect.DeepEqual(suite.Workflow, want) || suite.NewestAttempt != 2 {
		t.Fatalf("the suite's workflow = %+v (newest attempt %d), want %+v and 2", suite.Workflow, suite.NewestAttempt, want)
	}
	started := second
	started.started, started.updated, started.status = stamp(110), stamp(110), "in_progress"
	applyEach(t, pool, started.delivery(t, seq.take()))
	head = readHead(t, pool, testRepo, sha)
	if got := mustSuite(t, head, 7001).Workflow.Attempts[1]; !got.StartedAt.Equal(stamp(110)) {
		t.Errorf("attempt 2 after a delivery with its start = %+v, want started at %s", got, stamp(110))
	}

	var onDefault bool
	var conclusion string
	read := func() {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `select on_default_branch, conclusion from ci_workflow_runs where run_id = 9001 and run_attempt = 1`).
			Scan(&onDefault, &conclusion); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if onDefault || conclusion != "failure" {
		t.Fatalf("attempt 1 of a feature branch = default %t, conclusion %q; want false, failure", onDefault, conclusion)
	}
	push := later
	push.branch, push.event, push.updated = "main", "push", stamp(70)
	applyEach(t, pool, push.delivery(t, seq.take()))
	read()
	if !onDefault {
		t.Fatal("a run of the repository's default branch is not marked so")
	}
	answer := push
	answer.updated, answer.conclusion = stamp(80), nil
	body := answer.object(t)
	body["repository"] = map[string]any{"id": testRepoID, "full_name": testRepo}
	applyEach(t, pool, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubWorkflowRun, Repo: testRepo, ObjectID: 9001, Attempt: 1, Need: "8", HeadSHA: sha,
		Reason: contracts.RepairOverdue, BoundaryEpoch: testEpoch, ReadAt: stamp(90), Status: 200,
		Phase: contracts.RepairPhaseObject, Body: mustJSON(t, body),
	}, seq.take()))
	read()
	if !onDefault || conclusion != "" {
		t.Errorf("after an answer with no default branch and a null conclusion: default %t, conclusion %q; want true kept and the conclusion cleared",
			onDefault, conclusion)
	}
	unbranched := answer.object(t)
	unbranched["head_branch"], unbranched["updated_at"] = nil, githubTime(stamp(100))
	applyEach(t, pool, deliveryOf(t, contracts.GithubWorkflowRun, mustJSON(t, map[string]any{
		"action": "completed", "workflow_run": unbranched, "repository": testRepository("main"),
	}), seq.take()))
	read()
	if onDefault {
		t.Error("a newer delivery with a null head branch left the run marked as the default branch's")
	}
}

// Attempts are rows of their own: a delivery of an older attempt that arrives after a newer one
// changes nothing a reader serves (the suite's newest attempt stays), and a new attempt makes a
// suite completed by the attempt before it read as running again: GitHub tells only the owning App
// that a suite runs again, so the record still holds the earlier completion. Mutant: attempt order
// ignored, the newest attempt taken from the last delivery (the stale attempt is the newest; fails).
func TestAStaleAttemptChangesNothingAndANewAttemptQueuesTheSuiteAgain(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("b", 40)
	one := newTestAttempt(9002, 1, 7002, sha, stamp(10))
	applyEach(t, pool, one.delivery(t, seq.take()), runDelivery(t, 70021, 7002, sha, "build", stamp(20), stamp(30), seq.take()),
		newTestSuite(7002, sha, 1, stamp(40)).delivery(t, seq.take()))
	head := readHead(t, pool, testRepo, sha)
	if suite := mustSuite(t, head, 7002); !CurrentCompletion(suite, head) || !head.Whole() {
		t.Fatalf("a suite completed by its one attempt = current %t, whole %t (%s); want both", CurrentCompletion(suite, head), head.Whole(), gapText(head))
	}

	two := newTestAttempt(9002, 2, 7002, sha, stamp(100))
	two.status, two.conclusion = "queued", nil
	applyEach(t, pool, two.delivery(t, seq.take()))
	head = readHead(t, pool, testRepo, sha)
	suite := mustSuite(t, head, 7002)
	if CurrentCompletion(suite, head) || suite.NewestAttempt != 2 {
		t.Fatalf("after attempt 2 queued the suite = current %t, newest attempt %d; want running again at attempt 2", CurrentCompletion(suite, head), suite.NewestAttempt)
	}
	if gap, ok := head.Touched("build"); !ok || gap.Reason != GapSuiteRunning || gap.SuiteID != 7002 {
		t.Fatalf("after attempt 2 queued Touched(build) = %+v, %t; want suite 7002's running gap", gap, ok)
	}

	stale := one
	stale.status, stale.conclusion, stale.updated = "in_progress", nil, stamp(15)
	if applied := applyEach(t, pool, stale.delivery(t, seq.take())); applied.Changed {
		t.Errorf("a stale delivery of attempt 1 = %+v, want nothing changed", applied)
	}
	after := readHead(t, pool, testRepo, sha)
	if got := mustSuite(t, after, 7002); got.NewestAttempt != 2 || !reflect.DeepEqual(got, suite) {
		t.Errorf("after a stale attempt-1 delivery the suite = %+v, want %+v", got, suite)
	}
}

// A run keeps its newest 100 attempts: the 101st drops the first, and an attempt older than the 100
// held is not stored. Mutant: no bound (101 attempts held; fails).
func TestAttemptsKeepTheNewestHundred(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("c", 40)
	for n := 1; n <= 101; n++ {
		applyEach(t, pool, newTestAttempt(9003, n, 7003, sha, stamp(10*n)).delivery(t, seq.take()))
	}
	held := func() (count, oldest, newest int) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `select count(*), min(run_attempt), max(run_attempt) from ci_workflow_runs where run_id = 9003`).
			Scan(&count, &oldest, &newest); err != nil {
			t.Fatal(err)
		}
		return count, oldest, newest
	}
	if count, oldest, newest := held(); count != 100 || oldest != 2 || newest != 101 {
		t.Fatalf("after 101 attempts the record holds %d, %d to %d; want the newest 100, 2 to 101", count, oldest, newest)
	}
	applyEach(t, pool, newTestAttempt(9003, 1, 7003, sha, stamp(10)).delivery(t, seq.take()))
	if count, oldest, _ := held(); count != 100 || oldest != 2 {
		t.Errorf("after attempt 1 again the record holds %d from %d; want 100 from 2", count, oldest)
	}
}

// A suite's repair answer and its delivery end as GitHub's updated_at orders them, in either order
// (plan D3): the later state wins and the earlier changes nothing, whichever arrives first; an equal
// answer records its read and keeps the state. Mutant: arrival order (the later arrival wins; fails).
func TestASuiteRepairAndASuiteDeliveryEndByUpdatedAtInEitherOrder(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	running := newTestSuite(0, "", 3, stamp(20))
	running.status, running.conclusion = "in_progress", nil
	done := newTestSuite(0, "", 3, stamp(40))
	done.conclusion = "failure"
	for i, order := range []string{"delivery first", "answer first"} {
		id := int64(7010 + i)
		sha := strings.Repeat(string(rune('d'+i)), 40)
		answer, deliver := running, done
		answer.id, answer.sha, deliver.id, deliver.sha = id, sha, id, sha
		msgs := []Message{deliver.delivery(t, 2), answer.answer(t, "2", stamp(50), 3)}
		if i == 1 {
			msgs[0], msgs[1] = answer.answer(t, "2", stamp(50), 2), deliver.delivery(t, 3)
		}
		applyEach(t, pool, msgs...)
		head := readHead(t, pool, testRepo, sha)
		if suite := mustSuite(t, head, id); suite.Status != "completed" || suite.Conclusion != "failure" || !suite.UpdatedAt.Equal(stamp(40)) {
			t.Errorf("%s: the suite = %s/%s at %s, want completed/failure at %s", order, suite.Status, suite.Conclusion, suite.UpdatedAt, stamp(40))
		}
		equal := deliver.answer(t, "2", stamp(60), 4)
		applyEach(t, pool, equal)
		var readAt time.Time
		var seq int64
		if err := pool.QueryRow(t.Context(), `select read_at, stream_seq from ci_check_suites where check_suite_id = $1`, id).Scan(&readAt, &seq); err != nil {
			t.Fatal(err)
		}
		if !readAt.Equal(stamp(60)) {
			t.Errorf("%s: an equal answer's read = %s, want %s recorded", order, readAt, stamp(60))
		}
		// The completed state held is the delivery's, at its own sequence; an equal answer moves no
		// position (D3).
		if want := int64(2 + i); seq != want {
			t.Errorf("%s: after an equal answer the suite sits at sequence %d, want the delivery's %d", order, seq, want)
		}
		newer := deliver
		newer.conclusion, newer.updated = "success", stamp(70)
		applyEach(t, pool, newer.answer(t, "2", stamp(80), 5))
		if suite := mustSuite(t, readHead(t, pool, testRepo, sha), id); suite.Conclusion != "success" {
			t.Errorf("%s: a newer answer left the suite %s, want success", order, suite.Conclusion)
		}
	}
}

// A marker of a suite stores it body_omitted, a gap touching its names; a read answer begun after
// the marker clears it. A 404 to the suite's own read marks it gone, a gap too; a delivery clears it.
func TestASuiteMarkerAndAGoneSuiteAreGapsUntilRead(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("f", 40)
	suite := newTestSuite(7020, sha, 1, stamp(40))
	applyEach(t, pool, newTestAttempt(9020, 1, 7020, sha, stamp(10)).delivery(t, seq.take()),
		runDelivery(t, 70201, 7020, sha, "build", stamp(20), stamp(30), seq.take()))
	body := mustJSON(t, map[string]any{"action": "completed", "check_suite": suite.object(t), "repository": testRepository("main")})
	applyEach(t, pool, markerOfKind(t, contracts.GithubCheckSuite, body, seq.take()))
	head := readHead(t, pool, testRepo, sha)
	if gap, ok := head.Touched("build"); !ok || gap.Reason != GapBodyOmitted || gap.SuiteID != 7020 {
		t.Fatalf("a marker suite's run name is touched by %+v (%t), want the suite's body_omitted gap", gap, ok)
	}
	answer := suite.answer(t, "5", stamp(50), seq.take())
	answer.Repair.Boundary = 3
	applyEach(t, pool, answer)
	if head = readHead(t, pool, testRepo, sha); !head.Whole() {
		t.Fatalf("after a read answer the head = %s, want whole", gapText(head))
	}
	applyEach(t, pool, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubCheckSuite, Repo: testRepo, ObjectID: 7020, Need: "9", HeadSHA: sha, Reason: contracts.RepairOverdue,
		BoundaryEpoch: testEpoch, ReadAt: stamp(60), Status: 404, Phase: contracts.RepairPhaseObject,
	}, seq.take()))
	if gap, ok := readHead(t, pool, testRepo, sha).Touched("build"); !ok || gap.Reason != GapGone {
		t.Fatalf("a gone suite's run name is touched by %+v (%t), want gone", gap, ok)
	}
	applyEach(t, pool, suite.delivery(t, seq.take()))
	if head = readHead(t, pool, testRepo, sha); !head.Whole() {
		t.Errorf("after a delivery of the gone suite the head = %s, want whole", gapText(head))
	}
}
