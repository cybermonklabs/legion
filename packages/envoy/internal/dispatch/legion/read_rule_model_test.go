package legion

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type readRuleRow struct {
	seed       uint64
	steps      int
	heldStarts bool
}

var readRuleRows = []readRuleRow{
	{seed: 7, steps: 5}, {seed: 18, steps: 7}, {seed: 36, steps: 24}, {seed: 29, steps: 25},
	{seed: 12, steps: 27}, {seed: 5, steps: 40}, {seed: 8, steps: 40}, {seed: 37, steps: 40},
	{seed: 1030, steps: 120}, {seed: 1, steps: 30, heldStarts: true},
}

const readRuleDefaultSteps = 40

const (
	readRuleWindow  = 3 * time.Second
	readRuleCatchUp = 75 * time.Second
	readRuleSettle  = 2 * time.Second
	readRuleFloor   = 2*ReadRetryAfter + 15*time.Second
)

var readRuleInvariants = map[int]string{
	1: "no event of a store other than the cursor's is applied",
	2: "once the inputs stop and the setting's daemon answers, the cursor reaches the daemon's sequence and store within about a minute",
	3: "no message is held past about 11 minutes",
	4: "a project starts at most one whole read a minute",
}

// TestAnySequenceOfInputsAppliesNoOtherStoreCatchesUpHoldsNoMessageLongAndReadsOnceAMinute: R3's
// read rule, over random sequences of the inputs its cases name. Each seed is a subtest on a rig of
// its own (its own database and stream). Its steps, drawn from the seed (math/rand/v2, PCG):
//   - the daemon behind the setting's URL commits one to three events, each moving INFRA-1's phase
//     to a value that names the store and the sequence, and publishes them as one message; or drops
//     the message, a gap the stream never holds; or publishes a message whose seq its events do not
//     reach; or boots under a new run at the next sequence, sometimes moving its schema; or
//     publishes a transaction split in two parts;
//   - a daemon the setting named before (the recorded old store, mostly) commits and publishes, or
//     boots; a foreign store that no URL ever serves commits and publishes, or boots;
//   - a burst: the answers of the daemon the setting names are held while a read is made (for a gap;
//     by the message holding the owed gap read, which a take-over brings back; or at a write of the
//     same URL or of another daemon), stateMaxWaiting messages fill the project's runner and one to
//     four more arrive past the cap near the end of the read's minute, the first sometimes of a
//     dropped store; then the answer is let go;
//   - an outcome for the next reads of the setting's daemon: good, refused (refusesFor, or refuses
//     until it next commits), stalled (each RequestTimeout on the intake's clock), slow, or refused
//     a minute late, several reads in a row; or the daemon stops answering for 8 to 14 reads, each
//     refused a minute late, while a message past a gap holds the read and its redeliveries make
//     them: a hold goes back stateMaxHolds times at the most, and fewer where the refusals end
//     first (stopsAnsweringStep);
//   - a write of the setting: the same URL, another daemon in a store of its own, another daemon that
//     serves the same store (the daemon moved), or back to an earlier URL;
//   - a redeploy: the daemon behind the setting's URL comes to serve the old store, an earlier
//     daemon's store or a store of its own, with no write, and boots there;
//   - a take-over of the durable; the intake's clock moving on 5 to 70 seconds;
//   - where the row turns heldStarts on, which every seed a variable names does, two compound steps
//     drawn from a second stream of the seed (heldStartStep), each one step in 16: two writes of
//     the same URL, the second once the intake is idle after the first's wake, and a message of the
//     setting's daemon, which then holds the starting read where the cursor follows no daemon and
//     that read is not due (read-rule-cases state S0h); then a third write of the same URL (row
//     6.1b), or the intake's clock moving past the minute and a take-over (row 7.5).
//
// The model keeps each store's sequence, run, schema and INFRA-1's latest phase, and each fake
// daemon serves the store it is behind (daemonStateIn): a daemon commits before it publishes, so no
// message carries an event the daemon's served state does not hold. After each step it checks
// invariants 1, 3 and 4, and invariant 2's cheap form; once the steps end, the setting's daemon
// answers its reads (and publishes its next message where its last events were never published,
// since no message shows them), the intake's clock moves past ReadRetryAfter, and it checks all
// four:
//  1. No observed value of INFRA-1's phase names a store that no URL ever served behind the setting,
//     or a value no daemon committed; at the end the current value is the setting's daemon's latest.
//  2. The cursor reaches the daemon's sequence and store within readRuleCatchUp. The one exception R3
//     allows is a failed read that no message holds (the cursor owes a read, names no holder, and
//     the last read failed or a holder went back stateMaxHolds times), which waits for the project's
//     next message: there the daemon publishes its next message and the wait starts again. A cursor
//     that is behind with nothing pending and owes no read, or names a holder no delivery brings
//     back, fails the sequence. Its cheap form, after each step: where the intake is idle, a cursor
//     that follows the setting's URL and owes no read holds a store, and is not behind a delivered
//     message of it (checkIdleCursor).
//  3. No hold goes back to the stream more than stateMaxHolds times: each count the cursor counts a
//     hold to, and each handBack heldLine logs, is stateMaxHolds at the most, a message's count
//     starts again only once its hold ended, and no message goes back on a count that did not move
//     (checkHandBacks); and the durable's ack floor reaches the last message (finishedThrough):
//     within readRuleSettle, or within readRuleFloor of a take-over that brings back at once each
//     message handed back with a delay. The take-over comes after invariant 2 is checked, so it
//     reads nothing that check needs.
//  4. Consecutive whole reads of the project start at least ReadRetryAfter apart on the intake's
//     clock, whatever their reasons, with no exemption: a starting read, the read right after a
//     good starting read and the starting reads of two writes of the setting within a minute
//     included (read-rule-cases v11, cursor.readFor). legion_reads.read_at is the read's time once
//     the daemon answered (fetchWhole), not its start, so the start is last_read_started_at as
//     the read's row finds it on the cursor when it is inserted (readStartsTrigger).
//
// With no variable set it runs readRuleRows, each with the heldStarts its row sets.
// LEGION_READ_RULE_SEED=<n> runs that seed alone, LEGION_READ_RULE_SEEDS=<from>-<to> each seed of
// the range, both with heldStarts on, and LEGION_READ_RULE_STEPS=<n> sets the steps of every
// sequence. A failure names the seed, the step, the invariant, every step drawn so far and how to
// run the sequence alone.
// Each seed is a parallel subtest: it holds a rig of its own — its own database (storetest.Open),
// its own NATS account (testnats.URL), its own fake daemons and its own intake, whose clock,
// logger and client window are the rig's (Intake.clock, Intake.log, Intake.stateOptions) — so the
// seeds share nothing but the test process. The intake's clock is the module's fake
// (intakeClock), which moves only where a step or a wait moves it, and the hand-backs come back on
// it (intakeRig.park): each wait of a sequence ends at its event, the rig quiet among them
// (intakeRig.quiet), or moves the clock on to the next deadline armed on it within the budget the
// step or the end names (intakeRig.runUntil), a budget that bounds the wait's wall-clock time too.
// The parent is parallel too, and the seeds run beside the package's other parallel tests,
// storetest.DefaultParallel at once (TestMain).
func TestAnySequenceOfInputsAppliesNoOtherStoreCatchesUpHoldsNoMessageLongAndReadsOnceAMinute(t *testing.T) {
	t.Parallel()
	for _, row := range readRuleRowsOf(t) {
		t.Run(fmt.Sprintf("seed=%d", row.seed), func(t *testing.T) {
			t.Parallel()
			newReadRuleModel(t, row).run()
		})
	}
}

