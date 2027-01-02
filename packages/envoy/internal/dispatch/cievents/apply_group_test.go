package cievents

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func applyAsTheIntake(t *testing.T, pool *store.Pool, registry *Registry, raws []Raw) ([]Result, string) {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	results, back, err := ApplyBatch(ctx, pool, tx, registry, raws)
	if err != nil {
		t.Fatalf("apply the batch: %v", err)
	}
	var applied []Applied
	for _, result := range results {
		applied = append(applied, result.Applied...)
	}
	if err := MarkOwed(ctx, tx, applied); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the batch: %v", err)
	}
	return results, back
}

func hundredEvents(t *testing.T, batch int64, seq *sequence) []Raw {
	t.Helper()
	base := batch * 1_000_000
	sha := func(n int) string { return fmt.Sprintf("%040x", base+int64(n%10)) }
	var raws []Raw
	add := func(msg Message) { raws = append(raws, rawOf(t, msg)) }
	add(runDelivery(t, base+1, base+500_001, sha(1), "build", stamp(1), time.Time{}, seq.take()))
	for n := range 39 {
		add(jobDeliveryOf(t, base+int64(n), base+700_000, 1, sha(n), "completed", stamp(n), seq.take()))
	}
	for n := range 5 {
		add(newTestAttempt(base+700_000+int64(n), 1, base+500_100+int64(n), sha(n), stamp(n)).delivery(t, seq.take()))
	}
	for n := 1; n < 51; n++ {
		add(runDelivery(t, base+int64(n), base+500_000+int64(n), sha(n), "build", stamp(n), stamp(n+60), seq.take()))
	}
	for n := range 2 {
		add(newTestSuite(base+500_100+int64(n), sha(n), 1, stamp(n+90)).delivery(t, seq.take()))
	}
	for n := range 2 {
		add(testStatus{sha: sha(n), context: "ci/x", state: "success", id: base + int64(n), created: stamp(n)}.delivery(t, seq.take()))
	}
	add(runDelivery(t, base+1, base+500_001, sha(1), "build", stamp(1), stamp(300), seq.take()))
	if len(raws) != 100 {
		t.Fatalf("the batch holds %d events, want 100", len(raws))
	}
	return raws
}

// TestABatchTakesAtMostThirtyRoundTrips applies 100 events of the five kinds, one check run three
// times among them, on a connection that has prepared the statements, and counts every round trip
// from the transaction's begin to its commit.
func TestABatchTakesAtMostThirtyRoundTrips(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	activatedLongAgo(t, database.Pool)
	sent := &storetest.SentStatements{}
	pool := storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1)).Pool
	registry := registryOfTheFive()
	var seq sequence
	applyAsTheIntake(t, pool, registry, hundredEvents(t, 1, &seq))

	from := sent.RoundTripCount()
	results, back := applyAsTheIntake(t, pool, registry, hundredEvents(t, 2, &seq))
	trips := sent.RoundTripsSince(from)
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("the recorder could not read the wire: %v", blind)
	}
	statements := 0
	for _, trip := range trips {
		statements += len(trip.Statements)
	}
	if len(trips) > 30 {
		t.Errorf("a batch of 100 events took %d round trips for %d statements, want at most 30", len(trips), statements)
	}
	if back != "" {
		t.Errorf("the batch went back to one by one: %q", back)
	}
	for i, result := range results {
		if len(result.Applied) != 1 || !result.Applied[0].Changed || result.Err != nil {
			t.Errorf("event %d = %+v, want it applied with a change", i, result)
		}
	}
	t.Logf("%d round trips, %d statements", len(trips), statements)
}

func registryOfTheFive() *Registry {
	registry := NewRegistry()
	for _, handler := range testHandlers {
		registry.Register(handler)
	}
	return registry
}

func applyOneByOne(t *testing.T, pool *store.Pool, registry *Registry, raws []Raw) []Result {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	results := make([]Result, len(raws))
	var applied []Applied
	for i, raw := range raws {
		if results[i], err = applyOne(ctx, tx, registry, decodeRaw(raw), false); err != nil {
			t.Fatalf("apply message %d alone: %v", i, err)
		}
		applied = append(applied, results[i].Applied...)
	}
	if err := MarkOwed(ctx, tx, applied); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return results
}

