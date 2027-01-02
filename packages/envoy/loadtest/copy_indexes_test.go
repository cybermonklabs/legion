package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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
		create function public.loadtest_tuple_indexes_dropped() returns boolean language sql stable as 'select true';
		alter table public.graph_tuples add constraint loadtest_tuple_indexes_dropped check (public.loadtest_tuple_indexes_dropped());
		create or replace function public.loadtest_tuple_indexes_dropped() returns boolean language sql stable as $$
			select not exists (select 1 from pg_index where indrelid = 'public.graph_tuples'::regclass and not indisprimary)
		$$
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
	requireValidConstraint(t, ctx, database.Pool, "loadtest_tuple_indexes_dropped")
	if after := countTable(t, ctx, database.Pool, "graph_tuples"); after <= tuples {
		t.Errorf("graph_tuples holds %d rows after the copy and held %d before it, so the copy wrote no replica of one", after, tuples)
	}
	if rebuilt, err := (copyProgress{pool: database.Pool, copyID: "tuple-copy"}).done(ctx, copyStepBuildIndex+" graph_tuples_pkey", "", 0); err != nil || !rebuilt {
		t.Errorf("the copy records the rebuild of graph_tuples' primary key: %t, %v", rebuilt, err)
	}
}

func partitionIndexes(t *testing.T, ctx context.Context, pool *store.Pool, method string) map[string]liveIndex {
	t.Helper()
	rows, err := pool.Query(ctx, `select i.relname::text, pg_get_indexdef(i.oid), i.oid, i.relfilenode
		from pg_inherits h join pg_index x on x.indrelid = h.inhrelid join pg_class i on i.oid = x.indexrelid join pg_am a on a.oid = i.relam
		where h.inhparent = 'public.meaning_vectors'::regclass and a.amname = $1`, method)
	if err != nil {
		t.Fatalf("read the %s indexes of the partitions of meaning_vectors: %v", method, err)
	}
	indexes := map[string]liveIndex{}
	var name string
	var index liveIndex
	if _, err := pgx.ForEachRow(rows, []any{&name, &index.Definition, &index.OID, &index.Filenode}, func() error {
		indexes[name] = index
		return nil
	}); err != nil {
		t.Fatalf("read the %s indexes of the partitions of meaning_vectors: %v", method, err)
	}
	return indexes
}

