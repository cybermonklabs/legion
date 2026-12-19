package store

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
)

// The three migrations that partition text_trees by display-tree version (INFRA-9244): the CHECK
// constraint that bounds the versions the table can hold, added not valid; its validation; and the
// swap that renames the table text_trees_legacy and attaches it, unscanned, to a partitioned parent
// of the old name.
const (
	textTreesLegacyCheckVersion    = 20261217203929
	textTreesLegacyValidateVersion = 20261217203930
	textTreesPartitionedVersion    = 20261217203931
)

// insertTextTrees writes count rows of text_trees at version through q, each with a sum of its
// own that from makes distinct from every other call's, as a store of that version writes them.
func insertTextTrees(t *testing.T, store *Store, version, count int, from string) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `
		insert into text_trees (sum, mode, version, tree)
		select sha256(convert_to($3 || '/' || $1::integer || '/' || n, 'UTF8')), 0, $1::integer, '\x7b7d'::bytea
		  from generate_series(1, $2) n`, version, count, from); err != nil {
		t.Fatalf("insert %d trees at version %d: %v", count, version, err)
	}
}

// flushTableStats makes every idle connection of pool flush the statistics its backend holds
// pending (pg_stat_force_next_flush: a backend flushes them as it goes idle, at most once a second
// unless told), so a read of pg_stat_user_tables after it counts what those backends did.
func flushTableStats(t *testing.T, pool *Pool) {
	t.Helper()
	ctx := context.Background()
	for _, conn := range pool.AcquireAllIdle(ctx) {
		_, err := conn.Exec(ctx, `select pg_stat_force_next_flush()`)
		conn.Release()
		if err != nil {
			t.Fatalf("flush a backend's table statistics: %v", err)
		}
	}
}

// tableReads is what the statistics views count of one table, by its oid: its sequential scans,
// and the blocks of its heap, its TOAST table and its indexes read or found in shared buffers.
type tableReads struct {
	SeqScans, HeapBlocks, ToastBlocks, IndexBlocks int64
}

// readTableReads flushes the pending statistics of pool's idle backends (flushTableStats) and reads
// the counts of the table whose oid is relid.
func readTableReads(t *testing.T, pool *Pool, relid uint32) tableReads {
	t.Helper()
	flushTableStats(t, pool)
	var reads tableReads
	if err := pool.QueryRow(context.Background(), `
		select s.seq_scan,
		       coalesce(io.heap_blks_read, 0) + coalesce(io.heap_blks_hit, 0),
		       coalesce(io.toast_blks_read, 0) + coalesce(io.toast_blks_hit, 0),
		       coalesce(io.idx_blks_read, 0) + coalesce(io.idx_blks_hit, 0)
		  from pg_stat_user_tables s join pg_statio_user_tables io using (relid)
		 where s.relid = $1`, relid).Scan(&reads.SeqScans, &reads.HeapBlocks, &reads.ToastBlocks, &reads.IndexBlocks); err != nil {
		t.Fatalf("read the statistics of table %d: %v", relid, err)
	}
	return reads
}

// countAtVersion is how many rows a read of text_trees at version answers.
func countAtVersion(t *testing.T, store *Store, version int) int {
	t.Helper()
	var count int
	if err := store.Pool.QueryRow(context.Background(), `select count(*)::int from text_trees where version = $1`, version).Scan(&count); err != nil {
		t.Fatalf("count the trees at version %d: %v", version, err)
	}
	return count
}

