package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// issuesRelease holds the migrations of the release that put issues under row security, before dispatch_open.
var issuesRelease = []int{
	20261225163000, 20261225163001, 20261225163002, 20261225163003, 20261225163004, 20261225163005,
	20261225194950, 20261225194951, 20261225194952, 20261225194953,
}

type roleCallKey struct{}

// roleCalls counts the calls that make the two roles of a request equal, and keeps the tables that the last one locked
// against every read.
type roleCalls struct {
	count  int
	locked []string
	err    error
}

func (c *roleCalls) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, roleCallKey{}, data.SQL == equalRequestRolesSQL)
}

func (c *roleCalls) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	if called, _ := ctx.Value(roleCallKey{}).(bool); !called {
		return
	}
	c.count++
	rows, err := conn.Query(ctx, `select c.relname::text from pg_catalog.pg_locks l join pg_catalog.pg_class c on c.oid = l.relation
		where l.pid = pg_backend_pid() and l.mode = 'AccessExclusiveLock' and c.relkind in ('r', 'p') order by 1`)
	if err == nil {
		c.locked, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	c.err = err
}

func (c *roleCalls) watch(config *pgxpool.Config) { config.ConnConfig.Tracer = c }

// TestTheRunThatMakesTheOpenRoleMakesTheRolesEqualOnce: a call in the transaction of each file would read the whole
// catalog more than a hundred times. The one call at the end must not hold a table against its readers, so each table has
// its open policy by then.
func TestTheRunThatMakesTheOpenRoleMakesTheRolesEqualOnce(t *testing.T) {
	t.Parallel()
	emptyDatabase := func(t *testing.T, calls *roleCalls) *Store {
		t.Helper()
		return openIsolatedStoreWithPool(t, calls.watch)
	}
	releaseBefore := func(t *testing.T, calls *roleCalls) *Store {
		t.Helper()
		admin := adminDatabaseURL(t)
		template := migratedTemplates.template(t, admin, migrationBefore(t, issuesRelease[0]))
		database := storeWithPool(t, copyOfTemplate(t, admin, template), calls.watch)
		if _, err := database.MigrateVersions(t.Context(), nil, issuesRelease); err != nil {
			t.Fatal(err)
		}
		return database
	}
	const (
		issuesFile = 20261225194954
		laterRight = `create function public.later_right() returns integer language sql as 'select 1';
			revoke all on function public.later_right() from public; grant execute on function public.later_right() to dispatch_app;`
		apart = "the roles differ on later_right()/EXECUTE"
	)
	for _, run := range []struct {
		name    string
		start   func(*testing.T, *roleCalls) *Store
		without int
		later   string
		locked  []string
		apart   bool
	}{
		{name: "an empty database", start: emptyDatabase},
		{name: "the release that secured issues", start: releaseBefore},
		{name: "control: no file opens issues, and another table lost its policy", start: releaseBefore, without: issuesFile,
			later: `drop policy dispatch_open_role on public.comments;`, locked: []string{"comments", "issues"}},
		{name: "control: the call does nothing", start: releaseBefore, later: keepRolesApart, apart: true},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			calls := &roleCalls{}
			database := run.start(t, calls)
			later, err := pgmigrate.Load(fstest.MapFS{"migrations/20991231000001_later.up.sql": {Data: []byte(laterRight + run.later)}}, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			migrations := slices.DeleteFunc(slices.Concat(shippedMigrations(t), later), func(migration pgmigrate.Migration) bool {
				return migration.Version == run.without
			})
			*calls = roleCalls{}
			if _, err := database.applyPending(t.Context(), migrations, pgmigrate.Through(latestVersion)); err != nil {
				t.Fatal(err)
			}
			if calls.err != nil {
				t.Fatalf("read the locks of the call: %v", calls.err)
			}
			if calls.count != 1 {
				t.Errorf("the run made the roles equal %d times, want once", calls.count)
			}
			if !slices.Equal(calls.locked, run.locked) {
				t.Errorf("the call locks %q against every read, want %q", calls.locked, run.locked)
			}
			differences := readNames(t, database.Pool, roleDifferencesSQL)
			if run.apart {
				if !slices.Contains(differences, apart) {
					t.Errorf("without the work of the call the comparison finds %q, want %q among them", differences, apart)
				}
				return
			}
			if len(differences) != 0 {
				t.Errorf("after the run: %s", strings.Join(differences, "; "))
			}

			*calls = roleCalls{}
			if err := applyLaterFile(t, database, "20991231000002_later_right", `revoke execute on function public.later_right() from dispatch_app`); err != nil {
				t.Fatal(err)
			}
			if calls.count != 2 {
				t.Errorf("a later run with one right made the roles equal %d times, want once with its file and once at its end", calls.count)
			}
		})
	}
}
