package store

import (
	"context"
	"errors"
	"flag"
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
		refuses := migration.DownName == "20261229160927_outbox_architect_returns.down.sql" ||
			migration.DownName == "20261230081835_historical_dispatch_mail.down.sql" ||
			migration.DownName == "20261230085333_historical_dispatch_mail_quarantine.down.sql" ||
			migration.DownName == "20261230085833_historical_dispatch_mail_operator_quarantine.down.sql"
		var appliedSchema, appliedVersion string
		if refuses {
			appliedSchema = schemaDump(t, databaseURL)
			appliedVersion = downFileVersion(t, ctx, store, migration.Version)
			if appliedVersion == "" {
				t.Fatalf("%s did not record its version", migration.Name)
			}
		}
		conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect to apply %s: %v", migration.DownName, err)
		}
		applied := runDownFile(ctx, conn, migration.DownName, migration.Down)
		_ = conn.Close(ctx)
		ran = append(ran, migration.DownName)
		if refuses {
			beforeRefusal := len(failures)
			if !ReadSQLState(applied).Is(pgerrcode.ObjectNotInPrerequisiteState) {
				failures = append(failures, fmt.Errorf("%s returned %v, want SQLSTATE 55000", migration.DownName, applied))
			}
			if diff := dbcompare.SchemaDiff(appliedSchema, schemaDump(t, databaseURL)); diff != "" {
				failures = append(failures, fmt.Errorf("%s changed the schema despite the required refusal:\n%s", migration.DownName, diff))
			}
			if version := downFileVersion(t, ctx, store, migration.Version); version != appliedVersion {
				failures = append(failures, fmt.Errorf("%s changed version row from %s to %s", migration.DownName, appliedVersion, version))
			}
			if len(failures) == beforeRefusal {
				next = i + 1
			} else {
				store.Pool.Close()
				store = nil
			}
			continue
		}
		if applied != nil {
			failures = append(failures, fmt.Errorf("%s, applied right after %s, fails: %w", migration.DownName, migration.Name, applied))
		} else if diff := dbcompare.SchemaDiff(pgmigrate.WithoutComments(before), pgmigrate.WithoutComments(schemaDump(t, databaseURL))); diff != "" {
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

func downFileVersion(t *testing.T, ctx context.Context, store *Store, version int) string {
	t.Helper()
	var row string
	if err := store.Pool.QueryRow(ctx, `select coalesce((select to_jsonb(v)::text from schema_migrations v where version = $1), '')`, version).Scan(&row); err != nil {
		t.Fatalf("read the unchanged version row %d: %v", version, err)
	}
	return row
}

type downRunMode string

const (
	downInOneTransaction    downRunMode = "one transaction"
	downOutsideATransaction downRunMode = "concurrent drop"
	downOwnTransaction      downRunMode = "file-owned transaction"
	downCommittedPhases     downRunMode = "commits inside its DO block"
)

const downCommitsInItsDo = "20261231101500_issues_search_spec_trigger_off.down.sql"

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
	if name == downCommitsInItsDo {
		return downCommittedPhases, nil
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
	if ran == nil && changesRights.MatchString(text) {
		if _, err := conn.Exec(ctx, equalRequestRolesSQL); err != nil {
			return fmt.Errorf("give %s the rights of %s after %s, as the next run of the runner does: %w", OpenRole, RequestRole, name, err)
		}
	}
	return ran
}

type downRange struct{ start, last, end int }

func downRanges(migrations []pgmigrate.Migration, count int) []downRange {
	var down []int
	for i, migration := range migrations {
		if migration.DownName != "" {
			down = append(down, i)
		}
	}
	count = min(count, len(down))
	var ranges []downRange
	for k, first := 0, 0; k < count; k++ {
		next := first + len(down)/count
		if k < len(down)%count {
			next++
		}
		r := downRange{start: down[first], last: down[next-1], end: len(migrations)}
		if next < len(down) {
			r.end = down[next]
		}
		ranges = append(ranges, r)
		first = next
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
		if changesRights.MatchString(migration.SQL) {
			if err := equalRequestRoles(ctx, tx); err != nil {
				return err
			}
		}
		return pgmigrate.Record(ctx, tx, versionTable, migration)
	}); err != nil {
		return err
	}
	pgmigrate.LogFixes(versionTable, fixes)
	return pgmigrate.ResetSession(ctx, conn.Conn())
}