func readRuleRowsOf(t *testing.T) []readRuleRow {
	t.Helper()
	steps := 0
	if value := os.Getenv("LEGION_READ_RULE_STEPS"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 {
			t.Fatalf("LEGION_READ_RULE_STEPS=%q is not a count of steps of at least 1", value)
		}
		steps = parsed
	}
	parseSeed := func(name, value string) uint64 {
		seed, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			t.Fatalf("%s=%q: %q is not a seed (an unsigned integer)", name, os.Getenv(name), value)
		}
		return seed
	}
	one, seeds := os.Getenv("LEGION_READ_RULE_SEED"), os.Getenv("LEGION_READ_RULE_SEEDS")
	var rows []readRuleRow
	switch {
	case one != "" && seeds != "":
		t.Fatalf("LEGION_READ_RULE_SEED=%q and LEGION_READ_RULE_SEEDS=%q are both set: set one of them", one, seeds)
	case one != "":
		rows = []readRuleRow{{seed: parseSeed("LEGION_READ_RULE_SEED", one), heldStarts: true}}
	case seeds != "":
		from, to, found := strings.Cut(seeds, "-")
		if !found {
			t.Fatalf("LEGION_READ_RULE_SEEDS=%q is not a range <from>-<to>", seeds)
		}
		first, last := parseSeed("LEGION_READ_RULE_SEEDS", from), parseSeed("LEGION_READ_RULE_SEEDS", to)
		if last < first {
			t.Fatalf("LEGION_READ_RULE_SEEDS=%q ends before it begins", seeds)
		}
		for seed := first; seed <= last; seed++ {
			rows = append(rows, readRuleRow{seed: seed, heldStarts: true})
		}
	default:
		rows = append(rows, readRuleRows...)
	}
	for i := range rows {
		switch {
		case steps > 0:
			rows[i].steps = steps
		case rows[i].steps == 0:
			rows[i].steps = readRuleDefaultSteps
		}
	}
	return rows
}

type modelStore struct {
	name, id  string
	run       int
	seq       int
	published int
	phase     string
	schema    int64
}

func (s *modelStore) state() string {
	body := daemonStateIn("INFRA", s.seq, inPhase(s.phase), s.id, runID(s.run))
	if s.schema != stateSchema {
		body = strings.Replace(body, fmt.Sprintf(`"schemaVersion":%d`, stateSchema), fmt.Sprintf(`"schemaVersion":%d`, s.schema), 1)
	}
	return body
}

func runID(n int) string { return fmt.Sprintf("00000000-0000-4000-9000-%012x", n) }

type modelDaemon struct {
	name       string
	fake       *fakeDaemon
	store      *modelStore
	named      bool
	generation atomic.Uint64
}

type readRuleModel struct {
	t          *testing.T
	trace      *holdDecisionTrace
	tracePool  *store.Pool
	rig        *intakeRig
	random     *rand.Rand
	heldRandom *rand.Rand
	seed       uint64
	total      int
	steps      []string
	took       []time.Duration
	failed     bool
	stores     []*modelStore
	foreign    []*modelStore
	daemons    []*modelDaemon
	setting    *modelDaemon
	old        *modelDaemon
	behind     map[*modelStore]bool
	values     map[string]*modelStore
	commits    int
	runs       int
	valuesRead int64
	handBacks  handBackLog
	lastRead   *readRuleRead
}

type handBackLog struct {
	read   int
	change int64
	holder int64
	holds  int
	last   map[int64]int
	ended  map[int64]bool
}

func newReadRuleModel(t *testing.T, row readRuleRow) *readRuleModel {
	t.Helper()
	return newReadRuleModelOn(t, row, newIntakeRig(t))
}

func newReadRuleModelOn(t *testing.T, row readRuleRow, rig *intakeRig) *readRuleModel {
	t.Helper()
	seed := row.seed
	m := &readRuleModel{
		t: t, seed: seed, total: row.steps, random: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		behind: map[*modelStore]bool{}, values: map[string]*modelStore{},
		handBacks: handBackLog{last: map[int64]int{}, ended: map[int64]bool{}},
	}
	if row.heldStarts {
		m.heldRandom = rand.New(rand.NewPCG(seed^0xd1b54a32d192ed03, seed))
	}
	t.Cleanup(func() {
		if t.Failed() && !m.failed {
			t.Logf("seed %d failed outside its invariants; reproduce it alone with %s\n%s", seed, m.alone(), m.stepList())
		}
	})
	m.rig = rig
	m.trace = newHoldDecisionTrace()
	m.tracePool = storetest.Traced(t, rig.database.Pool, m.trace, nil)
	m.holdDecisionTrigger()
	m.rig.windowed(readRuleWindow)
	m.readStartsTrigger()
	first := m.newStore(false, 10)
	a := m.newDaemon(first)
	seedLegionProject(t, m.rig.database, "INFRA", a.fake.URL)
	a.named, m.setting, m.behind[first] = true, a, true
	m.startIntake()
	m.rig.awaitStartingRead("INFRA")
	return m
}

func (m *readRuleModel) startIntake() {
	m.rig.startWith(func(in *Intake) { in.pool = m.tracePool })
}

type holdTraceKey struct{}

type holdTraceStatement struct {
	pid     uint32
	kind    string
	inTx    bool
	counted bool
	count   int
}

type holdTraceConnection struct {
	pending []holdTraceStatement
	ready   []holdTraceStatement
}

type holdDecisionTrace struct {
	mu    sync.Mutex
	conns map[uint32]*holdTraceConnection
	err   error
}

func newHoldDecisionTrace() *holdDecisionTrace {
	return &holdDecisionTrace{conns: map[uint32]*holdTraceConnection{}}
}

func (tr *holdDecisionTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := strings.TrimSpace(strings.ToLower(data.SQL))
	stmt := holdTraceStatement{pid: conn.PgConn().PID(), inTx: conn.PgConn().TxStatus() != 'I'}
	switch {
	case strings.Contains(sql, "set read_reasons = read_reasons ||"):
		stmt.kind = "owe"
		if len(data.Args) != 5 {
			tr.mu.Lock()
			tr.err = fmt.Errorf("owe has %d arguments, want 5", len(data.Args))
			tr.mu.Unlock()
		} else if count, ok := data.Args[4].(*int); ok && count != nil {
			stmt.counted, stmt.count = true, *count
		}
	case sql == "commit":
		stmt.kind = "commit"
	case sql == "rollback":
		stmt.kind = "rollback"
	case strings.HasPrefix(sql, "rollback to") || strings.HasPrefix(sql, "savepoint"):
		stmt.kind = "savepoint"
	default:
		return ctx
	}
	return context.WithValue(ctx, holdTraceKey{}, stmt)
}

