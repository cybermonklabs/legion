package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func checkDownFiles(t *testing.T, ctx context.Context, migrations []pgmigrate.Migration, ladder *templateLadder, start, end int) (ran []string, failures []error) {
	t.Helper()
	if _, err := exec.LookPath("pg_dump"); err != nil {
		testdb.SkipOutsideCI(t, "pg_dump is not on PATH: install PostgreSQL 18's client (postgresql-client-18)")
	}
	admin := adminDatabaseURL(t)
	var store *Store
	var next int
	applyAgain := func(through int) {
		for _, pending := range migrations[next:through] {
			if err := store.applyMigration(ctx, migrations, pending); err != nil {
				failures = append(failures, fmt.Errorf("after %s ran, applying %s fails: %w", migrations[next].DownName, pending.Name, err))
				store.Pool.Close()
				store = nil
				return
			}
		}
	}
	for i := start; i < end; i++ {
		migration := migrations[i]
		if migration.DownName == "" {
			continue
		}
		if store != nil {
			applyAgain(i)
		}
		if store == nil {
			var predecessor int
			if i > 0 {
				predecessor = migrations[i-1].Version
			}
			store = openTemplateCopy(t, admin, ladder.template(t, admin, predecessor))
		}
		databaseURL := store.Pool.Config().ConnString()
		before := schemaDump(t, databaseURL)
		if err := store.applyMigration(ctx, migrations, migration); err != nil {
			t.Fatalf("migrate through %s: %v", migration.Name, err)
		}
		conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect to apply %s: %v", migration.DownName, err)
		}
		applied := runDownFile(ctx, conn, migration.DownName, migration.Down)
		_ = conn.Close(ctx)
		ran = append(ran, migration.DownName)
		if applied != nil {
			failures = append(failures, fmt.Errorf("%s, applied right after %s, fails: %w", migration.DownName, migration.Name, applied))
		} else if diff := dbcompare.SchemaDiff(before, schemaDump(t, databaseURL)); diff != "" {
			failures = append(failures, fmt.Errorf(
				"%s does not restore the schema that stood before %s; the schema before %s (-) against the schema after it and %s (+):\n%s",
				migration.DownName, migration.Name, migration.Name, migration.DownName, diff))
		} else {
			if _, err := store.Pool.Exec(ctx, "delete from schema_migrations where version = $1", migration.Version); err != nil {
				t.Fatalf("delete the version row of %s after its down file: %v", migration.Name, err)
			}
			next = i
			continue
		}
		store.Pool.Close()
		store = nil
	}
	if store != nil {
		applyAgain(end)
	}
	return ran, failures
}

type downRunMode string

const (
	downInOneTransaction    downRunMode = "one transaction"
	downOutsideATransaction downRunMode = "concurrent drop"
	downOwnTransaction      downRunMode = "file-owned transaction"
)

func downRunModeOf(name, text string) (downRunMode, error) {
	statements, err := parsedStatements(text)
	if err != nil {
		return "", fmt.Errorf("parse %s: %w", name, err)
	}
	own := false
	for i, raw := range statements {
		node := raw.GetStmt()
		if drop := node.GetDropStmt(); drop.GetConcurrent() {
			if len(statements) != 1 || drop.GetRemoveType() != pg_query.ObjectType_OBJECT_INDEX {
				return "", fmt.Errorf("%s must contain only its concurrent index drop", name)
			}
			return downOutsideATransaction, nil
		}
		if transaction := node.GetTransactionStmt(); transaction != nil {
			switch transaction.GetKind() {
			case pg_query.TransactionStmtKind_TRANS_STMT_BEGIN, pg_query.TransactionStmtKind_TRANS_STMT_START:
				if i != 0 || own {
					return "", fmt.Errorf("%s must begin its transaction before any other statement", name)
				}
				own = true
			case pg_query.TransactionStmtKind_TRANS_STMT_COMMIT:
				if !own || i != len(statements)-1 || transaction.GetChain() {
					return "", fmt.Errorf("%s must end its transaction with its final COMMIT", name)
				}
			default:
				return "", fmt.Errorf("%s has unsupported transaction control %s", name, transaction.GetKind())
			}
		}
	}
	if own {
		last := statements[len(statements)-1].GetStmt().GetTransactionStmt()
		if last.GetKind() != pg_query.TransactionStmtKind_TRANS_STMT_COMMIT {
			return "", fmt.Errorf("%s begins its transaction without a final COMMIT", name)
		}
		return downOwnTransaction, nil
	}
	return downInOneTransaction, nil
}