func resultText(r Result) string {
	return fmt.Sprintf("%s outcome %d parked %q refused %q error %v replay %t repair %t applied %+v",
		r.Kind, r.Outcome, r.Parked, r.Refused, r.Err, r.Replay, r.Repair != nil, r.Applied)
}

var recordTables = []string{"ci_check_runs", "ci_check_suites", "ci_workflow_runs", "ci_workflow_jobs", "ci_commit_statuses",
	"applied_deliveries", "ci_event_parked", "ci_event_held", "ci_lane_controls", "ci_lane_covers", "ci_lane_head_holds",
	"ci_head_evidence", "ci_receipt_debts"}

func rowsOf(t *testing.T, pool *store.Pool, table string) []string {
	t.Helper()
	var rows []string
	if err := pool.QueryRow(t.Context(), `select coalesce(array_agg(line order by line), '{}') from (
		select (to_jsonb(r) - '{applied_at,held_at,parked_at,not_before,recorded_at}'::text[])::text as line from `+table+` r) l`).
		Scan(&rows); err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	return rows
}

func missingFrom(rows, other []string) string {
	missing := slices.DeleteFunc(slices.Clone(rows), func(row string) bool { return slices.Contains(other, row) })
	return strings.Join(missing[:min(len(missing), 3)], "\n    ")
}

type batchMaker struct {
	t          *testing.T
	random     *rand.Rand
	seq        sequence
	sent       []Raw
	applied    []string
	generation int64
	active     bool
	activation uint64
	before     []func(pool *store.Pool)
}

func (m *batchMaker) one(n int) bool { return m.random.IntN(n) == 0 }

func (m *batchMaker) boundary() uint64 {
	m.seq.next = max(m.seq.next, 1)
	return m.seq.next - m.random.Uint64N(min(m.seq.next, 30))
}

func (m *batchMaker) moment() time.Time { return stamp(m.random.IntN(40)) }

func (m *batchMaker) owe(msg Message, kind string, id int64, context string, attempt int, sha string) Message {
	if m.one(3) {
		seq := int64(msg.StreamSeq)
		m.before = append(m.before, func(pool *store.Pool) {
			if _, err := pool.Exec(m.t.Context(), `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context,
				attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream)
				values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $10, $12)`, testRepo, testRepoID, sha, kind, id, context, attempt,
				msg.ID, testEpoch, seq, at(msg.StreamSeq), bus.Stream); err != nil {
				m.t.Fatalf("owe a receipt: %v", err)
			}
		})
	}
	return msg
}

func (m *batchMaker) failedRead(kind string, id int64, attempt int, name, sha string) Message {
	in := contracts.RepairInput{Kind: kind, Repo: testRepo, ObjectID: id, ObjectName: name, Attempt: attempt, Need: "4", HeadSHA: sha,
		Reason: contracts.RepairOverdue, Boundary: m.boundary(), BoundaryEpoch: testEpoch, ReadAt: m.moment(), Status: 404,
		Phase: contracts.RepairPhaseObject}
	return repairOf(m.t, in, m.seq.take())
}

func (m *batchMaker) unreadableAnswer(kind string, id int64, sha string) Message {
	in := contracts.RepairInput{Kind: kind, Repo: testRepo, ObjectID: id, Need: "4", HeadSHA: sha, Reason: contracts.RepairOverdue,
		Boundary: m.boundary(), BoundaryEpoch: testEpoch, ReadAt: m.moment(), Status: 200, Phase: contracts.RepairPhaseObject,
		Body: []byte(`{"id":"no number"}`)}
	return repairOf(m.t, in, m.seq.take())
}

