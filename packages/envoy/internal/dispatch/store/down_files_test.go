package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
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
	"github.com/sjawhar/envoy/internal/testwait"
)

func checkDownFiles(t *testing.T, ctx context.Context, migrations []pgmigrate.Migration, ladder *templateLadder, start, end int, report func(error)) (ran []string, failures []error) {
	t.Helper()
	fail := func(err error) {
		failures = append(failures, err)
		report(err)
	}
	if _, err := exec.LookPath("pg_dump"); err != nil {
		testdb.SkipOutsideCI(t, "pg_dump is not on PATH: install PostgreSQL 18's client (postgresql-client-18)")
	}
	admin := adminDatabaseURL(t)
	var store *Store
	var next int
	applyAgain := func(through int) {
		for _, pending := range migrations[next:through] {
			if err := store.applyMigration(ctx, migrations, pending); err != nil {
				fail(fmt.Errorf("after %s ran, applying %s fails: %w", migrations[next].DownName, pending.Name, err))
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
			fail(fmt.Errorf("%s, applied right after %s, fails: %w", migration.DownName, migration.Name, applied))
		} else if diff := dbcompare.SchemaDiff(before, schemaDump(t, databaseURL)); diff != "" {
			fail(fmt.Errorf(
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
	parts = min(parts, len(down))
	var ranges []downRange
	for part := range parts {
		first, after := part*len(down)/parts, (part+1)*len(down)/parts
		r := downRange{start: down[first], last: down[after-1], end: len(migrations)}
		if after < len(down) {
			r.end = down[after]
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
	if migration.NonTransactional || migration.Baseline != nil || migration.StatementTimeout > 0 || migration.Name == documentBlockPositionMigration {
		return store.applyMigration(ctx, migrations, migration)
	}
	conn, err := store.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, migration.SQL); err != nil {
			return fmt.Errorf("execute migration %s: %w", migration.Name, err)
		}
		return pgmigrate.Record(ctx, tx, versionTable, migration)
	}); err != nil {
		return err
	}
	return pgmigrate.ResetSession(ctx, conn.Conn())
}

func TestEveryDownFileBelongsToExactlyOneRange(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	list := exec.CommandContext(testwait.Context(t), binary,
		"-test.list=^TestEveryDownFileRestoresTheSchemaBeforeItsUpPart[0-9]+$", "-test.timeout=45s")
	list.Env = append(os.Environ(), "GO_TEST_WRAP=0", "XML_OUTPUT_FILE=", "LEGION_GO_CASE_RECORD=",
		"TEST_TOTAL_SHARDS=0", "TESTBRIDGE_TEST_ONLY=")
	output, err := list.CombinedOutput()
	if err != nil {
		t.Fatalf("list the compiled down-file parts: %v\n%s", err, output)
	}
	var gotParts, wantParts []string
	for _, name := range strings.Fields(string(output)) {
		if strings.HasPrefix(name, "TestEveryDownFileRestoresTheSchemaBeforeItsUpPart") {
			gotParts = append(gotParts, name)
		}
	}
	for part := 1; part <= downFileParts; part++ {
		wantParts = append(wantParts, fmt.Sprintf("TestEveryDownFileRestoresTheSchemaBeforeItsUpPart%d", part))
	}
	slices.Sort(gotParts)
	slices.Sort(wantParts)
	if !slices.Equal(gotParts, wantParts) {
		t.Fatalf("compiled down-file parts are %v, want %v", gotParts, wantParts)
	}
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
	ranges := downRanges(migrations, downFileParts)
	if len(ranges) != downFileParts {
		t.Fatalf("the loaded migration set supplies %d nonempty ranges, want %d", len(ranges), downFileParts)
	}
	var ran []string
	for part, r := range ranges {
		names := downNames(migrations[r.start:r.end])
		ran = append(ran, names...)
		t.Logf("part %d checks %d down files, %d through %d, then reapplies through %s",
			part+1, len(names), migrations[r.start].Version, migrations[r.last].Version, migrations[r.end-1].Name)
	}
	paths, err := fs.Glob(migrationFiles, "migrations/*.down.sql")
	if err != nil {
		t.Fatalf("list the down files of the migrations directory: %v", err)
	}
	want := make([]string, 0, len(paths))
	for _, p := range paths {
		want = append(want, path.Base(p))
	}
	counts := make(map[string]int, len(ran))
	for _, name := range ran {
		counts[name]++
		if !slices.Contains(want, name) {
			t.Errorf("the partition includes %s, which is no *.down.sql file of the migrations directory", name)
		}
	}
	for _, name := range want {
		if counts[name] != 1 {
			t.Errorf("the partition assigns %s to %d ranges, want exactly one", name, counts[name])
		}
	}
	if len(ran) != len(want) {
		t.Errorf("the partition assigns %d down files, want %d", len(ran), len(want))
	}
}

const downFileParts = 64

func downNames(migrations []pgmigrate.Migration) []string {
	var names []string
	for _, migration := range migrations {
		if migration.DownName != "" {
			names = append(names, migration.DownName)
		}
	}
	return names
}

func checkDownFilePart(t *testing.T, part int) {
	t.Helper()
	if want := fmt.Sprintf("TestEveryDownFileRestoresTheSchemaBeforeItsUpPart%d", part); t.Name() != want {
		t.Fatalf("down-file part %d was selected by %s, want %s", part, t.Name(), want)
	}
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the set the down files belong to: %v", err)
	}
	ranges := downRanges(migrations, downFileParts)
	if part < 1 || part > len(ranges) {
		t.Fatalf("down-file part %d has no range in the loaded migration set", part)
	}
	r := ranges[part-1]
	selected := false
	t.Run("migration ranges", func(t *testing.T) {
		t.Run(fmt.Sprintf("%d–%d", migrations[r.start].Version, migrations[r.last].Version), func(t *testing.T) {
			selected = true
			t.Parallel()
			ladder := newDownFileLadder(t, migrations)
			ran, _ := checkDownFiles(t, t.Context(), migrations, ladder, r.start, r.end, func(failure error) { t.Error(failure) })
			want := downNames(migrations[r.start:r.end])
			if !slices.Equal(ran, want) {
				t.Fatalf("part %d ran %v, want %v", part, ran, want)
			}
			for _, name := range ran {
				t.Logf("ran %s", name)
			}
		})
	})
	if !selected {
		t.Fatal("no migration range was selected; the down-file walk did not run")
	}
	t.Logf("selected part %d of %d; whole-directory coverage requires every part and the partition inventory", part, downFileParts)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart1(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 1)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart2(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 2)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart3(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 3)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart4(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 4)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart5(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 5)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart6(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 6)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart7(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 7)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart8(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 8)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart9(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 9)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart10(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 10)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart11(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 11)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart12(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 12)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart13(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 13)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart14(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 14)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart15(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 15)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart16(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 16)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart17(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 17)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart18(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 18)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart19(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 19)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart20(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 20)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart21(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 21)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart22(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 22)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart23(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 23)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart24(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 24)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart25(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 25)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart26(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 26)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart27(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 27)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart28(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 28)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart29(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 29)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart30(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 30)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart31(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 31)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart32(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 32)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart33(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 33)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart34(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 34)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart35(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 35)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart36(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 36)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart37(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 37)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart38(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 38)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart39(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 39)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart40(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 40)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart41(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 41)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart42(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 42)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart43(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 43)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart44(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 44)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart45(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 45)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart46(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 46)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart47(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 47)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart48(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 48)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart49(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 49)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart50(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 50)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart51(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 51)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart52(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 52)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart53(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 53)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart54(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 54)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart55(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 55)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart56(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 56)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart57(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 57)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart58(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 58)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart59(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 59)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart60(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 60)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart61(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 61)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart62(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 62)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart63(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 63)
}

func TestEveryDownFileRestoresTheSchemaBeforeItsUpPart64(t *testing.T) {
	t.Parallel()
	checkDownFilePart(t, 64)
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

func TestTheDownFileWalkReportsFailuresBeforeAnInterruption(t *testing.T) {
	t.Parallel()
	if os.Getenv("DISPATCH_DOWN_FILES_CONTROL") == "interruption" {
		migrations, err := pgmigrate.LoadBuilt(fstest.MapFS{
			"migrations/0001_t.up.sql":   {Data: []byte("create table t (a integer)")},
			"migrations/0002_b.up.sql":   {Data: []byte("alter table t add column b integer")},
			"migrations/0002_b.down.sql": {Data: []byte("select 1")},
			"migrations/0003_c.up.sql":   {Data: []byte("alter table missing_down_control add column c integer")},
			"migrations/0003_c.down.sql": {Data: []byte("select 1")},
		}, "migrations")
		if err != nil {
			t.Fatal(err)
		}
		ladder := newDownFileLadder(t, migrations)
		checkDownFiles(t, t.Context(), migrations, ladder, 1, len(migrations), func(failure error) { t.Error(failure) })
		t.Fatal("the walk returned after a forward migration that cannot apply")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := testwait.RunChild(t, binary, 45*time.Second,
		"^TestTheDownFileWalkReportsFailuresBeforeAnInterruption$", "DISPATCH_DOWN_FILES_CONTROL=interruption",
		"GO_TEST_WRAP=0", "XML_OUTPUT_FILE=", "LEGION_GO_CASE_RECORD=", "TESTBRIDGE_TEST_ONLY=", "TEST_TOTAL_SHARDS=0")
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
		t.Fatalf("interrupted walk exited with %v, want exit 1:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	failure := strings.Index(stdout, "0002_b.down.sql does not restore the schema")
	interruption := strings.Index(stdout, "migrate through 0003_c.up.sql:")
	if failure < 0 || interruption < 0 || failure >= interruption {
		t.Fatalf("the schema failure was not reported before the fatal interruption:\n%s\nstderr:\n%s", stdout, stderr)
	}
}

func TestTheDownFileWalkRefusesAFilterThatSelectsNoRange(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := testwait.RunChild(t, binary, 45*time.Second,
		"^TestEveryDownFileRestoresTheSchemaBeforeItsUpPart1$/^migration_ranges$/^no_such_range$",
		"GO_TEST_WRAP=0", "XML_OUTPUT_FILE=", "LEGION_GO_CASE_RECORD=", "TESTBRIDGE_TEST_ONLY=", "TEST_TOTAL_SHARDS=0")
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
		t.Fatalf("unmatched range filter exited with %v, want exit 1:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	if !strings.Contains(stdout, "no migration range was selected") {
		t.Fatalf("the unmatched filter did not report its empty selection:\n%s\nstderr:\n%s", stdout, stderr)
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
		partRan, partFailures := checkDownFiles(t, ctx, migrations, ladder, part.start, part.end, func(failure error) { t.Log(failure) })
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
