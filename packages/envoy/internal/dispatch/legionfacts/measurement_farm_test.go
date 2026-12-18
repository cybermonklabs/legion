//go:build farm

package legionfacts

// The base timing checkout copies admission_page_timing_farm_test.go,
// measurement_farm_test.go, statement_tracer_test.go, pass_reads_bound_test.go and
// session_issues_oracle_test.go, and changes no production file. LEGIONFACTS_FARM_BASELINE=1
// (farmBaselineEnv) permits the base's missing pass lines and records, rather than
// enforces, its time and read bounds. Counts and all measurement plumbing remain mandatory
// there. A build that writes pass lines is no base, and fails under it (logPassLines), so
// the head never runs with those relaxations.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// farmBaselineEnv is the variable that, set to 1, runs these files in the base's mode, the
// header's relaxations of the base alone.
const farmBaselineEnv = "LEGIONFACTS_FARM_BASELINE"

// farmClockEnv names the measurement clock, an RFC 3339 moment, that both builds of a paired
// measurement take, so main's arm and the head's write the same inputs at the same moments and run
// each pass at the same clock (TestTheWarmPassReadsOnTheSeededDatabase). The pair chooses it once,
// before either arm runs. Unset, a measurement takes the clock of its own start.
const farmClockEnv = "LEGIONFACTS_FARM_CLOCK"

// farmCleanupBound is the deadline of each step of the measurement's cleanup on its own, so one
// step's time never shortens the next's. The restore removes this test's observations and
// rewrites every row of the snapshot's tables, thousands of issue_facts rows on the scale-1 seed,
// each of which queues a pending delivery change through its table's triggers; the drain then
// moves those changes into the change log a batch per transaction, and has more of them to move
// where a timed pass rewrote every facts row. The cleanup logs each step's time; this bound is
// for a Postgres that hangs, far inside the measurement Job's go test -timeout.
const farmCleanupBound = 5 * time.Minute

// farmMeasurement owns the disposable seed's consumer and the connection whose temporary
// tables keep snapshots. The consumer never uses that connection, so snapshot work is
// outside its timings and does not occupy a connection of its pool.
type farmMeasurement struct {
	run       *consumer
	plans     *benchtime.Runner
	snapshots *store.Store
	tracer    *timedTracer
	baseline  bool
	appended  []int64
}

func openFarmMeasurement(t *testing.T) *farmMeasurement {
	t.Helper()
	url := os.Getenv(benchtime.DatabaseURLEnv)
	return openFarmMeasurementOn(t, url, benchtime.Open(t, url))
}