// TestMigrationsPartitionTextTreesByVersionAndAttachTheTableAsItStands runs the three shipped files
// over a table holding versions 8, 9 and 10, with rows of the serving build's version inserted
// between them, as a deployment's roll does. M1 bounds the versions at one above the highest the
// table or text_tree_builds holds (11) without reading a row; M2 validates that bound, reading the
// heap once; M3 makes text_trees a parent partitioned by version and attaches the old table, renamed
// text_trees_legacy, for every version below 11, reading none of its rows. Every row reads at its
// version after M3, and a store at version 11, which no partition covers yet, is refused.
func TestMigrationsPartitionTextTreesByVersionAndAttachTheTableAsItStands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, textTreesLegacyCheckVersion-1)

	insertTextTrees(t, store, 8, 2, "seed")
	insertTextTrees(t, store, 9, 2, "seed")
	insertTextTrees(t, store, 10, 2, "seed")
	if _, err := store.Pool.Exec(ctx, `insert into text_tree_builds (build_commit, version) values ('serving', 10)`); err != nil {
		t.Fatalf("record the serving build: %v", err)
	}
	var tableOID uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees'::regclass::oid`).Scan(&tableOID); err != nil {
		t.Fatalf("read text_trees' oid: %v", err)
	}

	if err := store.migrate(ctx, migrationsThrough(t, textTreesLegacyCheckVersion)); err != nil {
		t.Fatalf("migrate through %d: %v", textTreesLegacyCheckVersion, err)
	}
	var validated bool
	var definition string
	if err := store.Pool.QueryRow(ctx, `select convalidated, pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'public.text_trees'::regclass and conname = 'text_trees_legacy_versions'`).Scan(&validated, &definition); err != nil {
		t.Fatalf("read the constraint %d adds: %v", textTreesLegacyCheckVersion, err)
	}
	if validated || definition != "CHECK ((version < 11)) NOT VALID" {
		t.Errorf("after %d text_trees_legacy_versions is %q, validated %t; want CHECK ((version < 11)) NOT VALID, not validated", textTreesLegacyCheckVersion, definition, validated)
	}
	// The serving build's version passes the bound; the next one does not.
	insertTextTrees(t, store, 10, 1, "after M1")
	if _, err := store.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256('eleven'), 0, 11, '\x7b7d')`); !isSQLState(err, "23514") {
		t.Errorf("an insert at version 11 after %d answered %v, want the check violation 23514", textTreesLegacyCheckVersion, err)
	}

	// The negative control of the scan check below, inside this one run: M2's validation reads the
	// heap once, and the counters see it.
	beforeValidate := readTableReads(t, store.Pool, tableOID)
	if err := store.migrate(ctx, migrationsThrough(t, textTreesLegacyValidateVersion)); err != nil {
		t.Fatalf("migrate through %d: %v", textTreesLegacyValidateVersion, err)
	}
	afterValidate := readTableReads(t, store.Pool, tableOID)
	if afterValidate.SeqScans <= beforeValidate.SeqScans || afterValidate.HeapBlocks <= beforeValidate.HeapBlocks {
		t.Fatalf("control: the counters of text_trees did not move across %d's validation (%+v, then %+v), so they cannot show that %d reads no row", textTreesLegacyValidateVersion, beforeValidate, afterValidate, textTreesPartitionedVersion)
	}
	if err := store.Pool.QueryRow(ctx, `select convalidated from pg_constraint
		where conrelid = 'public.text_trees'::regclass and conname = 'text_trees_legacy_versions'`).Scan(&validated); err != nil {
		t.Fatalf("read the constraint after %d: %v", textTreesLegacyValidateVersion, err)
	}
	if !validated {
		t.Errorf("text_trees_legacy_versions is not validated after %d", textTreesLegacyValidateVersion)
	}
	insertTextTrees(t, store, 9, 1, "after M2")

	beforeSwap := readTableReads(t, store.Pool, tableOID)
	if err := store.migrate(ctx, migrationsThrough(t, textTreesPartitionedVersion)); err != nil {
		t.Fatalf("migrate through %d: %v", textTreesPartitionedVersion, err)
	}
	afterSwap := readTableReads(t, store.Pool, tableOID)
	if afterSwap != beforeSwap {
		t.Errorf("the legacy table's counters moved across %d, from %+v to %+v: the attach read its rows", textTreesPartitionedVersion, beforeSwap, afterSwap)
	}

	var parentKind string
	if err := store.Pool.QueryRow(ctx, `select relkind::text from pg_class where oid = 'public.text_trees'::regclass`).Scan(&parentKind); err != nil {
		t.Fatalf("read text_trees' kind: %v", err)
	}
	if parentKind != "p" {
		t.Errorf("text_trees is of kind %q after %d, want the partitioned parent p", parentKind, textTreesPartitionedVersion)
	}
	partitions, err := TextTreePartitions(ctx, store.Pool)
	if err != nil {
		t.Fatalf("read the partitions of text_trees: %v", err)
	}
	if len(partitions) != 1 || partitions[0].Name != "text_trees_legacy" || partitions[0].From != math.MinInt || partitions[0].To != 11 || partitions[0].DetachPending {
		t.Errorf("the partitions of text_trees after %d are %+v, want text_trees_legacy alone, from minvalue to 11", textTreesPartitionedVersion, partitions)
	}
	var legacyOID uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees_legacy'::regclass::oid`).Scan(&legacyOID); err != nil {
		t.Fatalf("read text_trees_legacy's oid: %v", err)
	}
	if legacyOID != tableOID {
		t.Errorf("text_trees_legacy is table %d, want %d, the table text_trees was", legacyOID, tableOID)
	}
	// The keys keep their names, and the parent's version index adopted the legacy table's.
	var parentKey, legacyKey, versionIndexParent string
	if err := store.Pool.QueryRow(ctx, `select
		(select conname from pg_constraint where conrelid = 'public.text_trees'::regclass and contype = 'p'),
		(select conname from pg_constraint where conrelid = 'public.text_trees_legacy'::regclass and contype = 'p'),
		(select inhparent::regclass::text from pg_inherits where inhrelid = 'public.text_trees_version'::regclass)`).Scan(&parentKey, &legacyKey, &versionIndexParent); err != nil {
		t.Fatalf("read the keys and the version index: %v", err)
	}
	if parentKey != "text_trees_pkey" || legacyKey != "text_trees_legacy_pkey" || versionIndexParent != "text_trees_by_version" {
		t.Errorf("after %d the parent's key is %q, the legacy table's %q and text_trees_version is attached to %q; want text_trees_pkey, text_trees_legacy_pkey and text_trees_by_version",
			textTreesPartitionedVersion, parentKey, legacyKey, versionIndexParent)
	}

	for version, want := range map[int]int{8: 2, 9: 3, 10: 3} {
		if got := countAtVersion(t, store, version); got != want {
			t.Errorf("a read at version %d after %d answers %d rows, want %d", version, textTreesPartitionedVersion, got, want)
		}
	}
	_, err = store.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256('eleven'), 0, 11, '\x7b7d')`)
	if !isNoTextTreePartition(err) {
		t.Errorf("a store at version 11, which no partition covers, answered %v, want 23514 no partition of relation", err)
	}
}

// TestTheSwapsRollbackLeavesTextTreesAsItWas runs M3's .down.sql, as an operator or a revert's
// forward migration would, over the partitioned table with a partition of version 11 beside the
// legacy one: text_trees is the plain table again, with its oid, its rows, its key's name and no
// CHECK constraint, and the version-11 partition, a cache, is gone.
func TestTheSwapsRollbackLeavesTextTreesAsItWas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, textTreesLegacyCheckVersion-1)
	insertTextTrees(t, store, 10, 2, "seed")
	var tableOID uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees'::regclass::oid`).Scan(&tableOID); err != nil {
		t.Fatalf("read text_trees' oid: %v", err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, textTreesPartitionedVersion)); err != nil {
		t.Fatalf("migrate through %d: %v", textTreesPartitionedVersion, err)
	}
	if err := EnsureTextTreePartition(ctx, store.Pool, 11); err != nil {
		t.Fatalf("make the partition of version 11: %v", err)
	}
	insertTextTrees(t, store, 11, 1, "v11")

	if err := runTextTreesDown(t, store); err != nil {
		t.Fatalf("run M3's rollback: %v", err)
	}

	var oid uint32
	var kind, key string
	var checks, partitions int
	if err := store.Pool.QueryRow(ctx, `select c.oid, c.relkind::text,
		(select conname from pg_constraint where conrelid = c.oid and contype = 'p'),
		(select count(*)::int from pg_constraint where conrelid = c.oid and contype = 'c'),
		(select count(*)::int from pg_class where relname like 'text_trees\_%' and relkind in ('r', 'p') and relname <> 'text_tree_rebuild' and relname <> 'text_tree_builds')
		from pg_class c where c.oid = 'public.text_trees'::regclass`).Scan(&oid, &kind, &key, &checks, &partitions); err != nil {
		t.Fatalf("read text_trees after the rollback: %v", err)
	}
	if oid != tableOID || kind != "r" || key != "text_trees_pkey" || checks != 0 || partitions != 0 {
		t.Errorf("after the rollback text_trees is table %d of kind %q with key %q, %d check constraints and %d other text_trees_ tables; want table %d, r, text_trees_pkey, none and none",
			oid, kind, key, checks, partitions, tableOID)
	}
	if got := countAtVersion(t, store, 10); got != 2 {
		t.Errorf("a read at version 10 after the rollback answers %d rows, want 2", got)
	}
}

