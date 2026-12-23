package store

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	textTreesLegacyCheckVersion    = 20261221081300
	textTreesLegacyValidateVersion = 20261221081301
	textTreesPartitionedVersion    = 20261221081302
)

func insertTextTrees(t *testing.T, store *Store, version, count int, from string) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `
		insert into text_trees (sum, mode, version, tree)
		select sha256(convert_to($3 || '/' || $1::integer || '/' || n, 'UTF8')), 0, $1::integer, '\x7b7d'::bytea
		  from generate_series(1, $2) n`, version, count, from); err != nil {
		t.Fatalf("insert %d trees at version %d: %v", count, version, err)
	}
}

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

type tableReads struct {
	SeqScans, HeapBlocks, ToastBlocks, IndexBlocks int64
}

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

func countAtVersion(t *testing.T, store *Store, version int) int {
	t.Helper()
	var count int
	if err := store.Pool.QueryRow(context.Background(), `select count(*)::int from text_trees where version = $1`, version).Scan(&count); err != nil {
		t.Fatalf("count the trees at version %d: %v", version, err)
	}
	return count
}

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
	insertTextTrees(t, store, 10, 1, "after M1")
	if _, err := store.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256('eleven'), 0, 11, '\x7b7d')`); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Errorf("an insert at version 11 after %d answered %v, want the check violation 23514", textTreesLegacyCheckVersion, err)
	}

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
		t.Fatalf("read text_trees after M3's rollback: %v", err)
	}
	if oid != tableOID || kind != "r" || key != "text_trees_pkey" || checks != 1 || partitions != 0 {
		t.Errorf("after M3's rollback text_trees is table %d of kind %q with key %q, %d check constraints and %d other text_trees_ tables; want table %d, r, text_trees_pkey, one (M1's) and none",
			oid, kind, key, checks, partitions, tableOID)
	}
	if definition, validated, held := textTreesLegacyCheck(t, store); !held || !validated || definition != "CHECK ((version < 11))" {
		t.Errorf("after M3's rollback M1's CHECK is %q, validated %t, held %t; want CHECK ((version < 11)), validated, as M2 left it", definition, validated, held)
	}

	if err := runInOneTransaction(t, store, textTreesDownFile(t, textTreesDownFiles[1])); err != nil {
		t.Fatalf("run M2's rollback: %v", err)
	}
	if definition, validated, held := textTreesLegacyCheck(t, store); !held || validated || definition != "CHECK ((version < 11)) NOT VALID" {
		t.Errorf("after M2's rollback M1's CHECK is %q, validated %t, held %t; want CHECK ((version < 11)) NOT VALID, as M1 added it", definition, validated, held)
	}
	if err := runInOneTransaction(t, store, textTreesDownFile(t, textTreesDownFiles[2])); err != nil {
		t.Fatalf("run M1's rollback: %v", err)
	}
	if definition, _, held := textTreesLegacyCheck(t, store); held {
		t.Errorf("after M1's rollback text_trees still holds M1's CHECK %q", definition)
	}
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees'::regclass::oid`).Scan(&oid); err != nil || oid != tableOID {
		t.Errorf("after the three rollbacks text_trees is table %d (%v), want %d", oid, err, tableOID)
	}
	if got := countAtVersion(t, store, 10); got != 2 {
		t.Errorf("a read at version 10 after the rollback answers %d rows, want 2", got)
	}
}