type downWalk struct {
	ran          []string
	began, ended time.Time
}

func walkDownRanges(t *testing.T, migrations []pgmigrate.Migration, ranges []downRange) []downWalk {
	t.Helper()
	if _, err := exec.LookPath("pg_dump"); err != nil {
		testdb.SkipOutsideCI(t, "pg_dump is not on PATH: install PostgreSQL 18's client (postgresql-client-18)")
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
	walks := make([]downWalk, len(ranges))
	t.Run("migration ranges", func(t *testing.T) {
		for part, r := range ranges {
			t.Run(fmt.Sprintf("%d–%d", migrations[r.start].Version, migrations[r.last].Version), func(t *testing.T) {
				t.Parallel()
				began := time.Now()
				ran, failures := checkDownFiles(t, t.Context(), migrations, ladder, r.start, r.end)
				walks[part] = downWalk{ran: ran, began: began, ended: time.Now()}
				for _, failure := range failures {
					t.Error(failure)
				}
			})
		}
	})
	return walks
}

const downRangesPerPart = 2

func downRangesOfPart(ranges []downRange, index, count int) []downRange {
	var part []downRange
	for i, r := range ranges {
		if i%count == index {
			part = append(part, r)
		}
	}
	return part
}

var (
	downFilePartIndex = flag.Int("down-file-part-index", 0, "zero-based part of the down-file walk")
	downFilePartCount = flag.Int("down-file-part-count", 1, "number of parts of the down-file walk")
)

func downNames(migrations []pgmigrate.Migration) []string {
	var names []string
	for _, migration := range migrations {
		if migration.DownName != "" {
			names = append(names, migration.DownName)
		}
	}
	return names
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUp(t *testing.T) {
	t.Parallel()
	index, count := *downFilePartIndex, *downFilePartCount
	if index < 0 || index >= count {
		t.Fatalf("part %d of %d is no part of the down-file walk", index, count)
	}
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the set the down files belong to: %v", err)
	}
	all := downRanges(migrations, downRangesPerPart*count)
	var walked []string
	for _, r := range all {
		walked = append(walked, downNames(migrations[r.start:r.end])...)
	}
	requireEveryDownFile(t, walked)
	ranges := downRangesOfPart(all, index, count)
	if len(ranges) != downRangesPerPart {
		t.Fatalf("part %d of %d of the walk holds %d ranges of down files, want %d", index, count, len(ranges), downRangesPerPart)
	}
	var want []string
	for _, r := range ranges {
		want = append(want, downNames(migrations[r.start:r.end])...)
	}
	var ran []string
	for _, walk := range walkDownRanges(t, migrations, ranges) {
		if walk.ran == nil {
			t.Fatal("a range stopped before its last down file, as its failure above says, so the files that ran are not checked")
		}
		ran = append(ran, walk.ran...)
	}
	for _, name := range ran {
		t.Logf("ran %s", name)
	}
	if !slices.Equal(ran, want) {
		t.Errorf("part %d of %d ran the down files %v, want %v", index, count, ran, want)
	}
}

func requireEveryDownFile(t *testing.T, walked []string) {
	t.Helper()
	paths, err := fs.Glob(migrationFiles, "migrations/*.down.sql")
	if err != nil {
		t.Fatalf("list the down files of the migrations directory: %v", err)
	}
	for _, p := range paths {
		if !slices.Contains(walked, path.Base(p)) {
			t.Errorf("no part of the walk holds %s, a down file of the migrations directory", path.Base(p))
		}
	}
	if len(walked) != len(paths) {
		t.Errorf("the parts of the walk hold %d down files, want the %d of the migrations directory", len(walked), len(paths))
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
		{downCommitsInItsDo, "set statement_timeout = 0; do $$ begin alter table down_mode_probe drop column b; commit; perform 1/0; end $$", downCommittedPhases, true, false, true},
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
			for _, name := range []string{"invalid.down.sql", downCommitsInItsDo} {
				if mode, err := downRunModeOf(name, text); err == nil {
					t.Fatalf("%s: mode=%q without an error for an incomplete or unsupported transaction boundary", name, mode)
				}
			}
		})
	}
}