func (tr *holdDecisionTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	stmt, ok := ctx.Value(holdTraceKey{}).(holdTraceStatement)
	if !ok {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	state := tr.conns[stmt.pid]
	if state == nil {
		state = &holdTraceConnection{}
		tr.conns[stmt.pid] = state
	}
	if stmt.kind == "savepoint" || (stmt.kind == "commit" && data.Err != nil) {
		tr.err = fmt.Errorf("cannot pair decisions after %s: %v", stmt.kind, data.Err)
		return
	}
	if data.Err != nil {
		return
	}
	switch stmt.kind {
	case "owe":
		if stmt.inTx {
			state.pending = append(state.pending, stmt)
		} else {
			state.ready = append(state.ready, stmt)
		}
	case "commit":
		if data.CommandTag.String() == "ROLLBACK" {
			state.pending = nil
		} else {
			state.ready = append(state.ready, state.pending...)
			state.pending = nil
		}
	case "rollback":
		state.pending = nil
	}
}

func (m *readRuleModel) holdDecisionTrigger() {
	for _, statement := range []string{
		`create table read_rule_decisions (id bigserial primary key, pid integer not null, xact bigint not null,
			is_owe boolean not null, query_text text not null, old_holder bigint, old_holds integer not null,
			holder bigint, holds integer not null, released bigint[] not null)`,
		`create table read_rule_good_reads (xact bigint primary key)`,
		`create function read_rule_decision() returns trigger language plpgsql as $$
		begin
			insert into read_rule_decisions (pid, xact, is_owe, query_text, old_holder, old_holds, holder, holds, released)
			values (pg_backend_pid(), txid_current(),
				position('set read_reasons = read_reasons ||' in current_query()) > 0, current_query(),
				old.read_holder, old.read_holds, new.read_holder, new.read_holds, new.released_holders);
			return null;
		end $$`,
		`create trigger read_rule_decision after update on legion_event_cursors
			for each row when (new.project = 'INFRA') execute function read_rule_decision()`,
		`create function read_rule_good_read() returns trigger language plpgsql as $$
		begin
			insert into read_rule_good_reads (xact) values (txid_current()) on conflict do nothing;
			return null;
		end $$`,
		`create trigger read_rule_good_read after insert on legion_reads
			for each row when (new.project = 'INFRA' and new.kind = 'read' and new.ok) execute function read_rule_good_read()`,
	} {
		if _, err := m.rig.database.Pool.Exec(context.Background(), statement); err != nil {
			m.t.Fatalf("record hold decisions: %v", err)
		}
	}
}

func (m *readRuleModel) readStartsTrigger() {
	for _, statement := range []string{
		`create table read_rule_read_starts (id bigserial primary key, read_id bigint, started timestamptz)`,
		`create function read_rule_read_start() returns trigger language plpgsql as $$
		begin
			insert into read_rule_read_starts (read_id, started)
			select new.id, last_read_started_at from legion_event_cursors
			where project = new.project and last_read_started_at is not null;
			return null;
		end
		$$`,
		`create trigger read_rule_read_start after insert on legion_reads
			for each row when (new.kind = 'read') execute function read_rule_read_start()`,
	} {
		if _, err := m.rig.database.Pool.Exec(context.Background(), statement); err != nil {
			m.t.Fatalf("record the start of each whole read: %v", err)
		}
	}
}

func (m *readRuleModel) newStore(foreign bool, seq int) *modelStore {
	prefix, count := "s", len(m.stores)-len(m.foreign)
	if foreign {
		prefix, count = "f", len(m.foreign)
	}
	m.runs++
	s := &modelStore{
		name: fmt.Sprintf("%s%d", prefix, count), id: fmt.Sprintf("00000000-0000-4000-8000-%012x", len(m.stores)+1),
		run: m.runs, seq: seq, published: seq, schema: stateSchema,
	}
	s.phase = m.value(s)
	m.stores = append(m.stores, s)
	if foreign {
		m.foreign = append(m.foreign, s)
	}
	return s
}

func (m *readRuleModel) newDaemon(store *modelStore) *modelDaemon {
	name := fmt.Sprintf("D%d", len(m.daemons))
	if len(m.daemons) < 26 {
		name = string(rune('A' + len(m.daemons)))
	}
	d := &modelDaemon{name: name, fake: newFakeDaemon(m.t, store.state()), store: store}
	m.daemons = append(m.daemons, d)
	return d
}

func (m *readRuleModel) value(s *modelStore) string {
	m.commits++
	value := fmt.Sprintf("%s.%d#%d", s.name, s.seq, m.commits)
	m.values[value] = s
	return value
}

func (m *readRuleModel) refresh(s *modelStore) {
	for _, d := range m.daemons {
		if d.store == s {
			d.fake.serves(s.state())
		}
	}
}

func (m *readRuleModel) commit(s *modelStore, n int) []map[string]any {
	var events []map[string]any
	for range n {
		s.seq++
		s.phase = m.value(s)
		events = append(events, change(s.seq, "INFRA-1", moved("phase", s.phase)))
	}
	m.refresh(s)
	return events
}

func (m *readRuleModel) boot(s *modelStore, schemaMoved bool) map[string]any {
	m.runs++
	s.run = m.runs
	s.seq++
	if schemaMoved {
		s.schema++
	}
	m.refresh(s)
	return booted(s.seq, s.schema, 2)
}

func (m *readRuleModel) publish(s *modelStore, more bool, events ...map[string]any) {
	m.rig.publishIn("INFRA", runID(s.run), s.id, time.Now().UTC().Truncate(time.Microsecond), more, events...)
	if !more {
		s.published = max(s.published, events[len(events)-1]["seq"].(int))
	}
}

func (m *readRuleModel) publishMalformed(s *modelStore, events []map[string]any) {
	m.rig.publishMessage("INFRA", map[string]any{
		"project": "INFRA", "run": runID(s.run), "stateId": s.id, "firstSeq": events[0]["seq"], "seq": events[len(events)-1]["seq"],
		"at": time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"), "events": events[:len(events)-1],
	})
}

func (m *readRuleModel) write(d *modelDaemon) {
	if _, err := PutSettings(m.t.Context(), m.rig.database.Pool, "INFRA", d.fake.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		m.t.Fatalf("write INFRA's setting naming %s: %v", d.name, err)
	}
	m.rig.wakeUp()
	if d != m.setting {
		m.old = m.setting
	}
	d.named, m.setting, m.behind[d.store] = true, d, true
}

func (m *readRuleModel) earlier() *modelDaemon {
	var candidates []*modelDaemon
	for _, d := range m.daemons {
		if d.named && d != m.setting {
			candidates = append(candidates, d)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	return candidates[m.random.IntN(len(candidates))]
}

func (m *readRuleModel) foreignStore() *modelStore {
	if len(m.foreign) == 0 || (len(m.foreign) < 3 && m.random.IntN(3) == 0) {
		return m.newStore(true, max(1, m.setting.store.seq-1+m.random.IntN(3)))
	}
	return m.foreign[m.random.IntN(len(m.foreign))]
}

func (m *readRuleModel) droppedStore() *modelStore {
	if m.old != nil && m.old.store != m.setting.store {
		return m.old.store
	}
	return m.foreignStore()
}

func (d *modelDaemon) reset() uint64 {
	generation := d.generation.Add(1)
	d.fake.stalls(nil)
	d.fake.refusesFor(0, 0)
	d.fake.lagsNext(nil)
	d.fake.serves(d.store.state())
	return generation
}

func (m *readRuleModel) record(format string, args ...any) {
	m.steps = append(m.steps, fmt.Sprintf(format, args...))
}

func span(s *modelStore, events []map[string]any) string {
	first, last := events[0]["seq"].(int), events[len(events)-1]["seq"].(int)
	if first == last {
		return fmt.Sprintf("%s %d", s.name, first)
	}
	return fmt.Sprintf("%s %d-%d", s.name, first, last)
}

var readRuleSteps = []struct {
	weight int
	step   func(*readRuleModel)
}{
	{28, (*readRuleModel).commitStep},
	{8, (*readRuleModel).oldStoreStep},
	{6, (*readRuleModel).foreignStep},
	{5, (*readRuleModel).burstStep},
	{12, (*readRuleModel).outcomeStep},
	{3, (*readRuleModel).stopsAnsweringStep},
	{11, (*readRuleModel).writeStep},
	{5, (*readRuleModel).redeployStep},
	{5, (*readRuleModel).takeOverStep},
	{20, (*readRuleModel).clockStep},
}

func (m *readRuleModel) run() {
	total := 0
	for _, kind := range readRuleSteps {
		total += kind.weight
	}
	for index := range m.total {
		began := time.Now()
		if !m.heldStartStep() {
			draw := m.random.IntN(total)
			for _, kind := range readRuleSteps {
				if draw < kind.weight {
					kind.step(m)
					break
				}
				draw -= kind.weight
			}
		}
		m.settle()
		m.checkValues(index)
		m.checkHandBacks(index)
		m.checkReadsApart(index)
		m.checkIdleCursor(index)
		m.took = append(m.took, time.Since(began))
	}
	m.t.Logf("seed %d:\n%s", m.seed, m.stepList())
	m.finish()
}

func (m *readRuleModel) settle() {
	testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return m.rig.consumerInfo().NumPending == 0 })
	testwait.Until(m.t, "the rig to be quiet once the step's messages reached the intake", m.rig.quiet)
}

func (m *readRuleModel) commitStep() {
	d, s := m.setting, m.setting.store
	switch kind := m.random.IntN(10); {
	case kind < 6:
		events := m.commit(s, 1+m.random.IntN(3))
		m.record("%s commits %s and publishes it", d.name, span(s, events))
		m.publish(s, false, events...)
	case kind < 8 && m.random.IntN(3) == 0:
		events := m.commit(s, 2)
		m.record("%s commits %s and publishes a message of it whose seq its events do not reach", d.name, span(s, events))
		m.publishMalformed(s, events)
	case kind < 8:
		events := m.commit(s, 1+m.random.IntN(2))
		m.record("%s commits %s and drops its message: a gap the stream never holds", d.name, span(s, events))
	case kind < 9:
		schemaMoved := m.random.IntN(4) == 0
		event := m.boot(s, schemaMoved)
		m.record("%s boots %s under run r%d at %d, schema %d", d.name, s.name, s.run, s.seq, s.schema)
		m.publish(s, false, event)
	default:
		events := m.commit(s, 2+m.random.IntN(2))
		split := 1 + m.random.IntN(len(events)-1)
		m.record("%s commits %s and publishes it in two parts, %s and %s", d.name, span(s, events), span(s, events[:split]), span(s, events[split:]))
		m.publish(s, true, events[:split]...)
		m.publish(s, false, events[split:]...)
	}
}

func (m *readRuleModel) oldStoreStep() {
	d := m.old
	if d == nil || m.random.IntN(10) < 3 {
		if earlier := m.earlier(); earlier != nil {
			d = earlier
		}
	}
	if d == nil {
		m.foreignStep()
		return
	}
	s := d.store
	if m.random.IntN(5) == 0 {
		event := m.boot(s, false)
		m.record("%s, named before, boots %s under run r%d at %d", d.name, s.name, s.run, s.seq)
		m.publish(s, false, event)
		return
	}
	events := m.commit(s, 1+m.random.IntN(2))
	m.record("%s, named before, commits %s and publishes it", d.name, span(s, events))
	m.publish(s, false, events...)
}

func (m *readRuleModel) foreignStep() {
	f := m.foreignStore()
	if m.random.IntN(5) == 0 {
		event := m.boot(f, false)
		m.record("foreign store %s boots under run r%d at %d", f.name, f.run, f.seq)
		m.publish(f, false, event)
		return
	}
	events := m.commit(f, 1+m.random.IntN(2))
	m.record("foreign store %s commits %s and publishes it", f.name, span(f, events))
	m.publish(f, false, events...)
}

func (m *readRuleModel) burstStep() {
	trigger := m.random.IntN(4)
	past := 1 + m.random.IntN(4)
	left := time.Duration(2+m.random.IntN(8)) * time.Second
	withDropped := m.random.IntN(3) == 0
	held, how, fill := m.setting, "a message past a gap, the read due", stateMaxWaiting-1
	switch trigger {
	case 1:
		how = "the redelivery of a message past a gap that holds the owed read, which a take-over brings back once the read is due"
	case 2:
		how, fill = "a write of the same URL", stateMaxWaiting
	case 3:
		held = m.newDaemon(m.newStore(false, 3+m.random.IntN(18)))
		how, fill = fmt.Sprintf("a write naming another daemon %s in store %s at %d", held.name, held.store.name, held.store.seq), stateMaxWaiting
		withDropped = withDropped || m.random.IntN(2) == 0
	}
	var dropped *modelStore
	switch {
	case withDropped && trigger == 3:
		dropped = m.setting.store
	case withDropped:
		dropped = m.droppedStore()
	}
	line := fmt.Sprintf("burst: %s's answers are held, the read made at %s; %d messages fill the runner, then %d past the cap %s before the read's minute ends",
		held.name, how, fill, past, left)
	if dropped != nil {
		line += fmt.Sprintf(", the first of dropped store %s", dropped.name)
	}
	m.record("%s", line)

	release := held.fake.holds(m.t)
	before := held.fake.served()
	deferred, _ := m.rig.clock.deferrals()
	decided := func() bool {
		if held.fake.served() > before {
			return true
		}
		if calls, _ := m.rig.clock.deferrals(); calls > deferred {
			return true
		}
		c := cursorOf(m.t, m.rig.database, "INFRA")
		if c.readHolder == nil {
			return false
		}
		_, parked := m.rig.parked()[uint64(*c.readHolder)]
		return parked
	}
	switch trigger {
	case 0:
		s := m.setting.store
		m.rig.clock.advance(ReadRetryAfter + time.Second)
		m.commit(s, 1)
		m.publish(s, false, m.commit(s, 1)...)
	case 1:
		s := m.setting.store
		m.commit(s, 1)
		holder := m.rig.lastStreamSeq() + 1
		withheld := m.rig.withholdOf(holder)
		m.publish(s, false, m.commit(s, 1)...)
		testwait.Holds(3*time.Second, 20*time.Millisecond, func() bool {
			parked := m.rig.parked()
			if _, out := parked[holder]; out || held.fake.served() > before {
				return true
			}
			info := m.rig.consumerInfo()
			return info.NumPending == 0 && info.Delivered.Stream >= holder && info.NumAckPending == len(parked) && m.intakeIdle()
		})
		m.rig.clock.advance(ReadRetryAfter + time.Second)
		before = held.fake.served()
		m.rig.stop()
		withheld.release()
		m.startIntake()
	default:
		m.write(held)
	}
	testwait.Holds(3*time.Second, 20*time.Millisecond, decided)
	began := held.fake.served() > before
	s := m.setting.store
	for range fill {
		m.publish(s, false, m.commit(s, 1)...)
	}
	testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool {
		info := m.rig.consumerInfo()
		return info.NumPending == 0 && info.Delivered.Stream >= m.rig.storedSeq() &&
			(!began || !m.rig.intake.readsNow("INFRA") || info.NumAckPending >= stateMaxWaiting)
	})
	m.rig.clock.advance(ReadRetryAfter - left)
	for i := range past {
		store := s
		if i == 0 && dropped != nil {
			store = dropped
		}
		m.publish(store, false, m.commit(store, 1)...)
	}
	testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool { return m.rig.consumerInfo().NumPending == 0 })
	testwait.Until(m.t, "every message past the cap to be judged before the held answer goes", func() (string, bool) {
		return m.rig.judgedOrWaiting("INFRA")
	})
	release()
}