func (m *batchMaker) checkRun() Message {
	id := 101 + m.random.Int64N(8)
	run := testRun{id: id, suite: 501 + id%3, sha: headSHA(int(id % 3)), repo: testRepo}
	body := recorded(m.t, "completed", run, func(_, checkRun map[string]any) {
		checkRun["started_at"], checkRun["completed_at"] = githubTime(m.moment()), githubTime(m.moment().Add(time.Minute))
	})
	switch m.random.IntN(9) {
	case 0:
		return m.owe(markerOf(m.t, body, m.seq.take()), contracts.GithubCheckRun, id, "", 0, run.sha)
	case 1, 2:
		return repairOf(m.t, readAnswer(run, restAnswer(m.t, body), m.boundary(), m.moment()), m.seq.take())
	case 3:
		return m.failedRead(contracts.GithubCheckRun, id, 0, "", run.sha)
	case 4:
		return m.unreadableAnswer(contracts.GithubCheckRun, id, run.sha)
	case 5, 6:
		return m.owe(runDelivery(m.t, id, run.suite, run.sha, "build", m.moment(), time.Time{}, m.seq.take()),
			contracts.GithubCheckRun, id, "", 0, run.sha)
	default:
		return m.owe(delivery(m.t, body, m.seq.take()), contracts.GithubCheckRun, id, "", 0, run.sha)
	}
}

func (m *batchMaker) suite() Message {
	id := 501 + m.random.Int64N(3)
	sha := headSHA(int(id-501) % 3)
	suite := newTestSuite(id, sha, m.random.IntN(3), m.moment())
	if m.one(3) {
		suite.status, suite.conclusion = "in_progress", nil
	}
	switch m.random.IntN(9) {
	case 0:
		body := mustJSON(m.t, map[string]any{"action": "completed", "check_suite": suite.object(m.t), "repository": testRepository("main")})
		return m.owe(markerOfKind(m.t, contracts.GithubCheckSuite, body, m.seq.take()), contracts.GithubCheckSuite, id, "", 0, sha)
	case 1, 2:
		return suite.answer(m.t, "4", m.moment(), m.seq.take())
	case 3:
		return m.failedRead(contracts.GithubCheckSuite, id, 0, "", sha)
	case 4:
		return m.unreadableAnswer(contracts.GithubCheckSuite, id, sha)
	default:
		return m.owe(suite.delivery(m.t, m.seq.take()), contracts.GithubCheckSuite, id, "", 0, sha)
	}
}

func (m *batchMaker) workflowRun() Message {
	run := 701 + m.random.Int64N(3)
	attempt := 1 + m.random.IntN(4)
	if run == crowdedRun && m.one(2) {
		attempt = 95 + m.random.IntN(20)
	}
	one := newTestAttempt(run, attempt, run-200, headSHA(int(run-701)), m.moment())
	if m.one(3) {
		one.status, one.conclusion = "in_progress", nil
	}
	switch m.random.IntN(9) {
	case 0:
		body := mustJSON(m.t, map[string]any{"action": "completed", "workflow_run": one.object(m.t), "repository": testRepository("main")})
		return m.owe(markerOfKind(m.t, contracts.GithubWorkflowRun, body, m.seq.take()), contracts.GithubWorkflowRun, run, "", attempt, one.sha)
	case 1:
		return repairOf(m.t, contracts.RepairInput{Kind: contracts.GithubWorkflowRun, Repo: testRepo, ObjectID: run, Attempt: attempt, Need: "4",
			HeadSHA: one.sha, Reason: contracts.RepairOverdue, Boundary: m.boundary(), BoundaryEpoch: testEpoch, ReadAt: m.moment(), Status: 200,
			Phase: contracts.RepairPhaseObject, Body: mustJSON(m.t, one.object(m.t))}, m.seq.take())
	case 2:
		return m.failedRead(contracts.GithubWorkflowRun, run, attempt, "", one.sha)
	case 3:
		return m.failedRead(contracts.GithubWorkflowRun, run, 0, "", one.sha)
	case 4:
		return m.unreadableAnswer(contracts.GithubWorkflowRun, run, one.sha)
	default:
		return m.owe(one.delivery(m.t, m.seq.take()), contracts.GithubWorkflowRun, run, "", attempt, one.sha)
	}
}

func (m *batchMaker) job() Message {
	id := 101 + m.random.Int64N(8)
	sha := headSHA(int(id % 3))
	msg := jobDeliveryOf(m.t, id, 701+id%3, 1+m.random.IntN(3), sha, []string{"queued", "in_progress", "completed"}[m.random.IntN(3)],
		m.moment(), m.seq.take())
	switch m.random.IntN(6) {
	case 0:
		return m.owe(markerOfKind(m.t, contracts.GithubWorkflowJob, []byte(msg.Envelope.Payload), msg.StreamSeq), contracts.GithubWorkflowJob, id, "", 0, sha)
	case 1:
		return m.failedRead(contracts.GithubWorkflowJob, id, 0, "", sha)
	case 2:
		return m.unreadableAnswer(contracts.GithubWorkflowJob, id, sha)
	default:
		return m.owe(msg, contracts.GithubWorkflowJob, id, "", 0, sha)
	}
}

