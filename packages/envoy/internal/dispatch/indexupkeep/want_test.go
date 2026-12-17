package indexupkeep

import (
	"context"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// xid reads a full transaction ID as PostgreSQL prints an xid8.
func xid(t *testing.T, text string) uint64 {
	t.Helper()
	value, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		t.Fatalf("read the transaction ID %q: %v", text, err)
	}
	return value
}

// wantIn records a want of public.<table> in tx through store.WantIndexUpkeep, failing the test
// where the record holds no row of the table, and answers tx's transaction ID.
func (h *harness) wantIn(tx pgx.Tx, table string) uint64 {
	h.t.Helper()
	recorded, err := store.WantIndexUpkeep(h.ctx, tx, "public."+table)
	if err != nil || !recorded {
		h.t.Fatalf("WantIndexUpkeep(public.%s) = %t, %v, want a want recorded", table, recorded, err)
	}
	var text string
	if err := tx.QueryRow(h.ctx, `select pg_current_xact_id()::text`).Scan(&text); err != nil {
		h.t.Fatal(err)
	}
	return xid(h.t, text)
}

// want records a want of public.<table> in a transaction of the test's own, which it commits, and
// answers that transaction's ID.
func (h *harness) want(table string) uint64 {
	h.t.Helper()
	tx, err := h.db.Pool.Begin(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	wanted := h.wantIn(tx, table)
	if err := tx.Commit(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	return wanted
}

// wanted is the transaction ID of public.<table>'s pending want, 0 where none is pending.
func (h *harness) wanted(table string) uint64 {
	h.t.Helper()
	var text *string
	if err := h.db.Pool.QueryRow(h.ctx, `select wanted_xid::text from index_upkeep_tables where table_name = $1`, "public."+table).Scan(&text); err != nil {
		h.t.Fatal(err)
	}
	if text == nil {
		return 0
	}
	return xid(h.t, *text)
}

// horizon is the horizon the record keeps for public.<index>, 0 where it keeps none.
func (h *harness) horizon(index string) uint64 {
	h.t.Helper()
	var text *string
	if err := h.db.Pool.QueryRow(h.ctx, `select rebuild_horizon::text from index_upkeep where index_name = $1`, "public."+index).Scan(&text); err != nil {
		h.t.Fatal(err)
	}
	if text == nil {
		return 0
	}
	return xid(h.t, *text)
}

// startedHorizons is the horizon each start line of public.<index>'s rebuild names, in order.
func (h *harness) startedHorizons(index string) []string {
	var horizons []string
	for _, line := range h.linesWhere(LineStarted, "index", "public."+index) {
		value, _ := horizontest.Field(line, "horizon")
		horizons = append(horizons, value)
	}
	return horizons
}

// cleanHorizon is store.IndexUpkeepCleanHorizon of public.<table>.
func (h *harness) cleanHorizon(table string) (uint64, bool) {
	h.t.Helper()
	horizon, ok, err := store.IndexUpkeepCleanHorizon(h.ctx, h.db.Pool, "public."+table)
	if err != nil {
		h.t.Fatal(err)
	}
	return horizon, ok
}

// pause sets the operator's pause, or clears it.
func (h *harness) pause(paused bool) {
	h.t.Helper()
	h.exec(`update index_upkeep_state set paused = $1`, paused)
}

// TestARebuildRecordsTheHorizonItReadBeforeItsReindex (cf-want): a named table's one HNSW index is
// built over a function that sleeps 10 ms for each row, so its rebuild's build runs for seconds.
// Once the build has taken its snapshot and indexed a row, a transaction of the test's own replaces
// one row's vector and commits. The record keeps for the rebuilt index a horizon at most that
// transaction's ID, the horizon its start line and its end line name; a horizon read after the
// REINDEX ends would be above it. The control shows that the rebuilt index holds the replaced
// version: its scan for the replaced vector returns one more entry than it fetches live rows.
func TestARebuildRecordsTheHorizonItReadBeforeItsReindex(t *testing.T) {
	// Not parallel: a horizon read late must find no older transaction of a test beside it open,
	// or it could fall below the replacement by chance and the wrong build would pass.
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.hz")})
	h.exec(`create function hz_slow(v vector) returns vector immutable language plpgsql as $$ begin perform pg_sleep(0.01); return v; end $$`)
	h.exec(`create table hz (id int primary key, embedding vector(3)) with (autovacuum_enabled = false, vacuum_index_cleanup = off)`)
	h.exec(`insert into hz select g, array[random(), random(), random()]::vector from generate_series(1, 400) g`)
	h.exec(`update hz set embedding = '[5,5,5]' where id = 1`)
	h.exec(`create index hz_graph on hz using hnsw ((hz_slow(embedding)::vector(3)) vector_l2_ops)`)
	h.exec(`analyze hz`)
	h.pass()
	testwait.Until(t, "the rebuild's build to have indexed a row", func() (struct{}, bool) {
		var n int
		err := h.db.Pool.QueryRow(h.ctx, `select count(*) from pg_stat_progress_create_index p join pg_stat_activity a on a.pid = p.pid
			where p.datname = current_database() and a.application_name = $1 and p.phase like 'building index%' and p.tuples_done > 0`,
			store.MaintenanceReindexApplication).Scan(&n)
		return struct{}{}, err == nil && n > 0
	})
	tx, err := h.connect().Begin(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(h.ctx, `update hz set embedding = '[7,7,7]' where id = 1`); err != nil {
		t.Fatal(err)
	}
	var text string
	if err := tx.QueryRow(h.ctx, `select pg_current_xact_id()::text`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(h.ctx); err != nil {
		t.Fatal(err)
	}
	replaced := xid(t, text)
	h.idle(h.upkeep)
	ended := h.linesWhere(LineRebuild, "index", "public.hz_graph")
	if len(ended) != 1 || h.field(ended[0], "outcome") != string(OutcomeCompleted) {
		t.Fatalf("the rebuild logged %q, want one completed line", ended)
	}
	recorded := h.horizon("hz_graph")
	if recorded == 0 || recorded > replaced {
		t.Errorf("the recorded horizon is %d, want at most %d, the transaction ID of the row's replacement, which committed after "+
			"the build took its snapshot: a horizon above it says the rebuilt index holds no entry of the replaced version", recorded, replaced)
	}
	printed := strconv.FormatUint(recorded, 10)
	if started := h.startedHorizons("hz_graph"); !slices.Equal(started, []string{printed}) || h.field(ended[0], "horizon") != printed {
		t.Errorf("the start line names the horizons %q and the end line %q, want the recorded %s on both", started, h.field(ended[0], "horizon"), printed)
	}

	scan, err := h.connect().Begin(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = scan.Rollback(context.Background()) }()
	if _, err := scan.Exec(h.ctx, `set local enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	var nearest int
	if err := scan.QueryRow(h.ctx, `select id from hz order by hz_slow(embedding)::vector(3) <-> '[5,5,5]' limit 1`).Scan(&nearest); err != nil {
		t.Fatal(err)
	}
	var returned, fetched int64
	if err := scan.QueryRow(h.ctx, `select pg_stat_get_xact_tuples_returned('hz_graph'::regclass), pg_stat_get_xact_tuples_fetched('hz_graph'::regclass)`).
		Scan(&returned, &fetched); err != nil {
		t.Fatal(err)
	}
	if nearest != 1 || returned != fetched+1 {
		t.Errorf("control: the rebuilt index's scan for the replaced vector answered row %d, returned %d entries and fetched %d live rows, "+
			"want row 1 and one entry more than live rows, the replaced version's", nearest, returned, fetched)
	}
}

// TestAFoundRebuildRecordsTheHorizonItsStartRead (cf-want): a rebuild whose sender's context ends
// while it runs, as a stopping server's does, runs on to its end unrecorded; the successor's pass
// finds it completed and records for the index the horizon its start line named, which its found
// line names too.
func TestAFoundRebuildRecordsTheHorizonItsStartRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	config := Config{Tables: named(t, "public.fhz")}
	h.upkeep = h.buildWith(config)
	h.graphTable("fhz", true, "a")
	release := h.writer("fhz")
	stopping, stop := context.WithCancel(h.ctx)
	h.upkeep.Pass(stopping)
	h.waiting(store.MaintenanceReindexApplication)
	stop()
	release()
	h.keyFree()
	h.idle(h.upkeep)
	if got := h.horizon("fhz_a"); got != 0 {
		t.Fatalf("the stopped sender recorded the horizon %d, want none until a pass finds the end", got)
	}
	started := h.startedHorizons("fhz_a")
	if len(started) != 1 || started[0] == "" || started[0] == "0" {
		t.Fatalf("the start lines name the horizons %q, want one", started)
	}
	h.passOf(h.buildWith(config))
	found := h.linesWhere(LineRebuild, "index", "public.fhz_a")
	if len(found) != 1 || h.field(found[0], "outcome") != string(OutcomeCompletedFound) {
		t.Fatalf("the successor logged %q, want one completed_found line", found)
	}
	if got := strconv.FormatUint(h.horizon("fhz_a"), 10); got != started[0] || h.field(found[0], "horizon") != started[0] {
		t.Errorf("the record holds the horizon %s and the found line names %s, want the horizon of the start line, %s",
			got, h.field(found[0], "horizon"), started[0])
	}
}

// TestAWantedTableIsRebuiltBeforeOtherDueWork (cf-want): two named tables, one whose cycle is due
// (its option off at first sight) and one with two graphs and no cycle due. After a want of the
// second, the first pass starts the rebuild of its smallest graph, not the due cycle's rebuild; after
// that rebuild the want stands, and the next pass rebuilds its other graph. Then each of its graphs
// has a horizon above the want's transaction ID, so the next pass clears the want, logs it served
// with the clean horizon, the least of the two, and starts the due cycle's rebuild.
func TestAWantedTableIsRebuiltBeforeOtherDueWork(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.wq_due", "public.wq_want")})
	h.graphTable("wq_due", true, "a")
	h.graphTable("wq_want", false, "a", "all")
	h.pause(true)
	h.pass()
	h.pause(false)
	wanted := h.want("wq_want")
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.wq_want_a"}) {
		t.Fatalf("the first pass after the want started %q, want the rebuild of the wanted table's smallest graph, public.wq_want_a, "+
			"not the rebuild of the older due cycle", got)
	}
	if got := h.wanted("wq_want"); got != wanted {
		t.Fatalf("after the first of the wanted table's two rebuilds the want reads %d, want it to stand at %d", got, wanted)
	}
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.wq_want_a", "public.wq_want_all"}) {
		t.Fatalf("the second pass after the want left the starts %q, want the wanted table's other graph next", got)
	}
	for _, index := range []string{"wq_want_a", "wq_want_all"} {
		if got := h.horizon(index); got <= wanted {
			t.Errorf("public.%s's horizon is %d, want one above the want's transaction ID %d", index, got, wanted)
		}
	}
	h.passAndSettle()
	if got := h.wanted("wq_want"); got != 0 {
		t.Errorf("with each graph's horizon above it the want still reads %d, want it cleared", got)
	}
	least := min(h.horizon("wq_want_a"), h.horizon("wq_want_all"))
	if horizon, ok := h.cleanHorizon("wq_want"); !ok || horizon != least {
		t.Errorf("the clean horizon is %d, %t, want %d, the least of the two graphs' horizons", horizon, ok, least)
	}
	served := h.linesWhere(LineWantServed, "table", "public.wq_want")
	if len(served) != 1 || h.field(served[0], "wanted_xid") != strconv.FormatUint(wanted, 10) ||
		h.field(served[0], "horizon") != strconv.FormatUint(least, 10) {
		t.Errorf("the want-served lines are %q, want one naming the want's transaction ID %d and the clean horizon %d", served, wanted, least)
	}
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.wq_want_a", "public.wq_want_all", "public.wq_due_a"}) {
		t.Errorf("once the want was served the starts are %q, want the due cycle's rebuild next", got)
	}
}

// TestAWantCommittedAfterTheHorizonReadSurvivesThatRebuild (cf-want): a transaction of the test's
// own wants a table and stays open while a pass starts the rebuild of the table's due graph, then
// commits once that rebuild has read its horizon. That horizon is the want's transaction ID, since
// the want's transaction was the oldest open, so the rebuild serves no want: the next pass rebuilds
// the graph again rather than clearing the want, and only the pass after clears it.
func TestAWantCommittedAfterTheHorizonReadSurvivesThatRebuild(t *testing.T) {
	// Not parallel: the rebuild's horizon equals the want's transaction ID only where no older
	// transaction of a test beside it is open.
	for attempt := 1; ; attempt++ {
		concluded := func() bool {
			h := newHarness(t, Config{})
			table := "ws" + strconv.Itoa(attempt)
			h.upkeep = h.buildWith(Config{Tables: named(t, "public."+table)})
			h.graphTable(table, true, "a")
			h.pause(true)
			h.pass()
			h.pause(false)
			tx, err := h.connect().Begin(h.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			wanted := h.wantIn(tx, table)
			h.pass()
			if started := h.startedHorizons(table + "_a"); len(started) != 1 {
				t.Fatalf("the pass over the due graph started %q, want one rebuild", started)
			}
			if err := tx.Commit(h.ctx); err != nil {
				t.Fatal(err)
			}
			h.idle(h.upkeep)
			if got := h.horizon(table + "_a"); got != wanted {
				t.Logf("attempt %d: the rebuild's horizon is %d, not the want's transaction ID %d: an older transaction was open, "+
					"so this attempt cannot tell a horizon equal to the want from one below it", attempt, got, wanted)
				return false
			}
			h.passAndSettle()
			if served := h.lines(LineWantServed); len(served) != 0 || h.wanted(table) != wanted {
				t.Fatalf("after the rebuild whose horizon equals the want's transaction ID, the pass logged the want served %q and the want reads %d, "+
					"want the want to stand at %d", served, h.wanted(table), wanted)
			}
			if started := h.startedHorizons(table + "_a"); len(started) != 2 {
				t.Fatalf("the pass after the want's commit started the rebuilds %q, want the graph rebuilt again", started)
			}
			h.passAndSettle()
			if got := h.wanted(table); got != 0 || len(h.lines(LineWantServed)) != 1 {
				t.Errorf("after a rebuild whose horizon is above the want's transaction ID the want reads %d, want it cleared and served once", got)
			}
			return true
		}()
		if concluded {
			return
		}
		if attempt == 3 {
			t.Fatal("in three attempts an older transaction was open at each rebuild's horizon read")
		}
	}
}

// TestAWantWaitsForAnOlderTransaction (cf-want): a transaction of the test's own takes a transaction
// ID and stays open; then a want of one named table commits, while another named table's cycle is
// due. While the older transaction stays open no rebuild could serve the want, so two passes take
// the due cycle's work and start no rebuild of the wanted table. Once the older transaction ends the
// next pass rebuilds the wanted table, and the pass after clears the want.
func TestAWantWaitsForAnOlderTransaction(t *testing.T) {
	// Not parallel: the older transaction is the test's own only where no test beside it holds one.
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.wo_due", "public.wo_want")})
	h.graphTable("wo_due", true, "a")
	h.graphTable("wo_want", false, "a")
	h.pause(true)
	h.pass()
	h.pause(false)
	older, err := h.connect().Begin(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = older.Rollback(context.Background()) }()
	if _, err := older.Exec(h.ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	wanted := h.want("wo_want")
	h.passAndSettle()
	h.passAndSettle()
	if started := h.startedHorizons("wo_want_a"); len(started) == 2 && started[0] == started[1] {
		t.Fatalf("two rebuilds of the wanted index record one horizon, %s: a rebuild started while a transaction older than the want "+
			"stays open serves nothing, and the next pass starts it again", started[0])
	}
	if started := h.started(StatementRebuild); slices.Contains(started, "public.wo_want_a") || !slices.Contains(started, "public.wo_due_a") {
		t.Fatalf("while a transaction older than the want stayed open the passes started %q, want the due cycle's work and no rebuild of the wanted table", started)
	}
	if err := older.Commit(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.passAndSettle()
	if started := h.startedHorizons("wo_want_a"); len(started) != 1 || xid(t, started[0]) <= wanted {
		t.Fatalf("once the older transaction ended the wanted index's rebuilds name the horizons %q, want one above the want's transaction ID %d", started, wanted)
	}
	h.passAndSettle()
	if got := h.wanted("wo_want"); got != 0 {
		t.Errorf("after the wanted rebuild the want reads %d, want it cleared", got)
	}
}