func (m *readRuleModel) outcomeStep() {
	d := m.setting
	switch kind := m.random.IntN(6); kind {
	case 0:
		m.record("%s answers its reads", d.name)
		d.reset()
	case 1:
		reads := 1 + m.random.IntN(3)
		m.record("%s refuses its next %d reads with 503", d.name, reads)
		d.reset()
		d.fake.refusesFor(reads, 503)
	case 2:
		m.record("%s refuses every read with 503 until it next commits", d.name)
		d.reset()
		d.fake.refuses(503)
	case 3:
		reads := 1 + m.random.IntN(2)
		m.record("%s stalls its next %d reads, each lasting RequestTimeout on the intake's clock", d.name, reads)
		generation := d.reset()
		var left atomic.Int64
		left.Store(int64(reads))
		d.fake.stalls(func() {
			m.rig.clock.advance(RequestTimeout)
			if left.Add(-1) <= 0 && d.generation.Load() == generation {
				d.fake.stalls(nil)
			}
		})
	case 4:
		late := time.Duration(10+m.random.IntN(41)) * time.Second
		m.record("%s answers its next read %s late on the intake's clock", d.name, late)
		generation := d.reset()
		d.fake.lagsNext(func() {
			if d.generation.Load() == generation {
				m.rig.clock.advance(late)
			}
		})
	default:
		reads := 1 + m.random.IntN(12)
		m.record("%s refuses its next %d reads with 503, each answered RequestTimeout late on the intake's clock", d.name, reads)
		m.refusesLate(d, reads)
	}
}

