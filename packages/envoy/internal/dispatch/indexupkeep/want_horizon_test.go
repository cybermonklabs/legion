package indexupkeep

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARebuildRecordsTheHorizonItReadBeforeItsReindex (cf-want): a named table's 100 rows have one
// HNSW index over a function that, once the index is built, sleeps 10 ms for each row (sleeper), so
// its rebuild's build runs for a second. Once the build has taken its snapshot and indexed a row, a
// transaction of the test's own, on a connection opened before the pass, replaces one row's vector
// and, once the REINDEX waits for it and no older transaction runs on the server, commits. The record
// keeps for the rebuilt index, with the file node it produced, a horizon at most that transaction's
// ID, the horizon its start line and its end line name; a horizon read after the REINDEX ends would
// be above it. The controls show that the REINDEX ended after that commit, as it waited for the
// transaction, and that the rebuilt index holds the replaced version: within one transaction, a
// forced scan of it for the replaced vector returns one more entry than it fetches live rows.
func TestARebuildRecordsTheHorizonItReadBeforeItsReindex(t *testing.T) {
	// Not parallel: a horizon read late must find no older transaction of a test beside it open,
	// or it could fall below the replacement by chance and the wrong build would pass.
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.hz")})
	h.sleeper("hz_slow", false)
	h.exec(`create table hz (id int primary key, embedding vector(3)) with (autovacuum_enabled = false, vacuum_index_cleanup = off)`)
	h.exec(`insert into hz select g, array[random(), random(), random()]::vector from generate_series(1, 100) g`)
	h.exec(`update hz set embedding = '[5,5,5]' where id = 1`)
	h.exec(`create index hz_graph on hz using hnsw ((hz_slow(embedding)::vector(3)) vector_l2_ops)`)
	h.exec(`analyze hz`)
	h.sleeper("hz_slow", true)
	// On a connection opened before the pass, the replacement takes tens of milliseconds of the
	// build's second after its first row; one too late for the REINDEX to wait for it fails the
	// control below rather than passing.
	replacer := h.connect()
	h.pass()
	h.building()
	tx, err := replacer.Begin(h.ctx)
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
	if !h.reindexWaitsFor(replacer.PgConn().PID()) {
		t.Fatal("control: the rebuild's REINDEX ended before it waited for the replacement's transaction, so a horizon read after " +
			"the REINDEX could not be told from one read before it")
	}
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

// sleeper creates public.<name>(vector), the identity on a vector, or with slow replaces it with
// one that first sleeps 10 ms. CREATE INDEX runs an index's expression once for each row and
// ANALYZE once for each sampled row, so a graph over it is built and analyzed while it is quick,
// and made slow for its rebuild alone.
func (h *harness) sleeper(name string, slow bool) {
	h.t.Helper()
	sleep := ""
	if slow {
		sleep = "perform pg_sleep(0.01); "
	}
	h.exec(`create or replace function ` + pgx.Identifier{name}.Sanitize() + `(v vector) returns vector immutable language plpgsql as $$ begin ` +
		sleep + `return v; end $$`)
}

// slowGraph creates public.<table>, with vacuum_index_cleanup off and 100 rows, and one HNSW index
// <table>_graph over a function that, once the index is built, sleeps 10 ms for each row
// (sleeper), so a rebuild's build runs for a second.
func (h *harness) slowGraph(table string) {
	h.t.Helper()
	ident := pgx.Identifier{table}.Sanitize()
	slow := table + "_slow"
	h.sleeper(slow, false)
	h.exec(`create table ` + ident + ` (id int primary key, embedding vector(3)) with (autovacuum_enabled = false, vacuum_index_cleanup = off)`)
	h.exec(`insert into ` + ident + ` select g, array[random(), random(), random()]::vector from generate_series(1, 100) g`)
	h.exec(`create index ` + pgx.Identifier{table + "_graph"}.Sanitize() + ` on ` + ident + ` using hnsw ((` + pgx.Identifier{slow}.Sanitize() +
		`(embedding)::vector(3)) vector_l2_ops)`)
	h.exec(`analyze ` + ident)
	h.sleeper(slow, true)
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

// reindexWaitsFor waits until the maintenance rebuild of h's database waits for the backend pid,
// as a REINDEX INDEX CONCURRENTLY does for each transaction that held a lock on its table when one
// of its waits began, and reports whether it did: false where the rebuild ended first.
func (h *harness) reindexWaitsFor(pid uint32) bool {
	h.t.Helper()
	return testwait.Until(h.t, "the rebuild to wait for backend "+strconv.FormatUint(uint64(pid), 10)+" or to end", func() (bool, bool) {
		var running, waits bool
		err := h.db.Pool.QueryRow(h.ctx, `select count(*) > 0, coalesce(bool_or($2::int = any(pg_blocking_pids(p.pid))), false)
			from pg_stat_progress_create_index p join pg_stat_activity a on a.pid = p.pid
			where p.datname = current_database() and a.application_name = $1`, store.MaintenanceReindexApplication, int64(pid)).Scan(&running, &waits)
		return waits, err == nil && (waits || !running)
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