// textTreesDown is M3's .down.sql.
func textTreesDown(t *testing.T) string {
	t.Helper()
	down, err := migrationFiles.ReadFile("migrations/20261217203931_text_trees_partitioned.down.sql")
	if err != nil {
		t.Fatalf("read M3's rollback: %v", err)
	}
	return string(down)
}

// runInOneTransaction runs statements on store's database in one transaction, as psql -1 runs its
// -f files and -c commands, and returns the first error, rolling back.
func runInOneTransaction(t *testing.T, store *Store, statements ...string) error {
	t.Helper()
	ctx := context.Background()
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
	}
	return tx.Commit(ctx)
}

// runTextTreesDown runs M3's .down.sql alone on store's database in one transaction, as a revert's
// forward migration runs it, and returns its error.
func runTextTreesDown(t *testing.T, store *Store) error {
	t.Helper()
	return runInOneTransaction(t, store, textTreesDown(t))
}

// runTextTreesDownByHand runs the rollback by hand as down.sql's header gives it: the file and
// TextTreesRollbackVersionsDelete in one transaction.
func runTextTreesDownByHand(t *testing.T, store *Store) error {
	t.Helper()
	return runInOneTransaction(t, store, textTreesDown(t), TextTreesRollbackVersionsDelete)
}

// revertSet is the migration set of a build that reverts INFRA-9244: none of the three
// partitioning files, and M3's .down.sql under a version of its own.
func revertSet(t *testing.T) fstest.MapFS {
	t.Helper()
	revert := migrationsWithout(t, "20261217203929_text_trees_legacy_check", "20261217203930_text_trees_legacy_validate", "20261217203931_text_trees_partitioned")
	revert["migrations/20261217203932_text_trees_unpartitioned.up.sql"] = &fstest.MapFile{Data: []byte(textTreesDown(t))}
	return revert
}