func TestTheValidationsRollbackMakesTheCheckNotValidAgainReadingNoRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, textTreesLegacyCheckVersion-1)
	insertTextTrees(t, store, 10, 3, "rows a scan would read")
	if err := store.migrate(ctx, migrationsThrough(t, textTreesLegacyCheckVersion)); err != nil {
		t.Fatalf("migrate through %d: %v", textTreesLegacyCheckVersion, err)
	}
	var relid uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees'::regclass::oid`).Scan(&relid); err != nil {
		t.Fatal(err)
	}
	before := readTableReads(t, store.Pool, relid)
	if err := store.migrate(ctx, migrationsThrough(t, textTreesLegacyValidateVersion)); err != nil {
		t.Fatalf("migrate through %d: %v", textTreesLegacyValidateVersion, err)
	}
	validatedReads := readTableReads(t, store.Pool, relid)
	if validatedReads.SeqScans == before.SeqScans {
		t.Fatalf("control: M2's validation left text_trees' seq_scan at %d, want its scan of the table counted", before.SeqScans)
	}
	definition, validated, held := textTreesLegacyCheck(t, store)
	if !held || !validated {
		t.Fatalf("control: after M2 M1's CHECK is %q, validated %t, held %t; want it validated", definition, validated, held)
	}

	if err := runInOneTransaction(t, store, textTreesDownFile(t, textTreesDownFiles[1])); err != nil {
		t.Fatalf("run M2's rollback: %v", err)
	}
	if after := readTableReads(t, store.Pool, relid); after.SeqScans != validatedReads.SeqScans {
		t.Errorf("M2's rollback moved text_trees' seq_scan from %d to %d, want it to read no row", validatedReads.SeqScans, after.SeqScans)
	}
	if again, validatedAgain, heldAgain := textTreesLegacyCheck(t, store); !heldAgain || validatedAgain || again != definition+" NOT VALID" {
		t.Errorf("after M2's rollback M1's CHECK is %q, validated %t, held %t; want %s NOT VALID, not validated", again, validatedAgain, heldAgain, definition)
	}
	if _, err := store.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256('eleven'), 0, 11, '\x7b7d')`); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Errorf("a store at version 11 after M2's rollback answered %v, want the NOT VALID CHECK to refuse it (23514)", err)
	}
}

var textTreesDownFiles = []string{
	"20261221081302_text_trees_partitioned.down.sql",
	"20261221081301_text_trees_legacy_validate.down.sql",
	"20261221081300_text_trees_legacy_check.down.sql",
}

func textTreesDownFile(t *testing.T, name string) string {
	t.Helper()
	down, err := migrationFiles.ReadFile("migrations/" + name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(down)
}

func textTreesDown(t *testing.T) string {
	t.Helper()
	return textTreesDownFile(t, textTreesDownFiles[0])
}

func textTreesRollback(t *testing.T) []string {
	t.Helper()
	files := make([]string, 0, len(textTreesDownFiles))
	for _, name := range textTreesDownFiles {
		files = append(files, textTreesDownFile(t, name))
	}
	return files
}

func textTreesLegacyCheck(t *testing.T, store *Store) (definition string, validated, held bool) {
	t.Helper()
	err := store.Pool.QueryRow(context.Background(), `select pg_get_constraintdef(oid), convalidated from pg_constraint
		where conrelid = 'public.text_trees'::regclass and conname = 'text_trees_legacy_versions'`).Scan(&definition, &validated)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, false
	}
	if err != nil {
		t.Fatalf("read M1's CHECK on text_trees: %v", err)
	}
	return definition, validated, true
}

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

func runTextTreesDown(t *testing.T, store *Store) error {
	t.Helper()
	return runInOneTransaction(t, store, textTreesDown(t))
}

func runTextTreesRollback(t *testing.T, store *Store) error {
	t.Helper()
	return runInOneTransaction(t, store, textTreesRollback(t)...)
}

func textTreesByHandCommand(t *testing.T) string {
	t.Helper()
	var command string
	for line := range strings.Lines(textTreesDown(t)) {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(strings.TrimPrefix(line, "--")), "psql "); ok {
			command = rest
		}
	}
	if command == "" {
		t.Fatal("M3's .down.sql header gives no by-hand psql command")
	}
	return command
}

func psqlStatements(t *testing.T, command string) (statements, files []string) {
	t.Helper()
	words := shellWords(t, command)
	oneTransaction, stops, database := false, false, ""
	for i := 0; i < len(words); i++ {
		next := func() string {
			t.Helper()
			if i+1 == len(words) {
				t.Fatalf("the command ends at %s, which takes an argument", words[i])
			}
			i++
			return words[i]
		}
		switch words[i] {
		case "-1":
			oneTransaction = true
		case "-v":
			stops = next() == "ON_ERROR_STOP=1" || stops
		case "-d":
			database = next()
		case "-c":
			statements = append(statements, next())
		case "-f":
			name := next()
			files = append(files, name)
			statements = append(statements, textTreesDownFile(t, name))
		default:
			t.Fatalf("the command %q holds %q, which this reading does not know", command, words[i])
		}
	}
	if !oneTransaction || !stops || database != "$DATABASE_URL" {
		t.Fatalf("the command %q runs in one transaction %t and stops at an error %t, on %q; want both, on $DATABASE_URL", command, oneTransaction, stops, database)
	}
	return statements, files
}

func shellWords(t *testing.T, command string) []string {
	t.Helper()
	var words []string
	var word strings.Builder
	quoted, inWord := false, false
	for _, r := range command {
		switch {
		case r == '"':
			quoted, inWord = !quoted, true
		case r == ' ' && !quoted:
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	if quoted {
		t.Fatalf("the by-hand command %q leaves a double quote open", command)
	}
	if inWord {
		words = append(words, word.String())
	}
	return words
}

func runTextTreesDownByHand(t *testing.T, store *Store) error {
	t.Helper()
	statements, _ := psqlStatements(t, textTreesByHandCommand(t))
	return runInOneTransaction(t, store, statements...)
}

func textTreesKind(t *testing.T, store *Store) string {
	t.Helper()
	var kind string
	if err := store.Pool.QueryRow(context.Background(), `select relkind::text from pg_class where oid = 'public.text_trees'::regclass`).Scan(&kind); err != nil {
		t.Fatal(err)
	}
	return kind
}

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
	if _, err := store.Pool.Exec(ctx, `alter table public.text_trees detach partition public.text_trees_v13`); err != nil {
		t.Fatal(err)
	}
	insertTextTrees(t, store, 14, 1, "v14")

	if err := runTextTreesDown(t, store); err != nil {
		t.Fatalf("run M3's rollback with the legacy partition gone: %v", err)
	}
	if kind := textTreesKind(t, store); kind != "r" {
		t.Errorf("after M3's rollback text_trees is of kind %q, want the plain table r", kind)
	}
	if definition, validated, held := textTreesLegacyCheck(t, store); !held || !validated || definition != "CHECK ((version < 15))" {
		t.Errorf("after M3's rollback M1's CHECK is %q, validated %t, held %t; want CHECK ((version < 15)), validated", definition, validated, held)
	}
	if err := runInOneTransaction(t, store, textTreesRollback(t)[1:]...); err != nil {
		t.Fatalf("run M2's and M1's rollbacks: %v", err)
	}
	if got := textTreesShape(t, store); !slices.Equal(got, original) {
		t.Errorf("after the rollback text_trees is\n  %s\nwant it as 20261105121325 made it:\n  %s", strings.Join(got, "\n  "), strings.Join(original, "\n  "))
	}
	if others := textTreeTablesBesides(t, store); len(others) != 0 {
		t.Errorf("after the rollback the tables %v are left, want none", others)
	}
	if recorded := partitioningVersionsRecorded(t, store); len(recorded) != 3 {
		t.Errorf("after the rollback schema_migrations records %v of the partitioning migrations' versions, want all three: no down file deletes one", recorded)
	}
}

func TestARollbackByHandThenTheNextBootPartitionsTextTreesAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	command := textTreesByHandCommand(t)
	if "psql "+command != TextTreesRecoveryCommand {
		t.Errorf("M3's .down.sql header gives the command\n  psql %s\nand the boot's refusal prints\n  %s\nwant one command", command, TextTreesRecoveryCommand)
	}
	statements, files := psqlStatements(t, command)
	if !slices.Equal(files, textTreesDownFiles) {
		t.Errorf("the by-hand command runs the files %v, want the three down files in the order %v", files, textTreesDownFiles)
	}
	if len(statements) < 2 || statements[0] != "set local lock_timeout = '5s'" || statements[len(statements)-1] != textTreesRollbackVersionsDelete {
		t.Errorf("the by-hand command runs %d statements, the first %.40q and the last %.80q; want the lock_timeout first and %q last", len(statements), statements[0], statements[len(statements)-1], textTreesRollbackVersionsDelete)
	}
	store := openTestStore(t)
	insertTextTrees(t, store, 0, 2, "seed")
	if err := runTextTreesDownByHand(t, store); err != nil {
		t.Fatalf("run the rollback by hand: %v", err)
	}
	kind := textTreesKind(t, store)
	if kind != "r" {
		t.Fatalf("control: text_trees is of kind %q after the rollback, want the plain table r", kind)
	}
	if definition, _, held := textTreesLegacyCheck(t, store); held {
		t.Errorf("after the rollback by hand text_trees still holds M1's CHECK %q", definition)
	}
	if recorded := partitioningVersionsRecorded(t, store); len(recorded) != 0 {
		t.Errorf("after the rollback by hand schema_migrations records %v of the partitioning migrations' versions, want none", recorded)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate after the rollback: %v", err)
	}
	if kind = textTreesKind(t, store); kind != "p" {
		t.Fatalf("text_trees is of kind %q after the next boot's migrations, want the partitioned parent p", kind)
	}
	if err := CheckTextTreesPartitioned(ctx, store.Pool, ""); err != nil {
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

func TestTheSwapsRollbackChangesNothingOnAPlainTextTrees(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	if err := runTextTreesRollback(t, store); err != nil {
		t.Fatalf("run the rollback: %v", err)
	}
	insertTextTrees(t, store, 10, 3, "the old build's cache")
	var before uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees'::regclass::oid`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	shape := textTreesShape(t, store)

	if err := runTextTreesRollback(t, store); err != nil {
		t.Fatalf("run the rollback a second time: %v", err)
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

func TestTheSwapsRollbackTakesNoLockOnAPlainTextTreesWithoutM1sCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	if err := runTextTreesRollback(t, store); err != nil {
		t.Fatalf("run the rollback: %v", err)
	}
	if held := textTreesLocksHeldAfter(t, store, `lock table public.text_trees in share mode`); !slices.Contains(held, "ShareLock") {
		t.Fatalf("control: a transaction that locked text_trees in SHARE mode holds %v on it, want ShareLock among them", held)
	}
	firstLocked := func(text string) []string {
		t.Helper()
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		tables, err := pgmigrate.FirstLockTables(ctx, tx, text)
		if err != nil {
			t.Fatalf("read the first lock of %.60q: %v", text, err)
		}
		var names []string
		for _, table := range tables {
			names = append(names, table.Qualified)
		}
		return names
	}
	if names := firstLocked(`select 1`); len(names) != 0 {
		t.Fatalf("control: pgmigrate's first lock of a migration that names no table takes %v, want none", names)
	}
	for i, down := range textTreesRollback(t) {
		if held := textTreesLocksHeldAfter(t, store, down); len(held) != 0 {
			t.Errorf("%s over the plain text_trees with no CHECK holds %v on it, want no lock", textTreesDownFiles[i], held)
		}
		if names, want := firstLocked(down), (pgx.Identifier{"public", "text_trees"}).Sanitize(); !slices.Contains(names, want) {
			t.Errorf("pgmigrate's first lock of %s as a forward migration over the plain text_trees takes %v, want %s among them", textTreesDownFiles[i], names, want)
		}
	}
	checked := openMigratedTestStore(t, textTreesLegacyValidateVersion)
	if _, _, held := textTreesLegacyCheck(t, checked); !held {
		t.Fatal("control: text_trees holds no CHECK after M2")
	}
	if held := textTreesLocksHeldAfter(t, checked, textTreesDown(t)); len(held) != 0 {
		t.Errorf("M3's rollback over the plain text_trees with M1's CHECK holds %v on it, want no lock", held)
	}
}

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
	if !ReadSQLState(rollbackErr).Is(pgerrcode.LockNotAvailable) {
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

func TestTheSwapsRollbackTakesBackEveryStateARetentionPassLeaves(t *testing.T) {
	t.Parallel()
	original := textTreesShape(t, openMigratedTestStore(t, textTreesLegacyCheckVersion-1))
	afterValidation := textTreesShape(t, openMigratedTestStore(t, textTreesLegacyValidateVersion))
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
			if got := textTreesShape(t, store); !slices.Equal(got, afterValidation) {
				t.Errorf("after M3's rollback text_trees is\n  %s\nwant it as M2 left it:\n  %s", strings.Join(got, "\n  "), strings.Join(afterValidation, "\n  "))
			}
			if others := textTreeTablesBesides(t, store); len(others) != 0 {
				t.Errorf("after M3's rollback the tables %v are left, want none", others)
			}
			if err := runInOneTransaction(t, store, textTreesRollback(t)[1:]...); err != nil {
				t.Fatalf("run M2's and M1's rollbacks: %v", err)
			}
			if got := textTreesShape(t, store); !slices.Equal(got, original) {
				t.Errorf("after the rollback text_trees is\n  %s\nwant it as 20261105121325 made it:\n  %s", strings.Join(got, "\n  "), strings.Join(original, "\n  "))
			}
		})
	}
}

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
	if _, err := store.Pool.Exec(ctx, atEleven); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Fatalf("control: a store at version 11 after %d answered %v, want M1's CHECK to refuse it (23514)", textTreesLegacyCheckVersion, err)
	}
	var before uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees'::regclass::oid`).Scan(&before); err != nil {
		t.Fatal(err)
	}

	if err := runTextTreesDownByHand(t, store); err != nil {
		t.Fatalf("run the rollback by hand: %v", err)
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
