package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func laneEvidence() *contracts.LaneEvidence {
	return &contracts.LaneEvidence{ObservedAt: time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC), Receivers: []contracts.LaneReceiver{{
		Name: "listener", Platform: "k8s", Endpoints: []string{"pod-1"}, Replicas: []contracts.LaneReplica{{ID: "pod-1", Copies: true}},
	}}}
}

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

type servingLockProbe struct {
	ledgerStreams
	pool       *store.Pool
	duringRead func()
}

func (p *servingLockProbe) CIStreamInfoFromLeader(ctx context.Context, stream string) (envoybustest.NotificationStreamState, error) {
	var obtained bool
	err := p.pool.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext('ci_lane_controls'))`).Scan(&obtained)
	if err != nil {
		return envoybustest.NotificationStreamState{}, err
	}
	if obtained {
		return envoybustest.NotificationStreamState{}, errors.New("serve read receipt coverage before taking the lane lock")
	}
	if p.reads == 0 && p.duringRead != nil {
		p.duringRead()
	}
	return p.ledgerStreams.CIStreamInfoFromLeader(ctx, stream)
}

func TestServeRefusesALockedLaneAndReadsCoverageUnderItsOwnLock(t *testing.T) {
	t.Parallel()
	pool, ctx := bareTestPool(t)
	if err := control(t, pool, contracts.LaneActivate, 1, "serve", 10); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update schema_migrations
		set applied_at = (select published_at - interval '1 hour' from ci_lane_controls where generation = 1)
		where version = 20270102101100`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_positions
		(durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		values ($1, 0, $2, 10, now(), now()), ($3, 0, $2, 0, now(), now())`,
		cievidence.NotificationsDurable, testEpoch, cievidence.ReceiptsDurable); err != nil {
		t.Fatal(err)
	}
	if err := RecordFullBackfill(ctx, pool, 1, cievidence.NotificationsDurable); err != nil {
		t.Fatal(err)
	}

	probe := &servingLockProbe{pool: pool, ledgerStreams: ledgerStreams{
		stream: envoybustest.NotificationStreamState{Epoch: testEpoch},
	}}
	if err := ReadingReceipts(probe).SetServing(ctx, pool, 1, true); !errors.Is(err, ErrServingRefused) || !strings.Contains(err.Error(), "UNKNOWN:") {
		t.Errorf("serve with an empty receipt stream returned %v, want a coverage refusal that reports UNKNOWN", err)
	}
	probe.reads = 0

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := lockLaneControls(ctx, holder); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := ReadingReceipts(probe).SetServing(bounded, pool, 1, true); !errors.Is(err, ErrServingRefused) || !strings.Contains(err.Error(), "lane control is busy") {
		t.Errorf("serve against the held lane lock returned %v, want a busy refusal before the deadline", err)
	}
	if probe.reads != 0 {
		t.Errorf("serve read the receipt stream %d times before taking the lane lock", probe.reads)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if serving, err := Serving(ctx, pool); err != nil || serving {
		t.Errorf("serve refusal left serving=%t, err=%v, want legacy mode", serving, err)
	}
}

func TestServeRefusesACopyFirstReceiptDuringCoverage(t *testing.T) {
	t.Parallel()
	pool, ctx := bareTestPool(t)
	if err := control(t, pool, contracts.LaneActivate, 1, "copy-first-race", 10); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update schema_migrations
		set applied_at = (select published_at - interval '1 hour' from ci_lane_controls where generation = 1)
		where version = 20270102101100`); err != nil {
		t.Fatal(err)
	}
	const receiptEpoch, created = int64(700), int64(900)
	if _, err := pool.Exec(ctx, `insert into ci_event_positions
		(durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at, consumer_created,
			ledger_from, ledger_checked_epoch, ledger_checked_consumer_created, ledger_checked_seq)
		values ($1, 0, $2, 10, now(), now(), 0, null, null, null, null),
			($3, 0, $4, 1, now(), now(), $5, 0, $4, $5, 1)`,
		cievidence.NotificationsDurable, testEpoch, cievidence.ReceiptsDurable, receiptEpoch, created); err != nil {
		t.Fatal(err)
	}
	if err := RecordFullBackfill(ctx, pool, 1, cievidence.NotificationsDurable); err != nil {
		t.Fatal(err)
	}
	var activatedAt time.Time
	if err := pool.QueryRow(ctx, `select recorded_at from ci_lane_controls where generation = 1`).Scan(&activatedAt); err != nil {
		t.Fatal(err)
	}
	probe := &servingLockProbe{pool: pool, ledgerStreams: ledgerStreams{
		stream: envoybustest.NotificationStreamState{Epoch: receiptEpoch, FirstSeq: 1, LastSeq: 1},
		consumer: envoybustest.CIConsumerState{Exists: true, Created: created, AckFloorStreamSeq: 1, Config: natsgo.ConsumerConfig{
			FilterSubject: cievidence.ReceiptsSubjects, DeliverPolicy: natsgo.DeliverAllPolicy, AckPolicy: natsgo.AckExplicitPolicy,
		}},
	}}
	legacy := func() {
		t.Helper()
		if err := SetServing(ctx, pool, 1, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := ReadingReceipts(probe).SetServing(ctx, pool, 1, true); err != nil {
		t.Fatalf("serve with a clean receipt ledger: %v", err)
	}
	legacy()

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := recordCopyFirstReceipt(ctx, holder, activatedAt); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, time.Second)
	if err := ReadingReceipts(probe).SetServing(bounded, pool, 1, true); !errors.Is(err, ErrServingRefused) {
		t.Errorf("serve with a copy-first marker write in progress returned %v, want a refusal before the deadline", err)
	}
	cancel()
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	legacy()

	probe.reads = 0
	applied := make(chan error, 1)
	probe.duringRead = func() {
		raw := splitReceipt(t, 91, "copy-first-during-serve", 701, 2, 2, receiptEpoch)
		raw.PublishedAt = activatedAt
		go func() {
			applied <- func() error {
				tx, err := pool.Begin(ctx)
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback(ctx) }()
				results, err := ApplyBatch(ctx, tx, NewRegistry(), []Raw{raw})
				if err != nil {
					return err
				}
				if len(results) != 1 || results[0].Err != nil || len(results[0].Applied) != 1 {
					return fmt.Errorf("the copy-first receipt applied as %+v", results)
				}
				return tx.Commit(ctx)
			}()
		}()
		testwait.Until(t, "the copy-first receipt's apply to wait for serve's lock on the receipt intake's position", func() (bool, bool) {
			var waiting bool
			err := pool.QueryRow(ctx, `select exists (select from pg_stat_activity
				where datname = current_database() and wait_event_type = 'Lock' and query like '%copy_first_at%')`).Scan(&waiting)
			return waiting, err == nil && waiting
		})
	}
	if err := ReadingReceipts(probe).SetServing(ctx, pool, 1, true); err != nil {
		t.Fatalf("serve while a copy-first receipt waits for the receipt intake's position returned %v, want it served from the position it locked", err)
	}
	if err := testwait.Receive(t, "the copy-first receipt's apply after serve commits", applied); err != nil {
		t.Fatal(err)
	}
	legacy()
	if err := ReadingReceipts(probe).SetServing(ctx, pool, 1, true); !errors.Is(err, ErrServingRefused) || !strings.Contains(err.Error(), "stores copies before their receipts") {
		t.Errorf("serve after the copy-first receipt committed returned %v, want a copy-first refusal", err)
	}
	if serving, err := Serving(ctx, pool); err != nil || serving {
		t.Errorf("the copy-first receipt left serving=%t, err=%v, want legacy mode", serving, err)
	}
}