// textTreesKind is text_trees' relkind: r for the plain table, p for the partitioned parent.
func textTreesKind(t *testing.T, store *Store) string {
	t.Helper()
	var kind string
	if err := store.Pool.QueryRow(context.Background(), `select relkind::text from pg_class where oid = 'public.text_trees'::regclass`).Scan(&kind); err != nil {
		t.Fatal(err)
	}
	return kind
}

// textTreesShape is what text_trees is, one fact a line, sorted: its kind and options, each column
// with its type, storage, nullability and default, each index's definition and each constraint's.
func textTreesShape(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `
		select 'kind ' || c.relkind::text || ' options ' || coalesce(array_to_string(c.reloptions, ','), '')
		  from pg_class c where c.oid = 'public.text_trees'::regclass
		union all
		select 'column ' || a.attnum || ' ' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
		       || ' storage ' || a.attstorage::text || case when a.attnotnull then ' not null' else '' end
		       || coalesce(' default ' || pg_get_expr(d.adbin, d.adrelid), '')
		  from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		 where a.attrelid = 'public.text_trees'::regclass and a.attnum > 0 and not a.attisdropped
		union all
		select 'index ' || pg_get_indexdef(x.indexrelid) from pg_index x where x.indrelid = 'public.text_trees'::regclass
		union all
		select 'constraint ' || k.conname || ' ' || pg_get_constraintdef(k.oid) from pg_constraint k where k.conrelid = 'public.text_trees'::regclass
		order by 1`)
	if err != nil {
		t.Fatalf("read text_trees' shape: %v", err)
	}
	shape, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read text_trees' shape: %v", err)
	}
	return shape
}

