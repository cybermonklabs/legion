package main

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type liveIndex struct {
	Definition    string
	OID, Filenode uint32
}

func secondaryIndexes(t *testing.T, ctx context.Context, pool *store.Pool, table string) map[string]liveIndex {
	t.Helper()
	rows, err := pool.Query(ctx, `select i.relname::text,
			pg_get_indexdef(i.oid) || coalesce(' of the constraint ' || c.conname || ' ' || pg_get_constraintdef(c.oid), ''), i.oid, i.relfilenode
		from pg_index x join pg_class i on i.oid = x.indexrelid
		left join pg_constraint c on c.conindid = i.oid and c.conrelid = x.indrelid
		where x.indrelid = ('public.' || $1)::regclass and not x.indisprimary`, table)
	if err != nil {
		t.Fatalf("read the secondary indexes of %s: %v", table, err)
	}
	indexes := map[string]liveIndex{}
	var name string
	var index liveIndex
	if _, err := pgx.ForEachRow(rows, []any{&name, &index.Definition, &index.OID, &index.Filenode}, func() error {
		indexes[name] = index
		return nil
	}); err != nil {
		t.Fatalf("read the secondary indexes of %s: %v", table, err)
	}
	return indexes
}

func requireSameDefinitions(t *testing.T, before, after map[string]liveIndex) {
	t.Helper()
	for name, index := range before {
		if after[name].Definition != index.Definition {
			t.Errorf("the index %s is %q after the copy, want %q as before it", name, after[name].Definition, index.Definition)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			t.Errorf("the copy left the index %s, which the source did not hold", name)
		}
	}
}

func writeTupleSource(t *testing.T, ctx context.Context, database *store.Store) map[string]liveIndex {
	t.Helper()
	writeSmallCopySource(t, database, "TUP", 2)
	if _, err := database.Pool.Exec(ctx, `alter table public.graph_tuples add constraint loadtest_tuple_constraint unique (seq, kind)`); err != nil {
		t.Fatal(err)
	}
	before := secondaryIndexes(t, ctx, database.Pool, "graph_tuples")
	if len(before) < 3 {
		t.Fatalf("graph_tuples holds the secondary indexes %v, want its migrations' and the test's constraint", slices.Sorted(maps.Keys(before)))
	}
	return before
}

func tupleCopyOptions(copyID string, multiple int) copyOptions {
	return copyOptions{CopyID: copyID, Multiple: multiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC()}
}

func stopBeforeTheIndexBuilds(t *testing.T, ctx context.Context, database *store.Store, opts copyOptions) {
	t.Helper()
	opts.EndBy, opts.IndexAllowance = time.Now().Add(time.Hour), 2*time.Hour
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "after -end-by") {
		t.Fatalf("a copy whose index builds are allowed past its -end-by ended with %v, want a stop after its last replica", err)
	}
}

// TestGraphTuplesTakesItsReplicasWithNoSecondaryIndex copies a source whose graph_tuples refuses a
// written row while a secondary index of it is live, so the time shift and each replica must find
// them dropped. After the copy each index is back with its definition, one that a constraint owned
// with its constraint, and the primary key, which took the replicas' rows in its middle, is rebuilt.
func TestGraphTuplesTakesItsReplicasWithNoSecondaryIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	before := writeTupleSource(t, ctx, database)
	if _, err := database.Pool.Exec(ctx, `
		create function public.loadtest_tuple_indexes_dropped() returns boolean language sql stable as $$
			select not exists (select 1 from pg_index where indrelid = 'public.graph_tuples'::regclass and not indisprimary)
		$$;
		alter table public.graph_tuples add constraint loadtest_tuple_indexes_dropped
			check (public.loadtest_tuple_indexes_dropped()) not valid
	`); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if _, err := database.Pool.Exec(ctx, `update public.graph_tuples set at = at`); !errors.As(err, &pgErr) || pgErr.ConstraintName != "loadtest_tuple_indexes_dropped" {
		t.Fatalf("a write of graph_tuples with its secondary indexes live returned %v, want the constraint's refusal", err)
	}
	tuples := countTable(t, ctx, database.Pool, "graph_tuples")
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), tupleCopyOptions("tuple-copy", 2)); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	requireSameDefinitions(t, before, secondaryIndexes(t, ctx, database.Pool, "graph_tuples"))
	if after := countTable(t, ctx, database.Pool, "graph_tuples"); after <= tuples {
		t.Errorf("graph_tuples holds %d rows after the copy and held %d before it, so the copy wrote no replica of one", after, tuples)
	}
	if rebuilt, err := (copyProgress{pool: database.Pool, copyID: "tuple-copy"}).done(ctx, copyStepBuildIndex+" graph_tuples_pkey", "", 0); err != nil || !rebuilt {
		t.Errorf("the copy records the rebuild of graph_tuples' primary key: %t, %v", rebuilt, err)
	}
}

