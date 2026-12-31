package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// watchedIndexBuilds has each dropped index's build write down, on its own session, how many builds
// were open with it, whether it may join another scan of its table and its limit of parallel workers.
// A build then keeps its index
// uncommitted until as many builds as the test wants open together have begun. A session holds the
// advisory lock 1 from its build's begin to its end, and the lock 2 is the test's to hold builds back.
const watchedIndexBuilds = `
create sequence loadtest_copy.begun;
create table loadtest_copy.builds (name text, place bigint, beside int, synchronized text, parallel text);
create function loadtest_copy.begin_build(built text) returns void language plpgsql as $$
declare
	opened int;
begin
	perform pg_advisory_xact_lock_shared(1);
	select count(*) into opened from pg_locks
		where locktype = 'advisory' and objid = 1 and database = (select oid from pg_database where datname = current_database());
	insert into loadtest_copy.builds values (built, nextval('loadtest_copy.begun'), opened, current_setting('synchronize_seqscans'), current_setting('max_parallel_workers'));
end $$;
create function loadtest_copy.end_build(together int) returns void language plpgsql as $$
begin
	for i in 1..2000 loop
		if (select last_value from loadtest_copy.begun) >= together then
			perform pg_advisory_xact_lock_shared(2);
			return;
		end if;
		perform pg_sleep(0.01);
	end loop;
	raise exception 'fewer than % builds were open together', together;
end $$;`

func execAll(t *testing.T, ctx context.Context, pool *store.Pool, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", firstLine(strings.TrimSpace(statement)), err)
		}
	}
}

func copyWithIndexesDropped(t *testing.T, ctx context.Context, database *store.Store, sets ...copyIndexSet) *copyMultiplier {
	t.Helper()
	mp := &copyMultiplier{db: database, progress: copyProgress{pool: database.Pool, copyID: "index-sessions"}}
	if err := mp.progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	execAll(t, ctx, database.Pool, `create schema loadtest_copy`)
	for _, set := range sets {
		if err := mp.dropIndexes(ctx, set); err != nil {
			t.Fatalf("drop the indexes of %s: %v", set.table, err)
		}
	}
	return mp
}

func watchIndexBuilds(t *testing.T, ctx context.Context, pool *store.Pool, together int, sets ...copyIndexSet) (unwatch func()) {
	t.Helper()
	execAll(t, ctx, pool, watchedIndexBuilds)
	for _, set := range sets {
		execAll(t, ctx, pool, `alter table `+set.kept+` add column was text`, fmt.Sprintf(`update %s set was = definition,
			definition = 'select loadtest_copy.begin_build(' || quote_literal(name) || '); ' || definition || '; select loadtest_copy.end_build(%d)'`, set.kept, together))
	}
	return func() {
		for _, set := range sets {
			execAll(t, ctx, pool, `update `+set.kept+` set definition = was`)
		}
	}
}