func (m *readRuleModel) refusesLate(d *modelDaemon, reads int) {
	generation := d.reset()
	d.fake.refusesFor(reads, 503)
	var left atomic.Int64
	left.Store(int64(reads))
	var lag func()
	lag = func() {
		if d.generation.Load() != generation {
			return
		}
		m.rig.clock.advance(RequestTimeout)
		if left.Add(-1) > 0 {
			d.fake.lagsNext(lag)
		}
	}
	d.fake.lagsNext(lag)
}

func (m *readRuleModel) stopsAnsweringStep() {
	d, s := m.setting, m.setting.store
	reads := 8 + m.random.IntN(7)
	m.record("%s stops answering: it refuses its next %d reads, each RequestTimeout late; the intake's clock moves on %s and %s commits %s, dropped, and %s, published",
		d.name, reads, ReadRetryAfter+time.Second, d.name, span(s, []map[string]any{{"seq": s.seq + 1}}), span(s, []map[string]any{{"seq": s.seq + 2}}))
	m.refusesLate(d, reads)
	before := d.fake.served()
	m.rig.clock.advance(ReadRetryAfter + time.Second)
	m.commit(s, 1)
	m.publish(s, false, m.commit(s, 1)...)
	budget := time.Duration(reads+2) * 1500 * time.Millisecond
	m.rig.runUntil(func() bool { return d.fake.served()-before >= reads }, budget, budget)
}

func (m *readRuleModel) writeStep() {
	var target *modelDaemon
	switch kind := m.random.IntN(4); kind {
	case 0:
		target = m.setting
		m.record("write of the same URL, %s's", target.name)
	case 2:
		target = m.newDaemon(m.setting.store)
		m.record("write naming another daemon %s that serves %s's store %s (the daemon moved)", target.name, m.setting.name, target.store.name)
	case 3:
		if target = m.earlier(); target != nil {
			m.record("write back to an earlier URL, %s's, serving %s at %d", target.name, target.store.name, target.store.seq)
			break
		}
		fallthrough
	default:
		target = m.newDaemon(m.newStore(false, 3+m.random.IntN(18)))
		m.record("write naming another daemon %s in store %s at %d", target.name, target.store.name, target.store.seq)
	}
	m.write(target)
}

func (m *readRuleModel) redeployStep() {
	d := m.setting
	var target *modelStore
	what := ""
	switch m.random.IntN(3) {
	case 0:
		if m.old != nil && m.old.store != d.store {
			target, what = m.old.store, fmt.Sprintf("the old store, %s's", m.old.name)
		}
	case 1:
		var candidates []*modelDaemon
		for _, earlier := range m.daemons {
			if earlier.named && earlier != d && earlier.store != d.store {
				candidates = append(candidates, earlier)
			}
		}
		if len(candidates) > 0 {
			earlier := candidates[m.random.IntN(len(candidates))]
			target, what = earlier.store, fmt.Sprintf("the store of earlier daemon %s", earlier.name)
		}
	}
	if target == nil {
		target, what = m.newStore(false, 3+m.random.IntN(18)), "a store of its own"
	}
	schemaMoved := m.random.IntN(4) == 0
	d.store = target
	event := m.boot(target, schemaMoved)
	m.behind[target] = true
	m.record("redeploy: %s's URL comes to serve %s, %s, with no write of the setting, and boots under run r%d at %d, schema %d",
		d.name, target.name, what, target.run, target.seq, target.schema)
	m.publish(target, false, event)
}

func (m *readRuleModel) takeOverStep() {
	m.record("take-over")
	m.rig.stop()
	m.startIntake()
}

func (m *readRuleModel) clockStep() {
	by := time.Duration(5+m.random.IntN(66)) * time.Second
	m.record("the intake's clock moves on %s", by)
	m.rig.clock.advance(by)
}

func (m *readRuleModel) heldStartStep() bool {
	if m.heldRandom == nil {
		return false
	}
	switch m.heldRandom.IntN(16) {
	case 0:
		m.heldStart("a third write of the same URL", false)
		m.write(m.setting)
	case 1:
		withheld := m.heldStart(fmt.Sprintf("the intake's clock moves on %s and a take-over", ReadRetryAfter+time.Second), true)
		m.rig.clock.advance(ReadRetryAfter + time.Second)
		m.rig.stop()
		withheld.release()
		m.startIntake()
	default:
		return false
	}
	return true
}