func writeVectorSource(t *testing.T, ctx context.Context, database *store.Store, projects ...string) map[string]liveIndex {
	t.Helper()
	for _, project := range projects {
		writeSmallCopySource(t, database, project, 2)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
		select 'issue', i.key, 'text', 'h', 'h', 'm', array_fill((0.01 * i.number)::real, array[1536])::vector, i.project_key, now() from issues i
		on conflict (kind, id) do update set embedded_hash = embeddings.content_hash, model = 'm', embedding = excluded.embedding, embedded_at = now()`); err != nil {
		t.Fatalf("embed the source: %v", err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	built := partitionIndexes(t, ctx, database.Pool, "hnsw")
	if len(built) != len(projects)*len(store.MeaningGraphKinds) {
		t.Fatalf("the server built the HNSW indexes %v, want one for each kind on the partition of each of %v", slices.Sorted(maps.Keys(built)), projects)
	}
	return built
}

func requireServerFindsEachVectorIndex(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	settled, err := database.MeaningVectorWorkSettled(ctx)
	if err != nil || !settled {
		t.Errorf("the server's read finds each partition's index valid: %t, %v", settled, err)
	}
	if built, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil || len(built) > 0 {
		t.Errorf("the server's build made %v on the copy, %v; want none", built, err)
	}
}

// TestMeaningVectorsTakeTheirReplicasWithNoHNSWIndex copies a source whose meaning_vectors
// refuses a written row while an HNSW index of a partition is live. After the copy each is back
// with its definition, the server finds it valid and builds none, and the partitions' other
// indexes are the ones the source held.
func TestMeaningVectorsTakeTheirReplicasWithNoHNSWIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	before := writeVectorSource(t, ctx, database, "VEA", "VEB")
	others := partitionIndexes(t, ctx, database.Pool, "btree")
	if _, err := database.Pool.Exec(ctx, `
		create function public.loadtest_refuse_live_hnsw() returns trigger language plpgsql as $$
		begin
			if exists (select 1 from pg_inherits h join pg_index x on x.indrelid = h.inhrelid
				join pg_class i on i.oid = x.indexrelid join pg_am a on a.oid = i.relam
				where h.inhparent = 'public.meaning_vectors'::regclass and a.amname = 'hnsw') then
				raise exception 'a row of meaning_vectors is written with an HNSW index live';
			end if;
			return new;
		end
		$$;
		create trigger loadtest_refuse_live_hnsw before insert or update on public.meaning_vectors
			for each row execute function public.loadtest_refuse_live_hnsw()
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update public.meaning_vectors set model = model`); err == nil || !strings.Contains(err.Error(), "with an HNSW index live") {
		t.Fatalf("a write of meaning_vectors with its HNSW indexes live returned %v, want the trigger's refusal", err)
	}
	vectors := countTable(t, ctx, database.Pool, "meaning_vectors")
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), tupleCopyOptions("vector-copy", 2)); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	requireSameDefinitions(t, before, partitionIndexes(t, ctx, database.Pool, "hnsw"))
	requireServerFindsEachVectorIndex(t, ctx, database)
	if after := partitionIndexes(t, ctx, database.Pool, "btree"); !maps.Equal(after, others) {
		t.Errorf("the partitions' btree indexes are %v after the copy, want %v as before it", after, others)
	}
	if after := countTable(t, ctx, database.Pool, "meaning_vectors"); vectors == 0 || after != 2*vectors {
		t.Errorf("meaning_vectors holds %d rows after the copy, want twice the source's %d", after, vectors)
	}
}

// TestACopyTakenUpAfterItsReplicasBuildsEachPartitionsHNSWIndex stops a copy after its last
// replica, finds no HNSW index of a partition there, and resumes it: each is back with its
// definition, and the server finds it valid.
func TestACopyTakenUpAfterItsReplicasBuildsEachPartitionsHNSWIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	before := writeVectorSource(t, ctx, database, "VRA", "VRB")
	opts := tupleCopyOptions("vector-resume", 2)
	stopBeforeTheIndexBuilds(t, ctx, database, opts)
	if live := partitionIndexes(t, ctx, database.Pool, "hnsw"); len(live) != 0 {
		t.Fatalf("after the last replica the partitions hold the HNSW indexes %v, want none", slices.Sorted(maps.Keys(live)))
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}
	requireSameDefinitions(t, before, partitionIndexes(t, ctx, database.Pool, "hnsw"))
	requireServerFindsEachVectorIndex(t, ctx, database)
}

// TestSearchTextVersionsTakesItsShiftAndReplicasWithNoTextIndex copies a source whose search_text_versions
// refuses a replica's row while its GIN index is live. The time shift fires no trigger, so the copy's record of
// its steps shows that the drop came before it. After the copy each of the table's indexes is back with its
// definition, and the others are the ones the source held.
func TestSearchTextVersionsTakesItsShiftAndReplicasWithNoTextIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "WRD", 2)
	if err := textversions.FillToHorizon(ctx, database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
		t.Fatal(err)
	}
	rows := countTable(t, ctx, database.Pool, "search_text_versions")
	if rows == 0 {
		t.Fatal("the source holds no row of search_text_versions, so the copy writes none")
	}
	before := secondaryIndexes(t, ctx, database.Pool, "search_text_versions")
	if _, err := database.Pool.Exec(ctx, `
		create function public.loadtest_refuse_live_gin() returns trigger language plpgsql as $$
		begin
			if exists (select 1 from pg_index x join pg_class i on i.oid = x.indexrelid join pg_am a on a.oid = i.relam
				where x.indrelid = 'public.search_text_versions'::regclass and a.amname = 'gin') then
				raise exception 'a row of search_text_versions is written with its text index live';
			end if;
			return new;
		end
		$$;
		create trigger loadtest_refuse_live_gin before insert or update on public.search_text_versions
			for each row execute function public.loadtest_refuse_live_gin()
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update public.search_text_versions set body = body`); err == nil || !strings.Contains(err.Error(), "with its text index live") {
		t.Fatalf("a write of search_text_versions with its text index live returned %v, want the trigger's refusal", err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), tupleCopyOptions("version-copy", 2)); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	var dropped, shifted time.Time
	if err := database.Pool.QueryRow(ctx, `select d.done_at, s.done_at from public.loadtest_copy_progress d join public.loadtest_copy_progress s using (copy_id)
		where copy_id = 'version-copy' and d.step = 'dropindex search_text_versions' and s.step = 'shift' and s.table_name = 'search_text_versions'`).Scan(&dropped, &shifted); err != nil {
		t.Fatalf("read when the copy dropped the text index and shifted the table's times: %v", err)
	}
	if !dropped.Before(shifted) {
		t.Errorf("the copy dropped the text index at %s, after the time shift of its table at %s", dropped, shifted)
	}
	after := secondaryIndexes(t, ctx, database.Pool, "search_text_versions")
	requireSameDefinitions(t, before, after)
	for name, index := range before {
		if gin := strings.Contains(index.Definition, " USING gin "); gin == (after[name] == index) {
			t.Errorf("the copy built %s of search_text_versions again: %t, want the text index alone", name, after[name] != index)
		}
	}
	if held := countTable(t, ctx, database.Pool, "search_text_versions"); held != 2*rows {
		t.Errorf("search_text_versions holds %d rows after the copy, want twice the source's %d", held, rows)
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
// them back itself: graph_tuples' indexes and the BM25 indexes of search_items take the options'
// memory and workers, embeddings' and the partitions' of meaning_vectors the options' memory and no
// worker. Each build reads its table from the first block on, and the server's own settings are as
// they were.
func TestEachIndexIsBuiltWithTheMemoryAndWorkersOfItsTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const served = `select concat_ws(' ', current_setting('maintenance_work_mem'), current_setting('max_parallel_maintenance_workers'), current_setting('synchronize_seqscans'))`
	var before, after string
	if err := database.Pool.QueryRow(ctx, served).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `create index meaning_vectors_default_hnsw on public.meaning_vectors_default using hnsw (embedding_prefix halfvec_cosine_ops)`); err != nil {
		t.Fatal(err)
	}
	opts := copyOptions{TupleIndexMemoryGiB: 2, TupleIndexWorkers: 1, VectorIndexMemoryGiB: 3}
	tuples, vectors := copyIndexSets(opts)
	partitions, search := copyPartitionIndexSet(opts), copySearchIndexSet(opts)
	mp := multiplierWithIndexesDropped(t, ctx, database, "index-settings", tuples, vectors, partitions, search)
	if _, err := database.Pool.Exec(ctx, `create table loadtest_copy.builds (indexed text, used text)`); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, set := range []struct{ kept, table, used string }{
		{"graph_tuples_indexes", "graph_tuples", "2GB 1 off"}, {"hnsw_indexes", "embeddings", "3GB 0 off"}, {"meaning_vectors_indexes", "meaning_vectors", "3GB 0 off"},
		{"search_items_indexes", "search_items", "2GB 1 off"},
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
	if _, bm25 := want["search_items_bm25"]; !bm25 || !strings.HasSuffix(before, " on") {
		t.Fatalf("premise: the drop recorded the indexes %v and a session of the server has the settings %q, want search_items_bm25 among them and on", slices.Sorted(maps.Keys(want)), before)
	}
	mp.stopper = &copyStopper{left: len(want)}
	if err := mp.buildIndexes(ctx, newLogger("copy"), time.Time{}, tuples, vectors, partitions, search); !errors.Is(err, errCopyStopped) {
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
		t.Errorf("the building sessions held the settings %v, want %v", built, want)
	}
	if err := database.Pool.QueryRow(ctx, served).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("a session of the server holds the settings %q after the builds, want %q as before them", after, before)
	}
}

func TestTheLineOfAStepNamesItAndItsSeconds(t *testing.T) {
	t.Parallel()
	for want, got := range map[string]string{
		"step issue hashes ended in 61.250 s":                     stepEnded("issue hashes", "", 0, 61250*time.Millisecond),
		"step replicate of comments, replica 3, ended in 0.004 s": stepEnded("replicate", "comments", 3, 4*time.Millisecond),
	} {
		if got != want {
			t.Errorf("a step's line is %q, want %q", got, want)
		}
	}
}

// TestAWorkersCompactionIsNoChangeOfAKeywordIndex records the indexes of search_items while a worker has
// set compaction on every keyword index but the first. The copy builds them all without the option,
// prepare's query names each of them until a worker has set it, and that setting is no change of an
// index, while another option's is.
func TestAWorkersCompactionIsNoChangeOfAKeywordIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `select i.relname::text from pg_index x join pg_class i on i.oid = x.indexrelid
		join pg_am a on a.oid = i.relam where x.indrelid = 'public.search_items'::regclass and a.amname = 'bm25' order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	keyword, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(keyword) < 2 {
		t.Fatalf("search_items holds the keyword indexes %v, %v; want at least two", keyword, err)
	}
	workerSetsCompaction := func(indexes []string) {
		t.Helper()
		for _, name := range indexes {
			if _, err := database.Pool.Exec(ctx, `alter index public.`+quoteIdent(name)+` set (compaction = 'manual')`); err != nil {
				t.Fatal(err)
			}
		}
	}
	query, err := os.ReadFile("cluster/readiness-keyword-option.sql")
	if err != nil {
		t.Fatal(err)
	}
	requireReading := func(when, want string) {
		t.Helper()
		var reading string
		if err := database.Pool.QueryRow(ctx, string(query)).Scan(&reading); err != nil || reading != want {
			t.Errorf("%s prepare reads %q, %v; want %q", when, reading, err, want)
		}
	}

	workerSetsCompaction(keyword[1:])
	set := copySearchIndexSet(copyOptions{TupleIndexMemoryGiB: 1})
	mp := multiplierWithIndexesDropped(t, ctx, database, "compaction", set)
	if err := mp.buildIndexesLeft(ctx, newLogger("copy"), time.Time{}, set); err != nil {
		t.Fatal(err)
	}
	requireReading("after the builds", "pending:compaction is not manual on "+strings.Join(keyword, ", "))
	workerSetsCompaction(keyword)
	requireReading("after the worker's round", "ready")
	check := func() error {
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error { return mp.checkIndexesBuilt(ctx, tx, set) })
	}
	if err := check(); err != nil {
		t.Errorf("the copy refuses the indexes on which a worker set compaction: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `alter index public.`+quoteIdent(keyword[0])+` set (k1 = 1.7)`); err != nil {
		t.Fatal(err)
	}
	if err := check(); err == nil || !strings.Contains(err.Error(), keyword[0]+" was ") {
		t.Errorf("the copy's check of an index with another k1 ended with %v, want a refusal that names %s", err, keyword[0])
	}
}

// TestAKeywordIndexIsBuiltWithoutWorkersWhereNoneStarts builds a keyword index of a table that is large
// enough for parallel workers, once where the server has them free and once where it can start none. The
// second build fails at each start with workers, and the copy ends with the index all the same. Each says when it
// has loaded its tuples.
func TestAKeywordIndexIsBuiltWithoutWorkersWhereNoneStarts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, statement := range []string{
		`create table public.loadtest_words (id bigint primary key, text text not null)`,
		`insert into public.loadtest_words select n, 'word' || n % 5000 || ' row ' || md5(n::text) || md5((-n)::text) from generate_series(1, 120000) n`,
		`analyze public.loadtest_words`,
		`create index loadtest_words_bm25 on public.loadtest_words using bm25 (text) with (text_config = 'english')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	build := func(copyID string) copyIndexWorkers {
		t.Helper()
		quiet, err := quietSearchWrites(ctx, database)
		if err != nil {
			t.Fatal(err)
		}
		defer quiet.Pool.Close()
		set := copyIndexSet{table: "loadtest_words", step: copyStepDropIndex + " loadtest_words", kept: copyScratchSchema + ".words_indexes", where: "not x.indisprimary",
			memoryGiB: 1, workers: 2, workerPause: time.Millisecond, phasePoll: time.Millisecond}
		mp := multiplierWithIndexesDropped(t, ctx, quiet, copyID, set)
		var said bytes.Buffer
		if err := mp.buildIndexes(ctx, log.New(&said, "", 0), time.Time{}, set); err != nil {
			t.Fatalf("the builds of %s: %v", copyID, err)
		}
		if n := strings.Count(said.String(), `the build of the index loadtest_words_bm25 ended "loading tuples" at `); n != 1 {
			t.Errorf("the log of %s says %d times when the build had loaded its tuples, want once: %s", copyID, n, said.String())
		}
		built, err := mp.progress.indexWorkers(ctx)
		if err != nil || len(built) != 1 || built[0].Index != "loadtest_words_bm25" {
			t.Fatalf("the copy %s records the builds %+v, %v; want the one index", copyID, built, err)
		}
		if _, err := quiet.Pool.Exec(ctx, `drop schema loadtest_copy cascade`); err != nil {
			t.Fatal(err)
		}
		return built[0]
	}
	if got := build("workers-free"); got.Workers == "none" || got.FailedStarts != 0 || got.WithoutWorkers {
		t.Errorf("with workers free the build is recorded as %+v, want the workers it started at its first start", got)
	}
	if _, err := database.Pool.Exec(ctx, `do $$ begin execute format('alter database %I set max_parallel_workers = 0', current_database()); end $$`); err != nil {
		t.Fatal(err)
	}
	if got, want := build("no-worker"), (copyIndexWorkers{Index: "loadtest_words_bm25", Workers: "none", FailedStarts: copyWorkerStarts, WithoutWorkers: true}); got != want {
		t.Errorf("with no worker to start the build is recorded as %+v, want %+v", got, want)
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
	if slices.ContainsFunc(dropped, func(build copyIndexBuild) bool { return build.bytes <= 0 }) {
		t.Errorf("the indexes left to build are %+v, want each with the size it had", dropped)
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

// leaveInvalidIndex builds the index concurrently while another transaction may still write its
// table, and gives up that wait: Postgres keeps the index, of the same definition, as not valid.
func leaveInvalidIndex(t *testing.T, ctx context.Context, pool *store.Pool, table, definition string) {
	t.Helper()
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	if _, err := writer.Exec(ctx, `lock table `+table+` in row exclusive mode`); err != nil {
		t.Fatal(err)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `set lock_timeout = '100ms'`); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if _, err := conn.Exec(ctx, strings.Replace(definition, "CREATE INDEX", "CREATE INDEX CONCURRENTLY", 1)); !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("the concurrent build beside a writer of %s ended with %v, want its lock timeout", table, err)
	}
	if _, err := conn.Exec(ctx, `reset lock_timeout`); err != nil {
		t.Fatal(err)
	}
}

// TestTheCopyRefusesAPartitionsIndexThatIsMissingInvalidOrDifferent builds the partitions' dropped
// indexes, then drops one, leaves one invalid and builds one with other parameters: the check at
// the builds' end names each of the three and no fourth, and the step stays unrecorded.
func TestTheCopyRefusesAPartitionsIndexThatIsMissingInvalidOrDifferent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	before := writeVectorSource(t, ctx, database, "VCA", "VCB", "VCC", "VCD")
	set := copyPartitionIndexSet(copyOptions{})
	mp := multiplierWithIndexesDropped(t, ctx, database, "vector-check", set)
	mp.stopper = &copyStopper{left: len(before)}
	if err := mp.buildIndexes(ctx, newLogger("copy"), time.Time{}, set); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the builds ended with %v, want errCopyStopped after the last one", err)
	}
	mp.stopper = nil
	for _, statement := range []string{
		`drop index public.meaning_vectors_p_vca_issue_hnsw`,
		`drop index public.meaning_vectors_p_vcb_issue_hnsw`,
		`drop index public.meaning_vectors_p_vcc_issue_hnsw`,
		`create index meaning_vectors_p_vcc_issue_hnsw on public.meaning_vectors_p_vcc using hnsw (embedding_prefix halfvec_cosine_ops) with (m = 16)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	leaveInvalidIndex(t, ctx, database.Pool, "public.meaning_vectors_p_vcb", before["meaning_vectors_p_vcb_issue_hnsw"].Definition)
	err := mp.buildIndexes(ctx, newLogger("copy"), time.Time{}, set)
	if err == nil {
		t.Fatal("the builds ended with no error over a missing, an invalid and a different index")
	}
	for name, want := range map[string]string{"meaning_vectors_p_vca_issue_hnsw": `is "no index"`, "meaning_vectors_p_vcb_issue_hnsw": `, not valid"`, "meaning_vectors_p_vcc_issue_hnsw": `m='16'`} {
		if !slices.ContainsFunc(strings.Split(err.Error(), "; "), func(part string) bool {
			return strings.Contains(part, name+" was ") && strings.Contains(part, want)
		}) {
			t.Errorf("the refusal %v does not say of %s %s", err, name, want)
		}
	}
	if strings.Contains(err.Error(), "meaning_vectors_p_vcd_") {
		t.Errorf("the refusal %v names an index that is as the copy dropped it", err)
	}
	if done, err := mp.progress.done(ctx, copyStepBuildIndex, "", 0); err != nil || done {
		t.Errorf("the refused builds are recorded: %t, %v", done, err)
	}
}

// TestTheCopyRefusesAPartitionsIndexThatItsTablesOwnIndexHolds copies a source whose
// meaning_vectors has an HNSW index of its own, to which each partition's is attached: Postgres
// drops none of those alone, so the copy ends before its first write, naming both indexes, and
// leaves every index and row as it was.
func TestTheCopyRefusesAPartitionsIndexThatItsTablesOwnIndexHolds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "VPA", 1)
	if _, err := database.Pool.Exec(ctx, `create index loadtest_whole_hnsw on public.meaning_vectors using hnsw (embedding_prefix halfvec_cosine_ops)`); err != nil {
		t.Fatal(err)
	}
	before, issues := partitionIndexes(t, ctx, database.Pool, "hnsw"), countTable(t, ctx, database.Pool, "issues")
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), tupleCopyOptions("vector-attached", 2))
	if err == nil || !strings.Contains(err.Error(), "drop an index of meaning_vectors") || !strings.Contains(err.Error(), "because index loadtest_whole_hnsw requires it") {
		t.Fatalf("the copy ended with %v, want a refusal to drop an index that loadtest_whole_hnsw holds", err)
	}
	if after := partitionIndexes(t, ctx, database.Pool, "hnsw"); len(before) == 0 || !maps.Equal(after, before) {
		t.Errorf("the partitions hold the HNSW indexes %v after the refusal, want %v as before it", after, before)
	}
	if after := countTable(t, ctx, database.Pool, "issues"); after != issues {
		t.Errorf("the refused copy left %d issues, want the source's %d", after, issues)
	}
}

// TestADatabaseWithNoMeaningVectorsHasNoPartitionsIndexToBuild drops and builds the partitions'
// indexes of a database that lacks the table.
func TestADatabaseWithNoMeaningVectorsHasNoPartitionsIndexToBuild(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `drop table public.meaning_vectors cascade`); err != nil {
		t.Fatal(err)
	}
	set := copyPartitionIndexSet(copyOptions{})
	mp := multiplierWithIndexesDropped(t, ctx, database, "vector-none", set)
	if left, err := mp.indexesLeft(ctx, set); err != nil || len(left) > 0 {
		t.Errorf("the indexes left to build are %v, %v; want none", left, err)
	}
	if err := mp.buildIndexes(ctx, newLogger("copy"), time.Time{}, set); err != nil {
		t.Errorf("the builds ended with %v", err)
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