// indexesOf returns the oid of each secondary index of table.
func indexesOf(t *testing.T, ctx context.Context, pool *store.Pool, table string) map[string]uint32 {
	t.Helper()
	rows, err := pool.Query(ctx, `select i.relname::text, i.oid from pg_index x join pg_class i on i.oid = x.indexrelid
		where x.indrelid = ('public.' || $1)::regclass and not x.indisprimary`, table)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]uint32{}
	var name string
	var oid uint32
	if _, err := pgx.ForEachRow(rows, []any{&name, &oid}, func() error {
		found[name] = oid
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return found
}

func textsOf(t *testing.T, ctx context.Context, pool *store.Pool, query string, args ...any) []string {
	t.Helper()
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		t.Fatalf("%s: %v", firstLine(query), err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", firstLine(query), err)
	}
	return texts
}

// TestTheIndexesAreBuiltOnAsManySessionsAsTheOptionsAllow drops the indexes of each table that the
// copy builds them of and builds them. With no number of builds at once, and with one, no two builds
// are open together, and they follow each other as the copy has always built them: table by table, the
// largest first. With three, three are open together and never more, and the first three are the ones
// expected to take longest, where a byte of an hnsw or bm25 index counts as ten of a btree. Each
// session has synchronize_seqscans off, and each index is the one that was dropped. Only a session that
// builds beside others raises max_parallel_workers, to what they may ask for together, and no session
// keeps it afterwards.
func TestTheIndexesAreBuiltOnAsManySessionsAsTheOptionsAllow(t *testing.T) {
	t.Parallel()
	for _, sessions := range []int{0, 1, 3} {
		t.Run(fmt.Sprintf("%d builds at once", sessions), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := storetest.Open(t)
			const limit = `select current_setting('max_parallel_workers')`
			served := textsOf(t, ctx, database.Pool, limit)[0]
			opts := copyOptions{IndexBuilds: sessions, TupleIndexMemoryGiB: 1, TupleIndexWorkers: 40, VectorIndexMemoryGiB: 1}
			tuples, vectors := copyIndexSets(opts)
			sets := []copyIndexSet{tuples, vectors, copyPartitionIndexSet(opts), copySearchIndexSet(opts)}
			mp := copyWithIndexesDropped(t, ctx, database, sets...)
			longest := []string{"embeddings_cosine_message_block", "graph_tuples_as_of_out", "search_items_bm25"}
			var want []string
			limits := map[string]string{}
			for _, set := range sets {
				execAll(t, ctx, database.Pool, `update `+set.kept+` set bytes = case name
					when 'embeddings_cosine_message_block' then 100 when 'search_items_bm25' then 90 when 'graph_tuples_as_of_out' then 800 when 'graph_tuples_values' then 700 else 1 end`)
				names := textsOf(t, ctx, database.Pool, `select name from `+set.kept+` order by bytes desc, name`)
				want = append(want, names...)
				for _, name := range names {
					limits[name] = served
					if sessions > 1 && set.workers > 0 {
						limits[name] = strconv.Itoa(sessions * set.workers)
					}
				}
			}
			unwatch := watchIndexBuilds(t, ctx, database.Pool, max(1, sessions), sets...)
			if err := mp.buildIndexesLeft(ctx, log.New(io.Discard, "", 0), time.Time{}, sets...); err != nil {
				t.Fatalf("build the indexes: %v", err)
			}
			var open int
			if err := database.Pool.QueryRow(ctx, `select max(beside) from loadtest_copy.builds`).Scan(&open); err != nil {
				t.Fatal(err)
			}
			if open != max(1, sessions) {
				t.Errorf("%d builds were open together, want %d", open, max(1, sessions))
			}
			if joins := textsOf(t, ctx, database.Pool, `select name from loadtest_copy.builds where synchronized <> 'off'`); len(joins) > 0 {
				t.Errorf("the sessions that built %v could join another scan of the table, want synchronize_seqscans off in each", joins)
			}
			built := textsOf(t, ctx, database.Pool, `select name from loadtest_copy.builds order by place`)
			for _, name := range built {
				if got := textsOf(t, ctx, database.Pool, `select parallel from loadtest_copy.builds where name = $1`, name)[0]; got != limits[name] {
					t.Errorf("the session that built %s had max_parallel_workers %s, want %s", name, got, limits[name])
				}
			}
			if after := textsOf(t, ctx, database.Pool, limit)[0]; after != served {
				t.Errorf("a session has max_parallel_workers %s after the builds, want %s as before them", after, served)
			}
			if sessions < 2 {
				if !slices.Equal(built, want) {
					t.Errorf("the indexes were built in the order %v, want %v", built, want)
				}
			} else if first := slices.Sorted(slices.Values(built[:sessions])); !slices.Equal(first, longest) || len(built) != len(want) {
				t.Errorf("%d indexes were built, the first of them %v; want %d and %v", len(built), first, len(want), longest)
			}
			unwatch()
			if err := mp.buildIndexes(ctx, log.New(io.Discard, "", 0), time.Time{}, sets...); err != nil {
				t.Errorf("compare the indexes with the dropped ones: %v", err)
			}
		})
	}
}

// lineSignal is a log's output that calls seen once, at the first line that holds text.
type lineSignal struct {
	text string
	seen func()
}