func (m *readRuleModel) heldStart(then string, withhold bool) *withheldHandBack {
	d, s := m.setting, m.setting.store
	m.record("held starting read: a write of the same URL, %s's, and a second once the intake is idle; %s commits %s and publishes it, which holds the starting read where the cursor follows no daemon and the read is not due; then %s",
		d.name, d.name, span(s, []map[string]any{{"seq": s.seq + 1}}), then)
	m.write(d)
	m.idleAfterWake()
	m.write(d)
	m.idleAfterWake()
	var withheld *withheldHandBack
	if withhold {
		withheld = m.rig.withholdOf(m.rig.lastStreamSeq() + 1)
	}
	m.publish(s, false, m.commit(s, 1)...)
	m.settle()
	return withheld
}

func (m *readRuleModel) idleAfterWake() {
	m.settle()
}

func (m *readRuleModel) finish() {
	d, s := m.setting, m.setting.store
	index := m.total
	m.record("end: %s answers its reads", d.name)
	d.reset()
	if s.published < s.seq {
		events := m.commit(s, 1)
		m.record("end: %s publishes %s, since no message carried its events after %d", d.name, span(s, events), s.published)
		m.publish(s, false, events...)
	}
	m.record("end: the intake's clock moves on %s", ReadRetryAfter+time.Second)
	m.rig.clock.advance(ReadRetryAfter + time.Second)
	ended := time.Now()
	m.awaitCaughtUp(index)
	caughtUp := time.Since(ended)
	last := m.rig.lastStreamSeq()
	if !m.rig.runUntil(m.rig.finishedThrough(last), readRuleSettle, readRuleSettle) {
		m.record("end: take-over, so each message handed back with a delay comes back at once")
		m.rig.stop()
		m.startIntake()
		if !m.rig.runUntil(m.rig.finishedThrough(last), readRuleFloor, readRuleFloor) {
			m.fail(index, 3, "%s after a take-over once INFRA caught up, the durable has not acknowledged every message through stream sequence %d: %+v; hand-backs by stream sequence %v",
				readRuleFloor, last, m.rig.consumerInfo(), m.rig.handBacksOf())
		}
	}
	mostHandBacks := 0
	for _, handBacks := range m.rig.handBacksOf() {
		mostHandBacks = max(mostHandBacks, handBacks)
	}
	m.t.Logf("seed %d: INFRA caught up %s after the inputs stopped, and the durable acknowledged its last message %s after that; %d whole reads, %d hand-backs, %d at the most of one message, %d released after %d",
		m.seed, caughtUp.Round(time.Millisecond), (time.Since(ended) - caughtUp).Round(time.Millisecond), len(m.reads(0)),
		len(m.rig.logRecords(heldLine)), mostHandBacks, len(m.rig.logRecords(releasedLine)), stateMaxHolds)
	m.checkValues(index)
	m.checkHandBacks(index)
	m.checkReadsApart(index)
}

func (m *readRuleModel) awaitCaughtUp(index int) {
	d, s := m.setting, m.setting.store
	nexts := 0
	for {
		if m.rig.runUntil(func() bool {
			c := cursorOf(m.t, m.rig.database, "INFRA")
			return c.stateID != nil && *c.stateID == s.id && c.lastSeq != nil && *c.lastSeq == int64(s.seq)
		}, readRuleCatchUp, readRuleCatchUp) {
			want, _ := json.Marshal(s.phase)
			if got := currentValues(m.t, m.rig.database, "INFRA")["INFRA-1/phase"]; got != string(want) {
				m.fail(index, 1, "INFRA's cursor reached %s's store %s at %d, and INFRA-1's phase is %s, want %s, the daemon's latest", d.name, s.name, s.seq, got, want)
			}
			return
		}
		c := cursorOf(m.t, m.rig.database, "INFRA")
		info := m.rig.consumerInfo()
		behind := fmt.Sprintf("INFRA's cursor is %s, behind %s's store %s (%s) at %d", c, d.name, s.name, s.id, s.seq)
		if len(m.rig.clock.Armed()) == 0 {
			if _, quiet := m.rig.quiet(); quiet {
				switch {
				case c.readOwed && c.readHolder == nil && nexts < 3 && m.failedReadUnheld():
					nexts++
					events := m.commit(s, 1)
					m.record("end: %s publishes %s, the project's next message, which the failed read that no message holds waits for", d.name, span(s, events))
					m.publish(s, false, events...)
					continue
				case !c.readOwed:
					m.fail(index, 2, "%s; it owes no read, and no message or read of INFRA is pending: nothing brings it up. INFRA's whole reads: %s", behind, m.readList())
				case c.readHolder != nil:
					m.fail(index, 2, "%s; it names the message at stream sequence %d as the owed read's holder, and no message of INFRA is pending: that holder never makes the read. INFRA's whole reads: %s",
						behind, *c.readHolder, m.readList())
				case c.readOwed && c.readHolder == nil && m.failedReadUnheld():
					m.fail(index, 2, "%s; it owes a read that no message holds, and its last read failed or a holder was released, but %d next messages of the daemon did not bring the cursor up. INFRA's whole reads: %s",
						behind, nexts, m.readList())
				default:
					m.fail(index, 2, "%s; it owes a read that no message holds, though its last read was good and no holder went back %d times. INFRA's whole reads: %s",
						behind, stateMaxHolds, m.readList())
				}
			}
		}
		m.fail(index, 2, "%s %s after the intake's clock moved past ReadRetryAfter; the durable is %+v. INFRA's whole reads: %s",
			behind, readRuleCatchUp, info, m.readList())
	}
}

func (m *readRuleModel) intakeIdle() bool {
	in := m.rig.intake
	if in.readsNow("INFRA") {
		return false
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return !in.waiting.calling["INFRA"] && in.waiting.projects["INFRA"] == 0
}

func (m *readRuleModel) checkIdleCursor(index int) {
	var floor uint64
	idle := func() bool {
		info := m.rig.consumerInfo()
		floor = info.AckFloor.Stream
		return info.NumPending == 0 && info.NumAckPending == 0 && m.intakeIdle()
	}
	if len(m.rig.parked()) > 0 {
		return
	}
	if !idle() {
		m.t.Fatalf("the rig was quiet with no message parked, and the intake is not idle since, though nothing moved its clock: %+v", m.rig.state())
	}
	seen := floor
	unmoved := func() {
		if !idle() || floor != seen {
			m.t.Fatalf("the rig was quiet with no message parked, and the intake is not idle, or the durable's ack floor moved from %d to %d, while INFRA's cursor was read, though nothing moved its clock: %+v",
				seen, floor, m.rig.state())
		}
	}
	c := cursorOf(m.t, m.rig.database, "INFRA")
	if c.readOwed {
		return
	}
	if c.stateID == nil {
		var stateURL string
		if err := m.rig.database.Pool.QueryRow(context.Background(),
			`select state_url from legion_event_cursors where project = 'INFRA'`).Scan(&stateURL); err != nil {
			m.t.Fatalf("read the URL INFRA's cursor follows: %v", err)
		}
		if stateURL != m.setting.fake.URL {
			return
		}
		unmoved()
		m.fail(index, 2, "the intake is idle, and INFRA's cursor is %s: it follows %s's URL, holds no store and owes no read, so no message of the daemon is applied and none calls for a read. INFRA's whole reads: %s",
			c, m.setting.name, m.readList())
	}
	if c.lastSeq == nil {
		return
	}
	for _, s := range m.stores {
		if s.id != *c.stateID || s.published <= int(*c.lastSeq) {
			continue
		}
		unmoved()
		m.fail(index, 2, "the intake is idle, and INFRA's cursor is %s: it owes no read, though the stream delivered %s's messages through %d, past the cursor. A project quiet from here stays behind. INFRA's whole reads: %s",
			c, s.name, s.published, m.readList())
	}
}

func (m *readRuleModel) failedReadUnheld() bool {
	released := false
	for line := range strings.Lines(m.rig.logs.String()) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		switch record["msg"] {
		case releasedLine:
			released = true
		case wholeReadLine:
			released = false
		}
	}
	reads := m.reads(0)
	return (len(reads) > 0 && !reads[len(reads)-1].ok) || released
}