// textTreeTablesBesides is the tables named text_trees_<something> besides the bookkeeping tables
// text_tree_rebuild and text_tree_builds: partitions, attached or not, and their leftovers.
func textTreeTablesBesides(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select relname::text from pg_class
		where relnamespace = 'public'::regnamespace and relkind in ('r', 'p') and relname like 'text\_trees\_%' order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// partitioningVersionsRecorded is the versions of the three partitioning migrations
// schema_migrations records.
func partitioningVersionsRecorded(t *testing.T, store *Store) []int64 {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select version from schema_migrations where version = any($1) order by 1`,
		[]int64{textTreesLegacyCheckVersion, textTreesLegacyValidateVersion, textTreesPartitionedVersion})
	if err != nil {
		t.Fatal(err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return versions
}

// Once retention has dropped text_trees_legacy - which a fresh database's first pass does, its
// legacy partition covering no version, and production's once its bound passes H - M3's .down.sql
// still takes text_trees back: it drops the partitioned parent with its partitions, and a
// standalone text_trees_v<N> a pass left, and makes text_trees as 20261105121325 made it, empty,
// since its rows are a cache. It leaves the three partitioning migrations' versions recorded: only
// the by-hand procedure deletes them.
func TestTheSwapsRollbackMakesTextTreesAgainOnceRetentionDroppedTheLegacyPartition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	original := textTreesShape(t, openMigratedTestStore(t, textTreesLegacyCheckVersion-1))
	store := openTestStore(t)
	for _, version := range []int{12, 13, 14} {
		if err := EnsureTextTreePartition(ctx, store.Pool, version); err != nil {
			t.Fatalf("make the partition of version %d: %v", version, err)
		}
	}
	insertTextTrees(t, store, 13, 2, "seed")
	dropped, _, err := DropTextTreePartitionsBelow(ctx, store.Pool, 13)
	if err != nil {
		t.Fatalf("drop the partitions below 13: %v", err)
	}
	if !slices.Contains(dropped, "text_trees_legacy") {
		t.Fatalf("control: the pass below 13 dropped %v, want text_trees_legacy among them", dropped)
	}
	// A standalone table a pass left between its detach and its DROP.
	if _, err := store.Pool.Exec(ctx, `alter table public.text_trees detach partition public.text_trees_v13`); err != nil {
		t.Fatal(err)
	}

	if err := runTextTreesDown(t, store); err != nil {
		t.Fatalf("run M3's rollback with the legacy partition gone: %v", err)
	}
	if got := textTreesShape(t, store); !slices.Equal(got, original) {
		t.Errorf("after the rollback text_trees is\n  %s\nwant it as 20261105121325 made it:\n  %s", strings.Join(got, "\n  "), strings.Join(original, "\n  "))
	}
	if others := textTreeTablesBesides(t, store); len(others) != 0 {
		t.Errorf("after the rollback the tables %v are left, want none", others)
	}
	if recorded := partitioningVersionsRecorded(t, store); len(recorded) != 3 {
		t.Errorf("after the rollback schema_migrations records %v of the partitioning migrations' versions, want all three: down.sql deletes none", recorded)
	}
}

// The rollback by hand, as down.sql's header gives it - the file and the delete of the three
// versions in one transaction - then the next boot of a build that holds the partitioning
// migrations: the boot runs them again, since the versions are gone, and a store lands in a
// partition. The header's command names the delete this test runs, the one the boot's refusal
// names (TextTreesRollbackVersionsDelete).
func TestARollbackByHandThenTheNextBootPartitionsTextTreesAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if down := textTreesDown(t); !strings.Contains(down, `psql -1 -v ON_ERROR_STOP=1 -d "$DATABASE_URL" -c "set local lock_timeout = '5s'" -f 20261217203931_text_trees_partitioned.down.sql -c "`+TextTreesRollbackVersionsDelete+`"`) {
		t.Errorf("down.sql's header does not give the by-hand command with %q", TextTreesRollbackVersionsDelete)
	}
	store := openTestStore(t)
	insertTextTrees(t, store, 0, 2, "seed")
	if err := runTextTreesDownByHand(t, store); err != nil {
		t.Fatalf("run M3's rollback by hand: %v", err)
	}
	kind := textTreesKind(t, store)
	if kind != "r" {
		t.Fatalf("control: text_trees is of kind %q after the rollback, want the plain table r", kind)
	}

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate after the rollback: %v", err)
	}
	if kind = textTreesKind(t, store); kind != "p" {
		t.Fatalf("text_trees is of kind %q after the next boot's migrations, want the partitioned parent p", kind)
	}
	if err := CheckTextTreesPartitioned(ctx, store.Pool); err != nil {
		t.Errorf("the boot's check refuses the table the next boot partitioned again: %v", err)
	}
	if err := InsertTextTrees(ctx, store.Pool, 12, func(ctx context.Context) error {
		_, err := store.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256('after the roll forward'), 0, 12, '\x7b7d')`)
		return err
	}); err != nil {
		t.Fatalf("store at version 12 after the roll forward: %v", err)
	}
	var table string
	if err := store.Pool.QueryRow(ctx, `select tableoid::regclass::text from text_trees where version = 12`).Scan(&table); err != nil {
		t.Fatal(err)
	}
	if table != "text_trees_v12" {
		t.Errorf("the row of version 12 landed in %s, want text_trees_v12", table)
	}
	if got := countAtVersion(t, store, 0); got != 2 {
		t.Errorf("a read at version 0 answers %d rows after the roll forward, want the 2 the legacy table kept", got)
	}
}