func multiplierWithIndexesDropped(t *testing.T, ctx context.Context, database *store.Store, copyID string, sets ...copyIndexSet) *copyMultiplier {
	t.Helper()
	mp := &copyMultiplier{db: database, progress: copyProgress{pool: database.Pool, copyID: copyID}}
	if err := mp.progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `create schema loadtest_copy`); err != nil {
		t.Fatal(err)
	}
	for _, set := range sets {
		if err := mp.dropIndexes(ctx, set); err != nil {
			t.Fatalf("drop the indexes of %s: %v", set.table, err)
		}
	}
	return mp
}

// TestEachIndexIsBuiltWithTheMemoryAndWorkersOfItsTable adds to each recorded definition a
// statement that writes down the settings in force, so the session that builds the index reads
// them back itself: graph_tuples' indexes take the options' memory and workers, embeddings' the
// options' memory and no worker, and the server's own settings are as they were.
func TestEachIndexIsBuiltWithTheMemoryAndWorkersOfItsTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const served = `select current_setting('maintenance_work_mem') || ' ' || current_setting('max_parallel_maintenance_workers')`
	var before, after string
	if err := database.Pool.QueryRow(ctx, served).Scan(&before); err != nil {
		t.Fatal(err)
	}
	tuples, vectors := copyIndexSets(copyOptions{TupleIndexMemoryGiB: 2, TupleIndexWorkers: 1, VectorIndexMemoryGiB: 3})
	mp := multiplierWithIndexesDropped(t, ctx, database, "index-settings", tuples, vectors)
	if _, err := database.Pool.Exec(ctx, `create table loadtest_copy.builds (indexed text, used text)`); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, set := range []struct{ kept, table, used string }{
		{"graph_tuples_indexes", "graph_tuples", "2GB 1"}, {"hnsw_indexes", "embeddings", "3GB 0"},
	} {
		rows, err := database.Pool.Query(ctx, `update loadtest_copy.`+set.kept+`
			set definition = definition || '; insert into loadtest_copy.builds select ' || quote_literal(name) || ', x.used from (`+strings.ReplaceAll(served, "'", "''")+` as used) x'
			returning name`)
		if err != nil {
			t.Fatal(err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(names) == 0 {
			t.Fatalf("the drop recorded the indexes %v of %s, %v; want at least one", names, set.table, err)
		}
		for _, name := range names {
			want[name] = set.used
		}
	}
	mp.stopper = &copyStopper{left: len(want)}
	if err := mp.buildIndexes(ctx, newLogger("copy"), time.Time{}, tuples, vectors); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the builds ended with %v, want errCopyStopped after the last one", err)
	}
	rows, err := database.Pool.Query(ctx, `select indexed, used from loadtest_copy.builds`)
	if err != nil {
		t.Fatal(err)
	}
	built := map[string]string{}
	var name, used string
	if _, err := pgx.ForEachRow(rows, []any{&name, &used}, func() error {
		built[name] = used
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(built, want) {
		t.Errorf("the building sessions held the memory and workers %v, want %v", built, want)
	}
	if err := database.Pool.QueryRow(ctx, served).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("a session of the server holds the memory and workers %q after the builds, want %q as before them", after, before)
	}
}

// TestACopyStoppedBetweenTwoTupleIndexBuildsBuildsOnlyTheOnesLeft stops a copy once the first of
// graph_tuples' indexes is built and resumes it: that one keeps its oid and its file, and every
// other is back with its definition.
func TestACopyStoppedBetweenTwoTupleIndexBuildsBuildsOnlyTheOnesLeft(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	before := writeTupleSource(t, ctx, database)
	opts := tupleCopyOptions("tuple-resume", 2)
	stopBeforeTheIndexBuilds(t, ctx, database, opts)
	if live := secondaryIndexes(t, ctx, database.Pool, "graph_tuples"); len(live) != 0 {
		t.Fatalf("after the last replica graph_tuples holds the secondary indexes %v, want none", slices.Sorted(maps.Keys(live)))
	}
	opts.StopAfterSteps = 1
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the copy ended with %v, want errCopyStopped after its first index", err)
	}
	first := secondaryIndexes(t, ctx, database.Pool, "graph_tuples")
	if len(first) != 1 {
		t.Fatalf("the copy stopped after its first index holds the secondary indexes %v, want one", slices.Sorted(maps.Keys(first)))
	}
	opts.StopAfterSteps = 0
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}
	after := secondaryIndexes(t, ctx, database.Pool, "graph_tuples")
	requireSameDefinitions(t, before, after)
	for name, index := range first {
		if after[name] != index {
			t.Errorf("the resumed copy built %s again: %+v before it, %+v after", name, index, after[name])
		}
	}
}