func (s *lineSignal) Write(line []byte) (int, error) {
	if s.seen != nil && strings.Contains(string(line), s.text) {
		s.seen()
		s.seen = nil
	}
	return len(line), nil
}

// TestACopyThatEndsInsideTwoIndexBuildsTakesUpAgain ends the builds of graph_tuples' indexes while two
// are open. After a pause, after an -end-by that the rest would pass and after a failed build, no
// further build begins, and the other open one ends and stays. A cancelled copy leaves neither. In each
// case the database holds the indexes that the copy recorded and no other, and the next start keeps
// those and builds the rest.
func TestACopyThatEndsInsideTwoIndexBuildsTakesUpAgain(t *testing.T) {
	t.Parallel()
	const failing = "graph_tuples_as_of_in"
	for _, tc := range []struct {
		name  string
		left  int
		endBy time.Time
		fails bool
		stops bool
		built int
		says  string
	}{
		{name: "a pause", left: 1, built: 2, says: errCopyStopped.Error()},
		{name: "an -end-by that the rest would pass", endBy: time.Now(), built: 2, says: "after -end-by"},
		{name: "a failed build", fails: true, built: 1, says: "build the index " + failing},
		{name: "a cancelled copy", stops: true, built: 0, says: context.Canceled.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := storetest.Open(t)
			before := indexesOf(t, ctx, database.Pool, "graph_tuples")
			tuples, _ := copyIndexSets(copyOptions{IndexBuilds: 2, TupleIndexMemoryGiB: 1})
			mp := copyWithIndexesDropped(t, ctx, database, tuples)
			execAll(t, ctx, database.Pool, `update `+tuples.kept+` set bytes = case name when '`+failing+`' then 2 else 1 end`)
			unwatch := watchIndexBuilds(t, ctx, database.Pool, 2, tuples)
			logger := log.New(io.Discard, "", 0)
			building, cancel := context.WithCancel(ctx)
			defer cancel()
			release := func() {}
			if tc.left > 0 {
				mp.stopper = &copyStopper{left: tc.left}
			}
			if tc.fails || tc.stops {
				held, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				release = func() { _ = held.Rollback(context.WithoutCancel(ctx)) }
				defer release()
				if _, err := held.Exec(ctx, `select pg_advisory_xact_lock(2)`); err != nil {
					t.Fatal(err)
				}
				if tc.fails {
					execAll(t, ctx, database.Pool, `update `+tuples.kept+` set definition = replace(definition, 'loadtest_copy.end_build(2)', '1/0') where name = '`+failing+`'`)
					logger = log.New(&lineSignal{text: "no further index build begins", seen: release}, "", 0)
				} else {
					go func() {
						for begun := int64(0); begun < 2 && building.Err() == nil; {
							if err := database.Pool.QueryRow(building, `select count(*) from pg_locks where locktype = 'advisory' and objid = 2 and not granted
								and database = (select oid from pg_database where datname = current_database())`).Scan(&begun); err != nil {
								return
							}
						}
						cancel()
					}()
				}
			}
			err := mp.buildIndexesLeft(building, logger, tc.endBy, tuples)
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("the builds ended with %v, want an error that says %q", err, tc.says)
			}
			kept := indexesOf(t, ctx, database.Pool, "graph_tuples")
			recorded := textsOf(t, ctx, database.Pool, `select substr(step, length($1) + 1) from loadtest_copy_progress where step like $1 || '%' order by 1 collate "C"`, copyStepBuildIndex+" ")
			if names := slices.Sorted(maps.Keys(kept)); len(names) != tc.built || !slices.Equal(names, recorded) {
				t.Errorf("the database holds the indexes %v and the copy records %v, want the same %d", names, recorded, tc.built)
			}

			release()
			unwatch()
			mp.stopper = nil
			if err := mp.buildIndexes(ctx, log.New(io.Discard, "", 0), time.Time{}, tuples); err != nil {
				t.Fatalf("the next start's builds: %v", err)
			}
			after := indexesOf(t, ctx, database.Pool, "graph_tuples")
			if !slices.Equal(slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before))) {
				t.Errorf("graph_tuples has the indexes %v, want %v", slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before)))
			}
			for name, oid := range kept {
				if after[name] != oid {
					t.Errorf("the next start built the index %s again", name)
				}
			}
		})
	}
}