func runDownFile(ctx context.Context, conn *pgx.Conn, name, text string) error {
	mode, err := downRunModeOf(name, text)
	if err != nil {
		return err
	}
	if mode == downInOneTransaction {
		if _, err := conn.Exec(ctx, "begin"); err != nil {
			return fmt.Errorf("begin %s: %w", name, err)
		}
	}
	ran := runStatements(ctx, conn, text, psqlStops)
	if ran == nil && mode == downInOneTransaction {
		_, ran = conn.Exec(ctx, "commit")
	}
	if conn.PgConn().TxStatus() != 'I' {
		if _, err := conn.Exec(ctx, "rollback"); err != nil {
			return errors.Join(ran, fmt.Errorf("roll back %s: %w", name, err))
		}
	}
	return ran
}

type downRange struct{ start, last, end int }

func downRanges(migrations []pgmigrate.Migration, parts int) []downRange {
	var down []int
	for i, migration := range migrations {
		if migration.DownName != "" {
			down = append(down, i)
		}
	}
	size := (len(down) + parts - 1) / parts
	var ranges []downRange
	for first := 0; first < len(down); first += size {
		r := downRange{start: down[first], last: down[min(first+size, len(down))-1], end: len(migrations)}
		if next := first + size; next < len(down) {
			r.end = down[next]
		}
		ranges = append(ranges, r)
	}
	return ranges
}

func newDownFileLadder(t *testing.T, migrations []pgmigrate.Migration) *templateLadder {
	t.Helper()
	ladder := newTemplateLadder(func(*testing.T) []pgmigrate.Migration { return migrations })
	ladder.apply = applyForTemplate
	admin := adminDatabaseURL(t)
	started := time.Now()
	t.Cleanup(func() {
		if err := ladder.dropAll(admin, testdb.TeardownDeadline(started)); err != nil {
			t.Error(err)
		}
	})
	return ladder
}

func applyForTemplate(store *Store, ctx context.Context, migrations []pgmigrate.Migration, migration pgmigrate.Migration) error {
	return applyOutsideTheRunner(store, ctx, migrations, migration, false)
}

// applyRecheckingForTemplate applies migration as applyForTemplate does, after the ledger check the
// runner makes at each step (applyMigrationOnce): pgmigrate.RecheckRecorded, in the transaction
// that runs the file, refuses a recorded row this build's files do not accept and skips a file
// whose version is recorded. So a file that writes a wrong row of the version table is refused at
// the next file, as the runner refuses it, even when a later file would put the row right.
func applyRecheckingForTemplate(store *Store, ctx context.Context, migrations []pgmigrate.Migration, migration pgmigrate.Migration) error {
	return applyOutsideTheRunner(store, ctx, migrations, migration, true)
}

func applyOutsideTheRunner(store *Store, ctx context.Context, migrations []pgmigrate.Migration, migration pgmigrate.Migration, recheck bool) error {
	if migration.NonTransactional || migration.Baseline != nil || migration.StatementTimeout > 0 || migration.Name == documentBlockPositionMigration {
		return store.applyMigration(ctx, migrations, migration)
	}
	conn, err := store.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var fixes []pgmigrate.Fix
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if recheck {
			applied, recorded, err := pgmigrate.RecheckRecorded(ctx, tx, versionTable, migrations, migration)
			if err != nil {
				return fmt.Errorf("check migration: %w", err)
			}
			if fixes = recorded; applied {
				return nil
			}
		}
		if _, err := tx.Exec(ctx, migration.SQL); err != nil {
			return fmt.Errorf("execute migration %s: %w", migration.Name, err)
		}
		return pgmigrate.Record(ctx, tx, versionTable, migration)
	}); err != nil {
		return err
	}
	pgmigrate.LogFixes(versionTable, fixes)
	return pgmigrate.ResetSession(ctx, conn.Conn())
}

