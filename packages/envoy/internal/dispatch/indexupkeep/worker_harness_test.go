package indexupkeep

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/namedtables"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// named is the setting's matches for entries, each <schema>.<table> or <schema>.<prefix>*.
func named(t *testing.T, entries ...string) []namedtables.Match {
	t.Helper()
	matches, err := namedtables.Parse(strings.Join(entries, ","))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// graphTable creates public.<name> with autovacuum off and 300 rows of three-dimension vectors, a
// third of kind 'a', and one HNSW index for each of graphs, each named <name>_<graph>: "all" over
// every row, "a" and "b" over that kind's rows, so the three differ in size, "a" the smallest.
// With off, the table's vacuum_index_cleanup is off before the server first reads it.
func (h *harness) graphTable(name string, off bool, graphs ...string) {
	h.t.Helper()
	ident := pgx.Identifier{name}.Sanitize()
	options := "autovacuum_enabled = false"
	if off {
		options += ", vacuum_index_cleanup = off"
	}
	h.exec(`create table ` + ident + ` (id serial primary key, kind text not null, embedding vector(3)) with (` + options + `)`)
	h.exec(`insert into ` + ident + ` (kind, embedding) select case when g % 3 = 0 then 'a' else 'b' end,
		array[random(), random(), random()]::vector from generate_series(1, 300) g`)
	for _, graph := range graphs {
		h.hnsw(name, graph)
	}
	h.exec(`analyze ` + ident)
}

// hnsw creates the HNSW index <table>_<graph> of graphTable's shape on public.<table>.
func (h *harness) hnsw(table, graph string) {
	h.t.Helper()
	where := ""
	if graph != "all" {
		where = ` where kind = '` + graph + `'`
	}
	h.exec(`create index ` + pgx.Identifier{table + "_" + graph}.Sanitize() + ` on ` + pgx.Identifier{table}.Sanitize() +
		` using hnsw (embedding vector_l2_ops)` + where)
}

// churn gives every row of public.<name> a new vector three times and analyzes the table, so each
// HNSW index holds about four times its elements while the planner's estimate of each predicate's
// rows stands: past twice its size scaled by its population, so due.
func (h *harness) churn(name string) {
	h.t.Helper()
	ident := pgx.Identifier{name}.Sanitize()
	for range 3 {
		h.exec(`update ` + ident + ` set embedding = array[random(), random(), random()]::vector`)
	}
	h.exec(`analyze ` + ident)
}

// passOf runs one pass of upkeep on h's context.
func (h *harness) passOf(upkeep *Upkeep) {
	h.t.Helper()
	upkeep.Pass(h.ctx)
}

// pass runs one pass of h's Upkeep.
func (h *harness) pass() { h.t.Helper(); h.passOf(h.upkeep) }

// idle waits until upkeep's maintenance slot is free: the statement a pass sent on its goroutine
// has ended and that goroutine closed its connection.
func (h *harness) idle(upkeep *Upkeep) {
	h.t.Helper()
	testwait.Until(h.t, "the upkeep's statement to end and give its slot back", func() (struct{}, bool) {
		return struct{}{}, len(upkeep.slot) == 0
	})
}

// passAndSettle runs one pass of h's Upkeep and waits for the statement it started, if any.
func (h *harness) passAndSettle() {
	h.t.Helper()
	h.pass()
	h.idle(h.upkeep)
}

// cycleOf runs passes of upkeep, each followed by the end of its statement, until table's cycle
// has completed: a cleanup of the table logged completed and its row holds no due cycle. A cycle
// that has not completed within 30 passes fails the test with the log.
func (h *harness) cycleOf(upkeep *Upkeep, table string) {
	h.t.Helper()
	for range 30 {
		h.passOf(upkeep)
		h.idle(upkeep)
		var due *time.Time
		err := h.db.Pool.QueryRow(h.ctx, `select cycle_due_at from index_upkeep_tables where table_name = $1`, "public."+table).Scan(&due)
		if err == nil && due == nil && len(h.cleaned(table)) > 0 {
			return
		}
	}
	h.t.Fatalf("the cycle of public.%s did not complete within 30 passes; the log:\n%s", table, h.logs.String())
}

// cleaned is every cleanup line of public.<table>'s cycle that logged a completion, observed or
// found.
func (h *harness) cleaned(table string) []string {
	var completed []string
	for _, line := range h.linesWhere(LineCleanup, "table", "public."+table) {
		if outcome, _ := horizontest.Field(line, "outcome"); outcome == string(OutcomeCompleted) || outcome == string(OutcomeCompletedFound) {
			completed = append(completed, line)
		}
	}
	return completed
}

// oid is public.<index>'s OID, 0 where no relation has that name.
func (h *harness) oid(index string) uint32 {
	h.t.Helper()
	var oid *uint32
	if err := h.db.Pool.QueryRow(h.ctx, `select to_regclass($1)::oid`, "public."+index).Scan(&oid); err != nil {
		h.t.Fatal(err)
	}
	if oid == nil {
		return 0
	}
	return *oid
}

// size is public.<index>'s size in bytes.
func (h *harness) size(index string) int64 {
	h.t.Helper()
	var size int64
	if err := h.db.Pool.QueryRow(h.ctx, `select pg_relation_size($1::regclass)`, "public."+index).Scan(&size); err != nil {
		h.t.Fatal(err)
	}
	return size
}

// option is public.<table>'s vacuum_index_cleanup reloption as the catalog holds it, "" where it is
// not set.
func (h *harness) option(table string) string {
	h.t.Helper()
	var value string
	if err := h.db.Pool.QueryRow(h.ctx, `select coalesce((select option_value from pg_options_to_table(c.reloptions)
		where option_name = 'vacuum_index_cleanup'), '') from pg_class c where c.oid = $1::regclass`, "public."+table).Scan(&value); err != nil {
		h.t.Fatal(err)
	}
	return value
}

// invalidLeftovers is every invalid index on public.<table> whose name ends in _ccnew or _ccold and
// an optional number, by name.
func (h *harness) invalidLeftovers(table string) []string {
	h.t.Helper()
	rows, err := h.db.Pool.Query(h.ctx, `select ic.relname from pg_index i join pg_class ic on ic.oid = i.indexrelid
		where i.indrelid = $1::regclass and not i.indisvalid and ic.relname ~ '_cc(new|old)[0-9]*$' order by 1`, "public."+table)
	if err != nil {
		h.t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		h.t.Fatal(err)
	}
	return names
}

// recorded counts public.<table>'s rows in index_upkeep_tables and index_upkeep.
func (h *harness) recorded(table string) (tables, indexes int) {
	h.t.Helper()
	if err := h.db.Pool.QueryRow(h.ctx, `select (select count(*) from index_upkeep_tables where table_name = $1),
		(select count(*) from index_upkeep where table_name = $1)`, "public."+table).Scan(&tables, &indexes); err != nil {
		h.t.Fatal(err)
	}
	return tables, indexes
}

// unname dates public.<table>'s last naming an hour back, past NamedSettle, as when no process has
// named it since: the record's stamp is what a pass reads, and a test's upkeeps run no stamp loop.
func (h *harness) unname(table string) {
	h.t.Helper()
	h.exec(`update index_upkeep_tables set named_at = now() - interval '1 hour' where table_name = $1`, "public."+table)
}

// held is public.<table>'s held, the record of what last held its cycle, nil where none is.
func (h *harness) held(table string) map[string]any {
	h.t.Helper()
	var raw []byte
	if err := h.db.Pool.QueryRow(h.ctx, `select held from index_upkeep_tables where table_name = $1`, "public."+table).Scan(&raw); err != nil {
		h.t.Fatal(err)
	}
	if raw == nil {
		return nil
	}
	var held map[string]any
	if err := json.Unmarshal(raw, &held); err != nil {
		h.t.Fatal(err)
	}
	return held
}

// owe records public.<table>'s current cycle as owing its cleanup: due now, with each valid HNSW
// index the table has rebuilt, as the cycle leaves it after its last rebuild.
func (h *harness) owe(table string) {
	h.t.Helper()
	h.exec(`insert into index_upkeep_tables (table_name, first_seen_option_off, cycle_due_at, rebuilt, last_rebuild_at)
		select $1::text, false, now(), coalesce(array_agg(n.nspname || '.' || ic.relname), '{}'), now()
		from pg_index i join pg_class ic on ic.oid = i.indexrelid join pg_namespace n on n.oid = ic.relnamespace
		join pg_am am on am.oid = ic.relam where i.indrelid = $1::text::regclass and am.amname = 'hnsw' and i.indisvalid
		on conflict (table_name) do update set cycle_due_at = excluded.cycle_due_at, rebuilt = excluded.rebuilt,
			last_rebuild_at = excluded.last_rebuild_at, cleanup_started_at = null`, "public."+table)
}

// lines is every line h's Upkeep wrote with message, in order.
func (h *harness) lines(message string) []string {
	text := strings.TrimSuffix(h.logs.Lines(`msg="`+message+`"`), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// linesWhere is every line with message whose key reads value.
func (h *harness) linesWhere(message, key, value string) []string {
	var matched []string
	for _, line := range h.lines(message) {
		if got, ok := horizontest.Field(line, key); ok && got == value {
			matched = append(matched, line)
		}
	}
	return matched
}

// started is every start line h's Upkeep wrote for statement, by its target: the index of a
// rebuild, the table of a cleanup.
func (h *harness) started(statement Statement) []string {
	var targets []string
	for _, line := range h.linesWhere(LineStarted, "statement", string(statement)) {
		key := "table"
		if statement == StatementRebuild {
			key = "index"
		}
		value, _ := horizontest.Field(line, key)
		targets = append(targets, value)
	}
	return targets
}

// writer opens a transaction of the test's own that inserts one row into public.<table> and stays
// open, so a REINDEX INDEX CONCURRENTLY of one of the table's indexes, once it has made its
// <index>_ccnew, waits for it; it answers the rollback that ends it.
func (h *harness) writer(table string) (release func()) {
	h.t.Helper()
	conn := h.connect()
	tx, err := conn.Begin(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := tx.Exec(h.ctx, `insert into `+pgx.Identifier{table}.Sanitize()+` (kind, embedding) values ('w', '[1,2,3]')`); err != nil {
		h.t.Fatal(err)
	}
	// A release called twice, as a deferred one after an explicit one, has nothing left to end.
	return func() { _ = tx.Rollback(context.Background()) }
}

// waiting waits until a backend named application waits for a lock in h's database, and answers
// its pid.
func (h *harness) waiting(application string) uint32 {
	h.t.Helper()
	return testwait.Until(h.t, "a backend named "+application+" waiting for a lock", func() (uint32, bool) {
		var pid uint32
		err := h.db.Pool.QueryRow(h.ctx, `select a.pid from pg_stat_activity a
			where a.datname = current_database() and a.application_name = $1
			  and exists (select from pg_locks l where l.pid = a.pid and not l.granted)`, application).Scan(&pid)
		return pid, err == nil
	})
}

// keyFree waits until no backend of h's database holds UPKP.
func (h *harness) keyFree() {
	h.t.Helper()
	testwait.Until(h.t, "no backend holding UPKP", func() (struct{}, bool) { return struct{}{}, h.keyHolders() == 0 })
}

// databaseClockPast waits until the database's clock, the one a pass judges its deadline, window
// and failing age on (Pass reads clock_timestamp()), stands more than d past since, a time the
// record holds: what names the span the test lowered. A failed read of the clock fails the test at
// once, rather than waiting to the wait's end and reporting a zero time.
func (h *harness) databaseClockPast(what string, since time.Time, d time.Duration) {
	h.t.Helper()
	testwait.Until(h.t, "the database's clock to pass "+what, func() (time.Time, bool) {
		var now time.Time
		if err := h.db.Pool.QueryRow(h.ctx, `select clock_timestamp()`).Scan(&now); err != nil {
			h.t.Fatalf("read the database's clock waiting for %s: %v", what, err)
		}
		return now, now.Sub(since) > d
	})
}

// cycleDueAt is when public.<table>'s cycle became due, as its record holds it.
func (h *harness) cycleDueAt(table string) time.Time {
	h.t.Helper()
	var due time.Time
	if err := h.db.Pool.QueryRow(h.ctx, `select cycle_due_at from index_upkeep_tables where table_name = $1`, "public."+table).Scan(&due); err != nil {
		h.t.Fatal(err)
	}
	return due
}

// lastRebuildAt is when public.<table>'s cycle last recorded a rebuild, as its record holds it.
func (h *harness) lastRebuildAt(table string) time.Time {
	h.t.Helper()
	var last time.Time
	if err := h.db.Pool.QueryRow(h.ctx, `select last_rebuild_at from index_upkeep_tables where table_name = $1`, "public."+table).Scan(&last); err != nil {
		h.t.Fatal(err)
	}
	return last
}

// gauged is a fixed gauge's file of 100 GiB, with used bytes used, growable bytes growable, current
// cores cores and one sample age old at utilization on reserved cores.
func gauged(used, growable int64, cores float64, age string, utilization, reserved float64) string {
	return fmt.Sprintf(`{"quota_bytes":107374182400,"used_bytes":%d,"growable_bytes":%d,"current_cores":%s,
		"samples":[{"age":%q,"utilization":%s,"reserved_cores":%s}]}`, used, growable,
		strconv.FormatFloat(cores, 'f', -1, 64), age, strconv.FormatFloat(utilization, 'f', -1, 64), strconv.FormatFloat(reserved, 'f', -1, 64))
}

// otherBuild starts a CREATE INDEX CONCURRENTLY on public.<table> that waits for a writer of the
// test's own, so pg_stat_progress_create_index shows a build in h's database until the release,
// which ends the writer and waits for the build.
func (h *harness) otherBuild(table string) (release func()) {
	h.t.Helper()
	ident := pgx.Identifier{table}.Sanitize()
	h.exec(`create table if not exists ` + ident + ` (id serial primary key, kind text, embedding vector(3))`)
	stop := h.writer(table)
	builder := h.connect()
	done := make(chan error, 1)
	go func() {
		_, err := builder.Exec(h.ctx, `create index concurrently `+pgx.Identifier{table + "_built"}.Sanitize()+` on `+ident+` (kind)`)
		done <- err
	}()
	testwait.Until(h.t, "the other build to show in pg_stat_progress_create_index", func() (struct{}, bool) {
		var n int
		err := h.db.Pool.QueryRow(h.ctx, `select count(*) from pg_stat_progress_create_index where datname = current_database()`).Scan(&n)
		return struct{}{}, err == nil && n > 0
	})
	return func() {
		stop()
		if err := testwait.Receive(h.t, "the other build's end", done); err != nil {
			h.t.Errorf("the other build ended with %v", err)
		}
	}
}

// recordedStart is the backend the record holds for public.<index>'s undecided rebuild, or for
// public.<table>'s undecided cleanup with cleanup true, and whether one is recorded.
func (h *harness) recordedStart(name string, cleanup bool) (pid uint32, ok bool) {
	h.t.Helper()
	query := `select rebuild_backend from index_upkeep where index_name = $1 and rebuild_started_at is not null`
	if cleanup {
		query = `select cleanup_backend from index_upkeep_tables where table_name = $1 and cleanup_started_at is not null`
	}
	err := h.db.Pool.QueryRow(h.ctx, query, "public."+name).Scan(&pid)
	if err == pgx.ErrNoRows {
		return 0, false
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return pid, true
}

// buildWith is New over h's database and log with h's fixed gauge and config.
func (h *harness) buildWith(config Config) *Upkeep {
	h.t.Helper()
	return h.build(dbgauge.Fixed{Path: h.gauge}, config)
}

// signal sends pg_cancel_backend, or pg_terminate_backend with terminate, to pid.
func (h *harness) signal(pid uint32, terminate bool) {
	h.t.Helper()
	function := "pg_cancel_backend"
	if terminate {
		function = "pg_terminate_backend"
	}
	var sent bool
	if err := h.db.Pool.QueryRow(h.ctx, `select `+function+`($1)`, pid).Scan(&sent); err != nil || !sent {
		h.t.Fatalf("%s(%d) = %t, %v", function, pid, sent, err)
	}
}

// maintenanceIdentity reads pid's application_name and whether store.MaintenanceBackend matches it.
func (h *harness) maintenanceIdentity(pid uint32) (string, bool) {
	h.t.Helper()
	var name string
	var matched bool
	if err := h.db.Pool.QueryRow(h.ctx, `select a.application_name, exists (select from pg_stat_activity a where a.pid = $1 and `+store.MaintenanceBackend+`)
		from pg_stat_activity a where a.pid = $1`, pid).Scan(&name, &matched); err != nil {
		h.t.Fatal(err)
	}
	return name, matched
}