func (m *batchMaker) status() Message {
	status := testStatus{sha: headSHA(m.random.IntN(3)), context: []string{"ci/x", "ci/y"}[m.random.IntN(2)],
		state: []string{"pending", "success", "failure"}[m.random.IntN(3)], id: 1 + m.random.Int64N(500), created: m.moment()}
	if m.one(8) {
		status.created = time.Date(2100, 1, 1, 0, 0, m.random.IntN(40), 0, time.UTC)
	}
	switch m.random.IntN(8) {
	case 0:
		return m.owe(statusMarker(m.t, status.sha, status.context, m.seq.take()), contracts.GithubStatusKind, 0, status.context, 0, status.sha)
	case 1:
		return statusAnswer(m.t, status.sha, status.context, []testStatus{status}, m.boundary(), m.moment(), m.seq.take())
	case 2:
		return m.failedRead(contracts.GithubStatusKind, 0, 0, status.context, status.sha)
	default:
		return m.owe(status.delivery(m.t, m.seq.take()), contracts.GithubStatusKind, 0, status.context, 0, status.sha)
	}
}

func (m *batchMaker) laneControl() Message {
	c := contracts.CILaneControl{Op: contracts.LaneActivate, Generation: m.generation + 1, ID: fmt.Sprintf("control-%d", m.generation+1)}
	if m.active {
		c.Op = contracts.LaneSuspend
	} else {
		c.Evidence = laneEvidence()
	}
	if m.generation > 0 && m.one(4) {
		c.Generation++
		return controlMessage(m.t, c, m.seq.take())
	}
	m.generation, m.active = c.Generation, !m.active
	msg := controlMessage(m.t, c, m.seq.take())
	if m.active {
		m.activation = msg.StreamSeq
	}
	return msg
}

func (m *batchMaker) cover() Message {
	activation := m.generation
	if !m.active {
		activation--
	}
	components := []string{m.applied[m.random.IntN(len(m.applied))]}
	return coverOf(m.t, headSHA(m.random.IntN(3)), activation, testEpoch, max(m.activation, m.boundary()), !m.one(4), components, m.seq.take())
}

func (m *batchMaker) copyOf(raw Raw) Raw {
	raw.StreamSeq = m.seq.take()
	raw.PublishedAt = at(raw.StreamSeq)
	return raw
}

func (m *batchMaker) pend(id, effect string) {
	m.before = append(m.before, func(pool *store.Pool) {
		for _, table := range []string{"applied_deliveries", "ci_event_held"} {
			if _, err := pool.Exec(m.t.Context(), `insert into `+table+` (delivery_id, effect) values ($1, $2)`, id, effect); err != nil {
				m.t.Fatalf("leave the claim of %s pending: %v", id, err)
			}
		}
	})
}

func (m *batchMaker) next() Raw {
	kinds := []func() Message{m.checkRun, m.checkRun, m.checkRun, m.suite, m.suite, m.workflowRun, m.workflowRun, m.job, m.job, m.status, m.status}
	switch n := m.random.IntN(60); {
	case n == 0:
		return rawOf(m.t, m.laneControl())
	case n == 1 && len(m.applied) > 0 && m.generation > 0:
		return rawOf(m.t, m.cover())
	case n == 2:
		msg := m.checkRun()
		raw := rawOf(m.t, msg)
		raw.Data = []byte("not json")
		return raw
	case n == 3:
		return rawOf(m.t, m.failedRead("unheard_of", 1+m.random.Int64N(3), 0, "", headSHA(0)))
	case n < 10 && len(m.sent) > 0:
		recent := m.sent[max(0, len(m.sent)-70):]
		return m.copyOf(recent[m.random.IntN(len(recent))])
	}
	msg := kinds[m.random.IntN(len(kinds))]()
	if msg.Repair == nil && m.one(12) {
		m.pend(msg.ID, "ci_"+msg.Kind)
	}
	m.applied = append(m.applied, msg.ID)
	return rawOf(m.t, msg)
}