// M3's .down.sql shipped as a revert's forward migration: the revert build's set holds none of the
// three partitioning files and holds the rollback under a version of its own. The runner leaves the
// three recorded versions with no file as they are, runs the rollback - its first lock among them -
// and records it; text_trees is the plain table again and the three versions stay recorded, so a
// later boot of a build that holds them does not partition the table behind the revert's back.
func TestTheSwapsRollbackRunsAsARevertsForwardMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	insertTextTrees(t, store, 0, 2, "seed")
	if err := EnsureTextTreePartition(ctx, store.Pool, 12); err != nil {
		t.Fatalf("make the partition of version 12: %v", err)
	}
	const revertVersion = 20261217203932
	if err := store.migrate(ctx, revertSet(t)); err != nil {
		t.Fatalf("migrate the revert build's set: %v", err)
	}
	var kind string
	var revertRecorded bool
	if err := store.Pool.QueryRow(ctx, `select (select relkind::text from pg_class where oid = 'public.text_trees'::regclass),
		exists(select from schema_migrations where version = $1)`, revertVersion).Scan(&kind, &revertRecorded); err != nil {
		t.Fatal(err)
	}
	if kind != "r" || !revertRecorded {
		t.Errorf("after the revert build's migrations text_trees is of kind %q and its rollback recorded %t, want the plain table r and the rollback recorded", kind, revertRecorded)
	}
	if recorded := partitioningVersionsRecorded(t, store); len(recorded) != 3 {
		t.Errorf("after the revert build's migrations schema_migrations records %v of the partitioning migrations' versions, want all three", recorded)
	}
	if got := countAtVersion(t, store, 0); got != 2 {
		t.Errorf("a read at version 0 after the revert answers %d rows, want the 2 the legacy table kept", got)
	}
	if others := textTreeTablesBesides(t, store); len(others) != 0 {
		t.Errorf("after the revert the tables %v are left, want none", others)
	}
}

// A revert's forward migration ran M3's .down.sql, and then a process of this build boots - a pod
// recreated during the revert's roll, or a rollback of the revert. Its migrations run nothing, the
// three versions being recorded, so text_trees stays the plain table the revert serves, and its
// boot's check refuses that state, naming the delete that lets a boot partition the table again.
// The revert build, booting again, still stores at a version no partition would cover.
func TestABootOfThisBuildAfterARevertRefusesAndLeavesTheRevertServing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	if err := CheckTextTreesPartitioned(ctx, store.Pool); err != nil {
		t.Fatalf("control: the boot's check refuses a database this build migrated: %v", err)
	}
	revert := revertSet(t)
	if err := store.migrate(ctx, revert); err != nil {
		t.Fatalf("migrate the revert build's set: %v", err)
	}

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate this build's set after the revert: %v", err)
	}
	if kind := textTreesKind(t, store); kind != "r" {
		t.Errorf("text_trees is of kind %q after this build's migrations, want the plain table r the revert left", kind)
	}
	err := CheckTextTreesPartitioned(ctx, store.Pool)
	if err == nil || !strings.Contains(err.Error(), TextTreesRollbackVersionsDelete) {
		t.Errorf("the boot's check after a revert answered %v, want a refusal naming the state and %q", err, TextTreesRollbackVersionsDelete)
	} else {
		// The state the refusal names, outside the remedy, which names the versions too.
		stated := strings.Replace(err.Error(), TextTreesRollbackVersionsDelete, "", 1)
		for _, version := range []int{textTreesLegacyCheckVersion, textTreesLegacyValidateVersion, textTreesPartitionedVersion} {
			if !strings.Contains(stated, strconv.Itoa(version)) {
				t.Errorf("the boot's refusal names the state without version %d: %v", version, err)
			}
		}
	}

	if err := store.migrate(ctx, revert); err != nil {
		t.Fatalf("migrate the revert build's set again: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256('revert again'), 0, 11, '\x7b7d')`); err != nil {
		t.Errorf("the revert build's store at version 11 failed: %v", err)
	}
}

// M3's .down.sql over a text_trees that is already the plain table - run a second time by hand, or
// shipped by a revert on a database whose boot already took it back - changes nothing: the table,
// its rows and the old build's cache stay.
func TestTheSwapsRollbackChangesNothingOnAPlainTextTrees(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	if err := runTextTreesDown(t, store); err != nil {
		t.Fatalf("run M3's rollback: %v", err)
	}
	insertTextTrees(t, store, 10, 3, "the old build's cache")
	var before uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees'::regclass::oid`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	shape := textTreesShape(t, store)

	if err := runTextTreesDown(t, store); err != nil {
		t.Fatalf("run M3's rollback a second time: %v", err)
	}
	var after uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees'::regclass::oid`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("the second rollback replaced text_trees (oid %d, then %d)", before, after)
	}
	if got := countAtVersion(t, store, 10); got != 3 {
		t.Errorf("a read at version 10 after the second rollback answers %d rows, want the 3 it held", got)
	}
	if got := textTreesShape(t, store); !slices.Equal(got, shape) {
		t.Errorf("the second rollback changed text_trees from\n  %s\nto\n  %s", strings.Join(shape, "\n  "), strings.Join(got, "\n  "))
	}
}

