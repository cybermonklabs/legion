package store

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// manualCompactionVersion sets compaction = 'manual' on the nine bm25 indexes of search_items.
const manualCompactionVersion = 20261221050122

// manualCompactionFile is the text of manualCompactionVersion's file of the given direction, "up" or
// "down".
func manualCompactionFile(t *testing.T, direction string) string {
	t.Helper()
	body, err := fs.ReadFile(migrationFiles, fmt.Sprintf("migrations/%d_search_items_bm25_manual_compaction.%s.sql", manualCompactionVersion, direction))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// inlineSearchBM25Indexes is each bm25 index of searchIndexes with its statement as it was before
// manualCompactionVersion: without the compaction option, so it builds on pg_textsearch's default,
// inline, as production's indexes were built.
func inlineSearchBM25Indexes(t *testing.T) []SearchIndex {
	t.Helper()
	var indexes []SearchIndex
	for _, index := range searchIndexes {
		if !strings.Contains(index.Statement, searchBM25ConfigMarker) {
			continue
		}
		inline := strings.Replace(index.Statement, ", compaction = 'manual'", "", 1)
		if inline == index.Statement {
			t.Fatalf("%s's statement holds no compaction option to leave out: %s", index.Name, index.Statement)
		}
		indexes = append(indexes, SearchIndex{Name: index.Name, Statement: inline})
	}
	return indexes
}

// openStoreWithInlineIndexes is a database migrated through the migration before
// manualCompactionVersion, with the nine bm25 indexes built as production's were, each reading no
// compaction option.
func openStoreWithInlineIndexes(t *testing.T, ctx context.Context) (*Store, int) {
	t.Helper()
	before := migrationBefore(t, manualCompactionVersion)
	s := openMigratedTestStore(t, before)
	indexes := inlineSearchBM25Indexes(t)
	built, err := s.buildSearchIndexes(ctx, indexes)
	if err != nil || len(built) != len(indexes) {
		t.Fatalf("build the bm25 indexes as production's were: built %v, %v", built, err)
	}
	requireCompaction(t, ctx, s, "", "built as production's were")
	return s, before
}

// requireCompaction fails t unless each of the nine bm25 indexes of search_items reads the
// compaction option want ("" for none).
func requireCompaction(t *testing.T, ctx context.Context, s *Store, want, when string) {
	t.Helper()
	options := searchBM25Compaction(t, ctx, s)
	names := searchBM25IndexNames()
	if len(options) != len(names) {
		t.Fatalf("%s: search_items has the bm25 indexes %v; want the nine %v", when, options, names)
	}
	for _, name := range names {
		if got, built := options[name]; !built || got != want {
			t.Errorf("%s: %s reads compaction %q (built: %t); want %q", when, name, got, built, want)
		}
	}
}

// manualCompactionRecorded reads whether schema_migrations records manualCompactionVersion.
func manualCompactionRecorded(t *testing.T, ctx context.Context, s *Store) bool {
	t.Helper()
	var recorded bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from schema_migrations where version = $1)`, manualCompactionVersion).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	return recorded
}

// On a database whose bm25 indexes were built before it, as production's, the migration sets
// compaction = 'manual' on each of the nine. Its down file, run as its header says in one
// transaction, puts each back on the default and deletes the version's row, so the next boot of a
// release that carries the migration applies it again, and it sets the option again.
func TestTheManualCompactionMigrationSetsTheOptionOnEachIndexAndItsDownFileTakesItBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, before := openStoreWithInlineIndexes(t, ctx)
	migrateAbove(t, s, before, manualCompactionVersion)
	requireCompaction(t, ctx, s, "manual", "after the migration")
	conn := connectForTest(t, ctx, s)
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for _, statement := range pgmigrate.Statements(manualCompactionFile(t, "down")) {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("run the down file in one transaction: %v", err)
	}
	requireCompaction(t, ctx, s, "", "after the down file")
	if manualCompactionRecorded(t, ctx, s) {
		t.Fatalf("after the down file schema_migrations still records %d; want its row deleted, so a later boot applies it again", manualCompactionVersion)
	}
	migrateAbove(t, s, before, manualCompactionVersion)
	requireCompaction(t, ctx, s, "manual", "after the migration ran again")
}

// On a database whose bm25 indexes are not built yet, as every new database at its boot's
// migrations (store.BuildSearchIndexes builds them after), the migration finds no index, changes
// nothing and records its version; the indexes the build makes then carry the option from their
// statements.
func TestTheManualCompactionMigrationPassesOverADatabaseWithoutTheIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := migrationBefore(t, manualCompactionVersion)
	s := openMigratedTestStore(t, before)
	if options := searchBM25Compaction(t, ctx, s); len(options) != 0 {
		t.Fatalf("the database migrated through %d already has the bm25 indexes %v; the test needs none", before, options)
	}
	migrateAbove(t, s, before, manualCompactionVersion)
	if !manualCompactionRecorded(t, ctx, s) {
		t.Fatalf("schema_migrations records no %d", manualCompactionVersion)
	}
	if _, err := s.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	requireCompaction(t, ctx, s, "manual", "built after the migration")
}

// What the migration's header says it locks: SHARE UPDATE EXCLUSIVE on each of the nine indexes,
// beside the ACCESS SHARE its opening of the index takes, and nothing on search_items above ACCESS
// SHARE, read in pg_locks while its statements' transaction is open. While it holds those locks, a
// writer takes the search items lock, writes a row and commits, and a search reads
// search_items_bm25_comment, each on a session whose lock waits end at 2 s, so a migration that
// blocked either fails the test.
func TestTheManualCompactionMigrationBlocksNoWriteOrSearch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := openStoreWithInlineIndexes(t, ctx)
	migrating := connectForTest(t, ctx, s)
	probe := connectForTest(t, ctx, s)
	if _, err := probe.Exec(ctx, `select set_config('lock_timeout', '2s', false)`); err != nil {
		t.Fatal(err)
	}
	tx, err := migrating.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	statements := pgmigrate.Statements(manualCompactionFile(t, "up"))
	if len(statements) != 9 {
		t.Fatalf("the migration holds %d statements; want one for each of the nine indexes", len(statements))
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	rows, err := probe.Query(ctx, `
		select relation::regclass::text, mode from pg_locks
		 where locktype = 'relation' and granted and pid = $1
		   and database = (select oid from pg_database where datname = current_database())`, int32(tx.Conn().PgConn().PID()))
	if err != nil {
		t.Fatal(err)
	}
	locks := map[string][]string{}
	for rows.Next() {
		var relation, mode string
		if err := rows.Scan(&relation, &mode); err != nil {
			t.Fatal(err)
		}
		locks[relation] = append(locks[relation], mode)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, mode := range locks["search_items"] {
		if mode != "AccessShareLock" {
			t.Errorf("the migration holds %s on search_items; want nothing above AccessShareLock", mode)
		}
	}
	t.Logf("the migration's open transaction holds %v on search_items", locks["search_items"])
	for _, name := range searchBM25IndexNames() {
		held := slices.Sorted(slices.Values(locks[name]))
		if !slices.Equal(held, []string{"AccessShareLock", "ShareUpdateExclusiveLock"}) {
			t.Errorf("the migration holds %v on %s; want ShareUpdateExclusiveLock and the AccessShareLock of its opening, nothing else", held, name)
		}
	}
	if err := writeSearchItem(ctx, probe, 1); err != nil {
		t.Fatalf("a writer beside the migration: %v", err)
	}
	var found string
	if err := probe.QueryRow(ctx, `
		select s.id from search_items s where s.kind = 'comment'
		 order by s.text <@> to_bm25query('alpha', 'search_items_bm25_comment') limit 1`).Scan(&found); err != nil {
		t.Fatalf("a search beside the migration: %v", err)
	}
}