const (
	downWalkRanges = 16
	downWalkParts  = 8
)

func downWalkPart(migrations []pgmigrate.Migration, part int) []downRange {
	ranges := downRanges(migrations, downWalkRanges)
	per := (len(ranges) + downWalkParts - 1) / downWalkParts
	first := min(part*per, len(ranges))
	return ranges[first:min(first+per, len(ranges))]
}

func TestEveryDownFileOfTheFirstEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp(t *testing.T) {
	walkDownFilesOfPart(t, 0)
}

func TestEveryDownFileOfTheSecondEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp(t *testing.T) {
	walkDownFilesOfPart(t, 1)
}

func TestEveryDownFileOfTheThirdEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp(t *testing.T) {
	walkDownFilesOfPart(t, 2)
}

func TestEveryDownFileOfTheFourthEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp(t *testing.T) {
	walkDownFilesOfPart(t, 3)
}

func TestEveryDownFileOfTheFifthEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp(t *testing.T) {
	walkDownFilesOfPart(t, 4)
}

func TestEveryDownFileOfTheSixthEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp(t *testing.T) {
	walkDownFilesOfPart(t, 5)
}

func TestEveryDownFileOfTheSeventhEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp(t *testing.T) {
	walkDownFilesOfPart(t, 6)
}

func TestEveryDownFileOfTheLastEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp(t *testing.T) {
	walkDownFilesOfPart(t, 7)
}

var downWalkCases = []func(*testing.T){
	TestEveryDownFileOfTheFirstEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp,
	TestEveryDownFileOfTheSecondEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp,
	TestEveryDownFileOfTheThirdEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp,
	TestEveryDownFileOfTheFourthEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp,
	TestEveryDownFileOfTheFifthEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp,
	TestEveryDownFileOfTheSixthEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp,
	TestEveryDownFileOfTheSeventhEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp,
	TestEveryDownFileOfTheLastEighthOfTheMigrationsRestoresTheSchemaBeforeItsUp,
}

func walkDownFilesOfPart(t *testing.T, part int) {
	t.Helper()
	t.Parallel()
	if _, err := exec.LookPath("pg_dump"); err != nil {
		testdb.SkipOutsideCI(t, "pg_dump is not on PATH: install PostgreSQL 18's client (postgresql-client-18)")
	}
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the set the down files belong to: %v", err)
	}
	ranges := downWalkPart(migrations, part)
	if len(ranges) == 0 {
		t.Fatalf("part %d of the walk holds no range of the loaded migration set", part)
	}
	ladder := newDownFileLadder(t, migrations)
	admin := adminDatabaseURL(t)
	for _, r := range ranges {
		var predecessor int
		if r.start > 0 {
			predecessor = migrations[r.start-1].Version
		}
		ladder.template(t, admin, predecessor)
	}
	results := make([][]string, len(ranges))
	t.Run("migration ranges", func(t *testing.T) {
		for at, r := range ranges {
			t.Run(fmt.Sprintf("%d–%d", migrations[r.start].Version, migrations[r.last].Version), func(t *testing.T) {
				t.Parallel()
				ran, failures := checkDownFiles(t, t.Context(), migrations, ladder, r.start, r.end)
				results[at] = ran
				for _, failure := range failures {
					t.Error(failure)
				}
			})
		}
	})
	for _, ran := range results {
		if ran == nil {
			t.Fatal("a range stopped before its last down file, as its failure above says, so this part's inventory is not checked")
		}
	}
	ran := slices.Concat(results...)
	if len(ran) == 0 {
		t.Fatal("this part ran no down file, so it checked nothing")
	}
	for _, name := range ran {
		t.Logf("ran %s", name)
	}
	want := downFileNamesOfPart(t, migrations, part)
	for _, name := range want {
		if !slices.Contains(ran, name) {
			t.Errorf("this part did not run %s, a down file of its ranges", name)
		}
	}
	for _, name := range ran {
		if !slices.Contains(want, name) {
			t.Errorf("this part ran %s, which is no down file of its ranges", name)
		}
	}
	if len(ran) != len(want) {
		t.Errorf("this part ran %d down files, want %d", len(ran), len(want))
	}
}