func (m *readRuleModel) checkValues(index int) {
	rows, err := m.rig.database.Pool.Query(context.Background(), `
		select id, value::text from legion_observations
		where project = 'INFRA' and issue_key = 'INFRA-1' and field = $1 and id > $2 order by id
	`, FieldPhase, m.valuesRead)
	if err != nil {
		m.t.Fatalf("read the history of INFRA-1/%s: %v", FieldPhase, err)
	}
	type observation struct {
		id  int64
		raw string
	}
	observed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (observation, error) {
		var o observation
		return o, row.Scan(&o.id, &o.raw)
	})
	if err != nil {
		m.t.Fatalf("read the history of INFRA-1/%s: %v", FieldPhase, err)
	}
	for _, o := range observed {
		m.valuesRead = o.id
		raw := o.raw
		value := JSONString([]byte(raw))
		s, known := m.values[value]
		switch {
		case !known:
			m.fail(index, 1, "INFRA-1's phase took %s, a value no daemon committed; its history is %v", raw, history(m.t, m.rig.database, "INFRA", "INFRA-1", FieldPhase))
		case !m.behind[s]:
			m.fail(index, 1, "INFRA-1's phase took %s, an event of store %s, which no URL ever served behind INFRA's setting; its history is %v",
				raw, s.name, history(m.t, m.rig.database, "INFRA", "INFRA-1", FieldPhase))
		}
	}
}

func (m *readRuleModel) checkHandBacks(index int) {
	m.rig.drained("INFRA")
	m.rig.drained(crowdedKey("INFRA"))
	h := &m.handBacks
	added := m.rig.logs.String()[h.read:]
	added = added[:strings.LastIndexByte(added, '\n')+1]
	h.read += len(added)
	for line := range strings.Lines(added) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		switch record["msg"] {
		case heldLine:
			if count, _ := record["handBack"].(float64); count > stateMaxHolds {
				m.fail(index, 3, "hand-back %v exceeds %d: %s", count, stateMaxHolds, strings.TrimSpace(line))
			}
		case releasedLine:
			if count, _ := record["handBacks"].(float64); count > stateMaxHolds {
				m.fail(index, 3, "release after %v hand-backs exceeds %d: %s", count, stateMaxHolds, strings.TrimSpace(line))
			}
		}
	}
	for _, change := range m.holdDecisions() {
		h.change = change.id
		if change.owe {
			m.trace.mu.Lock()
			state := m.trace.conns[uint32(change.pid)]
			if m.trace.err != nil || state == nil || len(state.ready) == 0 {
				err := m.trace.err
				m.trace.mu.Unlock()
				m.fail(index, 3, "cannot pair cursor update %d on backend %d with a committed owe trace: %v", change.id, change.pid, err)
			}
			stmt := state.ready[0]
			state.ready = state.ready[1:]
			m.trace.mu.Unlock()
			if stmt.counted {
				want := 1
				if change.oldHolder == change.holder {
					want = change.oldHolds + 1
				}
				if change.holder == 0 || stmt.count != change.holds || change.holds != want || change.holds > stateMaxHolds {
					m.fail(index, 3, "owed hand-back count %d moved cursor from (%d,%d) to (%d,%d), want count %d",
						stmt.count, change.oldHolder, change.oldHolds, change.holder, change.holds, want)
				}
			}
		}
		if change.oldHolder != 0 && change.oldHolder != change.holder {
			h.ended[change.oldHolder] = change.holder != 0 || change.oldHolds >= stateMaxHolds ||
				change.goodRead || slices.Contains(change.released, change.oldHolder)
		}
		if change.holder != 0 && (change.oldHolder != change.holder || change.oldHolds != change.holds) {
			if before, held := h.last[change.holder]; held && change.holds <= before && !h.ended[change.holder] {
				m.fail(index, 3, "the cursor counted the hold of message %d as hand-back %d after %d without ending it",
					change.holder, change.holds, before)
			}
			h.last[change.holder], h.ended[change.holder] = change.holds, false
		}
		h.holder, h.holds = change.holder, change.holds
	}
	m.trace.mu.Lock()
	var pending int
	for _, state := range m.trace.conns {
		pending += len(state.ready) + len(state.pending)
	}
	traceErr := m.trace.err
	m.trace.mu.Unlock()
	if traceErr != nil || pending != 0 {
		m.fail(index, 3, "cannot account for %d owed statements in the trace: %v", pending, traceErr)
	}
}

type holdDecision struct {
	id, pid, oldHolder, holder int64
	oldHolds, holds            int
	owe, goodRead              bool
	released                   []int64
}

func (m *readRuleModel) holdDecisions() []holdDecision {
	rows, err := m.rig.database.Pool.Query(context.Background(), `
		select d.id, d.pid, coalesce(d.old_holder, 0), d.old_holds, coalesce(d.holder, 0), d.holds,
			d.is_owe, d.released, exists(select 1 from read_rule_good_reads r where r.xact = d.xact)
		from read_rule_decisions d where d.id > $1 order by d.id
	`, m.handBacks.change)
	if err != nil {
		m.t.Fatalf("read hold decisions: %v", err)
	}
	decisions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (holdDecision, error) {
		var d holdDecision
		return d, row.Scan(&d.id, &d.pid, &d.oldHolder, &d.oldHolds, &d.holder, &d.holds, &d.owe, &d.released, &d.goodRead)
	})
	if err != nil {
		m.t.Fatalf("read hold decisions: %v", err)
	}
	return decisions
}

type readRuleRead struct {
	id      int64
	reason  string
	ok      bool
	at      time.Time
	started *time.Time
}

func (r readRuleRead) String() string {
	started := "none"
	if r.started != nil {
		started = r.started.Format("15:04:05.000")
	}
	return fmt.Sprintf("{%d %s ok=%v started=%s at=%s}", r.id, r.reason, r.ok, started, r.at.Format("15:04:05.000"))
}

