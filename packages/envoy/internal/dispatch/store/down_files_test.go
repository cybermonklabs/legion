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
)

func TestSuiteRepairMigrationRequiresASuspendedLaneAndDrainedReads(t *testing.T) {
	const version = 20261225044021
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == version })
	if index < 0 {
		t.Fatalf("missing suite repair migration %d", version)
	}
	migration := migrations[index]
	applyControl := func(t *testing.T, db *Store, generation int, op string, serving bool) {
		t.Helper()
		id := fmt.Sprintf("roll-suite-repair-%d", generation)
		_, err := db.Pool.Exec(t.Context(), `insert into ci_lane_controls
			(generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
			values ($1, $2, $3, $3, clock_timestamp(), 1, $1, $3, '{}', $4, clock_timestamp())`,
			generation, op, id, serving)
		if err != nil {
			t.Fatal(err)
		}
	}
	down := func(t *testing.T, db *Store) error {
		return pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), migration.Down)
			return err
		})
	}
	t.Run("upgrade needs a suspension", func(t *testing.T) {
		db := openMigratedTestStore(t, version-1)
		applyControl(t, db, 1, "activate", true)
		if err := db.applyMigration(t.Context(), migrations, migration); err == nil || !strings.Contains(err.Error(), "suspend the CI lane") {
			t.Fatalf("upgrading while stored CI is serving returned %v, want refusal until the lane is suspended", err)
		}
		if _, err := db.Pool.Exec(t.Context(), `update ci_lane_controls set serving = false where generation = 1`); err != nil {
			t.Fatal(err)
		}
		if err := db.applyMigration(t.Context(), migrations, migration); err == nil || !strings.Contains(err.Error(), "suspend the CI lane") {
			t.Fatalf("upgrading with a reusable activation returned %v, want refusal until the lane is suspended", err)
		}
		applyControl(t, db, 2, "suspend", false)
		if err := db.applyMigration(t.Context(), migrations, migration); err != nil {
			t.Fatalf("upgrade with a suspended CI lane: %v", err)
		}
	})
	t.Run("rollback needs a suspension", func(t *testing.T) {
		db := openMigratedTestStore(t, version)
		applyControl(t, db, 1, "activate", true)
		if err := down(t, db); err == nil || !strings.Contains(err.Error(), "suspend the CI lane") {
			t.Fatalf("rolling back while stored CI is serving returned %v, want refusal until the lane is suspended", err)
		}
		applyControl(t, db, 2, "suspend", false)
		if err := down(t, db); err != nil {
			t.Fatalf("rollback with a suspended and drained CI lane: %v", err)
		}
	})
	t.Run("rollback needs the pending read to drain", func(t *testing.T) {
		db := openMigratedTestStore(t, version)
		applyControl(t, db, 1, "activate", false)
		applyControl(t, db, 2, "suspend", false)
		const held = "fixture-held-suite-copy"
		if _, err := db.Pool.Exec(t.Context(), `insert into ci_event_held (delivery_id, effect)
			values ($1, 'ci_read_check_suite')`, held); err != nil {
			t.Fatal(err)
		}
		if err := down(t, db); err == nil || !strings.Contains(err.Error(), "drain the pending targeted check suite reads") {
			t.Fatalf("rolling back while a targeted read is held returned %v, want refusal until the read drains", err)
		}
		if _, err := db.Pool.Exec(t.Context(), `delete from ci_event_held where delivery_id = $1`, held); err != nil {
			t.Fatal(err)
		}
		if err := down(t, db); err != nil {
			t.Fatalf("rollback after the targeted read drained: %v", err)
		}
	})
}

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

func TestEveryDownFileRestoresTheSchemaBeforeItsUp(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pg_dump"); err != nil {
		testdb.SkipOutsideCI(t, "pg_dump is not on PATH: install PostgreSQL 18's client (postgresql-client-18)")
	}
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the set the down files belong to: %v", err)
	}
	ranges := downRanges(migrations, 8)
	if len(ranges) == 0 {
		t.Fatal("the loaded migration set contains no down files")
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
		for part, r := range ranges {
			t.Run(fmt.Sprintf("%d–%d", migrations[r.start].Version, migrations[r.last].Version), func(t *testing.T) {
				t.Parallel()
				ran, failures := checkDownFiles(t, t.Context(), migrations, ladder, r.start, r.end)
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