// openFarmMeasurementOn is openFarmMeasurement with the plan runner given, nil for a measurement
// that explains no statement and so needs none of the subjects a runner binds (benchtime.Open),
// as one that reads pg_stat_statements alone (TestTheWarmPassReadsOnTheSeededDatabase).
func openFarmMeasurementOn(t *testing.T, url string, plans *benchtime.Runner) *farmMeasurement {
	t.Helper()
	if url == "" {
		t.Skip(benchtime.DatabaseURLEnv + " must name the seeded measurement database (cmd/dispatch-seed); CI leaves it unset")
	}
	database := benchtime.OpenStore(t, url)
	var project string
	var floor time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select project_key from issues group by project_key order by count(*) desc, project_key limit 1`).Scan(&project); err != nil {
		t.Fatalf("read the seed's largest project: %v", err)
	}
	if err := database.Pool.QueryRow(t.Context(), `
		select greatest(clock_timestamp(),
			(select max(observed_at) + interval '1 second' from legion_observations),
			(select max(created_at) + interval '1 second' from events))`).Scan(&floor); err != nil {
		t.Fatalf("read the measurement clock after the seed's inputs: %v", err)
	}
	now, clockFrom := floor, "the database's clock at this measurement's start"
	if given := os.Getenv(farmClockEnv); given != "" {
		parsed, err := time.Parse(time.RFC3339Nano, given)
		if err != nil {
			t.Fatalf("%s=%q is no RFC 3339 moment: %v", farmClockEnv, given, err)
		}
		if parsed.Before(floor) {
			t.Fatalf("%s=%s is before %s, the later of the database's clock and the seed's newest input, so a pass at it would read inputs from its future",
				farmClockEnv, given, floor.Format(time.RFC3339Nano))
		}
		now, clockFrom = parsed.UTC(), farmClockEnv
	}
	m := &farmMeasurement{
		run: startConsumer(history{database: database, fixture: legiontest.Fixture{Project: project}, now: now},
			"legionfacts-farm-measurement", now),
		plans: plans, snapshots: storetest.SingleConnection(t, database), baseline: os.Getenv(farmBaselineEnv) == "1",
		tracer: &timedTracer{},
	}
	m.run.deps.Pool = storetest.Traced(t, database.Pool, m.tracer, nil)
	tables := []string{"issue_facts", "issue_filings", "issue_facts_computed", "issue_facts_cursor", "legion_current"}
	m.snapshot(t, "original", tables)
	t.Cleanup(func() {
		restoring, cancelRestore := context.WithTimeout(context.Background(), farmCleanupBound)
		defer cancelRestore()
		if _, err := database.Pool.Exec(restoring, `delete from legion_observations where id = any($1)`, m.appended); err != nil {
			t.Errorf("remove this test's observations: %v", err)
		}
		started := time.Now()
		m.restore(t, restoring, "original", tables)
		t.Logf("cleanup restore: elapsed=%s", time.Since(started))
		draining, cancelDrain := context.WithTimeout(context.Background(), farmCleanupBound)
		defer cancelDrain()
		started = time.Now()
		moved, err := delivery.DrainPending(draining, database.Pool)
		t.Logf("cleanup drain: elapsed=%s moved=%d error=%v", time.Since(started), moved, err)
		if err != nil {
			t.Errorf("drain the restored snapshot's changes: %v", err)
		}
	})
	t.Logf("largest seed project=%s measurement_clock=%s clock_from=%s baseline=%t", project, now.Format(time.RFC3339Nano), clockFrom, m.baseline)
	return m
}

// snapshot copies only mutable derived state, not the seed's history. Names are this
// file's constants, never input, and each test's tables live on its own connection.
func (m *farmMeasurement) snapshot(t *testing.T, name string, tables []string) {
	t.Helper()
	for _, table := range tables {
		if _, err := m.snapshots.Pool.Exec(t.Context(), "create temp table "+name+"_"+table+" as table "+table); err != nil {
			t.Fatalf("snapshot %s: %v", table, err)
		}
	}
}

func (m *farmMeasurement) restore(t *testing.T, ctx context.Context, name string, tables []string) {
	t.Helper()
	tx, err := m.snapshots.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin restoring %s: %v", name, err)
	}
	defer tx.Rollback(ctx)
	for _, table := range tables {
		if _, err := tx.Exec(ctx, "delete from "+table); err != nil {
			t.Fatalf("clear %s before restoring %s: %v", table, name, err)
		}
		if _, err := tx.Exec(ctx, "insert into "+table+" select * from pg_temp."+name+"_"+table); err != nil {
			t.Fatalf("restore %s from %s: %v", table, name, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit restoring %s: %v", name, err)
	}
}

// catchUp leaves every feed at its actual head and stamps this build without changing
// computed_at. A timed pass must leave that whole-read timestamp unchanged too.
func (m *farmMeasurement) catchUp(t *testing.T) {
	t.Helper()
	run := m.run
	if _, err := delivery.DrainPending(t.Context(), run.database.Pool); err != nil {
		t.Fatalf("drain setup changes: %v", err)
	}
	safe, err := run.deps.Horizon.Await(t.Context())
	if err != nil {
		t.Fatalf("await the seed's event horizon: %v", err)
	}
	head, err := readFeedHeads(t.Context(), run.database.Pool, safe, run.at)
	if err != nil {
		t.Fatal(err)
	}
	if newest := run.head(t, `select coalesce(max(id), 0) from events`); safe != newest {
		t.Fatalf("the settled event horizon is %d, not the head %d", safe, newest)
	}
	tx, err := run.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `update issue_facts_computed set computed_build = $1`, run.deps.Build); err != nil {
		t.Fatalf("stamp this measurement's build: %v", err)
	}
	if err := advanceCursors(t.Context(), tx, feedCursors{
		events:       head.events.position,
		observations: observationCursor{through: head.observations.position, ahead: head.observations.position, aheadAt: run.at, stamped: run.at},
		changes:      delivery.ChangeCursor{Seq: head.changes.position, At: head.changes.at, ReadAt: run.at},
	}, run.at); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (m *farmMeasurement) observe(t *testing.T, issue, field string, value []byte) {
	t.Helper()
	var id int64
	batch := &pgx.Batch{}
	var locks advisorystore.Batch
	legion.QueueLockObservations(batch, &locks)
	batch.Queue(`
		insert into legion_observations (project, issue_key, field, value, observed_at)
		values ($1, $2, $3, $4::jsonb, $5) returning id`, m.run.fixture.Project, issue, field, string(value), m.run.at).
		QueryRow(func(row pgx.Row) error { return row.Scan(&id) })
	if err := pgx.BeginFunc(t.Context(), m.run.database.Pool, func(tx pgx.Tx) error {
		return locks.Send(t.Context(), tx, batch).Close()
	}); err != nil {
		t.Fatalf("append the %s observation: %v", field, err)
	}
	m.appended = append(m.appended, id)
}

// moveAdmission changes Waiting or Blocked, the fields blockMoved actually reads.
// Alternating them also makes every restored run read a genuinely new move.
func (m *farmMeasurement) moveAdmission(t *testing.T) {
	t.Helper()
	var before []byte
	if err := m.run.database.Pool.QueryRow(t.Context(), `
		select value from legion_current where project = $1 and issue_key = $2 and field = $3`,
		m.run.fixture.Project, legion.AdmissionKey, legion.FieldAdmission).Scan(&before); err != nil {
		t.Fatalf("read the current admission block: %v", err)
	}
	block := legion.AdmissionOf(before)
	if block == nil {
		t.Fatal("the seed has no admission block")
	}
	var issue, blocker string
	if err := m.run.database.Pool.QueryRow(t.Context(), `
		select issue_key from issue_facts where project_key = $1 and closed_at is null order by issue_key limit 1`,
		m.run.fixture.Project).Scan(&issue); err != nil {
		t.Fatal(err)
	}
	if err := m.run.database.Pool.QueryRow(t.Context(), `
		select issue_key from issue_facts where project_key = $1 and issue_key <> $2 order by issue_key limit 1`,
		m.run.fixture.Project, issue).Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(block.Waiting, issue) {
		block.Waiting = nil
		block.Blocked = []legion.BlockedIssue{{Issue: issue, BlockedBy: []string{blocker}}}
	} else {
		block.Waiting, block.Blocked = []string{issue}, nil
	}
	after, err := json.Marshal(block)
	if err != nil {
		t.Fatal(err)
	}
	if !blockMoved(before, after) {
		t.Fatal("the measurement's admission observation did not change Waiting/Blocked")
	}
	m.observe(t, legion.AdmissionKey, legion.FieldAdmission, after)
}

// measuredPass times pass itself, including its writes and pending-change drain.
// Horizon setup, tracing-pool opening, snapshots and EXPLAIN are outside that interval.
func (m *farmMeasurement) measuredPass(t *testing.T, name string, wantEvents int) (tracedPage, time.Duration) {
	t.Helper()
	before := len(m.tracer.Statements())
	logs := &logtest.Buffer{}
	restore := logtest.Swap(t, slog.NewJSONHandler(logs, nil))
	defer restore()
	started := time.Now()
	changed, held, err := pass(t.Context(), m.run.deps, m.run.sched)
	elapsed := time.Since(started)
	restore()
	page := tracedPage{name: name, statements: m.tracer.Statements()[before:]}
	t.Logf("%s: elapsed=%s changed=%d statements=%d held=%t error=%v", name, elapsed, len(changed), len(page.statements), held, err)
	if err != nil || held {
		t.Errorf("%s: the complete pass returned held=%t error=%v", name, held, err)
	}
	m.logPassLines(t, name, logs.String(), wantEvents)
	return page, elapsed
}

// logPassLines reads portable JSON, not head-only passLine/pageLine types, so this
// file runs unchanged on the frozen base. Absence is allowed only in baseline mode.
func (m *farmMeasurement) logPassLines(t *testing.T, name, written string, wantEvents int) {
	t.Helper()
	var starts, ends []map[string]any
	for _, line := range logtest.JSONLines(t, written) {
		switch line["msg"] {
		case "dispatch: Legion facts pass started":
			starts = append(starts, line)
		case "dispatch: Legion facts pass":
			ends = append(ends, line)
		default:
			t.Logf("%s other log: %v", name, line)
		}
	}
	t.Logf("%s captured log:\n%s", name, written)
	if m.baseline {
		if len(starts) == 0 && len(ends) == 0 {
			t.Logf("%s: %s=1 permits absent pass lines: fa1a7917 predates them", name, farmBaselineEnv)
			return
		}
		t.Errorf("%s: %s=1 is the base's mode, and this build wrote %d start and %d end lines, which fa1a7917 predates: a head runs without it, under every bound",
			name, farmBaselineEnv, len(starts), len(ends))
	}
	if len(starts) != 1 || len(ends) != 1 {
		t.Errorf("%s: got %d start lines and %d end lines, want one each", name, len(starts), len(ends))
		return
	}
	if starts[0]["started"] == nil || starts[0]["started"] != ends[0]["started"] {
		t.Errorf("%s: pass lines do not carry the same started: %v / %v", name, starts[0], ends[0])
	}
	for _, field := range []string{"started", "took", "failed", "events", "max_event_age", "events_cursor"} {
		if _, ok := ends[0][field]; !ok {
			t.Errorf("%s: end line lacks %s: %v", name, field, ends[0])
		}
	}
	if ends[0]["failed"] != false || ends[0]["events"] != float64(wantEvents) {
		t.Errorf("%s: end line failed/events = %v/%v, want false/%d", name, ends[0]["failed"], ends[0]["events"], wantEvents)
	}
	if wantEvents == 0 && ends[0]["max_event_age"] != float64(0) {
		t.Errorf("%s: an observation-only pass has max_event_age=%v, want 0", name, ends[0]["max_event_age"])
	}
	if took, ok := ends[0]["took"].(float64); !ok || took <= 0 {
		t.Errorf("%s: end line has no positive took: %v", name, ends[0])
	}
	if cursor := m.run.head(t, `select coalesce(max(id), 0) from events`); ends[0]["events_cursor"] != float64(cursor) {
		t.Errorf("%s: end line's events_cursor=%v, want the settled head %d", name, ends[0]["events_cursor"], cursor)
	}
}

// logFarmPlan keeps the entire JSON plan beside its outline, top-node buffers,
// answer size, per-relation row reads and independently counted bound.
func logFarmPlan(t *testing.T, label string, plan json.RawMessage, bound rowsBound) {
	t.Helper()
	t.Logf("%s full JSON plan:\n%s", label, plan)
	explaintest.LogPlan(t, label, plan)
	nodes := explaintest.Nodes(t, plan)
	t.Logf("%s answer_rows=%.0f", label, nodes[0].Rows*nodes[0].Loops)
	read, _ := rowsRead(t, plan)
	for _, table := range slices.Sorted(maps.Keys(read)) {
		t.Logf("%s relation=%s rows_read=%.2f bound=%.0f (%s)", label, table, read[table], bound[table].rows, bound[table].of)
	}
}

func farmOverreads(t *testing.T, plans []json.RawMessage, bound rowsBound) bool {
	t.Helper()
	read, slack := planReads(t, plans)
	for _, table := range growingTables {
		if read[table] > bound[table].rows+slack[table] {
			return true
		}
	}
	return false
}

// logFarmReads uses the union of all read-query intervals, not their sum: overlapping
// queries count once. Rest includes writes/drain, Go work and time with no read in flight.
func logFarmReads(t *testing.T, page tracedPage, elapsed time.Duration) {
	t.Helper()
	var reads []timedStatement
	for _, statement := range page.statements {
		text := strings.ToLower(strings.TrimSpace(statement.SQL))
		if !strings.HasPrefix(text, "select") && !strings.HasPrefix(text, "with") {
			continue
		}
		// The drain's SELECT and the stale-row writes' WITH statements mutate
		// state. Keep their time in rest-of-pass, not in the read interval union.
		if compact := compactSQL(statement.SQL); strings.Contains(compact, "delivery_changes_drain(") ||
			strings.Contains(compact, "pg_advisory_xact_lock(") ||
			strings.Contains(compact, "deletefrom") || strings.Contains(compact, "insertinto") {
			continue
		}
		t.Logf("%s read: start=%s end=%s took=%s args=%v SQL=%s", page.name,
			statement.Start.Format(time.RFC3339Nano), statement.End.Format(time.RFC3339Nano), statement.Took(), statement.Args, statement.SQL)
		if statement.End.IsZero() || statement.Err != nil {
			t.Errorf("%s: incomplete or failed read: %s: %v", page.name, statement.SQL, statement.Err)
			continue
		}
		reads = append(reads, statement)
	}
	slices.SortFunc(reads, func(a, b timedStatement) int { return a.Start.Compare(b.Start) })
	var union time.Duration
	var through time.Time
	for _, read := range reads {
		from := read.Start
		if through.After(from) {
			from = through
		}
		if read.End.After(from) {
			union += read.End.Sub(from)
		}
		if read.End.After(through) {
			through = read.End
		}
	}
	t.Logf("%s: read_interval_union=%s rest_of_pass=%s elapsed=%s; overlapping read intervals count once, rest includes writes/drain and Go",
		page.name, union, elapsed-union, elapsed)
	if union > elapsed {
		t.Errorf("%s: read interval union %s exceeds complete pass %s", page.name, union, elapsed)
	}
}

// filedFarmPlans explains the admission pass's actual filed-key reads on the base's
// index setup (events_issue_created_by_session, events_session_issue_created and
// issue_sessions_session dropped in a rolled-back transaction, explainControl) and the
// running checkout's setup.
func (m *farmMeasurement) filedFarmPlans(t *testing.T, page tracedPage) {
	t.Helper()
	read := readNamed(t, boundedReads(m.run.database.Pool), "readFiledIssues")
	sent := sentRead(page, read)
	if len(sent) == 0 {
		t.Error("the admission pass sent no readFiledIssues")
		return
	}
	bound := read.bound(t, page, sent)
	for _, mode := range planModes {
		t.Run("readFiledIssues "+mode.name, func(t *testing.T) {
			explain := &explainer{t: t, ownSettings: true}
			var head []json.RawMessage
			for i, statement := range sent {
				label := fmt.Sprintf("%s readFiledIssues running checkout %s statement %d", page.name, mode.name, i+1)
				plan := explain.explain(mode, m.run.database.Pool, m.plans.Conn(), statement.SQL, statement.Args)
				logFarmPlan(t, label, plan, bound)
				head = append(head, plan)
			}
			if !m.baseline {
				requireWithinBound(t, read.name, page.name+" "+mode.name, head, bound)
			}
			var base []json.RawMessage
			for _, control := range read.controls(t, page, sent) {
				plan := explainControl(t, explain, m.run.database.Pool, m.plans.Conn(), mode, control)
				logFarmPlan(t, "readFiledIssues frozen base "+mode.name+" (events_issue_created_by_session, events_session_issue_created and issue_sessions_session dropped in a rolled-back transaction)", plan, bound)
				base = append(base, plan)
			}
			if !farmOverreads(t, base, bound) {
				t.Error("base readFiledIssues did not demonstrate events overread with its original indexes")
			}
		})
	}
}