func (m *batchMaker) batch(size int) []Raw {
	raws := make([]Raw, 0, size)
	for range size {
		raw := m.next()
		m.sent = append(m.sent, raw)
		raws = append(raws, raw)
	}
	return raws
}

const crowdedRun = 703

func (m *batchMaker) crowd(pool *store.Pool) {
	if _, err := pool.Exec(m.t.Context(), `insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event,
		status, conclusion, run_started_at, updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		select $1, n, $2, $3, $4, '.github/workflows/ci.yaml', 'pull_request', 'completed', 'success', $5, $5, $5, $5, 1, $6, 'crowd'
		from generate_series(3, 99) n`, crowdedRun, crowdedRun-200, testRepo, headSHA(2), testStart, testEpoch); err != nil {
		m.t.Fatal(err)
	}
}

func (m *batchMaker) scenarios() map[string][]Raw {
	raws := func(msgs ...Message) []Raw {
		out := make([]Raw, len(msgs))
		for i, msg := range msgs {
			out[i] = rawOf(m.t, msg)
		}
		return out
	}
	suite := func(id int64, status string, updated int) Message {
		s := newTestSuite(id, headSHA(9), 1, stamp(updated))
		if s.status = status; status != "completed" {
			s.conclusion = nil
		}
		return s.delivery(m.t, m.seq.take())
	}
	attempt := func(run int64, n int) Message {
		return newTestAttempt(run, n, run-200, headSHA(9), stamp(n)).delivery(m.t, m.seq.take())
	}
	status := func(context string, id int64, created int) Message {
		return testStatus{sha: headSHA(8), context: context, state: "success", id: id, created: stamp(created)}.delivery(m.t, m.seq.take())
	}
	marker := markerOfKind(m.t, contracts.GithubWorkflowJob,
		[]byte(jobDeliveryOf(m.t, 990, 991, 1, headSHA(9), "completed", stamp(1), 1).Envelope.Payload), m.seq.take())
	return map[string][]Raw{
		"1 an activation": raws(m.laneControl()),
		"2 a suite ends after its newest attempt and before a newer one": raws(
			attempt(801, 1), attempt(801, 2), suite(601, "completed", 10), attempt(801, 3)),
		"3 a new attempt after a failed read of its run and three events of its suite": raws(
			attempt(802, 1), suite(602, "in_progress", 5), suite(602, "in_progress", 6), suite(602, "completed", 10),
			m.failedRead(contracts.GithubWorkflowRun, 802, 1, "", headSHA(9)), attempt(802, 2)),
		"4 two statuses to replace":                      raws(status("ci/a", 1, 1), status("ci/b", 2, 1)),
		"5 the later replacement is in an earlier round": raws(status("ci/a", 1, 1), status("ci/a", 3, 5), status("ci/b", 4, 6)),
		"6 a copy of a message without an object":        {rawOf(m.t, marker), m.copyOf(rawOf(m.t, marker))},
	}
}