// textTreesLocksHeldAfter runs statements in one transaction of store's pool and answers the modes
// of the relation locks that transaction holds on text_trees once they have run, before it rolls
// back.
func textTreesLocksHeldAfter(t *testing.T, store *Store, statements ...string) []string {
	t.Helper()
	ctx := context.Background()
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("run %.60q: %v", statement, err)
		}
	}
	rows, err := tx.Query(ctx, `select mode from pg_locks
		where pid = pg_backend_pid() and locktype = 'relation' and relation = 'public.text_trees'::regclass order by mode`)
	if err != nil {
		t.Fatalf("read the transaction's locks on text_trees: %v", err)
	}
	modes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the transaction's locks on text_trees: %v", err)
	}
	return modes
}

// M3's .down.sql over a plain text_trees without M1's CHECK - a second run by hand, or a revert's
// migration on a database already taken back - takes no lock on text_trees in any mode: its
// transaction holds none once the file has run. A lock of any mode would queue behind, or hold back,
// the reads and stores of text_trees. The control takes SHARE, a mode reads do not wait on, and the
// same check finds it.
func TestTheSwapsRollbackTakesNoLockOnAPlainTextTreesWithoutM1sCheck(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	if err := runTextTreesDown(t, store); err != nil {
		t.Fatalf("run M3's rollback: %v", err)
	}
	if held := textTreesLocksHeldAfter(t, store, `lock table public.text_trees in share mode`); !slices.Contains(held, "ShareLock") {
		t.Fatalf("control: a transaction that locked text_trees in SHARE mode holds %v on it, want ShareLock among them", held)
	}
	if held := textTreesLocksHeldAfter(t, store, textTreesDown(t)); len(held) != 0 {
		t.Errorf("M3's rollback over the plain text_trees holds %v on it, want no lock", held)
	}
}

// M3's .down.sql over a partitioned text_trees whose legacy partition retention detached and could
// not drop, because another session holds it - an anti-wraparound autovacuum, which Postgres never
// cancels, holds SHARE UPDATE EXCLUSIVE. The file waits on that table before it locks text_trees,
// so a reader of text_trees answers while it waits, and under the by-hand command's lock_timeout it
// gives up holding nothing. Once the holder is gone it runs.
func TestTheSwapsRollbackWaitsOnALeftoverHoldingNoLockOnTextTrees(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	insertTextTrees(t, store, 12, 2, "seed")
	if err := detachTextTreePartition(ctx, store.Pool, "text_trees_legacy", detachConcurrently); err != nil {
		t.Fatalf("detach text_trees_legacy: %v", err)
	}
	holder := connectForTest(t, ctx, store)
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(ctx, `lock table public.text_trees_legacy in share update exclusive mode`); err != nil {
		t.Fatalf("hold text_trees_legacy: %v", err)
	}
	reader := connectForTest(t, ctx, store)
	if _, err := reader.Exec(ctx, `set statement_timeout = '1s'`); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Exec(ctx, `select count(*) from public.text_trees`); err != nil {
		t.Fatalf("control: a read of text_trees before the rollback answered %v", err)
	}

	down := textTreesDown(t)
	rolledBack := make(chan error, 1)
	go func() {
		tx, err := store.Pool.Begin(ctx)
		if err == nil {
			if _, err = tx.Exec(ctx, `set local lock_timeout = '3s'`); err == nil {
				_, err = tx.Exec(ctx, down)
			}
			_ = tx.Rollback(context.Background())
		}
		rolledBack <- err
	}()
	holdUntilWaitedFor(t, store, 0, `%text_trees_legacy%`, func() bool { return len(rolledBack) > 0 })
	_, readErr := reader.Exec(ctx, `select count(*) from public.text_trees`)
	rollbackErr := <-rolledBack
	if readErr != nil {
		t.Errorf("a read of text_trees while the rollback waited on text_trees_legacy answered %v, want it to answer: the rollback held text_trees", readErr)
	}
	if !isSQLState(rollbackErr, "55P03") {
		t.Errorf("the rollback beside a holder of text_trees_legacy answered %v, want its lock timeout 55P03", rollbackErr)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := runTextTreesDown(t, store); err != nil {
		t.Fatalf("run M3's rollback once the holder is gone: %v", err)
	}
	if kind := textTreesKind(t, store); kind != "r" {
		t.Errorf("text_trees is of kind %q after the rollback, want the plain table r", kind)
	}
	if others := textTreeTablesBesides(t, store); len(others) != 0 {
		t.Errorf("after the rollback the tables %v are left, want none", others)
	}
}

// M3's .down.sql over each state a retention pass can leave beside an attached partition of version
// 12: text_trees_legacy detached and not yet dropped, whose index still holds the name
// text_trees_version that the remade table's index takes; a standalone text_trees_v10 left the same
// way; and text_trees_legacy left detach-pending. In each, text_trees is afterwards the plain table
// as 20261105121325 made it, and no other text_trees_ table is left.
func TestTheSwapsRollbackTakesBackEveryStateARetentionPassLeaves(t *testing.T) {
	t.Parallel()
	original := textTreesShape(t, openMigratedTestStore(t, textTreesLegacyCheckVersion-1))
	for _, state := range []struct {
		name  string
		leave func(t *testing.T, store *Store)
	}{
		{"the legacy partition detached and not dropped", func(t *testing.T, store *Store) {
			if err := detachTextTreePartition(context.Background(), store.Pool, "text_trees_legacy", detachConcurrently); err != nil {
				t.Fatalf("detach text_trees_legacy: %v", err)
			}
		}},
		{"a standalone text_trees_v10 left", func(t *testing.T, store *Store) {
			ensure(t, store, 10)
			if err := detachTextTreePartition(context.Background(), store.Pool, "text_trees_v10", detachConcurrently); err != nil {
				t.Fatalf("detach text_trees_v10: %v", err)
			}
		}},
		{"the legacy partition left detach-pending", func(t *testing.T, store *Store) {
			leaveDetachPending(t, store, "text_trees_legacy")
		}},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			store := openTestStore(t)
			ensure(t, store, 12)
			insertTextTrees(t, store, 12, 2, "seed")
			state.leave(t, store)

			if err := runTextTreesDown(t, store); err != nil {
				t.Fatalf("run M3's rollback: %v", err)
			}
			if got := textTreesShape(t, store); !slices.Equal(got, original) {
				t.Errorf("after the rollback text_trees is\n  %s\nwant it as 20261105121325 made it:\n  %s", strings.Join(got, "\n  "), strings.Join(original, "\n  "))
			}
			if others := textTreeTablesBesides(t, store); len(others) != 0 {
				t.Errorf("after the rollback the tables %v are left, want none", others)
			}
		})
	}
}

