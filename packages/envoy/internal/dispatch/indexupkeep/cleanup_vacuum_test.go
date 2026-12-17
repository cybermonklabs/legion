package indexupkeep

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/namedtables"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/vacuumreport"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// passingGauge is a fixed gauge's file that every guard of a cleanup vacuum admits: 90 GiB free of
// 100 and 1.6 of 16 cores busy, a minute ago.
const passingGauge = `{"quota_bytes":107374182400,"used_bytes":10737418240,"current_cores":16,
	"samples":[{"age":"1m","utilization":0.1,"reserved_cores":16}]}`

// harness is one test's database, its fixed gauge's file, the log the Upkeep writes, and the
// Upkeep New built over them.
type harness struct {
	t      *testing.T
	ctx    context.Context
	db     *store.Store
	gauge  string
	logs   *logtest.Buffer
	upkeep *Upkeep
}

// newHarness builds an Upkeep with config over a database of its own and a fixed gauge whose file
// reads passingGauge.
func newHarness(t *testing.T, config Config) *harness {
	t.Helper()
	h := &harness{t: t, ctx: testwait.Context(t), db: storetest.Open(t), gauge: filepath.Join(t.TempDir(), "gauge.json"), logs: &logtest.Buffer{}}
	h.writeGauge(passingGauge)
	h.upkeep = h.build(dbgauge.Fixed{Path: h.gauge}, config)
	return h
}

// build is New over h's database and log with gauge and config.
func (h *harness) build(gauge dbgauge.Gauge, config Config) *Upkeep {
	h.t.Helper()
	upkeep, err := New(Options{Store: h.db, Gauge: gauge, GaugeConfig: "fixed:" + h.gauge, Config: config, Logger: slog.New(slog.NewTextHandler(h.logs, nil))})
	if err != nil {
		h.t.Fatalf("New = %v", err)
	}
	return upkeep
}