// TestABatchAppliesAsItsMessagesOneByOne applies the same batches, chosen by a fixed seed, to two
// databases: in groups by ApplyBatch, and each message by applyOne. Every table of the record and
// every result is the same after each batch, but for the times of the database's clock, and no batch
// goes back to one by one.
func TestABatchAppliesAsItsMessagesOneByOne(t *testing.T) {
	t.Parallel()
	grouped, _ := bareTestPool(t)
	single, _ := bareTestPool(t)
	registry := registryOfTheFive()
	registry.Register(LaneControlHandler())
	registry.Register(LaneStartCoverHandler())
	maker := &batchMaker{t: t, random: rand.New(rand.NewPCG(20, 26))}
	for _, pool := range []*store.Pool{grouped, single} {
		maker.crowd(pool)
	}
	same := func(name string, raws []Raw) {
		t.Helper()
		for _, prepare := range maker.before {
			prepare(grouped)
			prepare(single)
		}
		maker.before = nil
		want := applyOneByOne(t, single, registry, raws)
		got, back := applyAsTheIntake(t, grouped, registry, raws)
		if back != "" {
			t.Errorf("%s: the batch went back to one by one: %s", name, back)
		}
		for i := range raws {
			if resultText(got[i]) != resultText(want[i]) {
				t.Errorf("%s: message %d (%s) in groups =\n    %s\n  one by one =\n    %s", name, i, raws[i].Subject, resultText(got[i]), resultText(want[i]))
			}
		}
		for _, table := range recordTables {
			inGroups, oneByOne := rowsOf(t, grouped, table), rowsOf(t, single, table)
			if !slices.Equal(inGroups, oneByOne) {
				t.Errorf("%s: %s differs. In groups:\n    %s\n  one by one:\n    %s", name, table,
					missingFrom(inGroups, oneByOne), missingFrom(oneByOne, inGroups))
			}
		}
		if t.Failed() {
			t.FailNow()
		}
	}
	maker.pend("delivery-elsewhere", "ci_check_run")
	scenarios := maker.scenarios()
	for _, name := range slices.Sorted(maps.Keys(scenarios)) {
		same(name, scenarios[name])
	}
	for n := range 24 {
		same(fmt.Sprintf("batch %d", n), maker.batch(50))
	}
	for n := range 3 {
		same(fmt.Sprintf("batch of 400 %d", n), maker.batch(400))
	}
	seen := map[string]int{}
	for _, table := range recordTables {
		seen[table] = len(rowsOf(t, grouped, table))
		if seen[table] == 0 {
			t.Errorf("the batches left no row in %s, so they compare nothing there", table)
		}
	}
	t.Logf("rows after the last batch: %v", seen)
}

type interruptedStep struct {
	step
	interrupt func()
}

func (s interruptedStep) decide() decided {
	s.interrupt()
	return s.step.decide()
}

// TestABadEventOfABatchIsSetAsideAlone applies batches of 100 events that cannot be written as
// groups: the database refuses one or two of them, or another transaction stores a row or a claim
// between the batch's read and its write. Each refused event is parked with its error, and every
// other event is stored as if it had come alone.
func TestABadEventOfABatchIsSetAsideAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		bad  map[int]string
	}{
		{"the fiftieth is refused", map[int]string{49: "alter table ci_check_runs add constraint refuse_run check (check_run_id <> 1000005)"}},
		{"two are refused", map[int]string{
			49: "alter table ci_check_runs add constraint refuse_run check (check_run_id <> 1000005)",
			20: "alter table ci_workflow_jobs add constraint refuse_job check (job_id <> 1000019)",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := testPool(t)
			for _, refuse := range tc.bad {
				if _, err := pool.Exec(ctx, refuse); err != nil {
					t.Fatal(err)
				}
			}
			var seq sequence
			raws := hundredEvents(t, 1, &seq)
			results, back := applyAsTheIntake(t, pool, registryOfTheFive(), raws)
			if back != BackRefused {
				t.Errorf("the batch went back for %q, want %q", back, BackRefused)
			}
			stored := 0
			for i, result := range results {
				_, bad := tc.bad[i]
				row, parked := readParked(t, pool, testEpoch, raws[i].StreamSeq)
				if bad != parked || bad && (row.reason != ParkedPoison || !strings.Contains(row.errText, "refuse_")) {
					t.Errorf("event %d: parked %t as %+v, want parked %t with the constraint's error", i, parked, row, bad)
				}
				if !bad && len(result.Applied) == 1 && result.Applied[0].Changed {
					stored++
				}
			}
			if want := 100 - len(tc.bad); stored != want {
				t.Errorf("%d events were stored, want %d", stored, want)
			}
		})
	}
	t.Run("another transaction stores a row first", func(t *testing.T) {
		t.Parallel()
		pool, _ := testPool(t)
		var seq sequence
		raws := hundredEvents(t, 1, &seq)
		started := runDelivery(t, 1_000_007, 1_500_007, fmt.Sprintf("%040x", 1_000_007), "build", stamp(7), time.Time{}, 1000)
		results, back := applyInterrupted(t, pool, raws, "delivery-52", func() { applyEach(t, pool, started) })
		if back != BackOvertaken {
			t.Errorf("the batch went back for %q, want %q", back, BackOvertaken)
		}
		if run := mustStored(t, pool, 1_000_007); run.Status != "completed" {
			t.Errorf("the run that another transaction stored first is %s, want the batch's completed state", run.state())
		}
		for i, result := range results {
			if len(result.Applied) != 1 || result.Err != nil {
				t.Errorf("event %d = %s, want it applied", i, resultText(result))
			}
		}
	})
	t.Run("another transaction claims a delivery first", func(t *testing.T) {
		t.Parallel()
		pool, _ := testPool(t)
		var seq sequence
		raws := hundredEvents(t, 1, &seq)
		results, back := applyInterrupted(t, pool, raws, "delivery-50", func() {
			if _, err := pool.Exec(t.Context(), `insert into applied_deliveries (delivery_id, effect) values ('delivery-50', 'ci_check_run')`); err != nil {
				t.Error(err)
			}
		})
		if back != BackOvertaken {
			t.Errorf("the batch went back for %q, want %q", back, BackOvertaken)
		}
		for i, result := range results {
			if want := i == 49; (result.Refused == RefusedDuplicate) != want {
				t.Errorf("event %d = %s, want refused as a copy: %t", i, resultText(result), want)
			}
		}
	})
}