// A control applies only as the lane's next generation, in the order activate, suspend, activate;
// a repeat of the same request leaves its row and time as they are; anything else is poison and
// writes nothing. An activation's time is the database's clock at its write, and it records the
// message's publish time beside it.
// Mutants: a repeat with another request accepted; an activation while active accepted; a
// suspension while suspended accepted; the time taken from the message; no publish time recorded.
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
	var published *time.Time
	if err := pool.QueryRow(t.Context(), `select published_at from ci_lane_controls where generation = 1`).Scan(&published); err != nil {
		t.Fatal(err)
	}
	if published == nil || !published.Equal(at(10)) {
		t.Errorf("the first activation records the publish time %v, want the message's %s", published, at(10))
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

func touchedBy(t *testing.T, pool *store.Pool, sha, name string) string {
	t.Helper()
	head, err := Read(t.Context(), pool, testRepo, sha)
	if err != nil {
		t.Fatal(err)
	}
	gap, _ := head.Touched(name)
	return gap.Reason
}

func statusAt(t *testing.T, pool *store.Pool, sha, context string, id int64, created time.Time, seq uint64) {
	t.Helper()
	applyEach(t, pool, statusAnswer(t, sha, context, []testStatus{{sha: sha, context: context, state: "success", id: id, created: created}},
		1, time.Now(), seq))
}

func nameHeld(t *testing.T, pool *store.Pool, sha, name string) bool {
	t.Helper()
	return slices.ContainsFunc(laneHead(t, pool, sha).Missing, func(gap Gap) bool { return gap.Reason == GapBeforeActivation && gap.Name == name })
}

func headHeld(t *testing.T, pool *store.Pool, sha string) bool {
	t.Helper()
	return slices.Contains(reasonsAt(t, pool, sha), GapHeadBeforeActivation)
}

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
// its head held as a whole, and one created a second later reads whole (GitHub's created_at counts
// whole seconds). A status of the same context made after clears the context's hold, and the head
// stays held as a whole (ci_lane_head_holds) until a complete read covers it.
// Mutants: the margin taken as at-or-after; no margin; the newer status not superseding; no hold
// written on the replacement.
func TestAStatusIsMadeAfterOnlyMoreThanFiveMinutesAfterTheActivation(t *testing.T) {
	pool, _ := bareTestPool(t)
	if err := control(t, pool, contracts.LaneActivate, 1, "first", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `update ci_lane_controls set recorded_at = date_trunc('second', recorded_at)`); err != nil {
		t.Fatal(err)
	}
	activated := latestActivation(t, pool)
	exact, later := headSHA(20), headSHA(21)
	statusAt(t, pool, exact, "ci/x", 200, activated.Add(5*time.Minute), 2)
	statusAt(t, pool, later, "ci/x", 201, activated.Add(5*time.Minute+time.Second), 3)
	if !nameHeld(t, pool, exact, "ci/x") || !headHeld(t, pool, exact) {
		t.Errorf("a status created exactly 5 minutes after reads %v, want ci/x and the head held", reasonsAt(t, pool, exact))
	}
	if reasons := reasonsAt(t, pool, later); len(reasons) != 0 {
		t.Errorf("a status created 5 minutes and 1 s after reads %v, want whole", reasons)
	}
	statusAt(t, pool, exact, "ci/x", 202, activated.Add(10*time.Minute), 4)
	if nameHeld(t, pool, exact, "ci/x") {
		t.Errorf("after a newer status made after, ci/x is still held: %v", reasonsAt(t, pool, exact))
	}
	if !headHeld(t, pool, exact) {
		t.Errorf("after a newer status replaced one made before, the head reads %v, want it held as a whole until a cover", reasonsAt(t, pool, exact))
	}
}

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
	if !nameHeld(t, pool, before.sha, name) {
		t.Errorf("a run whose suite was created before reads %v, want %s held, whatever its started_at", reasonsAt(t, pool, before.sha), name)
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
	if !nameHeld(t, pool, run.sha, name) {
		t.Errorf("a job whose attempt the record lacks reads %v, want %s held", reasonsAt(t, pool, run.sha), name)
	}
	w := &world{t: t, pool: pool}
	w.attempt(attemptSeed{run: 4100, attempt: 1, suite: run.suite, sha: run.sha, status: "completed", startedAt: &late})
	if nameHeld(t, pool, run.sha, name) {
		t.Errorf("after its own attempt arrived started after, the job's run reads %v", reasonsAt(t, pool, run.sha))
	}
	older := newTestRun(42)
	applyEach(t, pool, runAt(t, older, late, late, 4), jobDeliveryOf(t, older.id, 4200, 1, older.sha, "completed", late, 5))
	w.attempt(attemptSeed{run: 4200, attempt: 1, suite: older.suite, sha: older.sha, status: "completed", startedAt: &early})
	w.attempt(attemptSeed{run: 4200, attempt: 2, suite: older.suite, sha: older.sha, status: "completed", startedAt: &late})
	if !nameHeld(t, pool, older.sha, storedName(t, pool, older.id)) {
		t.Errorf("a job of attempt 1 that started before, beside an attempt 2 that started after, reads %v, want its name held", reasonsAt(t, pool, older.sha))
	}
}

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

func staleEpoch(msg Message) Message {
	msg.StreamEpoch = testEpoch + 1
	return msg
}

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

// The head hold is written only where a deciding fact replaces one made before the activation: an
// older status of a context that arrives after a newer one made after decides nothing, writes no
// hold, and the head stays whole; a head whose stored facts were all made before the activation
// and that no message touches since reads held as a whole.
// Mutants: a hold written by an older status that decides nothing (the whole head held; fails);
// the head hold read from the hold rows alone (the untouched head reads whole; fails).
func TestAnOlderStatusThatDecidesNothingHoldsNoHead(t *testing.T) {
	pool, _ := bareTestPool(t)
	untouched := headSHA(60)
	statusAt(t, pool, untouched, "ci/x", 600, time.Now().Add(-time.Hour), 1)
	if err := control(t, pool, contracts.LaneActivate, 1, "first", 2); err != nil {
		t.Fatal(err)
	}
	activated := latestActivation(t, pool)
	if !headHeld(t, pool, untouched) {
		t.Errorf("a head whose one status was made before the activation reads %v, want it held as a whole", reasonsAt(t, pool, untouched))
	}
	sha := headSHA(61)
	statusAt(t, pool, sha, "ci/x", 610, activated.Add(10*time.Minute), 3)
	statusAt(t, pool, sha, "ci/x", 609, activated.Add(-time.Hour), 4)
	if reasons := reasonsAt(t, pool, sha); len(reasons) != 0 {
		t.Errorf("after an older status that decides nothing, the head reads %v, want whole", reasons)
	}
	var holds int
	if err := pool.QueryRow(t.Context(), `select count(*) from ci_lane_head_holds where head_sha = $1`, sha).Scan(&holds); err != nil || holds != 0 {
		t.Errorf("an older status that decides nothing wrote %d holds (%v), want none", holds, err)
	}
}

// receiptsOwedBeforeDeliverySettlement copies the filter of ci_receipt_uncovered as 20270102101102
// wrote it, which the status backfill's paging set must keep (ReadStatusBackfillContexts). The copy
// and the migration's view read the same, less the copy's filter on the asked head, so a change to
// one of them fails here until the other follows it.
// Mutants: a hold clause of the view dropped from the copy, or one added to the view alone (fails).
func TestReceiptsOwedBeforeDeliverySettlementIsTheViewBeforeIt(t *testing.T) {
	text, err := fs.ReadFile(store.Migrations(), "migrations/20270102101102_ci_receipt_copy_proof.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	space := regexp.MustCompile(`\s+`)
	_, view, ok := strings.Cut(string(text), "create or replace view ci_receipt_uncovered")
	view, _, _ = strings.Cut(view, ";")
	_, viewFilter, found := strings.Cut(view, "where d.raw_seq > d.answered_through")
	_, copyFilter, asked := strings.Cut(receiptsOwedBeforeDeliverySettlement, "d.raw_seq > d.answered_through")
	if !ok || !found || !asked || strings.TrimSpace(viewFilter) == "" {
		t.Fatalf("UNKNOWN: the view (%t, %t) or the copy (%t) holds no filter to compare", ok, found, asked)
	}
	if got, want := strings.TrimSpace(space.ReplaceAllString(copyFilter, " ")), strings.TrimSpace(space.ReplaceAllString(viewFilter, " ")); got != want {
		t.Errorf("receiptsOwedBeforeDeliverySettlement reads\n%s\nwhere 20270102101102's ci_receipt_uncovered reads\n%s", got, want)
	}
}

// Serve locks, with nowait, only the receipt reader's row of ci_event_positions
// (dispatch-ci-receipts, worker 0): another transaction that holds every other row of the table, the
// receipt durable's worker 1 and the copy intake's row included, leaves serve free to select event
// evidence, and the same hold on the receipt reader's row refuses serve at once, leaving legacy
// evidence selected.
// Mutants: serve locks the whole table with nowait (the first serve is refused; fails).
func TestServeLocksOnlyTheReceiptReadersPosition(t *testing.T) {
	t.Parallel()
	pool, ctx := bareTestPool(t)
	if err := control(t, pool, contracts.LaneActivate, 1, "only-the-reader", 10); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update schema_migrations
		set applied_at = (select published_at - interval '1 hour' from ci_lane_controls where generation = 1)
		where version = 20270102101100`); err != nil {
		t.Fatal(err)
	}
	const receiptEpoch, created = int64(700), int64(900)
	if _, err := pool.Exec(ctx, `insert into ci_event_positions
		(durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at, consumer_created,
			ledger_from, ledger_checked_epoch, ledger_checked_consumer_created, ledger_checked_seq)
		values ($1, 0, $2, 10, now(), now(), 0, null, null, null, null),
			($3, 0, $4, 1, now(), now(), $5, 0, $4, $5, 1),
			($3, 1, $4, 1, now(), now(), $5, 0, $4, $5, 1),
			('dispatch-ci-copies', 0, $2, 10, now(), now(), 0, null, null, null, null)`,
		cievidence.NotificationsDurable, testEpoch, cievidence.ReceiptsDurable, receiptEpoch, created); err != nil {
		t.Fatal(err)
	}
	if err := RecordFullBackfill(ctx, pool, 1, cievidence.NotificationsDurable); err != nil {
		t.Fatal(err)
	}
	streams := &ledgerStreams{
		stream: envoybustest.NotificationStreamState{Epoch: receiptEpoch, FirstSeq: 1, LastSeq: 1},
		consumer: envoybustest.CIConsumerState{Exists: true, Created: created, AckFloorStreamSeq: 1, Config: natsgo.ConsumerConfig{
			FilterSubject: cievidence.ReceiptsSubjects, DeliverPolicy: natsgo.DeliverAllPolicy, AckPolicy: natsgo.AckExplicitPolicy,
		}},
	}
	serveHolding := func(rows string) (time.Duration, error) {
		t.Helper()
		holder, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		tag, err := holder.Exec(ctx, `update ci_event_positions set last_commit_at = now() where `+rows, cievidence.ReceiptsDurable)
		if err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("hold the rows %s: %d rows, %v", rows, tag.RowsAffected(), err)
		}
		bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		start := time.Now()
		err = ReadingReceipts(streams).SetServing(bounded, pool, 1, true)
		return time.Since(start), err
	}
	if _, err := serveHolding(`not (durable = $1 and worker = 0)`); err != nil {
		t.Errorf("serve while another transaction holds every position row but the receipt reader's returned %v; want event evidence selected", err)
	}
	if serving, err := Serving(ctx, pool); err != nil || !serving {
		t.Errorf("after that serve serving=%t, %v; want event evidence", serving, err)
	}
	if err := SetServing(ctx, pool, 1, false); err != nil {
		t.Fatal(err)
	}
	took, err := serveHolding(`durable = $1 and worker = 0`)
	if !errors.Is(err, ErrServingRefused) || !strings.Contains(err.Error(), "receipt intake's position is busy") || took > 3*time.Second {
		t.Errorf("serve while another transaction holds the receipt reader's row returned %v after %s; want a busy refusal at once", err, took)
	}
	if serving, err := Serving(ctx, pool); err != nil || serving {
		t.Errorf("the refused serve left serving=%t, %v; want legacy", serving, err)
	}
}
