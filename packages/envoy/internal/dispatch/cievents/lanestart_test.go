package cievents

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The lane's activations (INFRA-7179 spec v26): the operator's controls, applied in generation
// order; no head whole before the first activation or while suspended; a fact proves it was made
// after the latest activation only by a GitHub source time more than 5 minutes after the
// activation's database time; and a complete backfill read after an activation covers a head.

// laneEvidence is a well-formed evidence record: one receiver, one copying replica.
func laneEvidence() *contracts.LaneEvidence {
	return &contracts.LaneEvidence{ObservedAt: time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC), Receivers: []contracts.LaneReceiver{{
		Name: "listener", Platform: "k8s", Endpoints: []string{"pod-1"}, Replicas: []contracts.LaneReplica{{ID: "pod-1", Copies: true}},
	}}}
}

// controlMessage is the lane control c as the intake decodes it from the stream at (testEpoch, seq).
func controlMessage(t *testing.T, c contracts.CILaneControl, seq uint64) Message {
	t.Helper()
	envelope, err := contracts.GithubLaneControlEnvelope(c)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := Decode(Raw{Subject: envelope.Topic, Data: data, StreamEpoch: testEpoch, StreamSeq: seq, PublishedAt: at(seq)})
	if err != nil {
		t.Fatalf("decode the control %+v: %v", c, err)
	}
	return msg
}

// control applies the lane control (op, generation, id) at seq with LaneControlHandler, in a
// transaction of its own, and answers the handler's error.
func control(t *testing.T, pool *store.Pool, op string, generation int64, id string, seq uint64) error {
	t.Helper()
	c := contracts.CILaneControl{Op: op, Generation: generation, ID: id}
	if op == contracts.LaneActivate {
		c.Evidence = laneEvidence()
	}
	return applyControl(t, pool, controlMessage(t, c, seq))
}

func applyControl(t *testing.T, pool *store.Pool, msg Message) error {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LaneControlHandler().Apply(t.Context(), tx, msg); err != nil {
		_ = tx.Rollback(t.Context())
		return err
	}
	return tx.Commit(t.Context())
}

// controlRow is one ci_lane_controls row's generation, op, id and time.
type controlRow struct {
	generation int64
	op, id     string
	recorded   time.Time
}