func downFileNamesOfPart(t *testing.T, migrations []pgmigrate.Migration, part int) []string {
	t.Helper()
	var names []string
	for _, r := range downWalkPart(migrations, part) {
		for _, migration := range migrations[r.start:r.end] {
			if migration.DownName != "" {
				names = append(names, migration.DownName)
			}
		}
	}
	return names
}

// TestTheDownFileWalksTogetherRunEveryDownFile reads the directory, not the walks, so a down file
// that no part holds fails here. It also states each file's transaction mode, which the walking
// cases no longer parse.
func TestTheDownFileWalksTogetherRunEveryDownFile(t *testing.T) {
	t.Parallel()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the set the down files belong to: %v", err)
	}
	modes := map[downRunMode]int{}
	topLevelLocks := 0
	for _, migration := range migrations {
		if migration.DownName == "" {
			continue
		}
		mode, err := downRunModeOf(migration.DownName, migration.Down)
		if err != nil {
			t.Fatal(err)
		}
		modes[mode]++
		statements, err := parsedStatements(migration.Down)
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range statements {
			if statement.GetStmt().GetLockStmt() != nil {
				topLevelLocks++
				break
			}
		}
	}
	t.Logf("parsed down-file modes: ordinary=%d concurrent-drop=%d file-owned=%d; files with top-level LOCK TABLE=%d",
		modes[downInOneTransaction], modes[downOutsideATransaction], modes[downOwnTransaction], topLevelLocks)
	if len(downWalkCases) != downWalkParts {
		t.Fatalf("%d cases walk the down files and the walk has %d parts, so a part runs in no case", len(downWalkCases), downWalkParts)
	}
	var held []string
	for part := range downWalkParts {
		held = append(held, downFileNamesOfPart(t, migrations, part)...)
	}
	paths, err := fs.Glob(migrationFiles, "migrations/*.down.sql")
	if err != nil {
		t.Fatalf("list the down files of the migrations directory: %v", err)
	}
	want := make([]string, 0, len(paths))
	for _, p := range paths {
		want = append(want, path.Base(p))
	}
	if len(want) == 0 {
		t.Fatal("the migrations directory holds no down file, so this check read nothing")
	}
	for _, name := range want {
		if !slices.Contains(held, name) {
			t.Errorf("no part of the walk holds %s, a down file of the migrations directory", name)
		}
	}
	for _, name := range held {
		if !slices.Contains(want, name) {
			t.Errorf("a part of the walk holds %s, which is no *.down.sql file of the migrations directory", name)
		}
	}
	if len(held) != len(want) {
		t.Errorf("the parts of the walk together hold %d down files, want %d", len(held), len(want))
	}
}

func TestWindowGitHubReadinessDownAllowsReapply(t *testing.T) {
	t.Parallel()
	const version = 20261223121654
	const name = "20261223121654_window_github_readiness"
	ctx := t.Context()
	store := openMigratedTestStore(t, version)
	const table = "merge_window_readiness_policy_fences"
	if !tableExists(t, store, table) {
		t.Fatalf("%s missing after initial migration", table)
	}
	if err := runDownScript(t, store, name, psqlStops); err != nil {
		t.Fatal(err)
	}
	if tableExists(t, store, table) {
		t.Fatalf("%s survived the down migration", table)
	}
	if err := store.migrate(ctx, migrationsThrough(t, version)); err != nil {
		t.Fatalf("apply readiness again after down: %v", err)
	}
	if !tableExists(t, store, table) {
		t.Fatalf("%s is missing after reapplying: the down migration left the version recorded", table)
	}
}