// TestABM25IndexKeepsEachWordWhileItsTableIsScanned builds a bm25 index while another session's scan
// stands in the middle of its table, which is large enough for scans to join each other. A build that
// began there would number the later rows first. The next merge of the index's segments then leaves a
// word out of a row's score, so a row written into the table's first quarter is scored by one word of two.
func TestABM25IndexKeepsEachWordWhileItsTableIsScanned(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	var rows int
	if err := database.Pool.QueryRow(ctx, `select setting::int / 4 + 400 from pg_settings where name = 'shared_buffers'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	execAll(t, ctx, database.Pool,
		`create table public.loadtest_words (id int primary key, text text not null) with (fillfactor = 10, autovacuum_enabled = off)`,
		fmt.Sprintf(`insert into public.loadtest_words select i, case when i %% 5 = 0 and i < %d then 'harbour ' else 'orchard ' end || repeat('crane ', 80) from generate_series(1, %d) i`, rows/4, rows),
		fmt.Sprintf(`delete from public.loadtest_words where id = %d`, rows/8/5*5+1),
		`vacuum (index_cleanup on) public.loadtest_words`,
		`create index loadtest_words_bm25 on public.loadtest_words using bm25 (text) with (text_config = 'simple')`,
	)
	set := copyIndexSet{table: "loadtest_words", step: copyStepDropIndex + " loadtest_words", kept: "loadtest_copy.loadtest_words_indexes", where: "not x.indisprimary", memoryGiB: 1}
	mp := copyWithIndexesDropped(t, ctx, database, set)
	scan, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = scan.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := scan.Exec(ctx, fmt.Sprintf(`set local enable_indexonlyscan = off; set local enable_indexscan = off; set local enable_bitmapscan = off;
		declare standing no scroll cursor for select id from public.loadtest_words; move forward %d in standing`, rows/2)); err != nil {
		t.Fatal(err)
	}
	if err := mp.buildIndexesLeft(ctx, log.New(io.Discard, "", 0), time.Time{}, set); err != nil {
		t.Fatal(err)
	}
	execAll(t, ctx, database.Pool,
		`insert into public.loadtest_words values (0, 'harbour glacier ' || repeat('crane ', 79))`,
		`select bm25_spill_index('loadtest_words_bm25')`,
		`select bm25_force_merge('loadtest_words_bm25')`,
	)
	var page int
	var byIndex, byText float64
	read, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = read.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := read.Exec(ctx, `set local enable_seqscan = off; set local enable_sort = off`); err != nil {
		t.Fatal(err)
	}
	if err := read.QueryRow(ctx, `select (ctid::text::point)[0]::int, bm25_get_current_score(), bm25_text_bm25query_score(text, to_bm25query('harbour glacier', 'loadtest_words_bm25'))
		from public.loadtest_words order by text <@> to_bm25query('harbour glacier', 'loadtest_words_bm25') limit 1`).Scan(&page, &byIndex, &byText); err != nil {
		t.Fatal(err)
	}
	if page > rows/4 {
		t.Fatalf("the row written after the build stands on page %d of about %d, so the test shows nothing: want it in the first quarter", page, rows)
	}
	if diff := byIndex - byText; diff > 0.01 || diff < -0.01 {
		t.Errorf("the index scores the row with both words %.4f and its text %.4f: the index left a word out", byIndex, byText)
	}
}

// TestABuildBesideOthersLogsTheParallelWorkersItHad builds an index slowly enough for the count to see
// its two parallel workers.
func TestABuildBesideOthersLogsTheParallelWorkersItHad(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	execAll(t, ctx, database.Pool,
		`create function public.loadtest_slowly(i int) returns int language plpgsql immutable parallel safe as $$ begin perform pg_sleep(0.002); return i; end $$`,
		`create table public.loadtest_slow (id int, filler text) with (fillfactor = 10, parallel_workers = 2)`,
		`insert into public.loadtest_slow select i, repeat('x', 500) from generate_series(1, 2000) i`,
		`create index loadtest_slow_index on public.loadtest_slow (public.loadtest_slowly(id))`,
	)
	set := copyIndexSet{table: "loadtest_slow", step: copyStepDropIndex + " loadtest_slow", kept: "loadtest_copy.loadtest_slow_indexes", where: "not x.indisprimary",
		memoryGiB: 1, workers: 3, sessions: 2, countEvery: 50 * time.Millisecond}
	mp := copyWithIndexesDropped(t, ctx, database, set)
	var logged strings.Builder
	if err := mp.buildIndexesLeft(ctx, log.New(&logged, "", 0), time.Time{}, set); err != nil {
		t.Fatal(err)
	}
	if want := "asked for up to 3 parallel workers and was seen with 2 at most"; !strings.Contains(logged.String(), want) {
		t.Errorf("the build logged %q, want a line with %q", logged.String(), want)
	}
}

// TestTheIndexSessionsStopBeforeABuildThatWouldEndTooLate forecasts the builds left on two sessions
// from the ones that ran and the ones that run: each build left goes to the session that is free first.
func TestTheIndexSessionsStopBeforeABuildThatWouldEndTooLate(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const gb = int64(1) << 30
	btree := func(gigabytes int64) copyIndexBuild {
		return copyIndexBuild{name: "a_btree", definition: "CREATE INDEX a_btree ON public.t USING btree (id)", bytes: gigabytes * gb}
	}
	hnsw := func(gigabytes int64) copyIndexBuild {
		return copyIndexBuild{name: "a_graph", definition: "CREATE INDEX a_graph ON public.t USING hnsw (v)", bytes: gigabytes * gb}
	}
	ran := func(build copyIndexBuild, took time.Duration) copyIndexRun {
		return copyIndexRun{build: build, took: took, began: now.Add(-took)}
	}
	for _, tc := range []struct {
		name          string
		done, running []copyIndexRun
		left          []copyIndexBuild
		need          time.Duration
	}{
		{"one beside a running one of its size", []copyIndexRun{ran(btree(9), 9*time.Hour)}, []copyIndexRun{ran(btree(9), 4*time.Hour)}, []copyIndexBuild{btree(9)}, 9 * time.Hour},
		{"a second one after that running one", []copyIndexRun{ran(btree(9), 9*time.Hour)}, []copyIndexRun{ran(btree(9), 4*time.Hour)}, []copyIndexBuild{btree(9), btree(9)}, 14 * time.Hour},
		{"one while a running one has taken longest", []copyIndexRun{ran(btree(1), time.Hour)}, []copyIndexRun{ran(btree(20), 20*time.Hour)}, []copyIndexBuild{btree(15)}, 15 * time.Hour},
		{"a btree after a graph", []copyIndexRun{ran(hnsw(1), 10*time.Hour)}, nil, []copyIndexBuild{btree(2)}, 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := copyIndexSessionsEndCheck(tc.done, tc.running, tc.left, 2, now, now.Add(tc.need)); err != nil {
				t.Errorf("with -end-by %s away the check answered %v, want no stop", tc.need, err)
			}
			if err := copyIndexSessionsEndCheck(tc.done, tc.running, tc.left, 2, now, now.Add(tc.need-time.Second)); err == nil || !strings.Contains(err.Error(), "need about "+tc.need.String()) {
				t.Errorf("with -end-by one second less than %s away the check answered %v, want a stop that names that time", tc.need, err)
			}
			if err := copyIndexSessionsEndCheck(nil, tc.running, tc.left, 2, now, now.Add(-time.Hour)); err != nil {
				t.Errorf("before a build has ended the check answered %v, want no stop", err)
			}
			if err := copyIndexSessionsEndCheck(tc.done, tc.running, tc.left, 2, now, time.Time{}); err != nil {
				t.Errorf("with no -end-by the check answered %v, want no stop", err)
			}
		})
	}
}

// TestIndexBuildsAtOnceNeedTheServersMemoryAndWorkers: the refusal names the numbers it compares, and
// the copy gives it before it writes anything.
func TestIndexBuildsAtOnceNeedTheServersMemoryAndWorkers(t *testing.T) {
	t.Parallel()
	server := copyIndexServer{sharedBuffers: 68 << 30, workerProcesses: 26, used: 2}
	opts := copyOptions{IndexBuilds: 3, InstanceTier: "db-custom-16-106496", TupleIndexMemoryGiB: 8, TupleIndexWorkers: 8, VectorIndexMemoryGiB: 12}
	if err := server.holds(opts); err != nil {
		t.Errorf("three builds of 12 GiB beside shared_buffers of 68 GiB on 104 GiB, with 24 worker processes free, were refused: %v", err)
	}
	for _, tc := range []struct {
		name  string
		spoil func(*copyIndexServer, *copyOptions)
		says  []string
	}{
		{"memory", func(_ *copyIndexServer, o *copyOptions) { o.InstanceTier = "db-custom-16-105472" }, []string{"-index-builds 3", "12 GiB", "68.0 GiB", "104.0 GiB", "103.0 GiB of -instance-tier db-custom-16-105472"}},
		{"workers", func(s *copyIndexServer, _ *copyOptions) { s.workerProcesses = 25 }, []string{"-index-builds 3", "8 parallel workers", "2 background workers", "max_worker_processes at 26 or more, and it is 25"}},
	} {
		s, o := server, opts
		tc.spoil(&s, &o)
		err := s.holds(o)
		for _, says := range tc.says {
			if err == nil || !strings.Contains(err.Error(), says) {
				t.Errorf("%s: the check answered %v, want a refusal with %q", tc.name, err, says)
			}
		}
	}

	database := storetest.Open(t)
	opts = copyOptions{CopyID: "index-sessions", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), IndexBuilds: 3, InstanceTier: "db-custom-1-3840", TupleIndexWorkers: 400}
	_, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, database), opts)
	for _, says := range []string{"-instance-tier db-custom-1-3840", "max_worker_processes"} {
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("a copy with three builds of 400 workers at once on an instance of 3.8 GiB ended with %v, want a refusal with %q", err, says)
		}
	}
	if err != nil && strings.Contains(err.Error(), "beside the 0 background workers") {
		t.Errorf("the refusal counts no background worker of the server, which runs at least the launcher of logical replication: %v", err)
	}
	var begun bool
	if err := database.Pool.QueryRow(t.Context(), `select to_regclass('public.loadtest_copy_progress') is not null`).Scan(&begun); err != nil || begun {
		t.Errorf("the refused copy wrote its progress table: %t, %v", begun, err)
	}
}

func TestTheCopyFlagsSetTheIndexBuildsAtOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dsn := filepath.Join(dir, "dsn")
	if err := os.WriteFile(dsn, []byte("postgres://user@127.0.0.1:5432/dispatch?sslmode=disable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	parse := func(args ...string) (copyOptions, error) {
		_, opts, err := parseCopyCLI(append([]string{
			"-dsn-file", dsn, "-target", "cloudsql", "-instance", "loadtest-clone-1",
			"-prod-address", "192.0.2.10", "-instance-prefix", "loadtest-clone-",
			"-multiple", "1", "-out", dir, "-private-projects", "none",
		}, args...))
		return opts, err
	}
	if opts, err := parse(); err != nil || opts.IndexBuilds != 1 {
		t.Errorf("without -index-builds the copy builds %d indexes at once, %v; want 1", opts.IndexBuilds, err)
	}
	if opts, err := parse("-index-builds", "3", "-instance-tier", "db-custom-32-212992"); err != nil || opts.IndexBuilds != 3 || opts.InstanceTier != "db-custom-32-212992" {
		t.Errorf("the flags gave %d builds at once and the tier %q, %v; want 3 and db-custom-32-212992", opts.IndexBuilds, opts.InstanceTier, err)
	}
	for _, refused := range [][]string{{"-index-builds", "0"}, {"-index-builds", "25"}, {"-instance-tier", "large"}, {"-index-builds", "2"}, {"-index-builds", "2", "-instance-tier", "large"}} {
		if _, err := parse(refused...); err == nil || !strings.Contains(err.Error(), refused[0]) {
			t.Errorf("%v answered %v, want a refusal naming the flag", refused, err)
		}
	}
}

// keywordScores returns, for each bm25 index of search_items and each word, the score of every row the
// index ranks for it.
func keywordScores(t *testing.T, ctx context.Context, database *store.Store, words ...string) map[string][]string {
	t.Helper()
	scores := map[string][]string{}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `set local enable_seqscan = off; set local enable_sort = off`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `select i.relname::text, pg_get_indexdef(i.oid, 1, true), coalesce(pg_get_expr(x.indpred, x.indrelid), 'true')
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_am a on a.oid = i.relam
		where x.indrelid = 'public.search_items'::regclass and a.amname = 'bm25'`)
	if err != nil {
		t.Fatal(err)
	}
	type keywordIndex struct{ Name, Text, Holds string }
	indexes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[keywordIndex])
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range indexes {
		for _, word := range words {
			rows, err := tx.Query(ctx, fmt.Sprintf(`with ranked as materialized (select kind || ' ' || id as item, bm25_get_current_score() as score
					from search_items where %s order by %s <@> to_bm25query('%s', '%s') limit 1000)
				select item || ' ' || round(score::numeric, 4) from ranked order by 1`, index.Holds, index.Text, word, index.Name))
			if err != nil {
				t.Fatal(err)
			}
			found, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("rank %q by %s: %v", word, index.Name, err)
			}
			scores[index.Name+" "+word] = found
		}
	}
	return scores
}

// TestACopyThatBuildsThreeIndexesAtOnceEqualsOneThatBuildsOne copies a database and its twin, one with
// each number. Both copies hold the same indexes, and each bm25 index ranks the same rows with the same
// scores. It is not parallel, since it reads what the copy logs.
func TestACopyThatBuildsThreeIndexesAtOnceEqualsOneThatBuildsOne(t *testing.T) {
	ctx := t.Context()
	one := storetest.Open(t)
	writeSmallCopySource(t, one, "OPEN", 2)
	three := storetest.Twin(t, one)
	opts := copyOptions{CopyID: "index-sessions", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), TupleIndexMemoryGiB: 1, VectorIndexMemoryGiB: 1, InstanceTier: "db-custom-32-212992"}
	const began = "on up to 3 sessions, the longest first"
	_, logged, err := copyWithLog(t, one, opts)
	if err != nil || strings.Contains(logged, began) {
		t.Fatalf("the copy that names no number of builds ended with %v and logs builds at once: %t", err, strings.Contains(logged, began))
	}
	opts.IndexBuilds = 3
	_, logged, err = copyWithLog(t, three, opts)
	if err != nil {
		t.Fatalf("the copy with three builds at once: %v", err)
	}
	if n := strings.Count(logged, began); n != 2 {
		t.Errorf("the copy began builds at once %d times, want 2: before and after it writes search_items", n)
	}
	const definitions = `select pg_get_indexdef(x.indexrelid) || ' ' || x.indisvalid from pg_index x
		join pg_class c on c.oid = x.indrelid where c.relnamespace = 'public'::regnamespace order by 1`
	if want, got := textsOf(t, ctx, one.Pool, definitions), textsOf(t, ctx, three.Pool, definitions); !slices.Equal(got, want) {
		t.Errorf("the copies' indexes differ: %d with one build at a time, %d with three", len(want), len(got))
	}
	words := []string{"crane", "calibration", "copied text", "comment", "glacier survey"}
	want, got := keywordScores(t, ctx, one, words...), keywordScores(t, ctx, three, words...)
	var ranked int
	for search, rows := range want {
		ranked += len(rows)
		if !slices.Equal(got[search], rows) {
			t.Errorf("%s ranks %v with three builds at once, want %v as with one", search, got[search], rows)
		}
	}
	if len(want) != len(got) || ranked == 0 {
		t.Errorf("the copies answered %d and %d searches with %d rows, want as many of both and at least one row", len(want), len(got), ranked)
	}
}
