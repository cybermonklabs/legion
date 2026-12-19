package store

import (
	"context"
	"errors"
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

// TestTheSwapsRollbackLeavesTextTreesAsItWas runs the three down files one at a time, as an
// operator or a revert's forward migrations would, over the partitioned table with a partition of
// version 11 beside the legacy one. M3's leaves text_trees the plain table again, with its oid, its
// rows, its key's name and M1's CHECK as M2 left it, validated, and the version-11 partition, a
// cache, is gone; M2's makes the CHECK NOT VALID again; M1's drops it.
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

// TestTheValidationsRollbackMakesTheCheckNotValidAgainReadingNoRow runs M2's .down.sql over a plain
// text_trees whose CHECK M2 validated. Postgres cannot take back a validation, so the file drops the
// CHECK and adds it again NOT VALID with its name and expression, in one transaction: a change of
// the catalog that reads no row, so the table's seq_scan count does not move across it. The control
// is M2 itself over the same table, whose validation scans it and moves the count. The NOT VALID
// CHECK still refuses a new row at or above its bound.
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
	if _, err := store.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256('eleven'), 0, 11, '\x7b7d')`); !isSQLState(err, "23514") {
		t.Errorf("a store at version 11 after M2's rollback answered %v, want the NOT VALID CHECK to refuse it (23514)", err)
	}
}

// textTreesDownFiles are the down files of the three partitioning migrations, in the order a
// rollback runs them: M3's, which takes text_trees back to the plain table with M1's CHECK
// validated; M2's, which makes the CHECK NOT VALID again; and M1's, which drops it.
var textTreesDownFiles = []string{
	"20261217203931_text_trees_partitioned.down.sql",
	"20261217203930_text_trees_legacy_validate.down.sql",
	"20261217203929_text_trees_legacy_check.down.sql",
}

// textTreesDownFile is the text of name in the migrations directory.
func textTreesDownFile(t *testing.T, name string) string {
	t.Helper()
	down, err := migrationFiles.ReadFile("migrations/" + name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(down)
}

// textTreesDown is M3's .down.sql.
func textTreesDown(t *testing.T) string {
	t.Helper()
	return textTreesDownFile(t, textTreesDownFiles[0])
}

// textTreesRollback is the text of the three down files, in the order a rollback runs them.
func textTreesRollback(t *testing.T) []string {
	t.Helper()
	files := make([]string, 0, len(textTreesDownFiles))
	for _, name := range textTreesDownFiles {
		files = append(files, textTreesDownFile(t, name))
	}
	return files
}

// textTreesLegacyCheck is M1's CHECK on text_trees as pg_get_constraintdef writes it and whether it
// is validated; held is false where text_trees has no such constraint.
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

// runTextTreesRollback runs the three down files on store's database in their order, in one
// transaction, and returns the first error.
func runTextTreesRollback(t *testing.T, store *Store) error {
	t.Helper()
	return runInOneTransaction(t, store, textTreesRollback(t)...)
}

// textTreesByHandStatements reads the by-hand rollback that M3's .down.sql header gives, its line
// that starts with `psql `, and answers what psql runs: each -c command and each -f file, read from
// the migrations directory, in the command's order, and the files it names. It fails t unless the
// command runs them in one transaction (-1), stops at the first error (-v ON_ERROR_STOP=1) and names
// the database by "$DATABASE_URL" after -d, or where it holds a word this reading does not know.
func textTreesByHandStatements(t *testing.T) (statements, files []string) {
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
	words := shellWords(t, command)
	oneTransaction, stops, database := false, false, ""
	for i := 0; i < len(words); i++ {
		next := func() string {
			t.Helper()
			if i+1 == len(words) {
				t.Fatalf("the by-hand command ends at %s, which takes an argument", words[i])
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
			t.Fatalf("the by-hand command %q holds %q, which this reading does not know", command, words[i])
		}
	}
	if !oneTransaction || !stops || database != "$DATABASE_URL" {
		t.Fatalf("the by-hand command %q runs in one transaction %t and stops at an error %t, on %q; want both, on $DATABASE_URL", command, oneTransaction, stops, database)
	}
	return statements, files
}

// shellWords splits command into its words as a POSIX shell does for the header's command: at
// spaces outside double quotes, each double-quoted run kept whole and its quotes dropped.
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

// runTextTreesDownByHand runs the by-hand rollback as M3's .down.sql header gives it
// (textTreesByHandStatements), all of it in one transaction, as psql -1 does.
func runTextTreesDownByHand(t *testing.T, store *Store) error {
	t.Helper()
	statements, _ := textTreesByHandStatements(t)
	return runInOneTransaction(t, store, statements...)
}

// revertSet is the migration set of a build that reverts INFRA-9244: none of the three
// partitioning files, and their three down files under versions of their own, in a rollback's
// order.
func revertSet(t *testing.T) fstest.MapFS {
	t.Helper()
	revert := migrationsWithout(t, "20261217203929_text_trees_legacy_check", "20261217203930_text_trees_legacy_validate", "20261217203931_text_trees_partitioned")
	for i, name := range []string{"20261217203932_text_trees_unpartitioned", "20261217203933_text_trees_legacy_unvalidated", "20261217203934_text_trees_legacy_unchecked"} {
		revert["migrations/"+name+".up.sql"] = &fstest.MapFile{Data: []byte(textTreesDownFile(t, textTreesDownFiles[i]))}
	}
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
// since its rows are a cache, with M1's CHECK validated under the bound M1 would add now: one above
// the highest version of the parent's rows and of text_tree_builds, here 15. M2's and M1's down
// files then leave the table as it was before M1. None deletes a version row: only the by-hand
// procedure does.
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

// The by-hand rollback end to end, as M3's .down.sql header gives it, parsed from the header and
// run as psql -1 runs it: the lock_timeout, M3's, M2's and M1's down files in that order and the
// delete of the three versions, in one transaction. text_trees is afterwards the plain table with
// no CHECK and the legacy rows, and no partitioning version is recorded; the next boot of a build
// that holds the partitioning migrations runs them again and a store lands in a partition. The
// header's command names the delete the boot's refusal names (TextTreesRollbackVersionsDelete).
func TestARollbackByHandThenTheNextBootPartitionsTextTreesAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	statements, files := textTreesByHandStatements(t)
	if !slices.Equal(files, textTreesDownFiles) {
		t.Errorf("the by-hand command runs the files %v, want the three down files in the order %v", files, textTreesDownFiles)
	}
	if len(statements) < 2 || statements[0] != "set local lock_timeout = '5s'" || statements[len(statements)-1] != TextTreesRollbackVersionsDelete {
		t.Errorf("the by-hand command runs %d statements, the first %.40q and the last %.80q; want the lock_timeout first and %q last", len(statements), statements[0], statements[len(statements)-1], TextTreesRollbackVersionsDelete)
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

// The three down files shipped as a revert's forward migrations: the revert build's set holds none
// of the three partitioning files and holds their down files under versions of their own, in a
// rollback's order. The runner leaves the three recorded versions with no file as they are, runs the
// rollbacks - their first locks among them - and records them; text_trees is the plain table again
// with no CHECK and the three versions stay recorded, so a later boot of a build that holds them does
// not partition the table behind the revert's back.
func TestTheSwapsRollbackRunsAsARevertsForwardMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	insertTextTrees(t, store, 0, 2, "seed")
	if err := EnsureTextTreePartition(ctx, store.Pool, 12); err != nil {
		t.Fatalf("make the partition of version 12: %v", err)
	}
	revertVersions := []int64{20261217203932, 20261217203933, 20261217203934}
	if err := store.migrate(ctx, revertSet(t)); err != nil {
		t.Fatalf("migrate the revert build's set: %v", err)
	}
	var kind string
	var revertsRecorded int
	if err := store.Pool.QueryRow(ctx, `select (select relkind::text from pg_class where oid = 'public.text_trees'::regclass),
		(select count(*)::int from schema_migrations where version = any($1))`, revertVersions).Scan(&kind, &revertsRecorded); err != nil {
		t.Fatal(err)
	}
	if kind != "r" || revertsRecorded != len(revertVersions) {
		t.Errorf("after the revert build's migrations text_trees is of kind %q and %d of its rollbacks are recorded, want the plain table r and all %d", kind, revertsRecorded, len(revertVersions))
	}
	if definition, _, held := textTreesLegacyCheck(t, store); held {
		t.Errorf("after the revert text_trees still holds M1's CHECK %q", definition)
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

// A revert's forward migrations ran the three down files, and then a process of this build boots - a pod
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

// The three down files over a text_trees that is already the plain table with no CHECK - the
// rollback run a second time by hand, or shipped by a revert on a database whose boot already took
// it back - change nothing: the table, its rows and the old build's cache stay.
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

// Over a plain text_trees - a second run by hand, or a revert's migrations on a database already
// taken back - no down file takes a lock on text_trees in any mode where it has nothing to change:
// M3's whether or not the table holds M1's CHECK, and M2's and M1's once the CHECK is gone. Its
// transaction holds none once the file has run. A lock of any mode would queue behind, or hold back,
// the reads and stores of text_trees. The control takes SHARE, a mode reads do not wait on, and the
// same check finds it.
func TestTheSwapsRollbackTakesNoLockOnAPlainTextTreesWithoutM1sCheck(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	if err := runTextTreesRollback(t, store); err != nil {
		t.Fatalf("run the rollback: %v", err)
	}
	if held := textTreesLocksHeldAfter(t, store, `lock table public.text_trees in share mode`); !slices.Contains(held, "ShareLock") {
		t.Fatalf("control: a transaction that locked text_trees in SHARE mode holds %v on it, want ShareLock among them", held)
	}
	for i, down := range textTreesRollback(t) {
		if held := textTreesLocksHeldAfter(t, store, down); len(held) != 0 {
			t.Errorf("%s over the plain text_trees with no CHECK holds %v on it, want no lock", textTreesDownFiles[i], held)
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

// The down files over each state a retention pass can leave beside an attached partition of version
// 12: text_trees_legacy detached and not yet dropped, whose index still holds the name
// text_trees_version that the remade table's index takes; a standalone text_trees_v10 left the same
// way; and text_trees_legacy left detach-pending. In each, M3's leaves text_trees the plain table as
// M2 left it, with M1's CHECK validated, its bound read from the legacy table, and no other
// text_trees_ table; M2's and M1's then leave it as 20261105121325 made it.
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

// M1 committed and M2 or M3 failed, so text_trees is still the plain table and carries the CHECK
// M1 added, NOT VALID. The rollback by hand drops that CHECK in M1's down file - M3's and M2's find
// nothing to change - and touches nothing else: the table keeps its oid, its rows and its shape from
// before M1, so a store at a version at or above M1's bound lands, and the next boot runs M1 again
// rather than failing on the CHECK's name (42710).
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