func TestTheDownFileTestFindsAColumnItsDownFileLeaves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := func(down string) ([]string, []error) {
		return checkCraftedDownFiles(t, ctx, fstest.MapFS{
			"migrations/0001_t.up.sql":   {Data: []byte("create table t (a integer)")},
			"migrations/0002_b.up.sql":   {Data: []byte("alter table t add column b integer")},
			"migrations/0002_b.down.sql": {Data: []byte(down)},
		}, 1)
	}
	ran, failures := run("-- Drops nothing, so the column b stays.\nselect 1")
	if want := []string{"0002_b.down.sql"}; !slices.Equal(ran, want) {
		t.Errorf("the walk ran %v, want %v", ran, want)
	}
	if len(failures) != 1 {
		t.Fatalf("the walk failed %d times (%v), want once, naming 0002_b.down.sql and the column b", len(failures), failures)
	}
	message := failures[0].Error()
	t.Logf("the walk's failure: %s", message)
	for _, want := range []string{"0002_b.down.sql", "0002_b.up.sql", "\n+    b integer\n"} {
		if !strings.Contains(message, want) {
			t.Errorf("the failure does not name %q:\n%s", want, message)
		}
	}

	ran, failures = run("alter table t drop column b")
	if want := []string{"0002_b.down.sql"}; !slices.Equal(ran, want) || len(failures) != 0 {
		t.Errorf("with a down file that drops b, the walk ran %v and failed with %v, want it to run %v and fail nothing", ran, failures, want)
	}
}

func TestTheDownFileTestFindsARowItsDownFileLeavesAtARangesEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fsys := fstest.MapFS{
		"migrations/0001_t.up.sql":   {Data: []byte("create table t (a integer primary key)")},
		"migrations/0002_r.up.sql":   {Data: []byte("insert into t values (1)")},
		"migrations/0002_r.down.sql": {Data: []byte("select 1")},
		"migrations/0003_c.up.sql":   {Data: []byte("alter table t add column c integer")},
		"migrations/0003_c.down.sql": {Data: []byte("alter table t drop column c")},
	}
	for _, parts := range []int{1, 2} {
		ran, failures := checkCraftedDownFiles(t, ctx, fsys, parts)
		if want := []string{"0002_r.down.sql", "0003_c.down.sql"}; !slices.Equal(ran, want) {
			t.Errorf("in %d ranges the walk ran %v, want %v", parts, ran, want)
		}
		if len(failures) != 1 {
			t.Errorf("in %d ranges the walk failed %d times (%v), want once, naming 0002_r.down.sql and 0002_r.up.sql", parts, len(failures), failures)
			continue
		}
		message := failures[0].Error()
		t.Logf("in %d ranges the walk's failure: %s", parts, message)
		for _, want := range []string{"0002_r.down.sql", "0002_r.up.sql", "duplicate key"} {
			if !strings.Contains(message, want) {
				t.Errorf("in %d ranges the failure does not name %q:\n%s", parts, want, message)
			}
		}
	}
}

func checkCraftedDownFiles(t *testing.T, ctx context.Context, fsys fs.FS, parts int) (ran []string, failures []error) {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(fsys, "migrations")
	if err != nil {
		t.Fatalf("load the crafted migrations: %v", err)
	}
	ladder := newDownFileLadder(t, migrations)
	for _, part := range downRanges(migrations, parts) {
		partRan, partFailures := checkDownFiles(t, ctx, migrations, ladder, part.start, part.end)
		ran = append(ran, partRan...)
		failures = append(failures, partFailures...)
	}
	return ran, failures
}

