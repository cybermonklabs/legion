package pgschema

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/github/internal/testpg/testdb"
)

// The second file fails unless the backend that runs it holds the migration lock, the advisory lock
// on hashtextextended('<schema>.schema_migrations', 0) that every release of a component takes, so a
// runner that takes another lock, or this one outside the file's transaction, fails here on every
// run, not only when two boots happen to race.
var threeFiles = fstest.MapFS{
	"migrations/0001_widgets.up.sql": {Data: []byte("create table widgets (id int primary key);")},
	"migrations/0002_names.up.sql": {Data: []byte(`alter table widgets add column name text not null default '';
do $$
begin
  if not exists (select 1 from pg_locks where locktype = 'advisory' and pid = pg_backend_pid() and granted
      and objsubid = 1 and ((classid::bigint << 32) | objid::bigint) = hashtextextended('app.schema_migrations', 0)) then
    raise exception 'the migration ran without holding the migration lock';
  end if;
end $$;`)},
	"migrations/0003_first_widget.up.sql": {Data: []byte("insert into widgets (id, name) values (1, 'one');")},
}

type applied struct {
	Version int
	Name    string
}

// bootBound bounds the boots of TestMigrationsApplyOnceInOrderUnderConcurrentBoots, far past what
// three small files take. A boot that waits this long waits for a migration lock no file's
// transaction holds any more, and the test then names that lock rather than ending at go test's
// alarm.
const bootBound = 30 * time.Second

