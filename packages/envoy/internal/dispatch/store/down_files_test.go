package store

import (
	"context"
	"fmt"
	"io/fs"
	"os/exec"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// checkDownFiles walks the down files of migrations[start:end]. After a down file that restores the
// schema, it applies that down file's up again, and the ups after it up to the next down file or
// end: a down file that leaves what its up makes again, such as a row, fails there, which the
// schema comparison cannot see.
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
		applied := applyStatements(ctx, conn, pgmigrate.Statements(migration.Down))
		_ = conn.Close(ctx)
		ran = append(ran, migration.DownName)
		if applied != nil {
			failures = append(failures, fmt.Errorf("%s, applied right after %s, fails: %w", migration.DownName, migration.Name, applied))
		} else if diff := schemaDiff(before, schemaDump(t, databaseURL)); diff != "" {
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

// downRange is one part of the walk of the down files: migrations[start:end], whose last down file
// is migrations[last]. It runs on to end, the next range's first down file or the end of the set,
// so the up of its last down file is applied again after that down file, as the walk does for
// every other one.
type downRange struct{ start, last, end int }

// downRanges splits the down files of migrations into parts ranges of about as many down files.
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

func TestEveryDownFileRestoresTheSchemaBeforeItsUp(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pg_dump"); err != nil {
		testdb.SkipOutsideCI(t, "pg_dump is not on PATH: install PostgreSQL 18's client (postgresql-client-18)")
	}
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the set the down files belong to: %v", err)
	}
	ranges := downRanges(migrations, 4)
	if len(ranges) == 0 {
		t.Fatal("the loaded migration set contains no down files")
	}
	results := make([][]string, len(ranges))
	// Each range starts once its own starting template is built, and the next range's template
	// builds on that one meanwhile, so no range waits for the templates of the ranges after it.
	built := make([]chan struct{}, len(ranges))
	for part := range built {
		built[part] = make(chan struct{})
	}
	t.Run("migration ranges", func(t *testing.T) {
		for part, r := range ranges {
			t.Run(fmt.Sprintf("%d–%d", migrations[r.start].Version, migrations[r.last].Version), func(t *testing.T) {
				t.Parallel()
				if part > 0 {
					testwait.Receive(t, fmt.Sprintf("the starting template of the range before %d", migrations[r.start].Version), built[part-1])
				}
				func() {
					defer close(built[part])
					var predecessor int
					if r.start > 0 {
						predecessor = migrations[r.start-1].Version
					}
					migratedTemplates.template(t, adminDatabaseURL(t), predecessor)
				}()
				ran, failures := checkDownFiles(t, t.Context(), migrations, migratedTemplates, r.start, r.end)
				results[part] = ran
				for _, failure := range failures {
					t.Error(failure)
				}
			})
		}
	})
	for _, ran := range results {
		if ran == nil {
			t.Fatal("a range stopped before its last down file, as its failure above says, so the walk's inventory is not checked")
		}
	}
	ran := slices.Concat(results...)
	for _, name := range ran {
		t.Logf("ran %s", name)
	}
	paths, err := fs.Glob(migrationFiles, "migrations/*.down.sql")
	if err != nil {
		t.Fatalf("list the down files of the migrations directory: %v", err)
	}
	want := make([]string, 0, len(paths))
	for _, p := range paths {
		want = append(want, path.Base(p))
	}
	for _, name := range want {
		if !slices.Contains(ran, name) {
			t.Errorf("the walk did not run %s, a down file of the migrations directory", name)
		}
	}
	for _, name := range ran {
		if !slices.Contains(want, name) {
			t.Errorf("the walk ran %s, which is no *.down.sql file of the migrations directory", name)
		}
	}
	if len(ran) != len(want) {
		t.Errorf("the walk ran %d down files, want %d", len(ran), len(want))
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
		"migrations/0002_r.down.sql": {Data: []byte("-- Leaves the row, so the schema is restored but 0002_r.up.sql cannot insert it again.\nselect 1")},
		"migrations/0003_c.up.sql":   {Data: []byte("alter table t add column c integer")},
		"migrations/0003_c.down.sql": {Data: []byte("alter table t drop column c")},
	}
	// In one range 0002_r.down.sql has a down file after it; in two it is the first range's last.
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

// checkCraftedDownFiles walks the down files of the migrations in fsys in the ranges
// downRanges splits them into, one after another.
func checkCraftedDownFiles(t *testing.T, ctx context.Context, fsys fs.FS, parts int) (ran []string, failures []error) {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(fsys, "migrations")
	if err != nil {
		t.Fatalf("load the crafted migrations: %v", err)
	}
	ladder := newTemplateLadder(func(*testing.T) []pgmigrate.Migration { return migrations })
	admin := adminDatabaseURL(t)
	started := time.Now()
	t.Cleanup(func() {
		if err := ladder.dropAll(admin, testdb.TeardownDeadline(started)); err != nil {
			t.Error(err)
		}
	})
	for _, part := range downRanges(migrations, parts) {
		partRan, partFailures := checkDownFiles(t, ctx, migrations, ladder, part.start, part.end)
		ran = append(ran, partRan...)
		failures = append(failures, partFailures...)
	}
	return ran, failures
}