// M1 committed and M2 or M3 failed, so text_trees is still the plain table and carries the CHECK
// M1 added. M3's .down.sql run by hand drops that CHECK and touches nothing else - the table keeps
// its oid, its rows and its shape from before M1 - so a store at a version at or above M1's bound
// lands, and the next boot runs M1 again rather than failing on the CHECK's name (42710).
func TestTheSwapsRollbackDropsM1sCheckFromAPlainTextTrees(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, textTreesLegacyCheckVersion-1)
	original := textTreesShape(t, store)
	insertTextTrees(t, store, 10, 3, "the old build's cache")
	if err := store.migrate(ctx, migrationsThrough(t, textTreesLegacyCheckVersion)); err != nil {
		t.Fatalf("migrate through %d: %v", textTreesLegacyCheckVersion, err)
	}
	const atEleven = `insert into text_trees (sum, mode, version, tree) values (sha256('eleven'), 0, 11, '\x7b7d')`
	if _, err := store.Pool.Exec(ctx, atEleven); !isSQLState(err, "23514") {
		t.Fatalf("control: a store at version 11 after %d answered %v, want M1's CHECK to refuse it (23514)", textTreesLegacyCheckVersion, err)
	}
	var before uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees'::regclass::oid`).Scan(&before); err != nil {
		t.Fatal(err)
	}

	if err := runTextTreesDownByHand(t, store); err != nil {
		t.Fatalf("run M3's rollback by hand: %v", err)
	}
	var after uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees'::regclass::oid`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("the rollback replaced text_trees (oid %d, then %d)", before, after)
	}
	if got := textTreesShape(t, store); !slices.Equal(got, original) {
		t.Errorf("after the rollback text_trees is\n  %s\nwant it as before %d:\n  %s", strings.Join(got, "\n  "), textTreesLegacyCheckVersion, strings.Join(original, "\n  "))
	}
	if got := countAtVersion(t, store, 10); got != 3 {
		t.Errorf("a read at version 10 after the rollback answers %d rows, want the 3 it held", got)
	}
	if _, err := store.Pool.Exec(ctx, atEleven); err != nil {
		t.Errorf("a store at version 11 after the rollback failed: %v", err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate after the rollback: %v", err)
	}
	if kind := textTreesKind(t, store); kind != "p" {
		t.Errorf("text_trees is of kind %q after the next boot's migrations, want the partitioned parent p", kind)
	}
}