// TestATupleTheReplicasRepeatFailsTheCopyByItsUniqueIndex copies a source with a tuple whose ends
// and event no replica renames, so replica 1 writes it a second time: with graph_tuples_once live
// the replica's insert would refuse it, and with it dropped its build does, naming it.
func TestATupleTheReplicasRepeatFailsTheCopyByItsUniqueIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeTupleSource(t, ctx, database)
	if _, err := database.Pool.Exec(ctx, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('page', 'loadtest-one', 'mentions', 'page', 'loadtest-other', now(), '{"kind": "user", "id": "alice"}', 999999999)`); err != nil {
		t.Fatal(err)
	}
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), tupleCopyOptions("tuple-repeat", 2))
	if err == nil || !strings.Contains(err.Error(), "build the index graph_tuples_once of graph_tuples") {
		t.Fatalf("a copy whose replica repeats a tuple ended with %v, want the build of graph_tuples_once refused", err)
	}
	if err := checkCopyComplete(ctx, database, "tuple-repeat", nil); err == nil {
		t.Error("checkCopyComplete passed a copy whose unique index was refused")
	}
}

// TestACopyOfTheBuildBeforeResumesWithGraphTuplesIndexesLive resumes a copy whose progress and
// indexes are as a build of loadgen that never dropped graph_tuples' indexes left them: one with a
// replica to go drops them and builds them after it, and one whose replicas are all written builds
// none of them again.
func TestACopyOfTheBuildBeforeResumesWithGraphTuplesIndexesLive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stop  func(t *testing.T, ctx context.Context, database *store.Store, opts copyOptions)
		built bool
	}{
		{"with a replica to go", func(t *testing.T, ctx context.Context, database *store.Store, opts copyOptions) {
			opts.StopAfterSteps = 1
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
				t.Fatalf("the first run of the copy ended with %v, want errCopyStopped", err)
			}
		}, true},
		{"with every replica written", stopBeforeTheIndexBuilds, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			before := writeTupleSource(t, ctx, database)
			opts := tupleCopyOptions("tuple-before", 2)
			tc.stop(t, ctx, database, opts)
			rows, err := database.Pool.Query(ctx, `select definition from loadtest_copy.graph_tuples_indexes`)
			if err != nil {
				t.Fatal(err)
			}
			definitions, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			for _, statement := range append(definitions, `drop table loadtest_copy.graph_tuples_indexes`,
				`alter table loadtest_copy.hnsw_indexes drop column removal, drop column bytes`,
				`delete from public.loadtest_copy_progress where step = 'dropindex graph_tuples'`) {
				if _, err := database.Pool.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			live := secondaryIndexes(t, ctx, database.Pool, "graph_tuples")
			requireSameDefinitions(t, before, live)
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
				t.Fatalf("the resumed copy: %v", err)
			}
			after := secondaryIndexes(t, ctx, database.Pool, "graph_tuples")
			requireSameDefinitions(t, before, after)
			for name, index := range live {
				if built := after[name] != index; built != tc.built {
					t.Errorf("the resumed copy built %s again: %t, want %t", name, built, tc.built)
				}
			}
		})
	}
}

// TestACopyMappedByTheBuildBeforeKeepsItsSourcesOrder stops a copy once graph_tuples is cut into
// parts and takes back the step that spans the replicas' numbers, so the copy stands as a build
// without that step left it: mapped, shifted, and with no replica. The part that holds TUP-1's newer
// tuple is then written before the part with the older one, as one of the connections that share the
// parts can do. The server takes the newest tuple by seq, and finds the newer one in the replica too.
func TestACopyMappedByTheBuildBeforeKeepsItsSourcesOrder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeTupleSource(t, ctx, database)
	opts := tupleCopyOptions("tuple-order", 2)
	opts.RowShardBlocks, opts.WriteWorkers = 1, 1
	if err := (copyProgress{pool: database.Pool, copyID: opts.CopyID}).ensure(ctx); err != nil {
		t.Fatal(err)
	}
	exec := func(statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	exec(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select case when n in (1, 400) then 'issue' else 'page' end, case when n in (1, 400) then 'TUP-1' else 'loadtest-between' end, 'state', 'value',
			case n when 400 then 'newer' else 'older' end, timestamptz '2020-01-01 00:00Z' + n * interval '1 minute', '{"kind": "user", "id": "alice"}', 0
		from generate_series(1, 400) n order by n`,
		`alter table public.loadtest_copy_progress add constraint loadtest_stop check (step <> 'pause triggers')`)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
		t.Fatalf("the copy to stop before its first replica ended with %v", err)
	}
	exec(`alter table public.loadtest_copy_progress drop constraint loadtest_stop`,
		`delete from public.loadtest_copy_progress where step = 'number spans'`,
		`drop table loadtest_copy.number_spans`,
		`update loadtest_copy.shards set number = -number where table_name = 'graph_tuples'`)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}
	var issues, newer int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where newest = 'newer') from (
			select distinct on (from_id) to_id as newest from graph_tuples
			where from_kind = 'issue' and kind = 'state' and to_kind = 'value' and at < timestamptz '2021-01-01'
			order by from_id, seq desc) n`).Scan(&issues, &newer); err != nil {
		t.Fatal(err)
	}
	if issues != 2 || newer != 2 {
		t.Errorf("%d issues hold the state, and the newest of %d is the newer one, want 2 of 2: TUP-1 and its replica", issues, newer)
	}
}

// TestTheCopyRefusesAnIndexThatIsNotTheOneItDropped builds graph_tuples' dropped indexes, puts
// another index under the name of one, and runs the builds again: they end only with every index
// as it was recorded, so the check names that index and the step stays unrecorded.
func TestTheCopyRefusesAnIndexThatIsNotTheOneItDropped(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tuples, _ := copyIndexSets(copyOptions{})
	mp := multiplierWithIndexesDropped(t, ctx, database, "index-check", tuples)
	dropped, err := mp.indexesLeft(ctx, tuples)
	if err != nil || len(dropped) < 2 {
		t.Fatalf("the indexes left to build are %v, %v; want those the drop recorded", dropped, err)
	}
	mp.stopper = &copyStopper{left: len(dropped)}
	if err := mp.buildIndexes(ctx, newLogger("copy"), time.Time{}, tuples); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the builds ended with %v, want errCopyStopped after the last one", err)
	}
	mp.stopper = nil
	if _, err := database.Pool.Exec(ctx, `drop index public.graph_tuples_values; create index graph_tuples_values on public.graph_tuples (from_kind)`); err != nil {
		t.Fatal(err)
	}
	if err := mp.buildIndexes(ctx, newLogger("copy"), time.Time{}, tuples); err == nil || !strings.Contains(err.Error(), "graph_tuples_values") {
		t.Errorf("the builds ended with %v where another index has the name graph_tuples_values, want a refusal naming it", err)
	}
	if done, err := mp.progress.done(ctx, copyStepBuildIndex, "", 0); err != nil || done {
		t.Errorf("the refused builds are recorded: %t, %v", done, err)
	}
}

// TestTheCopyFlagsBoundTheIndexBuildsMemoryAndWorkers parses the settings of the building
// sessions: each value reaches the copy's options, and one Postgres would refuse at the first
// build, hours into the copy, is refused at the start by its flag's name.
func TestTheCopyFlagsBoundTheIndexBuildsMemoryAndWorkers(t *testing.T) {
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
	opts, err := parse("-tuple-index-memory-gib", "2047", "-tuple-index-workers", "0", "-vector-index-memory-gib", "1")
	if err != nil || opts.TupleIndexMemoryGiB != 2047 || opts.TupleIndexWorkers != 0 || opts.VectorIndexMemoryGiB != 1 {
		t.Errorf("the flags gave %d GiB, %d workers and %d GiB, %v; want 2047, 0 and 1", opts.TupleIndexMemoryGiB, opts.TupleIndexWorkers, opts.VectorIndexMemoryGiB, err)
	}
	for _, refused := range [][2]string{
		{"-tuple-index-memory-gib", "0"}, {"-tuple-index-memory-gib", "2048"},
		{"-tuple-index-workers", "-1"}, {"-tuple-index-workers", "1025"},
		{"-vector-index-memory-gib", "0"}, {"-vector-index-memory-gib", "2048"},
	} {
		if _, err := parse(refused[0], refused[1]); err == nil || !strings.Contains(err.Error(), refused[0]) {
			t.Errorf("%s %s answered %v, want a refusal naming the flag", refused[0], refused[1], err)
		}
	}
}