func TestMigrationsApplyOnceInOrderUnderConcurrentBoots(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), bootBound)
	defer cancel()
	databaseURL := testdb.Database(t, "pgschema_boots")
	const boots = 8
	pools := make([]*pgxpool.Pool, boots)
	for i := range pools {
		pools[i] = testdb.Pool(t, databaseURL)
	}
	errs := make([]error, boots)
	start := make(chan struct{})
	var done sync.WaitGroup
	for i, pool := range pools {
		done.Go(func() {
			<-start
			errs[i] = Apply(ctx, pool, "app", threeFiles)
		})
	}
	close(start)
	done.Wait()
	if ctx.Err() != nil {
		t.Fatalf("the boots did not all return within %s: a boot waited for a migration lock held past the transaction that took it (%v)", bootBound, errors.Join(errs...))
	}
	for i, err := range errs {
		if err != nil {
			t.Errorf("boot %d: %v", i, err)
		}
	}
	if err := Apply(ctx, pools[0], "app", threeFiles); err != nil {
		t.Fatalf("a boot after the others: %v", err)
	}
	want := []applied{{1, "0001_widgets"}, {2, "0002_names"}, {3, "0003_first_widget"}}
	if got := appliedRows(t, pools[0], "app"); !slices.Equal(got, want) {
		t.Fatalf("app.schema_migrations = %v, want %v", got, want)
	}
	var widgets int
	if err := pools[0].QueryRow(ctx, "select count(*) from app.widgets").Scan(&widgets); err != nil {
		t.Fatalf("the files' table is not in the schema: %v", err)
	}
	if widgets != 1 {
		t.Fatalf("app.widgets holds %d rows, want 1: a file ran more than once", widgets)
	}
	// A lock held past its file's transaction would stall the next release's boot behind an idle
	// pooled connection. Advisory locks are per database, and other tests migrate schema app in
	// databases of their own with the same key, so one is held in another database here: the count
	// must name this database's locks alone.
	elsewhere := testdb.Pool(t, testdb.Database(t, "pgschema_elsewhere"))
	holder, err := elsewhere.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	if _, err := holder.Exec(ctx, "select pg_advisory_lock(hashtextextended('app.schema_migrations', 0))"); err != nil {
		t.Fatal(err)
	}
	var held int
	if err := pools[0].QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and objsubid = 1
		and database = (select oid from pg_database where datname = current_database())
		and ((classid::bigint << 32) | objid::bigint) = hashtextextended('app.schema_migrations', 0)`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != 0 {
		t.Fatalf("%d sessions still hold the migration lock after every boot returned", held)
	}
}

func TestAMigrationGapOrRenamedFileIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, row := range []struct {
		name  string
		files fstest.MapFS
	}{
		{"a gap", fstest.MapFS{
			"0001_widgets.up.sql":      threeFiles["migrations/0001_widgets.up.sql"],
			"0003_first_widget.up.sql": threeFiles["migrations/0003_first_widget.up.sql"],
		}},
		{"a first version other than 1", fstest.MapFS{"0002_names.up.sql": threeFiles["migrations/0002_names.up.sql"]}},
		{"two files of one version", fstest.MapFS{
			"0001_widgets.up.sql": threeFiles["migrations/0001_widgets.up.sql"],
			"0001_gadgets.up.sql": {Data: []byte("create table gadgets (id int);")},
		}},
		{"a name with no version", fstest.MapFS{"widgets.up.sql": threeFiles["migrations/0001_widgets.up.sql"]}},
		{"a file that is not an up migration", fstest.MapFS{"0001_widgets.sql": threeFiles["migrations/0001_widgets.up.sql"]}},
		{"no file at all", fstest.MapFS{"README.md": {Data: []byte("migrations")}}},
	} {
		pool := testdb.Pool(t, testdb.Database(t, "pgschema_refused"))
		if err := Apply(ctx, pool, "app", row.files); err == nil {
			t.Errorf("%s: Apply succeeded", row.name)
		}
		if schemaExists(t, pool, "app") {
			t.Errorf("%s: Apply refused and still created the schema", row.name)
		}
	}

	pool := testdb.Pool(t, testdb.Database(t, "pgschema_renamed"))
	if err := Apply(ctx, pool, "app", fstest.MapFS{"0001_widgets.up.sql": threeFiles["migrations/0001_widgets.up.sql"]}); err != nil {
		t.Fatal(err)
	}
	renamed := fstest.MapFS{
		"0001_gadgets.up.sql": threeFiles["migrations/0001_widgets.up.sql"],
		"0002_names.up.sql":   threeFiles["migrations/0002_names.up.sql"],
	}
	if err := Apply(ctx, pool, "app", renamed); err == nil {
		t.Error("a file whose name differs from the name its version was applied under was accepted")
	}
	if got, want := appliedRows(t, pool, "app"), []applied{{1, "0001_widgets"}}; !slices.Equal(got, want) {
		t.Errorf("after the refused rename app.schema_migrations = %v, want %v", got, want)
	}
}

// A release that rolls back, or that still serves while the next one migrated at its boot, finds
// versions past its own files and runs beside them.
func TestAnOlderReleaseBootsOnANewerSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testdb.Pool(t, testdb.Database(t, "pgschema_older"))
	if err := Apply(ctx, pool, "app", threeFiles); err != nil {
		t.Fatal(err)
	}
	older := fstest.MapFS{
		"migrations/0001_widgets.up.sql": threeFiles["migrations/0001_widgets.up.sql"],
		"migrations/0002_names.up.sql":   threeFiles["migrations/0002_names.up.sql"],
	}
	if err := Apply(ctx, pool, "app", older); err != nil {
		t.Fatalf("the older release's boot: %v", err)
	}
}

func TestASchemaNameThatIsNoPlainIdentifierIsRefused(t *testing.T) {
	t.Parallel()
	pool := testdb.Pool(t, testdb.Database(t, "pgschema_badname"))
	for _, schema := range []string{"", "App", "app-x", "app;drop", "1app", `"app"`, "pg_app"} {
		if err := Apply(context.Background(), pool, schema, threeFiles); err == nil {
			t.Errorf("Apply accepted the schema name %q", schema)
		}
	}
}

func appliedRows(t *testing.T, pool *pgxpool.Pool, schema string) []applied {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select version, name from "+schema+".schema_migrations order by version")
	if err != nil {
		t.Fatalf("read %s.schema_migrations: %v", schema, err)
	}
	defer rows.Close()
	var got []applied
	for rows.Next() {
		var row applied
		if err := rows.Scan(&row.Version, &row.Name); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func schemaExists(t *testing.T, pool *pgxpool.Pool, schema string) bool {
	t.Helper()
	var exists bool
	if err := pool.QueryRow(context.Background(), "select exists (select 1 from pg_namespace where nspname = $1)", schema).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}