func (m *readRuleModel) reads(after int64) []readRuleRead {
	rows, err := m.rig.database.Pool.Query(context.Background(), `
		select r.id, r.reason, r.ok, r.read_at, s.started
		from legion_reads r
		left join lateral (select started from read_rule_read_starts where read_id = r.id order by id desc limit 1) s on true
		where r.project = 'INFRA' and r.kind = $1 and r.id > $2
		order by r.id
	`, readKindRead, after)
	if err != nil {
		m.t.Fatalf("read INFRA's whole reads: %v", err)
	}
	defer rows.Close()
	var reads []readRuleRead
	for rows.Next() {
		var read readRuleRead
		var reason *string
		if err := rows.Scan(&read.id, &reason, &read.ok, &read.at, &read.started); err != nil {
			m.t.Fatalf("scan INFRA's whole reads: %v", err)
		}
		if reason != nil {
			read.reason = *reason
		}
		reads = append(reads, read)
	}
	if err := rows.Err(); err != nil {
		m.t.Fatalf("read INFRA's whole reads: %v", err)
	}
	return reads
}

func (m *readRuleModel) readList() string {
	return fmt.Sprint(m.reads(0))
}

func (m *readRuleModel) checkReadsApart(index int) {
	var after int64
	if m.lastRead != nil {
		after = m.lastRead.id
	}
	for _, later := range m.reads(after) {
		earlier := m.lastRead
		m.lastRead = &later
		if earlier == nil {
			continue
		}
		if earlier.started == nil || later.started == nil {
			m.fail(index, 4, "whole read %v or %v records no start; INFRA's whole reads: %v", *earlier, later, m.reads(0))
		}
		if apart := later.started.Sub(*earlier.started); apart < ReadRetryAfter {
			m.fail(index, 4, "whole read %v started %s after %v, want at least %s; INFRA's whole reads: %v", later, apart, *earlier, ReadRetryAfter, m.reads(0))
		}
	}
}

func (m *readRuleModel) fail(index, invariant int, format string, args ...any) {
	m.t.Helper()
	m.failed = true
	m.t.Fatalf("seed %d, step %d of %d: invariant %d (%s) fails: %s\nreproduce it alone with %s\n%s\nthe intake's log:\n%s",
		m.seed, index, m.total, invariant, readRuleInvariants[invariant], fmt.Sprintf(format, args...), m.alone(), m.stepList(), m.logDigest())
}

func (m *readRuleModel) alone() string {
	if m.heldRandom != nil {
		return fmt.Sprintf("LEGION_READ_RULE_SEED=%d LEGION_READ_RULE_STEPS=%d", m.seed, m.total)
	}
	return fmt.Sprintf("-run '^%s$' with LEGION_READ_RULE_STEPS=%d and neither LEGION_READ_RULE_SEED nor LEGION_READ_RULE_SEEDS set",
		m.t.Name(), m.total)
}

func (m *readRuleModel) stepList() string {
	var list strings.Builder
	list.WriteString("steps:")
	for index, step := range m.steps {
		fmt.Fprintf(&list, "\n  %d: %s", index, step)
		if index < len(m.took) {
			fmt.Fprintf(&list, " [%s]", m.took[index].Round(10*time.Millisecond))
		}
	}
	return list.String()
}

func (m *readRuleModel) logDigest() string {
	var digest strings.Builder
	for line := range strings.Lines(m.rig.logs.String()) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		delete(record, "time")
		delete(record, "level")
		message, _ := record["msg"].(string)
		delete(record, "msg")
		encoded, _ := json.Marshal(record)
		fmt.Fprintf(&digest, "  %s %s\n", strings.TrimPrefix(message, "legion intake: "), encoded)
	}
	return digest.String()
}

// TestARefusedHandBackCannotPayForARepeatedCount holds the oracle to a refused decision,
// followed by a new hold and a defective redelivery that repeats its count.
func TestARefusedHandBackCannotPayForARepeatedCount(t *testing.T) {
	const child = "LEGION_HOLD_TRACE_CHILD"
	if os.Getenv(child) != "1" {
		out, stderr, err := testwait.RunChild(t, os.Args[0], 2*time.Minute,
			"^TestARefusedHandBackCannotPayForARepeatedCount$", child+"=1")
		if err == nil || !strings.Contains(out, "owed hand-back count 1 moved cursor from (42,1) to (42,1)") {
			t.Fatalf("child did not reject the repeated count: %v\n%s\n%s", err, out, stderr)
		}
		return
	}
	m := newReadRuleModel(t, readRuleRow{steps: 1})
	m.settle()
	back := readAnswer{back: time.Second, hold: true, holds: 1}
	if err := owe(t.Context(), m.tracePool, "INFRA", back, 42); err != nil {
		t.Fatal(err)
	}
	tx, err := m.rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := resetCursor(t.Context(), tx, "INFRA", m.setting.fake.URL, "https://another-daemon.invalid"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := owe(t.Context(), m.tracePool, "INFRA", back, 42); err != nil {
		t.Fatal(err)
	}
	back.hold = false
	if err := owe(t.Context(), m.tracePool, "INFRA", back, 42); err != nil {
		t.Fatal(err)
	}
	m.checkHandBacks(0)
	t.Fatal("the oracle accepted the repeated hand-back")
}

type ambiguousCommitTrace struct {
	trace    *holdDecisionTrace
	armed    atomic.Bool
	injected atomic.Bool
}

func (tr *ambiguousCommitTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return tr.trace.TraceQueryStart(ctx, conn, data)
}

func (tr *ambiguousCommitTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	stmt, ok := ctx.Value(holdTraceKey{}).(holdTraceStatement)
	if ok && stmt.kind == "commit" && data.Err == nil && tr.armed.CompareAndSwap(true, false) {
		tr.injected.Store(true)
		data.Err = fmt.Errorf("injected loss of COMMIT answer")
	}
	tr.trace.TraceQueryEnd(ctx, conn, data)
}

func TestHoldDecisionTraceRefusesAnAmbiguousCommit(t *testing.T) {
	t.Parallel()
	m := newReadRuleModel(t, readRuleRow{steps: 1})
	m.settle()
	m.checkHandBacks(0)

	injection := &ambiguousCommitTrace{trace: m.trace}
	pool := storetest.Traced(t, m.rig.database.Pool, injection, nil)
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	pid := conn.Conn().PgConn().PID()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := owe(t.Context(), tx, "INFRA", readAnswer{back: time.Second, hold: true, holds: 1}, 42); err != nil {
		t.Fatal(err)
	}
	injection.armed.Store(true)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !injection.injected.Load() {
		t.Fatal("the COMMIT did not reach the injected query-end callback")
	}
	var committed int
	if err := m.rig.database.Pool.QueryRow(t.Context(),
		`select count(*) from read_rule_decisions where pid = $1 and is_owe`, pid).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	if committed != 1 {
		t.Fatalf("the database recorded %d owed updates, want one committed before the simulated lost answer", committed)
	}
	m.trace.mu.Lock()
	traceErr := m.trace.err
	state := m.trace.conns[pid]
	var ready int
	if state != nil {
		ready = len(state.ready)
	}
	m.trace.mu.Unlock()
	if traceErr == nil || !strings.Contains(traceErr.Error(), "cannot pair decisions after commit: injected loss of COMMIT answer") || ready != 0 {
		t.Fatalf("after the ambiguous COMMIT the tracer reports %v and %d ready decisions, want a pairing error and none ready", traceErr, ready)
	}
}