func TestDownFilesUseTheirOperatorTransactionMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sql string
		mode      downRunMode
		fails     bool
		column    bool
		index     bool
	}{
		{"ordinary lock", "lock table down_mode_probe in access exclusive mode nowait; alter table down_mode_probe drop column b", downInOneTransaction, false, false, true},
		{"ordinary late failure", "alter table down_mode_probe drop column b; select 1/0", downInOneTransaction, true, true, true},
		{"file-owned transaction", "begin; alter table down_mode_probe drop column b; commit", downOwnTransaction, false, false, true},
		{"file-owned late failure", "begin; alter table down_mode_probe drop column b; select 1/0; commit", downOwnTransaction, true, true, true},
		{"concurrent index drop", "drop index concurrently if exists down_mode_probe_idx", downOutsideATransaction, false, true, false},
		{"comment-only no-op", "-- BEGIN; DROP INDEX CONCURRENTLY; LOCK TABLE;\n", downInOneTransaction, false, true, true},
		{"quoted words and DO body", "select 'BEGIN; DROP INDEX CONCURRENTLY'; do $$ begin lock table down_mode_probe in access exclusive mode; end; $$", downInOneTransaction, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mode, err := downRunModeOf(tc.name, tc.sql)
			if err != nil || mode != tc.mode {
				t.Fatalf("mode = %q, %v, want %q", mode, err, tc.mode)
			}
			ctx := t.Context()
			store := openEmptyTestStore(t)
			if _, err := store.Pool.Exec(ctx, "create table down_mode_probe (a integer, b integer); insert into down_mode_probe values (7, 13); create index down_mode_probe_idx on down_mode_probe (a)"); err != nil {
				t.Fatal(err)
			}
			conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close(context.Background()) }()
			err = runDownFile(ctx, conn, tc.name, tc.sql)
			if tc.fails {
				if !ReadSQLState(err).Is(pgerrcode.DivisionByZero) {
					t.Fatalf("run = %v, want division by zero", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if conn.PgConn().TxStatus() != 'I' {
				t.Fatal("the rollback left a transaction open")
			}
			var column, index bool
			if err := store.Pool.QueryRow(ctx, `select
				exists (select 1 from pg_attribute where attrelid = 'down_mode_probe'::regclass and attname = 'b' and not attisdropped),
				to_regclass('down_mode_probe_idx') is not null`).Scan(&column, &index); err != nil {
				t.Fatal(err)
			}
			if column != tc.column || index != tc.index {
				t.Fatalf("column present=%t, index present=%t; want %t, %t", column, index, tc.column, tc.index)
			}
			var a int
			if err := store.Pool.QueryRow(ctx, "select a from down_mode_probe").Scan(&a); err != nil || a != 7 {
				t.Fatalf("retained row a=%d, %v, want 7", a, err)
			}
		})
	}
}

func TestDownFilesRefuseIncompleteTransactionBoundaries(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"begin; select 1",
		"select 1; begin; commit",
		"begin; commit; select 1",
		"begin; begin; commit; commit",
		"commit",
		"begin; rollback",
		"begin; commit and chain",
		"begin; drop index concurrently if exists probe; commit",
		"drop index concurrently if exists probe; select 1",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			if mode, err := downRunModeOf("invalid.down.sql", text); err == nil {
				t.Fatalf("mode=%q without an error for an incomplete or unsupported transaction boundary", mode)
			}
		})
	}
}

func TestTheDownFileWalkRunsTransactionRequiredSQL(t *testing.T) {
	t.Parallel()
	ran, failures := checkCraftedDownFiles(t, t.Context(), fstest.MapFS{
		"migrations/0001_t.up.sql":   {Data: []byte("create table down_walk_probe (a integer)")},
		"migrations/0002_b.up.sql":   {Data: []byte("alter table down_walk_probe add column b integer")},
		"migrations/0002_b.down.sql": {Data: []byte("lock table down_walk_probe in access exclusive mode nowait; alter table down_walk_probe drop column b")},
	}, 1)
	if !slices.Equal(ran, []string{"0002_b.down.sql"}) || len(failures) != 0 {
		t.Fatalf("walk ran %v and failed %v, want the transaction-required down file and no failure", ran, failures)
	}
}
