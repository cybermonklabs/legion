package indexupkeep

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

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
// where the upkeep does not hold the table, and answers tx's transaction ID.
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

// wants is the transaction ID of each pending want of public.<table>, in order.
func (h *harness) wants(table string) []uint64 {
	h.t.Helper()
	rows, err := h.db.Pool.Query(h.ctx, `select wanted_xid::text from index_upkeep_wants where table_name = $1 order by wanted_xid`, "public."+table)
	if err != nil {
		h.t.Fatal(err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		h.t.Fatal(err)
	}
	wants := make([]uint64, len(texts))
	for i, text := range texts {
		wants[i] = xid(h.t, text)
	}
	return wants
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

// record runs one pass under the pause, which records each named table and graph and starts
// nothing, and lifts the pause.
func (h *harness) record() {
	h.t.Helper()
	h.pause(true)
	h.pass()
	h.pause(false)
}

// timed records a duration of one second for each rebuild and the cleanup of each of tables, as a
// pass reads them after each has run once, so the room cut leaves a want room beside a due cycle.
func (h *harness) timed(tables ...string) {
	h.t.Helper()
	for _, table := range tables {
		h.exec(`update index_upkeep set rebuild_seconds = 1 where table_name = $1`, "public."+table)
		h.exec(`update index_upkeep_tables set cleanup_seconds = 1 where table_name = $1`, "public."+table)
	}
}

// noOlderTransaction waits until no backend of the server but the caller's own holds a transaction
// ID below below: the tests that judge a horizon read against a transaction ID can tell the cases
// apart only while the transactions they open are the oldest the server runs. Background work can
// hold one for a moment; one that stays fails the test as one it cannot judge.
func (h *harness) noOlderTransaction(below uint64) {
	h.t.Helper()
	testwait.Until(h.t, "no other transaction older than "+strconv.FormatUint(below, 10)+" on the server", func() (struct{}, bool) {
		var older int
		err := h.db.Pool.QueryRow(h.ctx, `select count(*) from pg_stat_activity where backend_xid is not null
			and pid <> pg_backend_pid() and age(backend_xid) > age(($1::bigint % 4294967296)::text::xid)`, int64(below)).Scan(&older)
		return struct{}{}, err == nil && older == 0
	})
}

// TestARebuildRecordsTheHorizonItReadBeforeItsReindex (cf-want): a named table's one HNSW index is
// built over a function that sleeps 10 ms for each row, so its rebuild's build runs for seconds.
// Once the build has taken its snapshot and indexed a row, a transaction of the test's own replaces
// one row's vector and, once no older transaction runs on the server, commits. The record keeps for
// the rebuilt index, with the file node it produced, a horizon at most that transaction's ID, the
// horizon its start line and its end line name; a horizon read after the REINDEX ends would be above
// it. The control shows that the rebuilt index holds the replaced version: within one transaction, a
// forced scan of it for the replaced vector returns one more entry than it fetches live rows.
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
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(h.ctx, `update hz set embedding = '[7,7,7]' where id = 1`); err != nil {
		t.Fatal(err)
	}
	var text string
	if err := tx.QueryRow(h.ctx, `select pg_current_xact_id()::text`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	replaced := xid(t, text)
	h.noOlderTransaction(replaced)
	if err := tx.Commit(h.ctx); err != nil {
		t.Fatal(err)
	}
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
	var matched bool
	if err := h.db.Pool.QueryRow(h.ctx, `select u.rebuild_filenode = c.relfilenode and u.index_oid = c.oid from index_upkeep u
		join pg_class c on c.oid = 'public.hz_graph'::regclass where u.index_name = 'public.hz_graph'`).Scan(&matched); err != nil || !matched {
		t.Errorf("the record's OID and file node of public.hz_graph match pg_class: %t, %v, want both to match", matched, err)
	}

	scan, err := h.connect().Begin(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = scan.Rollback(context.Background()) }()
	counts := func() (returned, fetched int64) {
		if err := scan.QueryRow(h.ctx, `select pg_stat_get_xact_tuples_returned('hz_graph'::regclass), pg_stat_get_xact_tuples_fetched('hz_graph'::regclass)`).
			Scan(&returned, &fetched); err != nil {
			t.Fatal(err)
		}
		return returned, fetched
	}
	if _, err := scan.Exec(h.ctx, `set local enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	returnedBefore, fetchedBefore := counts()
	var nearest int
	if err := scan.QueryRow(h.ctx, `select id from hz order by hz_slow(embedding)::vector(3) <-> '[5,5,5]' limit 1`).Scan(&nearest); err != nil {
		t.Fatal(err)
	}
	returnedAfter, fetchedAfter := counts()
	returned, fetched := returnedAfter-returnedBefore, fetchedAfter-fetchedBefore
	if nearest != 1 || returned != fetched+1 {
		t.Errorf("control: the rebuilt index's scan for the replaced vector answered row %d, returned %d entries and fetched %d live rows, "+
			"want row 1 and one entry more than live rows, the replaced version's", nearest, returned, fetched)
	}
}

// TestACancelledRebuildKeepsTheIndexsHorizon (cf-want): a rebuild that pg_cancel_backend ends, while
// its REINDEX waits for a writer of the test's own, changes neither the index's recorded horizon nor
// its file node: they stay those of its last completed rebuild.
func TestACancelledRebuildKeepsTheIndexsHorizon(t *testing.T) {
	// Not parallel: each want has priority only while no older transaction runs on the server.
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.chz")})
	h.graphTable("chz", false, "a")
	h.record()
	h.noOlderTransaction(h.want("chz"))
	h.passAndSettle()
	before := h.horizon("chz_a")
	if before == 0 {
		t.Fatal("the wanted rebuild recorded no horizon")
	}
	h.noOlderTransaction(h.want("chz"))
	release := h.writer("chz")
	defer release()
	h.pass()
	h.signal(h.waiting(store.MaintenanceReindexApplication), false)
	h.idle(h.upkeep)
	ended := h.linesWhere(LineRebuild, "index", "public.chz_a")
	if len(ended) != 2 || h.field(ended[1], "outcome") != string(OutcomeCancelled) {
		t.Fatalf("the rebuilds logged %q, want a second line, cancelled", ended)
	}
	if got := h.horizon("chz_a"); got != before {
		t.Errorf("after a rebuild that pg_cancel_backend ended, rebuild_horizon is %d, want it unchanged at %d", got, before)
	}
}

// TestAFoundRebuildRecordsNoHorizon (cf-want): a rebuild whose sender's context ends while it waits
// for a writer, as a stopping server's does, runs on to its end unrecorded, and no pass sees it
// build; the successor's pass finds it completed and records the index's new OID with no horizon,
// since nothing shows that the index the name now names is the one the rebuild produced, so the
// table has no clean horizon. The found line still names the horizon the start read.
func TestAFoundRebuildRecordsNoHorizon(t *testing.T) {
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
	started := h.startedHorizons("fhz_a")
	if len(started) != 1 || started[0] == "" {
		t.Fatalf("the start lines name the horizons %q, want one", started)
	}
	h.passOf(h.buildWith(config))
	found := h.linesWhere(LineRebuild, "index", "public.fhz_a")
	if len(found) != 1 || h.field(found[0], "outcome") != string(OutcomeCompletedFound) {
		t.Fatalf("the successor logged %q, want one completed_found line", found)
	}
	if got := h.horizon("fhz_a"); got != 0 || h.field(found[0], "horizon") != started[0] {
		t.Errorf("after a found completion the record holds the horizon %d and the line names %s, want none recorded and the start's %s named",
			got, h.field(found[0], "horizon"), started[0])
	}
	if horizon, ok := h.cleanHorizon("fhz"); ok {
		t.Errorf("after a found completion the table's clean horizon is %d, want none", horizon)
	}
}

// TestAWantGoesBeforeACyclesRebuildAndAlternatesWithIt (cf-want): two named tables of two graphs each,
// one whose cycle is due (its option off at first sight) and one with no cycle due. After a want of
// the second, the first pass starts the rebuild of the wanted table's smallest graph, not the due
// cycle's rebuild, and records the want, with the wanted table and its transaction ID, as what held
// the due cycle. The next pass starts the due cycle's rebuild, and the want stands while the wanted
// table's other graph has no horizon. The pass after rebuilds that graph; then each wanted graph has
// a horizon above the want's transaction ID, and the next pass deletes the want, logs it served with
// the clean horizon, the least of the two, and starts the due cycle's other rebuild. The cycle's owed
// cleanup follows.
func TestAWantGoesBeforeACyclesRebuildAndAlternatesWithIt(t *testing.T) {
	// Not parallel: the want has priority only while no older transaction runs on the server.
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.wq_due", "public.wq_want")})
	h.graphTable("wq_due", true, "a", "all")
	h.graphTable("wq_want", false, "a", "all")
	h.record()
	h.timed("wq_due", "wq_want")
	wanted := h.want("wq_want")
	h.noOlderTransaction(wanted)
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.wq_want_a"}) {
		t.Fatalf("the first pass after the want started %q, want the rebuild of the wanted table's smallest graph, public.wq_want_a, "+
			"not the rebuild of the older due cycle", got)
	}
	if held := h.held("wq_due"); held["reason"] != "want" || held["table"] != "public.wq_want" || held["wanted_xid"] != float64(wanted) {
		t.Fatalf("after the wanted rebuild's start the record keeps %v as what held the due cycle, want the want of public.wq_want, %d", held, wanted)
	}
	h.passAndSettle()
	if got := h.wants("wq_want"); !slices.Equal(got, []uint64{wanted}) {
		t.Fatalf("after the first of the wanted table's two rebuilds the wants read %v, want the want to stand at %d", got, wanted)
	}
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.wq_want_a", "public.wq_due_a", "public.wq_want_all"}) {
		t.Fatalf("the next two passes left the starts %q, want the due cycle's rebuild and then the wanted table's other graph", got)
	}
	for _, index := range []string{"wq_want_a", "wq_want_all"} {
		if got := h.horizon(index); got <= wanted {
			t.Errorf("public.%s's horizon is %d, want one above the want's transaction ID %d", index, got, wanted)
		}
	}
	h.passAndSettle()
	if got := h.wants("wq_want"); len(got) != 0 {
		t.Errorf("with each graph's horizon above it the wants read %v, want none", got)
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
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.wq_want_a", "public.wq_due_a", "public.wq_want_all", "public.wq_due_all"}) {
		t.Errorf("once the want was served the starts are %q, want the due cycle's other rebuild next", got)
	}
	h.passAndSettle()
	if got := h.started(StatementCleanup); !slices.Equal(got, []string{"public.wq_due"}) {
		t.Errorf("after the cycle's last rebuild the cleanups started are %q, want the cycle's own", got)
	}
}

// TestAnOwedCleanupGoesBeforeAWant (cf-want): with a cycle that has rebuilt each of its graphs and
// owes its cleanup, and a want of another table, the first pass starts the owed cleanup, since a
// delay past the restart window throws away that cycle's rebuilds; the next pass starts the wanted
// rebuild.
func TestAnOwedCleanupGoesBeforeAWant(t *testing.T) {
	// Not parallel: the want has priority only while no older transaction runs on the server.
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.oc_owed", "public.oc_want")})
	h.graphTable("oc_owed", false, "a")
	h.graphTable("oc_want", false, "a")
	h.record()
	h.owe("oc_owed")
	wanted := h.want("oc_want")
	h.noOlderTransaction(wanted)
	h.passAndSettle()
	if cleaned, rebuilt := h.started(StatementCleanup), h.started(StatementRebuild); !slices.Equal(cleaned, []string{"public.oc_owed"}) || len(rebuilt) != 0 {
		t.Fatalf("the first pass started the cleanups %q and the rebuilds %q, want the owed cleanup alone", cleaned, rebuilt)
	}
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.oc_want_a"}) {
		t.Errorf("the next pass started the rebuilds %q, want the wanted one", got)
	}
}

// TestAStreamOfWantsCannotStarveADueCycle (cf-want): before every pass a new want of a one-graph
// table commits, so that table always has a want no rebuild has served; a second table's cycle of
// two graphs is due. Within eight passes that cycle still rebuilds each of its graphs and completes
// with its cleanup, since a wanted rebuild gives the next start to the due cycle.
func TestAStreamOfWantsCannotStarveADueCycle(t *testing.T) {
	// Not parallel: each want has priority only while no older transaction runs on the server.
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.st_due", "public.st_want")})
	h.graphTable("st_due", true, "a", "all")
	h.graphTable("st_want", false, "a")
	h.record()
	h.timed("st_due", "st_want")
	for pass := 1; pass <= 8; pass++ {
		h.noOlderTransaction(h.want("st_want"))
		h.passAndSettle()
		if len(h.cleaned("st_due")) == 1 {
			if wanted := h.started(StatementRebuild); slices.Index(wanted, "public.st_want_a") < 0 {
				t.Errorf("the starts %q hold no wanted rebuild, want the wants served beside the cycle", wanted)
			}
			return
		}
	}
	t.Errorf("with a want before every pass the due cycle did not complete within eight passes; the starts: %q, the cleanups: %q",
		h.started(StatementRebuild), h.started(StatementCleanup))
}

// TestAWantCommittedAfterTheHorizonReadSurvivesThatRebuild (cf-want): a committed want of a table
// with one graph and no cycle due makes a pass start its rebuild while a second want's transaction,
// the oldest the server runs, stays open, and commits only once that rebuild has read its horizon.
// That horizon is the second want's transaction ID, so the rebuild serves the first want and not the
// second: the next pass deletes the first want alone and rebuilds the graph again, and only the pass
// after deletes the second.
func TestAWantCommittedAfterTheHorizonReadSurvivesThatRebuild(t *testing.T) {
	// Not parallel: the rebuild's horizon equals the open want's transaction ID only where no older
	// transaction of a test beside it is open.
	for attempt := 1; ; attempt++ {
		concluded := func() bool {
			h := newHarness(t, Config{})
			table := "ws" + strconv.Itoa(attempt)
			h.upkeep = h.buildWith(Config{Tables: named(t, "public."+table)})
			h.graphTable(table, false, "a")
			h.record()
			first := h.want(table)
			tx, err := h.connect().Begin(h.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			second := h.wantIn(tx, table)
			h.noOlderTransaction(first)
			h.pass()
			if started := h.startedHorizons(table + "_a"); len(started) != 1 {
				t.Fatalf("the pass over the wanted graph started %q, want one rebuild", started)
			}
			if err := tx.Commit(h.ctx); err != nil {
				t.Fatal(err)
			}
			h.idle(h.upkeep)
			if got := h.horizon(table + "_a"); got != second {
				t.Logf("attempt %d: the rebuild's horizon is %d, not the open want's transaction ID %d: an older transaction was open, "+
					"so this attempt cannot tell a horizon equal to the want from one below it", attempt, got, second)
				return false
			}
			h.passAndSettle()
			if got := h.wants(table); !slices.Equal(got, []uint64{second}) {
				t.Fatalf("after the rebuild whose horizon equals the second want's transaction ID the wants read %v, "+
					"want the second want to stand at %d and the first, %d, served", got, second, first)
			}
			if started := h.startedHorizons(table + "_a"); len(started) != 2 {
				t.Fatalf("the pass after the second want's commit started the rebuilds %q, want the graph rebuilt again", started)
			}
			h.passAndSettle()
			if got := h.wants(table); len(got) != 0 {
				t.Errorf("after a rebuild whose horizon is above the second want's transaction ID the wants read %v, want none", got)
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
// ID, holds no lock on either table and no snapshot, and stays open, the oldest the server runs; then
// a want of one named table commits, while another named table's cycle is due. While the older
// transaction stays open no rebuild could serve the want, so four passes take the due cycle's
// rebuild and its cleanup and start no rebuild of the wanted table. Once the older transaction ends
// the next pass rebuilds the wanted table, and the pass after deletes the want.
func TestAWantWaitsForAnOlderTransaction(t *testing.T) {
	// Not parallel: the older transaction is the test's own only where no test beside it holds one.
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.wo_due", "public.wo_want")})
	h.graphTable("wo_due", true, "a")
	h.graphTable("wo_want", false, "a")
	h.record()
	older, err := h.connect().Begin(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = older.Rollback(context.Background()) }()
	var olderText string
	if err := older.QueryRow(h.ctx, `select pg_current_xact_id()::text`).Scan(&olderText); err != nil {
		t.Fatal(err)
	}
	// The ID's read leaves the extended protocol's unnamed portal, and its snapshot, open; a statement
	// on the simple protocol drops it, so the older transaction holds an ID and no snapshot, which a
	// REINDEX CONCURRENTLY would wait for.
	if _, err := older.Exec(h.ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	h.noOlderTransaction(xid(t, olderText))
	wanted := h.want("wo_want")
	for range 4 {
		h.passAndSettle()
	}
	if started := h.startedHorizons("wo_want_a"); len(started) == 2 && started[0] == started[1] {
		t.Fatalf("two rebuilds of the wanted index record one horizon, %s: a rebuild started while a transaction older than the want "+
			"stays open serves nothing, and the next pass starts it again", started[0])
	}
	if started, cleaned := h.started(StatementRebuild), h.started(StatementCleanup); !slices.Equal(started, []string{"public.wo_due_a"}) ||
		!slices.Equal(cleaned, []string{"public.wo_due"}) {
		t.Fatalf("while a transaction older than the want stayed open the passes started the rebuilds %q and the cleanups %q, "+
			"want the due cycle's rebuild and cleanup and no rebuild of the wanted table", started, cleaned)
	}
	if err := older.Commit(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.noOlderTransaction(wanted)
	h.passAndSettle()
	if started := h.startedHorizons("wo_want_a"); len(started) != 1 || xid(t, started[0]) <= wanted {
		t.Fatalf("once the older transaction ended the wanted index's rebuilds name the horizons %q, want one above the want's transaction ID %d", started, wanted)
	}
	h.passAndSettle()
	if got := h.wants("wo_want"); len(got) != 0 {
		t.Errorf("after the wanted rebuild the wants read %v, want none", got)
	}
}

// TestAWantedRebuildTakesTheRebuildGuards (cf-want): under the pause a want starts nothing, and its
// refusal line names the pause, the wanted index and the want's transaction ID. With free disk that
// covers a due cycle's small graph but not the wanted table's large one, the wanted rebuild is
// refused by disk and logged, and the same pass goes on to the due cycle's rebuild.
func TestAWantedRebuildTakesTheRebuildGuards(t *testing.T) {
	// Not parallel: the want has priority only while no older transaction runs on the server.
	const gib = int64(1) << 30
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.wg_due", "public.wg_want")})
	h.graphTable("wg_due", true, "a")
	h.graphTable("wg_want", false, "all")
	h.record()
	h.timed("wg_due", "wg_want")
	wanted := h.want("wg_want")
	h.noOlderTransaction(wanted)
	h.pause(true)
	h.passAndSettle()
	refused := h.linesWhere(LineRefused, "index", "public.wg_want_all")
	if len(h.lines(LineStarted)) != 0 || len(refused) != 1 || h.field(refused[0], "guard") != string(GuardPause) ||
		h.field(refused[0], "wanted_xid") != strconv.FormatUint(wanted, 10) {
		t.Fatalf("under the pause the pass started %q and refused %q, want nothing started and the wanted rebuild refused by the pause",
			h.lines(LineStarted), refused)
	}
	h.pause(false)
	small, large := h.size("wg_due_a"), h.size("wg_want_all")
	if small >= large {
		t.Fatalf("control: public.wg_due_a holds %d bytes and public.wg_want_all %d, want the due graph the smaller", small, large)
	}
	h.writeGauge(gauged(100*gib-9*gib-(small+large), 0, 16, "1m", 0.1, 16))
	h.passAndSettle()
	refused = h.linesWhere(LineRefused, "index", "public.wg_want_all")
	if len(refused) != 2 || h.field(refused[1], "guard") != string(GuardDisk) {
		t.Fatalf("with free disk short of the wanted graph's need the refusals are %q, want a second, by disk", refused)
	}
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.wg_due_a"}) {
		t.Errorf("after the wanted rebuild's refusal the pass started %q, want the due cycle's rebuild", got)
	}
}

// TestAWantedRebuildKeepsTheBaselineOutsideACycle (cf-want): a wanted rebuild of a table whose cycle
// is not due records the index's new OID, its file node and its horizon, and keeps the size,
// population, counters and time of the index's baseline, from which its cycle falls due; it adds
// nothing to the table's cycle.
func TestAWantedRebuildKeepsTheBaselineOutsideACycle(t *testing.T) {
	// Not parallel: the want has priority only while no older transaction runs on the server.
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.wb")})
	h.graphTable("wb", false, "a")
	h.record()
	read := func() (baseline string, oid uint32, rebuilt []string, due *time.Time) {
		if err := h.db.Pool.QueryRow(h.ctx, `select format('%s %s %s %s %s', u.size_bytes, u.population, u.tup_upd, u.tup_del, u.baseline_at),
			u.index_oid, t.rebuilt, t.cycle_due_at from index_upkeep u join index_upkeep_tables t on t.table_name = u.table_name
			where u.index_name = 'public.wb_a'`).Scan(&baseline, &oid, &rebuilt, &due); err != nil {
			t.Fatal(err)
		}
		return baseline, oid, rebuilt, due
	}
	before, oidBefore, _, _ := read()
	h.exec(`update wb set embedding = array[random(), random(), random()]::vector where id % 10 = 0`)
	wanted := h.want("wb")
	h.noOlderTransaction(wanted)
	h.passAndSettle()
	after, oidAfter, rebuilt, due := read()
	if oidAfter == oidBefore || oidAfter != h.oid("wb_a") || h.horizon("wb_a") <= wanted {
		t.Fatalf("after the wanted rebuild the record holds OID %d (it was %d, pg_class reads %d) and the horizon %d, "+
			"want the new OID and a horizon above the want's transaction ID %d", oidAfter, oidBefore, h.oid("wb_a"), h.horizon("wb_a"), wanted)
	}
	if after != before || len(rebuilt) != 0 || due != nil {
		t.Errorf("after the wanted rebuild outside a cycle the baseline reads %q (it was %q), the cycle's rebuilt %q and its due time %v, "+
			"want the baseline unchanged, nothing rebuilt in a cycle and none due", after, before, rebuilt, due)
	}
}

// TestAnOpenWantBlocksNoPassWrite (cf-want): a caller's transaction wants a named table and stays open
// while passes write that table's record: a refusal by the pause that records what held its cycle,
// with the overdue warning; the near-limit cancel of the table's running rebuild, which records
// freezing as what held the cycle; and the rebuild that then completes, which takes a new baseline.
// Each pass and each statement's end finishes within its bound while the want's transaction stays
// open.
func TestAnOpenWantBlocksNoPassWrite(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	config := Config{Tables: named(t, "public.ow"), CycleDeadline: time.Millisecond}
	h.upkeep = h.buildWith(config)
	h.graphTable("ow", true, "a")
	h.record()
	caller, err := h.connect().Begin(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = caller.Rollback(context.Background()) }()
	h.wantIn(caller, "ow")
	// A statement on the simple protocol drops the extended protocol's unnamed portal, and the snapshot
	// it holds: a REINDEX CONCURRENTLY waits for any transaction of the database that holds an older
	// snapshot, whatever it is, and this test is about the locks of the want alone.
	if _, err := caller.Exec(h.ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	within := func(what string, pass func()) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			pass()
		}()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatalf("%s did not finish within 30 s while the want's transaction stayed open", what)
		}
	}
	h.pause(true)
	within("a pass under the pause", h.pass)
	if held := h.held("ow"); held["reason"] != "guard" || h.logged(LineOverdue) == 0 {
		t.Fatalf("under the pause the record keeps %v as what held the cycle and the overdue warning was logged %d time(s), "+
			"want the guard and the warning", held, h.logged(LineOverdue))
	}
	h.pause(false)
	release := h.writer("ow")
	defer release()
	within("a pass that starts the rebuild", h.pass)
	h.waiting(store.MaintenanceReindexApplication)
	within("the near-limit pass", func() { h.passOf(h.buildWith(Config{Tables: config.Tables, NearLimit: 1})) })
	within("the cancelled rebuild's end", func() { h.idle(h.upkeep) })
	if held := h.held("ow"); held["reason"] != "freezing" {
		t.Fatalf("after the near-limit cancel the record keeps %v as what held the cycle, want freezing", held)
	}
	release()
	within("a pass and the rebuild it starts", h.passAndSettle)
	ended := h.linesWhere(LineRebuild, "index", "public.ow_a")
	if len(ended) != 2 || h.field(ended[1], "outcome") != string(OutcomeCompleted) || h.horizon("ow_a") == 0 {
		t.Errorf("while the want's transaction stayed open the rebuilds logged %q and recorded the horizon %d, want a second, completed, "+
			"with its horizon", ended, h.horizon("ow_a"))
	}
}

// slowGraph creates public.<table>, with vacuum_index_cleanup off and 400 rows, and one HNSW index
// <table>_graph over a function that sleeps 10 ms for each row, so a rebuild's build runs for
// seconds.
func (h *harness) slowGraph(table string) {
	h.t.Helper()
	ident := pgx.Identifier{table}.Sanitize()
	slow := pgx.Identifier{table + "_slow"}.Sanitize()
	h.exec(`create function ` + slow + `(v vector) returns vector immutable language plpgsql as $$ begin perform pg_sleep(0.01); return v; end $$`)
	h.exec(`create table ` + ident + ` (id int primary key, embedding vector(3)) with (autovacuum_enabled = false, vacuum_index_cleanup = off)`)
	h.exec(`insert into ` + ident + ` select g, array[random(), random(), random()]::vector from generate_series(1, 400) g`)
	h.exec(`create index ` + pgx.Identifier{table + "_graph"}.Sanitize() + ` on ` + ident + ` using hnsw ((` + slow + `(embedding)::vector(3)) vector_l2_ops)`)
	h.exec(`analyze ` + ident)
}

// building waits until the maintenance rebuild of h's database is building its new index and has
// indexed a row.
func (h *harness) building() {
	h.t.Helper()
	testwait.Until(h.t, "the rebuild's build to have indexed a row", func() (struct{}, bool) {
		var n int
		err := h.db.Pool.QueryRow(h.ctx, `select count(*) from pg_stat_progress_create_index p join pg_stat_activity a on a.pid = p.pid
			where p.datname = current_database() and a.application_name = $1 and p.phase like 'building index%' and p.tuples_done > 0`,
			store.MaintenanceReindexApplication).Scan(&n)
		return struct{}{}, err == nil && n > 0
	})
}

// TestAFoundRebuildRecordsTheHorizonOfTheIndexAPassSawItBuild (cf-want): a rebuild whose sender's
// context ends while it builds, as a stopping server's does, runs on to its end unrecorded; a pass
// of a successor while it builds records the OID and the file node of the index it builds. The
// successor's pass after its end finds it completed and, as the index's name then names that OID
// and file node, records the horizon its start line named. A found completion that no pass saw
// build records none (TestAFoundRebuildRecordsNoHorizon).
func TestAFoundRebuildRecordsTheHorizonOfTheIndexAPassSawItBuild(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	config := Config{Tables: named(t, "public.fs")}
	h.upkeep = h.buildWith(config)
	h.slowGraph("fs")
	stopping, stop := context.WithCancel(h.ctx)
	h.upkeep.Pass(stopping)
	h.building()
	h.passOf(h.buildWith(config))
	var sampled *int64
	if err := h.db.Pool.QueryRow(h.ctx, `select (rebuild_readings->>'new_oid')::bigint from index_upkeep where index_name = 'public.fs_graph'`).
		Scan(&sampled); err != nil || sampled == nil {
		t.Fatalf("a pass while the rebuild built recorded the new index %v, %v, want its OID", sampled, err)
	}
	stop()
	h.keyFree()
	h.idle(h.upkeep)
	started := h.startedHorizons("fs_graph")
	if len(started) != 1 || started[0] == "" {
		t.Fatalf("the start lines name the horizons %q, want one", started)
	}
	h.passOf(h.buildWith(config))
	found := h.linesWhere(LineRebuild, "index", "public.fs_graph")
	if len(found) != 1 || h.field(found[0], "outcome") != string(OutcomeCompletedFound) || uint32(*sampled) != h.oid("fs_graph") {
		t.Fatalf("the successor logged %q, and the sampled OID %d against the index's %d, want one completed_found line and the sampled OID",
			found, *sampled, h.oid("fs_graph"))
	}
	if got := strconv.FormatUint(h.horizon("fs_graph"), 10); got != started[0] || h.field(found[0], "horizon") != started[0] {
		t.Errorf("after a found completion of the index a pass saw it build, the record holds the horizon %s and the line names %s, "+
			"want the horizon of the start line, %s", got, h.field(found[0], "horizon"), started[0])
	}
}

// TestAWantedRebuildRestartsNoCycle (cf-want): a cycle of two graphs whose restart window is 2 s
// rebuilds its first graph; a wanted rebuild of another table then runs past that window, held by a
// writer. A pass while it runs logs no restart, since a start is undecided; the pass after its end
// logs none either and rebuilds the cycle's second graph: the window runs from the later of the
// cycle's last rebuild and the end of another table's last statement.
func TestAWantedRebuildRestartsNoCycle(t *testing.T) {
	// Not parallel: each want has priority only while no older transaction runs on the server.
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.rw_due", "public.rw_want"), RestartWindow: 2 * time.Second})
	h.graphTable("rw_due", true, "a", "all")
	h.graphTable("rw_want", false, "a")
	h.record()
	h.timed("rw_due", "rw_want")
	h.noOlderTransaction(h.want("rw_want"))
	h.passAndSettle()
	// The second want commits before the cycle's rebuild, so no wait of the test's falls inside the
	// 2 s window that runs from that rebuild's end.
	h.noOlderTransaction(h.want("rw_want"))
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.rw_want_a", "public.rw_due_a"}) {
		t.Fatalf("the first two passes started %q, want the wanted rebuild and the cycle's first", got)
	}
	release := h.writer("rw_want")
	defer release()
	h.pass()
	h.waiting(store.MaintenanceReindexApplication)
	testwait.Pause(3 * time.Second)
	h.pass()
	if restarted := h.lines(LineCycleRestarted); len(restarted) != 0 {
		t.Fatalf("the pass during the wanted rebuild logged the restarts %q, want none while a start is undecided", restarted)
	}
	release()
	h.idle(h.upkeep)
	h.passAndSettle()
	if restarted := h.lines(LineCycleRestarted); len(restarted) != 0 {
		t.Errorf("after a wanted rebuild that ran past the restart window the pass logged the restarts %q, want none", restarted)
	}
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.rw_want_a", "public.rw_due_a", "public.rw_want_a", "public.rw_due_all"}) {
		t.Errorf("the starts are %q, want the cycle's second graph after the long wanted rebuild, not its first again", got)
	}
}

// TestEachOwedCleanupGoesFirst (cf-want): with one cycle due for an hour with a rebuild left, and a
// second, due since now, that owes its cleanup, the pass starts the second's cleanup, not the first
// cycle's rebuild.
func TestEachOwedCleanupGoesFirst(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.ec_old", "public.ec_owes")})
	h.graphTable("ec_old", true, "a")
	h.graphTable("ec_owes", false, "a")
	h.record()
	h.exec(`update index_upkeep_tables set cycle_due_at = now() - interval '1 hour' where table_name = 'public.ec_old'`)
	h.owe("ec_owes")
	h.passAndSettle()
	if cleaned, rebuilt := h.started(StatementCleanup), h.started(StatementRebuild); !slices.Equal(cleaned, []string{"public.ec_owes"}) || len(rebuilt) != 0 {
		t.Errorf("the pass started the cleanups %q and the rebuilds %q, want the cleanup the later cycle owes alone", cleaned, rebuilt)
	}
}

// TestARefusedCycleKeepsItsGuardAsWhatHeldIt (cf-want): with the turn the cycle's, a due cycle whose
// rebuild the disk guard refuses records that guard as what held it; the want's rebuild that the same
// pass then starts leaves that record as it is.
func TestARefusedCycleKeepsItsGuardAsWhatHeldIt(t *testing.T) {
	// Not parallel: the want has priority only while no older transaction runs on the server.
	const gib = int64(1) << 30
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.rk_due", "public.rk_want")})
	h.graphTable("rk_due", true, "all")
	h.graphTable("rk_want", false, "a")
	h.record()
	h.noOlderTransaction(h.want("rk_want"))
	h.exec(`update index_upkeep_state set cycle_turn = true`)
	small, large := h.size("rk_want_a"), h.size("rk_due_all")
	if small >= large {
		t.Fatalf("control: public.rk_want_a holds %d bytes and public.rk_due_all %d, want the wanted graph the smaller", small, large)
	}
	h.writeGauge(gauged(100*gib-9*gib-(small+large), 0, 16, "1m", 0.1, 16))
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.rk_want_a"}) {
		t.Fatalf("the pass started %q, want the wanted rebuild after the cycle's refusal", got)
	}
	if held := h.held("rk_due"); held["reason"] != "guard" || held["guard"] != string(GuardDisk) {
		t.Errorf("after the cycle's refusal and the want's start the record keeps %v as what held the cycle, want the disk guard", held)
	}
}

// TestWantsAlternateUntilHalfTheDeadlineThenWait (cf-want): with a cycle deadline of 10 h and each
// statement's duration recorded at 1 s, a want and a cycle of three graphs take turns while the
// cycle has been due for less than 5 h. Once it has been due for 5 h 1 min, the cycle takes every
// turn though the room cut would still admit the want: its two other graphs and its cleanup go
// before a pending want, which the pass logs held once, naming the cycle and the cut half_deadline;
// the want's rebuild follows the cycle's end.
func TestWantsAlternateUntilHalfTheDeadlineThenWait(t *testing.T) {
	// Not parallel: each want has priority only while no older transaction runs on the server.
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.hd_due", "public.hd_want"), CycleDeadline: 10 * time.Hour})
	h.graphTable("hd_due", true, "a", "b", "all")
	h.graphTable("hd_want", false, "a")
	h.record()
	h.timed("hd_due", "hd_want")
	h.noOlderTransaction(h.want("hd_want"))
	h.passAndSettle()
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.hd_want_a", "public.hd_due_a"}) {
		t.Fatalf("before half the deadline the starts are %q, want the want and the cycle in turn", got)
	}
	wanted := h.want("hd_want")
	h.noOlderTransaction(wanted)
	h.exec(`update index_upkeep_tables set cycle_due_at = now() - interval '5 hours 1 minute' where table_name = 'public.hd_due'`)
	h.passAndSettle()
	h.passAndSettle()
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.hd_want_a", "public.hd_due_a", "public.hd_due_b", "public.hd_due_all"}) {
		t.Fatalf("past half the deadline the starts are %q, want the cycle's two other graphs before the pending want", got)
	}
	held := h.lines(LineWantHeld)
	if len(held) != 1 || h.field(held[0], "table") != "public.hd_want" || h.field(held[0], "cycle") != "public.hd_due" ||
		h.field(held[0], "wanted_xid") != strconv.FormatUint(wanted, 10) || h.field(held[0], "cut") != "half_deadline" ||
		h.field(held[0], "half_deadline") != "5h0m0s" {
		t.Errorf("the want-held lines are %q, want one naming the wanted table, the cycle, the want's transaction ID, the cut half_deadline and 5h0m0s", held)
	}
	h.passAndSettle()
	h.passAndSettle()
	if cleaned, got := h.started(StatementCleanup), h.started(StatementRebuild); !slices.Equal(cleaned, []string{"public.hd_due"}) ||
		!slices.Equal(got, []string{"public.hd_want_a", "public.hd_due_a", "public.hd_due_b", "public.hd_due_all", "public.hd_want_a"}) {
		t.Errorf("after the cycle's last rebuild the cleanups are %q and the rebuilds %q, want the cycle's cleanup and then the want's rebuild", cleaned, got)
	}
}

// TestACycleWhoseOwnCleanupIsCancelledStartsAgainPastTheWindow (cf-want): a cycle whose restart
// window is 2 s rebuilds its graph; its cleanup then waits behind a lock past the window, and a
// cancel ends it. The next pass starts the cycle again and rebuilds the graph again: the cycle's
// own cancelled statement moves no window, only another table's statements do.
func TestACycleWhoseOwnCleanupIsCancelledStartsAgainPastTheWindow(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.cw"), RestartWindow: 2 * time.Second})
	h.graphTable("cw", true, "a")
	h.passAndSettle()
	release := h.slow("cw")
	defer release()
	h.pass()
	pid := h.waiting(store.MaintenanceCleanupApplication)
	testwait.Pause(3 * time.Second)
	h.signal(pid, false)
	h.idle(h.upkeep)
	release()
	if ended := h.lines(LineCleanup); len(ended) != 1 || h.field(ended[0], "outcome") != string(OutcomeCancelled) {
		t.Fatalf("the cleanup logged %q, want one cancelled line", ended)
	}
	h.passAndSettle()
	if restarted := h.lines(LineCycleRestarted); len(restarted) != 1 {
		t.Errorf("after the cycle's own cleanup was cancelled past the window the pass logged the restarts %q, want one", restarted)
	}
	if got := h.started(StatementRebuild); !slices.Equal(got, []string{"public.cw_a", "public.cw_a"}) {
		t.Errorf("the starts are %q, want the cycle's graph rebuilt again", got)
	}
}

// TestAWantThatLeavesTheCycleNoRoomWaits (cf-want): a cycle due now of two graphs, a and all, whose
// rebuilds the record holds at 900 s each, and a want of a one-graph table. In each row the first
// pass, though the turn is the want's, starts the cycle's rebuild and logs the want held, with its
// cut, where the cut applies:
//   - no room: deadline 1 h, the cleanup at 900 s, so 2,700 s are left, and the want's 1,200 s
//     would end the cycle past its deadline: held, deadline_room, the remainder 45m0s and the
//     want's 20m0s;
//   - room: the same with the want's 600 s, which fits: the want's rebuild starts;
//   - unrecorded: deadline 100 h, the cleanup unrecorded, as before a table's first cleanup, and the
//     want's 600 s: held, unrecorded, naming the cleanup, though any duration under 99 h for it
//     would leave room;
//   - the want unrecorded: deadline 100 h, the cleanup at 900 s and the want's graph unrecorded:
//     held, unrecorded, naming the want's rebuild;
//   - rebuilt: deadline 1 h, the cleanup at 900 s, and the cycle has rebuilt graph a, so 1,800 s are
//     left and the want's 1,500 s fits: the want's rebuild starts;
//   - the cycle's own table: deadline 50 min, the cleanup at 900 s, and the want is of the due table
//     itself, whose graph a the cycle has not rebuilt: the want's rebuild of that graph is a step of
//     the cycle, so no cut holds it, though 2,700 s and its 900 s pass 50 min, and it starts first,
//     naming the want's transaction ID.
func TestAWantThatLeavesTheCycleNoRoomWaits(t *testing.T) {
	// Not parallel: each want has priority only while no older transaction runs on the server.
	for _, row := range []struct {
		name     string
		deadline time.Duration
		cleanup  bool   // the cycle's cleanup recorded at 900 s
		wantTook int    // public.dr_want_a's recorded rebuild, 0 for none
		rebuilt  bool   // the cycle has rebuilt public.dr_due_a
		wanted   string // the wanted table
		start    string // the first pass's rebuild
		forWant  bool   // that rebuild is the want's
		cut      string // the held line's cut, "" for no hold
		detail   []string
	}{
		{"no room", time.Hour, true, 1200, false, "dr_want", "public.dr_due_a", false, "deadline_room", []string{"remaining", "45m0s", "want_took", "20m0s"}},
		{"room", time.Hour, true, 600, false, "dr_want", "public.dr_want_a", true, "", nil},
		{"unrecorded", 100 * time.Hour, false, 600, false, "dr_want", "public.dr_due_a", false, "unrecorded", []string{"unrecorded", "cleanup public.dr_due"}},
		{"the want unrecorded", 100 * time.Hour, true, 0, false, "dr_want", "public.dr_due_a", false, "unrecorded", []string{"unrecorded", "rebuild public.dr_want_a"}},
		{"rebuilt", time.Hour, true, 1500, true, "dr_want", "public.dr_want_a", true, "", nil},
		{"the cycle's own table", 50 * time.Minute, true, 0, false, "dr_due", "public.dr_due_a", true, "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHarness(t, Config{})
			h.upkeep = h.buildWith(Config{Tables: named(t, "public.dr_due", "public.dr_want"), CycleDeadline: row.deadline})
			h.graphTable("dr_due", true, "a", "all")
			h.graphTable("dr_want", false, "a")
			h.record()
			h.exec(`update index_upkeep set rebuild_seconds = 900 where table_name = 'public.dr_due'`)
			if row.cleanup {
				h.exec(`update index_upkeep_tables set cleanup_seconds = 900 where table_name = 'public.dr_due'`)
			}
			if row.wantTook > 0 {
				h.exec(`update index_upkeep set rebuild_seconds = $1 where index_name = 'public.dr_want_a'`, row.wantTook)
			}
			if row.rebuilt {
				h.exec(`update index_upkeep_tables set rebuilt = '{public.dr_due_a}', last_rebuild_at = now(), cycle_due_at = now()
					where table_name = 'public.dr_due'`)
			}
			wanted := h.want(row.wanted)
			h.noOlderTransaction(wanted)
			h.passAndSettle()
			started := h.linesWhere(LineStarted, "statement", string(StatementRebuild))
			held := h.lines(LineWantHeld)
			var target, xidField string
			if len(started) == 1 {
				target, _ = horizontest.Field(started[0], "index")
				xidField, _ = horizontest.Field(started[0], "wanted_xid")
			}
			if row.forWant {
				if target != row.start || xidField != strconv.FormatUint(wanted, 10) || len(held) != 0 {
					t.Errorf("the first pass started %q and held %q, want the wanted rebuild of %s, naming the want's transaction ID %d, and no hold",
						started, held, row.start, wanted)
				}
				return
			}
			if target != row.start || xidField != "" {
				t.Fatalf("the first pass started %q, want the cycle's rebuild of %s", started, row.start)
			}
			matches := len(held) == 1 && h.field(held[0], "cut") == row.cut
			for i := 0; matches && i < len(row.detail); i += 2 {
				got, _ := horizontest.Field(held[0], row.detail[i])
				matches = got == row.detail[i+1]
			}
			if !matches {
				t.Errorf("the want-held lines are %q, want one with the cut %s and %q", held, row.cut, row.detail)
			}
		})
	}
}

// TestARebuildAndACleanupRecordTheirDurations (cf-want): a cycle's rebuild and its cleanup, each
// seen to complete by its process, record their durations in seconds, each its end line's duration
// to the millisecond, which a later cut reads; before them the record holds none.
func TestARebuildAndACleanupRecordTheirDurations(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.rd")})
	h.graphTable("rd", true, "a")
	read := func() (rebuild, cleanup *float64) {
		t.Helper()
		if err := h.db.Pool.QueryRow(h.ctx, `select u.rebuild_seconds, t.cleanup_seconds from index_upkeep u
			join index_upkeep_tables t on t.table_name = u.table_name where u.index_name = 'public.rd_a'`).Scan(&rebuild, &cleanup); err != nil {
			t.Fatal(err)
		}
		return rebuild, cleanup
	}
	h.record()
	if rebuild, cleanup := read(); rebuild != nil || cleanup != nil {
		t.Fatalf("before any statement the record holds the durations %v and %v, want none", rebuild, cleanup)
	}
	h.passAndSettle()
	h.passAndSettle()
	cleaned := h.cleaned("rd")
	rebuilt := h.linesWhere(LineRebuild, "index", "public.rd_a")
	if len(cleaned) != 1 || len(rebuilt) != 1 {
		t.Fatalf("the cycle's cleanups are %q and its rebuilds %q, want one of each, completed", cleaned, rebuilt)
	}
	rebuild, cleanup := read()
	for _, statement := range []struct {
		what     string
		recorded *float64
		line     string
	}{{"rebuild", rebuild, rebuilt[0]}, {"cleanup", cleanup, cleaned[0]}} {
		logged, err := time.ParseDuration(h.field(statement.line, "duration"))
		if err != nil {
			t.Fatalf("the %s's end line names the duration %q: %v", statement.what, h.field(statement.line, "duration"), err)
		}
		if statement.recorded == nil || (time.Duration(*statement.recorded*float64(time.Second))-logged).Abs() > time.Millisecond {
			t.Errorf("after the cycle the record holds the %s's duration %v s, want its end line's %s to the millisecond", statement.what,
				statement.recorded, logged)
		}
	}
}