func controlRows(t *testing.T, pool *store.Pool) []controlRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select generation, op, id, recorded_at from ci_lane_controls order by generation`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []controlRow
	for rows.Next() {
		var r controlRow
		if err := rows.Scan(&r.generation, &r.op, &r.id, &r.recorded); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// A control applies only as the lane's next generation, in the order activate, suspend, activate;
// a repeat of the same request leaves its row and time as they are; anything else is poison and
// writes nothing. An activation's time is the database's clock at its write.
// Mutants: a repeat with another request accepted; an activation while active accepted; a
// suspension while suspended accepted; the time taken from the message.
func TestALaneControlAppliesOnlyAsTheNextGeneration(t *testing.T) {
	pool, _ := bareTestPool(t)
	before := time.Now()
	if err := control(t, pool, contracts.LaneActivate, 1, "first", 10); err != nil {
		t.Fatalf("the first activation: %v", err)
	}
	first := controlRows(t, pool)
	if len(first) != 1 || first[0].recorded.Before(before.Add(-time.Second)) || first[0].recorded.Equal(at(10)) {
		t.Fatalf("after the first activation the rows are %+v, want one at the database's clock (not the publish time %s)", first, at(10))
	}
	if err := control(t, pool, contracts.LaneActivate, 1, "first", 11); err != nil {
		t.Errorf("a repeat of the same request: %v, want it accepted", err)
	}
	if got := controlRows(t, pool); !slices.Equal(got, first) {
		t.Errorf("after the repeat the rows are %+v, want %+v unchanged", got, first)
	}
	for _, tc := range []struct {
		name       string
		op         string
		generation int64
		id         string
	}{
		{"another request at generation 1", contracts.LaneActivate, 1, "other"},
		{"an activation while active", contracts.LaneActivate, 2, "second"},
		{"a skipped generation", contracts.LaneSuspend, 3, "third"},
	} {
		if err := control(t, pool, tc.op, tc.generation, tc.id, 12); !errors.Is(err, ErrPoison) || !errors.Is(err, errLaneControlOrder) {
			t.Errorf("%s: %v, want poison", tc.name, err)
		}
	}
	if err := control(t, pool, contracts.LaneSuspend, 2, "pause", 13); err != nil {
		t.Fatalf("the suspension: %v", err)
	}
	for _, tc := range []struct {
		name string
		op   string
		id   string
	}{
		{"a suspension while suspended", contracts.LaneSuspend, "pause-again"},
		{"an id another control holds", contracts.LaneActivate, "first"},
	} {
		if err := control(t, pool, tc.op, 3, tc.id, 14); !errors.Is(err, ErrPoison) {
			t.Errorf("%s: %v, want poison", tc.name, err)
		}
	}
	if err := control(t, pool, contracts.LaneActivate, 3, "again", 15); err != nil {
		t.Fatalf("the second activation: %v", err)
	}
	if got := controlRows(t, pool); len(got) != 3 || got[2].op != contracts.LaneActivate || got[2].recorded.Before(got[0].recorded) {
		t.Errorf("the rows are %+v, want activate, suspend, activate in time order", got)
	}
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

// touchedBy is the reason of the gap that touches name at sha, "" where none.
func touchedBy(t *testing.T, pool *store.Pool, sha, name string) string {
	t.Helper()
	head, err := Read(t.Context(), pool, testRepo, sha)
	if err != nil {
		t.Fatal(err)
	}
	gap, _ := head.Touched(name)
	return gap.Reason
}

// statusAt applies a success status of context at sha that GitHub created at created, at seq.
func statusAt(t *testing.T, pool *store.Pool, sha, context string, id int64, created time.Time, seq uint64) {
	t.Helper()
	applyEach(t, pool, statusAnswer(t, sha, context, []testStatus{{sha: sha, context: context, state: "success", id: id, created: created}},
		1, time.Now(), seq))
}

// latestActivation is the latest activation's time.
func latestActivation(t *testing.T, pool *store.Pool) time.Time {
	t.Helper()
	var at time.Time
	if err := pool.QueryRow(t.Context(), `select recorded_at from ci_lane_controls where op = 'activate' order by generation desc limit 1`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

// Before the first activation, and while the latest control is a suspension, no head reads whole,
// whatever its facts: the lane's own gap touches every name. A head whose every fact was made more
// than 5 minutes after the activation reads whole, with no head set taken at the activation: the
// head first appears after it.
// Mutants: no gap before the first activation; a suspension that does not block reads.
func TestNoHeadReadsWholeBeforeTheFirstActivationOrWhileSuspended(t *testing.T) {
	pool, _ := bareTestPool(t)
	sha := headSHA(10)
	if reason := touchedBy(t, pool, sha, "ci/x"); reason != GapLaneNotActive {
		t.Errorf("before any activation ci/x reads %q, want %q", reason, GapLaneNotActive)
	}
	if err := control(t, pool, contracts.LaneActivate, 1, "first", 1); err != nil {
		t.Fatal(err)
	}
	statusAt(t, pool, sha, "ci/x", 100, latestActivation(t, pool).Add(6*time.Minute), 2)
	if reasons := reasonsAt(t, pool, sha); len(reasons) != 0 {
		t.Errorf("a head whose one status was made 6 minutes after the activation reads %v, want whole", reasons)
	}
	if err := control(t, pool, contracts.LaneSuspend, 2, "pause", 3); err != nil {
		t.Fatal(err)
	}
	if reason := touchedBy(t, pool, sha, "anything"); reason != GapLaneSuspended {
		t.Errorf("while suspended a name reads %q, want %q", reason, GapLaneSuspended)
	}
}

// A fact proves it was made after the activation only where its GitHub source time is more than 5
// minutes after the activation's time: a status created exactly 5 minutes after reads incomplete,
// one created a microsecond later does not, and a status of the same context made after supersedes
// an older one.
// Mutants: the margin taken as at-or-after; no margin; the newer status not superseding.
func TestAStatusIsMadeAfterOnlyMoreThanFiveMinutesAfterTheActivation(t *testing.T) {
	pool, _ := bareTestPool(t)
	if err := control(t, pool, contracts.LaneActivate, 1, "first", 1); err != nil {
		t.Fatal(err)
	}
	activated := latestActivation(t, pool)
	exact, later := headSHA(20), headSHA(21)
	statusAt(t, pool, exact, "ci/x", 200, activated.Add(5*time.Minute), 2)
	statusAt(t, pool, later, "ci/x", 201, activated.Add(5*time.Minute+time.Microsecond), 3)
	if reason := touchedBy(t, pool, exact, "ci/x"); reason != GapBeforeActivation {
		t.Errorf("a status created exactly 5 minutes after reads %q, want %q", reason, GapBeforeActivation)
	}
	if reason := touchedBy(t, pool, later, "ci/x"); reason != "" {
		t.Errorf("a status created 5 minutes and 1µs after reads %q, want no gap", reason)
	}
	statusAt(t, pool, exact, "ci/x", 202, activated.Add(10*time.Minute), 4)
	if reason := touchedBy(t, pool, exact, "ci/x"); reason != "" {
		t.Errorf("after a newer status made after, ci/x reads %q, want no gap", reason)
	}
}

// runAt is a completed check run of run's id, suite and head whose own delivery carries the suite's
// created_at suiteCreated and the run's started_at started.
func runAt(t *testing.T, run testRun, suiteCreated, started time.Time, seq uint64) Message {
	t.Helper()
	return delivery(t, recorded(t, "completed", run, func(_, checkRun map[string]any) {
		checkRun["started_at"] = started.Format(time.RFC3339Nano)
		checkRun["check_suite"].(map[string]any)["created_at"] = suiteCreated.Format(time.RFC3339Nano)
	}), seq)
}

// A check run's source time is its suite's GitHub created_at, which its own delivery carries, never
// its started_at, which the App creating it may set: a run whose suite was created before the
// activation reads incomplete however late its started_at, and a run whose suite was created after
// reads whole however early its started_at. A run of the same name made after supersedes one made
// before.
// Mutant: the run's started_at as its source time.
func TestACheckRunIsDatedByItsSuitesCreationNotItsStart(t *testing.T) {
	pool, _ := bareTestPool(t)
	if err := control(t, pool, contracts.LaneActivate, 1, "first", 1); err != nil {
		t.Fatal(err)
	}
	activated := latestActivation(t, pool)
	early, late := activated.Add(-time.Hour), activated.Add(time.Hour)
	before, after := newTestRun(31), newTestRun(32)
	applyEach(t, pool, runAt(t, before, early, late, 2), runAt(t, after, late, early, 3))
	name := storedName(t, pool, before.id)
	if reason := touchedBy(t, pool, before.sha, name); reason != GapBeforeActivation {
		t.Errorf("a run whose suite was created before reads %q, want %q, whatever its started_at", reason, GapBeforeActivation)
	}
	for _, gap := range laneHead(t, pool, after.sha).Missing {
		if gap.Reason == GapBeforeActivation {
			t.Errorf("a run whose suite was created after reads %+v", gap)
		}
	}
	again := testRun{id: 33, suite: before.suite + 1, sha: before.sha, repo: before.repo}
	applyEach(t, pool, runAt(t, again, late, late, 4))
	for _, gap := range laneHead(t, pool, before.sha).Missing {
		if gap.Reason == GapBeforeActivation && gap.Name == name {
			t.Errorf("after a run of the same name made after, %s still reads %+v", name, gap)
		}
	}
}

// storedName is the name ci_check_runs holds of run id.
func storedName(t *testing.T, pool *store.Pool, id int64) string {
	t.Helper()
	var name string
	if err := pool.QueryRow(t.Context(), `select name from ci_check_runs where check_run_id = $1`, id).Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

func laneHead(t *testing.T, pool *store.Pool, sha string) Head {
	t.Helper()
	head, err := Read(t.Context(), pool, testRepo, sha)
	if err != nil {
		t.Fatal(err)
	}
	return head
}

// A workflow job is dated by its own attempt's run_started_at, never another attempt's: while the
// record holds no row of its attempt its run reads incomplete; once its attempt's row arrives with a
// start after the activation it does not; and a job of attempt 1 reads incomplete beside an attempt
// 2 that started after, when attempt 1 started before.
// Mutant: a job dated by its run's newest attempt.
func TestAJobIsDatedByItsOwnAttemptsStart(t *testing.T) {
	pool, _ := bareTestPool(t)
	if err := control(t, pool, contracts.LaneActivate, 1, "first", 1); err != nil {
		t.Fatal(err)
	}
	activated := latestActivation(t, pool)
	late, early := activated.Add(time.Hour), activated.Add(-time.Hour)
	run := newTestRun(41)
	applyEach(t, pool, runAt(t, run, late, late, 2), jobDeliveryOf(t, run.id, 4100, 1, run.sha, "completed", late, 3))
	name := storedName(t, pool, run.id)
	if reason := touchedBy(t, pool, run.sha, name); reason != GapBeforeActivation {
		t.Errorf("a job whose attempt the record lacks reads %q, want %q", reason, GapBeforeActivation)
	}
	w := &world{t: t, pool: pool}
	w.attempt(attemptSeed{run: 4100, attempt: 1, suite: run.suite, sha: run.sha, status: "completed", startedAt: &late})
	if reason := touchedBy(t, pool, run.sha, name); reason == GapBeforeActivation {
		t.Errorf("after its own attempt arrived started after, the job's run reads %q", reason)
	}
	older := newTestRun(42)
	applyEach(t, pool, runAt(t, older, late, late, 4), jobDeliveryOf(t, older.id, 4200, 1, older.sha, "completed", late, 5))
	w.attempt(attemptSeed{run: 4200, attempt: 1, suite: older.suite, sha: older.sha, status: "completed", startedAt: &early})
	w.attempt(attemptSeed{run: 4200, attempt: 2, suite: older.suite, sha: older.sha, status: "completed", startedAt: &late})
	if reason := touchedBy(t, pool, older.sha, storedName(t, pool, older.id)); reason != GapBeforeActivation {
		t.Errorf("a job of attempt 1 that started before, beside an attempt 2 that started after, reads %q, want %q", reason, GapBeforeActivation)
	}
}

// coverOf is the lane_start_cover answer of sha, read after activation with the stream's boundary
// (epoch, seq), complete or not, naming components, published at (testEpoch, at).
func coverOf(t *testing.T, sha string, activation, epoch int64, seq uint64, complete bool, components []string, at uint64) Message {
	t.Helper()
	body, err := json.Marshal(contracts.LaneStartCover{Activation: activation, Complete: complete, Components: components})
	if err != nil {
		t.Fatal(err)
	}
	return repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubLaneStartCoverKind, Repo: testRepo, HeadSHA: sha, ObjectName: sha, Reason: contracts.RepairColdStart,
		Boundary: seq, BoundaryEpoch: epoch, ReadAt: time.Now(), Status: 200, Phase: contracts.RepairPhaseObject, Body: body,
	}, at)
}

// staleEpoch is msg published on the stream's next epoch: its read began on the epoch before, after
// the activation, and the stream was made again before the answer was published.
func staleEpoch(msg Message) Message {
	msg.StreamEpoch = testEpoch + 1
	return msg
}

// applyCover applies msg with the lane_start_cover handler in a transaction of its own and answers
// its result and error; it commits only where the handler did not fail.
func applyCover(t *testing.T, pool *store.Pool, msg Message) (Applied, error) {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	applied, applyErr := LaneStartCoverHandler().Apply(t.Context(), tx, msg)
	if applyErr != nil {
		_ = tx.Rollback(t.Context())
		return applied, applyErr
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return applied, nil
}

// A cover clears a head's facts made before the activation only where it is complete, of a read on
// the message's epoch at or after the position of the activation it names, and every answer it
// names is applied with no hold pending: an incomplete cover, a stale epoch and a read from before
// the activation write nothing; an answer not yet applied hands the cover back (RetryLater), and a
// parked one makes it cover nothing. A cover of an earlier activation covers nothing after a later
// one.
// Mutants: complete not checked; the epoch not checked; the boundary not checked; components not
// checked; a cover of any activation counting.
func TestACoverClearsOnlyItsActivationWhenCompleteAndEveryAnswerIsApplied(t *testing.T) {
	pool, _ := bareTestPool(t)
	if err := control(t, pool, contracts.LaneActivate, 1, "first", 40); err != nil {
		t.Fatal(err)
	}
	sha := headSHA(50)
	statusAt(t, pool, sha, "ci/x", 500, latestActivation(t, pool).Add(-time.Hour), 41)
	before := func() bool { return slices.Contains(reasonsAt(t, pool, sha), GapBeforeActivation) }
	if !before() {
		t.Fatal("the head with a status made before the activation reads no gap")
	}
	exec := func(sql string, args ...any) {
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into applied_deliveries (delivery_id, effect) values ('answer-1', 'ci_commit_status'), ('answer-held', 'ci_commit_status')`)
	exec(`insert into ci_event_held (delivery_id, effect) values ('answer-held', 'ci_commit_status')`)
	exec(`insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
		values ($1, 7, 'status', 's', 'answer-parked', 'poison', '{}', now())`, testEpoch)
	for _, tc := range []struct {
		name  string
		msg   Message
		retry bool
	}{
		{name: "incomplete", msg: coverOf(t, sha, 1, testEpoch, 50, false, []string{"answer-1"}, 60)},
		{name: "a stale epoch", msg: staleEpoch(coverOf(t, sha, 1, testEpoch, 50, true, []string{"answer-1"}, 61))},
		{name: "a read from before the activation", msg: coverOf(t, sha, 1, testEpoch, 39, true, []string{"answer-1"}, 62)},
		{name: "a parked answer", msg: coverOf(t, sha, 1, testEpoch, 50, true, []string{"answer-1", "answer-parked"}, 63)},
		{name: "an answer not yet applied", msg: coverOf(t, sha, 1, testEpoch, 50, true, []string{"answer-1", "answer-2"}, 64), retry: true},
		{name: "an answer still held", msg: coverOf(t, sha, 1, testEpoch, 50, true, []string{"answer-held"}, 65), retry: true},
	} {
		_, err := applyCover(t, pool, tc.msg)
		if tc.retry != errors.Is(err, RetryLater) || (!tc.retry && err != nil) {
			t.Errorf("%s: the cover answered %v, want RetryLater %t", tc.name, err, tc.retry)
		}
		if !before() {
			t.Fatalf("%s: the cover cleared the head", tc.name)
		}
	}
	applied, err := applyCover(t, pool, coverOf(t, sha, 1, testEpoch, 50, true, []string{"answer-1", "answer-1"}, 66))
	if err != nil || !applied.Changed || before() {
		t.Fatalf("a complete cover after the activation answered %+v, %v; the head reads a gap %t, want covered", applied, err, before())
	}
	if err := control(t, pool, contracts.LaneSuspend, 2, "pause", 70); err != nil {
		t.Fatal(err)
	}
	if err := control(t, pool, contracts.LaneActivate, 3, "again", 71); err != nil {
		t.Fatal(err)
	}
	if !before() {
		t.Fatal("after a second activation the head still reads covered by the first activation's cover")
	}
	if _, err := applyCover(t, pool, coverOf(t, sha, 1, testEpoch, 80, true, []string{"answer-1"}, 81)); err != nil || !before() {
		t.Errorf("a cover naming the first activation, read after the second: %v; the head reads a gap %t, want still a gap", err, before())
	}
	if _, err := applyCover(t, pool, coverOf(t, sha, 3, testEpoch, 70, true, []string{"answer-1"}, 82)); err != nil || !before() {
		t.Errorf("a cover naming the second activation, read before it: %v; the head reads a gap %t, want still a gap", err, before())
	}
	if _, err := applyCover(t, pool, coverOf(t, sha, 3, testEpoch, 80, true, []string{"answer-1"}, 83)); err != nil || before() {
		t.Errorf("a cover naming the second activation, read after it: %v; the head reads a gap %t, want covered", err, before())
	}
}