// TestABadEventOfALargeBatchSendsOnlyItsPieceOneByOne applies 400 events of which the database
// refuses one. The batch goes back and is applied in pieces of 100: three of them in groups, and only
// the piece of the refused event with a savepoint for each message, and one more to park that event.
// The batch and each of its four pieces also take one savepoint before their first group.
// Mutant: the whole batch is applied message by message (402 savepoints).
func TestABadEventOfALargeBatchSendsOnlyItsPieceOneByOne(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	activatedLongAgo(t, database.Pool)
	if _, err := database.Pool.Exec(t.Context(), "alter table ci_check_runs add constraint refuse_run check (check_run_id <> 3000005)"); err != nil {
		t.Fatal(err)
	}
	sent := &storetest.SentStatements{}
	pool := storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1)).Pool
	var seq sequence
	var raws []Raw
	for batch := range int64(4) {
		raws = append(raws, hundredEvents(t, batch+1, &seq)...)
	}
	const bad = 249

	from := sent.RoundTripCount()
	results, back := applyAsTheIntake(t, pool, registryOfTheFive(), raws)
	savepoints := 0
	for _, trip := range sent.RoundTripsSince(from) {
		for _, statement := range trip.Statements {
			if strings.HasPrefix(statement.SQL, "savepoint sp_") {
				savepoints++
			}
		}
	}
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("the recorder could not read the wire: %v", blind)
	}
	if back != BackRefused {
		t.Errorf("the batch went back for %q, want %q", back, BackRefused)
	}
	if want := 1 + 4 + 100 + 1; savepoints != want {
		t.Errorf("400 messages took %d savepoints, want %d: one for the batch, one for each of its 4 pieces, one for each of the 100 in the refused event's piece and one to park that event", savepoints, want)
	}
	for i, result := range results {
		row, parked := readParked(t, database.Pool, testEpoch, raws[i].StreamSeq)
		if i == bad {
			if !parked || row.reason != ParkedPoison || !strings.Contains(row.errText, "refuse_run") {
				t.Errorf("the refused event: parked %t as %+v, want it parked with the constraint's error", parked, row)
			}
			continue
		}
		if parked || len(result.Applied) != 1 || !result.Applied[0].Changed {
			t.Errorf("event %d = %s, parked %t, want it stored", i, resultText(result), parked)
		}
	}
}

func applyInterrupted(t *testing.T, pool *store.Pool, raws []Raw, delivery string, interrupt func()) ([]Result, string) {
	t.Helper()
	handler := CheckRunHandler()
	plan := handler.Plan
	once := sync.OnceFunc(interrupt)
	handler.Plan = func(msg Message) (step, error) {
		planned, err := plan(msg)
		if err == nil && msg.ID == delivery {
			planned = interruptedStep{planned, once}
		}
		return planned, err
	}
	registry := NewRegistry(handler, CheckSuiteHandler(), WorkflowRunHandler(), WorkflowJobHandler(), StatusHandler())
	return applyAsTheIntake(t, pool, registry, raws)
}