func (h *harness) writeGauge(body string) {
	h.t.Helper()
	if err := os.WriteFile(h.gauge, []byte(body), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) exec(sql string, args ...any) {
	h.t.Helper()
	if _, err := h.db.Pool.Exec(h.ctx, sql, args...); err != nil {
		h.t.Fatalf("%s: %v", sql, err)
	}
}

// table creates public.<name> with a primary key, rows, and dead rows a vacuum has work on.
func (h *harness) table(name string) {
	h.t.Helper()
	ident := pgx.Identifier{name}.Sanitize()
	h.exec(`create table ` + ident + ` (id int primary key, body text) with (autovacuum_enabled = false)`)
	h.exec(`insert into ` + ident + ` select g, md5(g::text) from generate_series(1, 500) g`)
	h.exec(`delete from ` + ident + ` where id % 5 = 0`)
}

// connect opens a connection of the test's own to h's database, closed when the test ends.
func (h *harness) connect() *pgx.Conn {
	h.t.Helper()
	conn, err := pgx.ConnectConfig(h.ctx, h.db.Pool.Config().ConnConfig)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

// slow takes SHARE UPDATE EXCLUSIVE on public.<name> in a transaction of its own, which a VACUUM of
// the table waits behind, and answers the release, which ends that transaction.
func (h *harness) slow(name string) (release func()) {
	h.t.Helper()
	holder := h.connect()
	tx, err := holder.Begin(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := tx.Exec(h.ctx, `lock table `+pgx.Identifier{name}.Sanitize()+` in share update exclusive mode`); err != nil {
		h.t.Fatal(err)
	}
	return func() { tx.Rollback(context.Background()) }
}

// called is what one CleanupVacuum call answered.
type called struct {
	result CleanupResult
	err    error
}

// call runs one CleanupVacuum of public.<name> and fails the test on an error.
func (h *harness) call(name string) CleanupResult {
	h.t.Helper()
	result, err := h.upkeep.CleanupVacuum(h.ctx, "public."+name)
	if err != nil {
		h.t.Fatalf("CleanupVacuum(public.%s) = %v, want a result", name, err)
	}
	return result
}

// waitingCall starts a CleanupVacuum of public.<name> on ctx, which a holder of the table's lock
// slows, and answers its backend's pid, once that backend waits for the table's lock, and the
// channel its answer comes on. A call that answers before its VACUUM waits, as one that sent no
// VACUUM does, fails the test at once with its answer: the holder keeps any VACUUM of the table
// waiting, so an answer first means no VACUUM was sent behind it.
func (h *harness) waitingCall(ctx context.Context, name string) (uint32, <-chan called) {
	h.t.Helper()
	done := make(chan called, 1)
	go func() {
		result, err := h.upkeep.CleanupVacuum(ctx, "public."+name)
		done <- called{result, err}
	}()
	pid := testwait.Until(h.t, "the call's VACUUM waiting for the lock of "+name, func() (uint32, bool) {
		var pid uint32
		err := h.db.Pool.QueryRow(h.ctx, `select a.pid from pg_stat_activity a join pg_locks l on l.pid = a.pid
			where a.datname = current_database() and a.application_name = $1 and not l.granted
			  and l.relation = $2::regclass`, store.MaintenanceCleanupApplication, "public."+name).Scan(&pid)
		if err != nil {
			select {
			case answer := <-done:
				h.t.Fatalf("the call on %s answered %+v, %v before its VACUUM waited behind the table's holder", name, answer.result, answer.err)
			default:
			}
		}
		return pid, err == nil
	})
	return pid, done
}

// runs counts h's rows of index_upkeep_runs.
func (h *harness) runs() int {
	h.t.Helper()
	var n int
	if err := h.db.Pool.QueryRow(h.ctx, `select count(*) from index_upkeep_runs`).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// lastRun reads the outcome and error of the newest row of index_upkeep_runs ("" for null).
func (h *harness) lastRun() (outcome, errText string) {
	h.t.Helper()
	if err := h.db.Pool.QueryRow(h.ctx, `select coalesce(outcome, ''), coalesce(error, '') from index_upkeep_runs order by id desc limit 1`).Scan(&outcome, &errText); err != nil {
		h.t.Fatal(err)
	}
	return outcome, errText
}

// keyHolders counts the backends that hold the maintenance key in h's database. An advisory key
// is a database's own, so the tests beside this one, each on a database of its own, hold theirs
// apart from it.
func (h *harness) keyHolders() int {
	h.t.Helper()
	var n int
	if err := h.db.Pool.QueryRow(h.ctx, `select count(*) from pg_locks where locktype = 'advisory' and classid = $1
		and objid = 0 and objsubid = 2 and granted
		and database = (select oid from pg_database where datname = current_database())`, uint32(KeyNamespace)).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// vacuumCount reads public.<name>'s vacuum_count.
func (h *harness) vacuumCount(name string) int64 {
	h.t.Helper()
	var n int64
	if err := h.db.Pool.QueryRow(h.ctx, `select vacuum_count from pg_stat_user_tables where relid = $1::regclass`, "public."+name).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// nextXID reads pg_snapshot_xmax(pg_current_snapshot()) on a pooled connection.
func (h *harness) nextXID() uint64 {
	h.t.Helper()
	var text string
	if err := h.db.Pool.QueryRow(h.ctx, `select pg_snapshot_xmax(pg_current_snapshot())::text`).Scan(&text); err != nil {
		h.t.Fatal(err)
	}
	next, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		h.t.Fatal(err)
	}
	return next
}

// heapReport is the heap's summary among a call's reports, "" where none is.
func (h *harness) heapReport(result CleanupResult, name string) string {
	h.t.Helper()
	var database string
	if err := h.db.Pool.QueryRow(h.ctx, `select current_database()`).Scan(&database); err != nil {
		h.t.Fatal(err)
	}
	for _, report := range result.Reports {
		if strings.HasPrefix(report, `finished vacuuming "`+database+`.public.`+name+`": index scans: `) {
			return report
		}
	}
	return ""
}

func requireOutcome(t *testing.T, what string, result CleanupResult, want CleanupOutcome) {
	t.Helper()
	if result.Outcome != want {
		t.Fatalf("%s answered %+v, want %s", what, result, want)
	}
}

// TestCleanupVacuumIsBusyWhileTheKeyIsHeld: while another session holds UPKP the call answers Busy
// at once, sends no VACUUM, so the table's vacuum_count stands and no report comes back, and writes
// no run. With the key free but this Upkeep's one maintenance slot taken it answers Busy too and
// dials nothing: its connection configuration points at an address that refuses every dial, and the
// answer is Busy, not the failed dial the control gets once the slot is free. With both free, the
// call completes.
func TestCleanupVacuumIsBusyWhileTheKeyIsHeld(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.table("busy_t")
	holder := h.connect()
	if _, err := holder.Exec(h.ctx, `select pg_advisory_lock($1, 0)`, KeyNamespace); err != nil {
		t.Fatal(err)
	}
	before := h.vacuumCount("busy_t")
	result := h.call("busy_t")
	requireOutcome(t, "a call while another session holds UPKP", result, Busy)
	if len(result.Reports) != 0 || h.runs() != 0 || h.vacuumCount("busy_t") != before {
		t.Fatalf("the busy call left %d report(s), %d run(s) and vacuum_count %d (it was %d), want none, none and the same",
			len(result.Reports), h.runs(), h.vacuumCount("busy_t"), before)
	}
	if _, err := holder.Exec(h.ctx, `select pg_advisory_unlock($1, 0)`, KeyNamespace); err != nil {
		t.Fatal(err)
	}

	base := h.upkeep.base
	refused := base.Copy()
	host, port, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatal(err)
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	refused.Host, refused.Port, refused.Fallbacks = host, uint16(number), nil
	h.upkeep.base = refused
	h.upkeep.slot <- struct{}{}
	result = h.call("busy_t")
	requireOutcome(t, "a call while this Upkeep's slot is taken", result, Busy)
	<-h.upkeep.slot
	requireOutcome(t, "control: a call with the slot free, whose dial is refused", h.call("busy_t"), Failed)
	h.upkeep.base = base
	requireOutcome(t, "a call with the key and the slot free", h.call("busy_t"), Completed)
}

// TestCleanupVacuumIsBusyWhileACycleCleanupIsOwed: a named table whose current cycle has rebuilt
// every valid HNSW index it has and whose cleanup has not started owes that cleanup at once, so a
// call on any table answers Busy and sends nothing. A cycle that has rebuilt one of its two graphs
// owes none yet, and neither does a table the setting does not name; once the owed cleanup has
// started, and once it has ended, a call completes.
func TestCleanupVacuumIsBusyWhileACycleCleanupIsOwed(t *testing.T) {
	t.Parallel()
	tables, err := namedtables.Parse("public.owed_*")
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, Config{Tables: tables})
	for _, name := range []string{"owed_graph", "unnamed_graph"} {
		h.exec(`create table ` + name + ` (embedding vector(3))`)
		h.exec(`create index ` + name + `_a on ` + name + ` using hnsw (embedding vector_cosine_ops)`)
		h.exec(`create index ` + name + `_b on ` + name + ` using hnsw (embedding vector_l2_ops)`)
	}
	h.table("owed_other")
	h.exec(`insert into index_upkeep_tables (table_name, first_seen_option_off, cycle_due_at, rebuilt) values
		('public.owed_graph', false, now(), '{public.owed_graph_a}'),
		('public.unnamed_graph', false, now(), '{public.unnamed_graph_a, public.unnamed_graph_b}')`)
	requireOutcome(t, "a call while a named cycle has rebuilt one of two graphs and an unnamed one both", h.call("owed_other"), Completed)

	h.exec(`update index_upkeep_tables set rebuilt = '{public.owed_graph_a, public.owed_graph_b}' where table_name = 'public.owed_graph'`)
	runs := h.runs()
	result := h.call("owed_other")
	requireOutcome(t, "a call while a cycle's cleanup is owed", result, Busy)
	if len(result.Reports) != 0 || h.runs() != runs {
		t.Fatalf("the busy call left %d report(s) and %d run(s) (there were %d), want none and the same", len(result.Reports), h.runs(), runs)
	}
	h.exec(`update index_upkeep_tables set cleanup_started_at = now() where table_name = 'public.owed_graph'`)
	requireOutcome(t, "a call once the owed cleanup has started", h.call("owed_other"), Completed)
	h.exec(`update index_upkeep_tables set cleanup_started_at = null, rebuilt = '{}', cycle_due_at = null where table_name = 'public.owed_graph'`)
	requireOutcome(t, "a call once the owed cleanup has ended", h.call("owed_other"), Completed)
}

// TestCleanupVacuumAddsNoConnection: while a call runs, its VACUUM held behind the table's lock, the
// database holds exactly one backend named dispatch-maintenance:cleanup, and a second call answers
// Busy at once rather than opening another; the first completes once the lock is free.
func TestCleanupVacuumAddsNoConnection(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.table("conn_t")
	release := h.slow("conn_t")
	defer release()
	pid, done := h.waitingCall(h.ctx, "conn_t")
	count := func() (int, []uint32) {
		rows, err := h.db.Pool.Query(h.ctx, `select pid from pg_stat_activity where datname = current_database() and application_name = $1`, store.MaintenanceCleanupApplication)
		if err != nil {
			t.Fatal(err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatal(err)
		}
		return len(pids), pids
	}
	if n, pids := count(); n != 1 || pids[0] != pid {
		t.Fatalf("while the call runs the database holds cleanup backends %v, want exactly the call's, %d", pids, pid)
	}
	requireOutcome(t, "a second call while the first runs", h.call("conn_t"), Busy)
	if n, pids := count(); n != 1 {
		t.Fatalf("after the second call the database holds cleanup backends %v, want exactly the first call's", pids)
	}
	release()
	first := testwait.Receive(t, "the first call's answer", done)
	if first.err != nil {
		t.Fatal(first.err)
	}
	requireOutcome(t, "the first call once the lock is free", first.result, Completed)
}

// TestCleanupVacuumIsRefusedNamingTheGuard: the pause, a relation past the freeze threshold, a
// failing gauge, no gauge at all and a load at the bar each answer Refused, Guard naming the guard
// and its reading, write no run and log the refusal with the guard; free disk below any rebuild's
// need refuses no cleanup vacuum.
func TestCleanupVacuumIsRefusedNamingTheGuard(t *testing.T) {
	t.Parallel()
	refused := func(h *harness, what string, guard Guard, name string, extra string) {
		t.Helper()
		result := h.call(name)
		requireOutcome(t, what, result, Refused)
		if !strings.HasPrefix(result.Guard, string(guard)+":") || !strings.Contains(result.Guard, extra) {
			t.Errorf("%s: Guard = %q, want it to start %q and hold %q", what, result.Guard, string(guard)+":", extra)
		}
		if h.runs() != 0 {
			t.Errorf("%s wrote %d run(s), want none", what, h.runs())
		}
		if lines := h.logs.Lines(`msg="` + LineRefused + `"`); !strings.Contains(lines, "guard="+string(guard)) {
			t.Errorf("%s logged no refusal by %s:\n%s", what, guard, h.logs.String())
		}
	}

	h := newHarness(t, Config{})
	h.table("guard_t")
	h.exec(`update index_upkeep_state set paused = true`)
	refused(h, "a paused call", GuardPause, "guard_t", "paused=true")
	h.exec(`update index_upkeep_state set paused = false`)
	h.writeGauge(`{"quota_bytes":107374182400,"used_bytes":1,"current_cores":16,"samples":[{"age":"1m","utilization":0.1,"reserved_cores":16}],"error":"timeSeries.list answered 403"}`)
	refused(h, "a call with a failing gauge", GuardGauge, "guard_t", "timeSeries.list answered 403")
	h.writeGauge(`{"quota_bytes":107374182400,"used_bytes":1,"current_cores":16,"samples":[{"age":"1m","utilization":0.5625,"reserved_cores":16}]}`)
	refused(h, "a call past the bar (9 busy and 1 more against 0.6 x 16)", GuardLoad, "guard_t", "busy_cores=9 ")
	h.writeGauge(`{"quota_bytes":107374182400,"used_bytes":107374182399,"current_cores":16,"samples":[{"age":"1m","utilization":0.1,"reserved_cores":16}]}`)
	requireOutcome(t, "a call with one byte free", h.call("guard_t"), Completed)

	freezing := newHarness(t, Config{FreezeThreshold: 1})
	freezing.table("guard_t")
	refused(freezing, "a call while a relation is past the freeze threshold", GuardFreezing, "guard_t", "freeze_threshold=1")

	ungauged := newHarness(t, Config{})
	ungauged.upkeep = ungauged.build(nil, Config{})
	ungauged.table("guard_t")
	refused(ungauged, "a call with no gauge", GuardGauge, "guard_t", "")
}

// TestCleanupVacuumCompletesWithItsReportsAndNextXID: a completed call answers every NoticeResponse
// message of its VACUUM in the order the server sent them, the heap's summary after the vacuum's
// opening line; NextXID was read after the VACUUM on its own session, so it lies between reads made
// just before and just after the call; and the call logs its start and its end with its run's id.
func TestCleanupVacuumCompletesWithItsReportsAndNextXID(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.table("done_t")
	before := h.nextXID()
	result := h.call("done_t")
	after := h.nextXID()
	requireOutcome(t, "a call with every guard clear", result, Completed)
	heap := h.heapReport(result, "done_t")
	opening, summary := -1, -1
	for i, report := range result.Reports {
		if strings.HasPrefix(report, `vacuuming "`) && strings.HasSuffix(report, `.public.done_t"`) && opening < 0 {
			opening = i
		}
		if report == heap {
			summary = i
		}
	}
	if heap == "" || opening < 0 || summary < opening {
		t.Fatalf("the reports %q hold the opening line at %d and the heap's summary at %d, want both, the opening first", result.Reports, opening, summary)
	}
	if result.NextXID < before || result.NextXID > after {
		t.Errorf("NextXID = %d, want it between %d and %d", result.NextXID, before, after)
	}
	if result.Took <= 0 {
		t.Errorf("Took = %v, want a positive duration", result.Took)
	}
	var id int64
	if err := h.db.Pool.QueryRow(h.ctx, `select id from index_upkeep_runs`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	call := strconv.FormatInt(id, 10)
	for _, line := range []string{LineStarted, LineCleanup} {
		logged := h.logs.Lines(`msg="` + line + `"`)
		got, _ := horizontest.Field(logged, "call")
		if got != call || !strings.Contains(logged, "table=public.done_t") {
			t.Errorf("the %q line names call %q, want %s and the table:\n%s", line, got, call, h.logs.String())
		}
	}
	for _, row := range []struct{ line, field string }{{LineStarted, "statement=cleanup_vacuum"}, {LineCleanup, "verbose=true outcome=completed"}} {
		if logged := h.logs.Lines(`msg="` + row.line + `"`); !strings.Contains(logged, row.field) {
			t.Errorf("the %q line holds no %s:\n%s", row.line, row.field, h.logs.String())
		}
	}
}

// TestCleanupVacuumWritesItsStartAndEnd: a call's row holds its table, its start, the instance's
// start, its backend and that backend's start, the readings that admitted it, its end, its outcome
// and how long it took; a call that failed holds its error.
func TestCleanupVacuumWritesItsStartAndEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{CleanupVacuumBound: time.Second})
	h.table("record_t")
	requireOutcome(t, "a call with every guard clear", h.call("record_t"), Completed)
	var table, outcome string
	var started, ended, backendStart time.Time
	var instanceSame, backendSet, readingsHold, tookPositive, errNull bool
	if err := h.db.Pool.QueryRow(h.ctx, `select table_name, started_at, instance_start = pg_postmaster_start_time(), backend > 0,
		backend_start, readings ? 'busy_cores' and readings ? 'current_cores' and readings ? 'oldest_relation',
		ended_at, outcome, took > interval '0', error is null from index_upkeep_runs`).Scan(
		&table, &started, &instanceSame, &backendSet, &backendStart, &readingsHold, &ended, &outcome, &tookPositive, &errNull); err != nil {
		t.Fatalf("read the run: %v", err)
	}
	if table != "public.record_t" || !instanceSame || !backendSet || backendStart.IsZero() || !readingsHold ||
		ended.Before(started) || outcome != "completed" || !tookPositive || !errNull {
		t.Errorf("the run reads table %q, instance start matches %t, backend set %t, backend start %v, readings hold the guards' fields %t, "+
			"started %v, ended %v, outcome %q, took positive %t, no error %t", table, instanceSame, backendSet, backendStart, readingsHold,
			started, ended, outcome, tookPositive, errNull)
	}
	release := h.slow("record_t")
	defer release()
	requireOutcome(t, "a call past its 1 s bound", h.call("record_t"), Failed)
	if outcome, errText := h.lastRun(); outcome != "failure" || !strings.Contains(errText, "statement timeout") {
		t.Errorf("the failed run reads outcome %q and error %q, want failure and the statement timeout", outcome, errText)
	}
}

// TestCleanupVacuumRecordsTheRemovableCutoff: a completed call records its table's removable cutoff,
// the heap report's, widened to a full transaction ID against NextXID, its end and its run; a second
// call replaces the row.
func TestCleanupVacuumRecordsTheRemovableCutoff(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.table("cutoff_t")
	for attempt := 1; attempt <= 2; attempt++ {
		result := h.call("cutoff_t")
		requireOutcome(t, fmt.Sprintf("call %d", attempt), result, Completed)
		low, _, err := vacuumreport.RemovableCutoff(h.heapReport(result, "cutoff_t"))
		if err != nil {
			t.Fatalf("call %d: the heap report has no cutoff: %v", attempt, err)
		}
		var rows int
		var cutoff string
		var sameEnd, sameRun bool
		if err := h.db.Pool.QueryRow(h.ctx, `select count(*) over (), c.removable_cutoff::text, c.ended_at = r.ended_at, c.run = r.id
			from index_upkeep_cutoffs c, (select id, ended_at from index_upkeep_runs order by id desc limit 1) r
			where c.table_name = 'public.cutoff_t'`).Scan(&rows, &cutoff, &sameEnd, &sameRun); err != nil {
			t.Fatalf("call %d: read the cutoff: %v", attempt, err)
		}
		if want := strconv.FormatUint(vacuumreport.FullXID(low, result.NextXID), 10); rows != 1 || cutoff != want || !sameEnd || !sameRun {
			t.Errorf("call %d: the table's cutoff rows %d, cutoff %s, same end %t, same run %t, want one row, %s, true and true",
				attempt, rows, cutoff, sameEnd, sameRun, want)
		}
	}
}

// TestCleanupVacuumHoldsNoLockBetweenCalls: after a call completes, is refused or fails, no backend
// holds UPKP and this Upkeep's slot is free. The control holds the key from a session of the test's
// own and reads one holder, so the count can see a holder at all.
func TestCleanupVacuumHoldsNoLockBetweenCalls(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{CleanupVacuumBound: time.Second})
	h.table("free_t")
	holder := h.connect()
	if _, err := holder.Exec(h.ctx, `select pg_advisory_lock($1, 0)`, KeyNamespace); err != nil {
		t.Fatal(err)
	}
	if n := h.keyHolders(); n != 1 {
		t.Fatalf("control: with a session of the test's holding UPKP the count reads %d holder(s), want 1", n)
	}
	if _, err := holder.Exec(h.ctx, `select pg_advisory_unlock($1, 0)`, KeyNamespace); err != nil {
		t.Fatal(err)
	}
	check := func(what string) {
		t.Helper()
		if n := h.keyHolders(); n != 0 || len(h.upkeep.slot) != 0 {
			t.Errorf("after %s %d backend(s) hold UPKP and the slot holds %d, want none and none", what, n, len(h.upkeep.slot))
		}
	}
	requireOutcome(t, "a call", h.call("free_t"), Completed)
	check("a completed call")
	h.exec(`update index_upkeep_state set paused = true`)
	requireOutcome(t, "a paused call", h.call("free_t"), Refused)
	check("a refused call")
	h.exec(`update index_upkeep_state set paused = false`)
	release := h.slow("free_t")
	requireOutcome(t, "a call past its bound", h.call("free_t"), Failed)
	release()
	check("a failed call")
}

// TestCleanupVacuumCarriesTheCleanupIdentity: during a call its backend's application_name is
// dispatch-maintenance:cleanup, and store.MaintenanceBackend, the condition a repair gate reads,
// matches it.
func TestCleanupVacuumCarriesTheCleanupIdentity(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.table("identity_t")
	release := h.slow("identity_t")
	defer release()
	pid, done := h.waitingCall(h.ctx, "identity_t")
	var name string
	var matched bool
	if err := h.db.Pool.QueryRow(h.ctx, `select a.application_name, exists (select from pg_stat_activity a where a.pid = $1 and `+store.MaintenanceBackend+`)
		from pg_stat_activity a where a.pid = $1`, pid).Scan(&name, &matched); err != nil {
		t.Fatal(err)
	}
	if name != store.MaintenanceCleanupApplication || !matched {
		t.Errorf("the call's backend is named %q and matched by MaintenanceBackend %t, want %q and true", name, matched, store.MaintenanceCleanupApplication)
	}
	release()
	if answer := testwait.Receive(t, "the call's answer", done); answer.err != nil || answer.result.Outcome != Completed {
		t.Fatalf("the call answered %+v, %v, want Completed", answer.result, answer.err)
	}
}

// TestCleanupVacuumSetsItsSessionBounds: the session a call's VACUUM runs on waits 30 s for a lock,
// runs a statement at most the call's bound, 2 h unless the configuration sets another, has no
// transaction timeout and no check of its client, whatever it held before.
func TestCleanupVacuumSetsItsSessionBounds(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	conn, err := h.upkeep.dial(h.ctx, store.MaintenanceCleanupApplication, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(h.ctx, `set lock_timeout = '1s'; set statement_timeout = '3s'; set transaction_timeout = '5s'; set client_connection_check_interval = '1s'`); err != nil {
		t.Fatal(err)
	}
	if err := setCleanupVacuumSession(h.ctx, conn, h.upkeep.cleanupVacuumBound()); err != nil {
		t.Fatalf("setCleanupVacuumSession = %v", err)
	}
	for name, want := range map[string]string{"lock_timeout": "30s", "statement_timeout": "2h", "transaction_timeout": "0", "client_connection_check_interval": "0", "application_name": store.MaintenanceCleanupApplication} {
		var got string
		if err := conn.QueryRow(h.ctx, `select current_setting($1)`, name).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s = %q on the call's session, want %q", name, got, want)
		}
	}
}

// TestCleanupVacuumPastItsBoundAnswersFailed: a call whose VACUUM waits behind the table's lock past
// its statement bound, 1 s here, inside its 30 s lock wait, answers Failed, its run's outcome is
// failure and its error names the statement timeout; the control, the same table once the holder
// has gone, completes.
func TestCleanupVacuumPastItsBoundAnswersFailed(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{CleanupVacuumBound: time.Second})
	h.table("bound_t")
	release := h.slow("bound_t")
	requireOutcome(t, "a call held past its bound", h.call("bound_t"), Failed)
	if outcome, errText := h.lastRun(); outcome != "failure" || !strings.Contains(errText, "statement timeout") {
		t.Errorf("the run reads outcome %q and error %q, want failure and the statement timeout", outcome, errText)
	}
	release()
	requireOutcome(t, "control: the call once the holder has gone", h.call("bound_t"), Completed)
}

// TestACleanupVacuumCancelledMidCallAnswersGaveWay: an operator's pg_cancel_backend of a call's
// backend, and the end of the call's context, each answer GaveWay and record the run cancelled; a
// pg_terminate_backend answers Failed and records it terminated.
func TestACleanupVacuumCancelledMidCallAnswersGaveWay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		end     func(h *harness, pid uint32, cancel context.CancelFunc)
		want    CleanupOutcome
		outcome string
	}{
		{"an operator's cancel", func(h *harness, pid uint32, _ context.CancelFunc) {
			h.exec(`select pg_cancel_backend($1)`, pid)
		}, GaveWay, "cancelled"},
		{"the end of the call's context", func(_ *harness, _ uint32, cancel context.CancelFunc) { cancel() }, GaveWay, "cancelled"},
		{"a termination", func(h *harness, pid uint32, _ context.CancelFunc) {
			h.exec(`select pg_terminate_backend($1)`, pid)
		}, Failed, "terminated"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			h.table("cancel_t")
			release := h.slow("cancel_t")
			defer release()
			ctx, cancel := context.WithCancel(h.ctx)
			defer cancel()
			pid, done := h.waitingCall(ctx, "cancel_t")
			row.end(h, pid, cancel)
			answer := testwait.Receive(t, "the call's answer", done)
			if answer.err != nil || answer.result.Outcome != row.want {
				t.Fatalf("the call answered %+v, %v, want %s", answer.result, answer.err, row.want)
			}
			if outcome, _ := h.lastRun(); outcome != row.outcome {
				t.Errorf("the run's outcome is %q, want %q", outcome, row.outcome)
			}
		})
	}
}

// TestCleanupVacuumRefusesATableOutsideItsPopulation: a name that is not <schema>.<table>, a shared
// catalog, a partitioned parent and a table that is not there are refused with an error before any
// attempt, writing no run.
func TestCleanupVacuumRefusesATableOutsideItsPopulation(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.exec(`create table refused_parted (id int) partition by range (id)`)
	for _, table := range []string{"refused_parted_bare", "pg_catalog.pg_database", "public.refused_parted", "public.no_such_table", ".x", "public."} {
		result, err := h.upkeep.CleanupVacuum(h.ctx, table)
		if err == nil || strings.Contains(err.Error(), ErrNotBuilt.Error()) || !strings.Contains(err.Error(), table) {
			t.Errorf("CleanupVacuum(%q) = %+v, %v, want an error naming the table", table, result, err)
		}
	}
	if h.runs() != 0 {
		t.Errorf("the refusals wrote %d run(s), want none", h.runs())
	}
}