func TestTheDownFileWalkRunsItsRangesTogether(t *testing.T) {
	migrations, err := pgmigrate.LoadBuilt(fstest.MapFS{
		"migrations/0001_t.up.sql":             {Data: []byte("create table down_ranges_probe (a integer)")},
		"migrations/0002_b.up.sql":             {Data: []byte("alter table down_ranges_probe add column b integer")},
		"migrations/0002_b.down.sql":           {Data: []byte("lock table down_ranges_probe in access exclusive mode nowait; alter table down_ranges_probe drop column b")},
		"migrations/0003_i.up.sql":             {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists down_ranges_probe_b on down_ranges_probe (b)")},
		"migrations/0003_i.down.sql":           {Data: []byte("drop index concurrently if exists down_ranges_probe_b")},
		"migrations/0004_c.up.sql":             {Data: []byte("alter table down_ranges_probe add column c integer")},
		"migrations/0004_c.down.sql":           {Data: []byte("begin; alter table down_ranges_probe drop column c; commit")},
		"migrations/20261221100612_w.up.sql":   {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists down_ranges_probe_c on down_ranges_probe (c)")},
		"migrations/20261221100612_w.down.sql": {Data: []byte("drop index concurrently if exists down_ranges_probe_c")},
		"migrations/" + strings.Replace(downCommitsInItsDo, ".down.", ".up.", 1): {Data: []byte("alter table down_ranges_probe add column d integer")},
		"migrations/" + downCommitsInItsDo:                                       {Data: []byte("do $$ begin alter table down_ranges_probe drop column d; commit; end $$")},
	}, "migrations")
	if err != nil {
		t.Fatalf("load the crafted migrations: %v", err)
	}
	var modes []downRunMode
	var waiting []string
	for _, migration := range migrations[1:] {
		if _, ok := indexBuildOf(migration); ok {
			waiting = append(waiting, migration.DownName)
		}
		mode, err := downRunModeOf(migration.DownName, migration.Down)
		if err != nil {
			t.Fatal(err)
		}
		modes = append(modes, mode)
	}
	if want := []downRunMode{downInOneTransaction, downOutsideATransaction, downOwnTransaction, downOutsideATransaction, downCommittedPhases}; !slices.Equal(modes, want) {
		t.Fatalf("the crafted down files run as %v, want %v", modes, want)
	}
	if want := []string{"0003_i.down.sql", "20261221100612_w.down.sql"}; !slices.Equal(waiting, want) {
		t.Fatalf("the crafted files whose index build waits are %v, want %v", waiting, want)
	}
	want := [][]string{{"0002_b.down.sql", "0003_i.down.sql", "0004_c.down.sql"}, {"20261221100612_w.down.sql", downCommitsInItsDo}}
	walks := walkDownRanges(t, migrations, downRanges(migrations, len(want)))
	var ran [][]string
	for _, walk := range walks {
		ran = append(ran, walk.ran)
	}
	if !slices.EqualFunc(ran, want, slices.Equal) {
		t.Fatalf("the ranges ran %v, want %v", ran, want)
	}
	if first, second := walks[0], walks[1]; !first.began.Before(second.ended) || !second.began.Before(first.ended) {
		t.Fatalf("one range ran from %s to %s and the other from %s to %s, want the two to overlap",
			first.began, first.ended, second.began, second.ended)
	}
}

// TestTheDownFileWalkGivesEveryPartAsManyRanges checks that the walk splits its down files into
// exactly the ranges it asks for (one for each down file when there are fewer), consecutive, with
// each down file in one range and sizes that differ by at most one, the older ranges the larger,
// and that the deal gives each range to one part and every part as many ranges.
func TestTheDownFileWalkGivesEveryPartAsManyRanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ down, parts, perPart int }{
		{436, 8, 3},
		{430, 10, 3},
		{439, 8, 3},
		{439, 20, 2},
		{4, 3, 1},
		{5, 2, 1},
		{2, 5, 1},
		{1, 1, 3},
		{0, 1, 3},
	} {
		count := tc.parts * tc.perPart
		t.Run(fmt.Sprintf("%d down files in %d ranges", tc.down, count), func(t *testing.T) {
			t.Parallel()
			migrations := migrationsWithDownFiles(tc.down)
			ranges := downRanges(migrations, count)
			if want := min(count, tc.down); len(ranges) != want {
				t.Fatalf("the split made %d ranges, want %d", len(ranges), want)
			}
			if len(ranges) == 0 {
				return
			}
			var walked []string
			var sizes []int
			for k, r := range ranges {
				if k == 0 && r.start != slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.DownName != "" }) {
					t.Errorf("the first range starts at migration %d, not at the first down file", r.start)
				}
				if k > 0 && r.start != ranges[k-1].end {
					t.Errorf("range %d starts at migration %d, not at %d, where range %d ends", k, r.start, ranges[k-1].end, k-1)
				}
				if migrations[r.start].DownName == "" || migrations[r.last].DownName == "" || r.last < r.start || r.end <= r.last {
					t.Errorf("range %d is %+v, want a down file at its start and at its last migration, and its end after its last", k, r)
				} else if after := downNames(migrations[r.last+1 : r.end]); len(after) != 0 {
					t.Errorf("range %d holds the down files %v after its last migration", k, after)
				}
				names := downNames(migrations[r.start:r.end])
				walked = append(walked, names...)
				sizes = append(sizes, len(names))
			}
			if end := ranges[len(ranges)-1].end; end != len(migrations) {
				t.Errorf("the last range ends at migration %d, want %d, after the last migration", end, len(migrations))
			}
			if want := downNames(migrations); !slices.Equal(walked, want) {
				t.Errorf("the ranges hold the down files %v, want each of %v once, in order", walked, want)
			}
			if slices.Max(sizes)-slices.Min(sizes) > 1 || !slices.IsSortedFunc(sizes, func(a, b int) int { return b - a }) {
				t.Errorf("the ranges hold %v down files, want sizes that differ by at most one, the larger first", sizes)
			}
			var dealt []downRange
			for part := range tc.parts {
				held := downRangesOfPart(ranges, part, tc.parts)
				if len(held) != tc.perPart && tc.down >= count {
					t.Errorf("part %d of %d holds %d ranges, want %d", part, tc.parts, len(held), tc.perPart)
				}
				dealt = append(dealt, held...)
			}
			slices.SortFunc(dealt, func(a, b downRange) int { return a.start - b.start })
			if !slices.Equal(dealt, ranges) {
				t.Errorf("the parts hold the ranges %v, want each of %v once", dealt, ranges)
			}
		})
	}
}

func migrationsWithDownFiles(down int) []pgmigrate.Migration {
	var migrations []pgmigrate.Migration
	for version := 1; down > 0; version++ {
		migration := pgmigrate.Migration{Version: version, Name: fmt.Sprintf("%04d_m.up.sql", version)}
		if version%3 != 1 {
			migration.DownName = fmt.Sprintf("%04d_m.down.sql", version)
			down--
		}
		migrations = append(migrations, migration)
	}
	version := len(migrations) + 1
	return append(migrations, pgmigrate.Migration{Version: version, Name: fmt.Sprintf("%04d_m.up.sql", version)})
}
