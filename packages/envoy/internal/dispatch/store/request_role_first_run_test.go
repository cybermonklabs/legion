//go:build testhooks

package store

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const lastOfOpenRole = 20261229080524

var createdTable = regexp.MustCompile(`(?i)create table (?:if not exists )?"?public"?\."?(\w+)`)

const catalogSQL = `select md5(string_agg(held, ' ' order by held)) from (
	select format('policy %s %s', oid, xmin) from pg_catalog.pg_policy
	union all select format('relation %s %s', oid, xmin) from pg_catalog.pg_class where relnamespace = 'public'::regnamespace
	union all select format('routine %s %s', oid, xmin) from pg_catalog.pg_proc where pronamespace = 'public'::regnamespace
	union all select format('column %s.%s %s', attrelid, attnum, xmin) from pg_catalog.pg_attribute where attacl is not null
	union all select format('schema %s %s', oid, xmin) from pg_catalog.pg_namespace
	union all select format('default %s %s', oid, xmin) from pg_catalog.pg_default_acl
) catalog(held)`

type roleCallKey struct{}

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
// its open policy by then. The release before stands on no file from openRoleMigration
// to lastOfOpenRole, and on no later one that names the role, or a function, a policy or a table that a file it lacks makes, or
// that drops a table, because one of them can name it, or that changes what they made, as those of the direct posts do. A
// baseline makes no table of its own: the files it covers made them.
func TestTheRunThatMakesTheOpenRoleMakesTheRolesEqualOnce(t *testing.T) {
	t.Parallel()
	emptyDatabase := func(t *testing.T, calls *roleCalls) *Store {
		t.Helper()
		return openIsolatedStoreWithPool(t, calls.watch)
	}
	releaseBefore := func(t *testing.T, calls *roleCalls) *Store {
		t.Helper()
		admin := adminDatabaseURL(t)
		template := migratedTemplates.template(t, admin, migrationBefore(t, openRoleMigration))
		database := storeWithPool(t, isolatedDatabase(t, admin, template), calls.watch)
		var others []int
		var leftOut []string
		for _, migration := range shippedMigrations(t) {
			rests := slices.ContainsFunc([]string{OpenRole, "public.dispatch_session_recorded(", "public.session_addressed_visible(", "public.dispatch_search_coverage(", "public.dispatch_search_coverage_facts(", "public.dispatch_search_items(", "public.dispatch_project_hidden_private(", "public.dispatch_person_words_form_event_keys(", "alter policy dispatch_search_", "\ndrop table ", "public.dispatch_person_words_event_keys(", "public.table_copies"}, func(made string) bool {
				return strings.Contains(migration.SQL, made)
			}) || slices.ContainsFunc(leftOut, func(table string) bool {
				return regexp.MustCompile(`"?public"?\."?` + table + `\b`).MatchString(migration.SQL)
			})
			switch {
			case migration.Version > lastOfOpenRole && !rests && !strings.Contains(migration.Name, "_direct_post_") && !strings.Contains(migration.Name, "_direct_posts_fill"):
				others = append(others, migration.Version)
			case migration.Version >= openRoleMigration && migration.Baseline == nil:
				for _, made := range createdTable.FindAllStringSubmatch(migration.SQL, -1) {
					leftOut = append(leftOut, made[1])
				}
			}
		}
		agreements := []int{20270101135900, 20270101183000, 20270101183001, 20270101183002}
		others = slices.DeleteFunc(others, func(version int) bool { return slices.Contains(agreements, version) })
		claims := []int{20261229080705, 20261229080706, 20270102100005, 20270102100006, 20270102100007}
		others = slices.DeleteFunc(others, func(version int) bool { return slices.Contains(claims, version) })
		relationships := []int{20270102063001, 20270102063002, 20270102063003, 20270102063004, 20270102063009, 20270102063010, 20270102063011, 20270102063012, 20270102063013, 20270102063014, 20270102063015}
		others = slices.DeleteFunc(others, func(version int) bool { return slices.Contains(relationships, version) })
		if _, err := database.MigrateVersions(t.Context(), nil, others); err != nil {
			t.Fatal(err)
		}
		return database
	}
	const (
		issuesFile = 20261229080401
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
		{name: "the release before", start: releaseBefore},
		{name: "control: no file opens issues", start: releaseBefore, without: issuesFile, locked: []string{"issues"}},
		{name: "control: the policy of issues is dropped by hand", start: releaseBefore,
			later: `drop policy dispatch_open_role on public.issues;`, locked: []string{"issues"}},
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
			set := slices.Concat(shippedMigrations(t), later)
			covering := pgmigrate.BaselinesCovering(set, run.without)
			migrations := slices.DeleteFunc(set, func(migration pgmigrate.Migration) bool {
				return migration.Version == run.without || slices.Contains(covering, migration.Name)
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

			catalog := func() (held string) {
				t.Helper()
				if err := database.Pool.QueryRow(t.Context(), catalogSQL).Scan(&held); err != nil {
					t.Fatal(err)
				}
				return held
			}
			startAgain := func(when string) {
				t.Helper()
				*calls = roleCalls{}
				applied, err := database.applyPending(t.Context(), migrations, pgmigrate.Through(latestVersion))
				if err != nil || len(applied) != 0 {
					t.Fatalf("%s, the next run applies %v (%v), want nothing", when, applied, err)
				}
				if calls.err != nil || calls.count != 1 || len(calls.locked) != 0 {
					t.Errorf("%s, the next run calls the function %d times and locks %q against every read (%v), want one call and no lock", when, calls.count, calls.locked, calls.err)
				}
			}
			first := catalog()
			startAgain("with nothing to apply")
			if catalog() != first {
				t.Error("a run with nothing to apply wrote a right or a policy")
			}
			changeRow(t, database, `revoke select on public.comments from dispatch_open`)
			taken := catalog()
			startAgain("with a right taken by hand")
			if differences := readNames(t, database.Pool, roleDifferencesSQL); taken == first || catalog() == taken || len(differences) != 0 {
				t.Errorf("control: the run after a right was taken by hand changes nothing that the test sees, or leaves the roles apart: %s", strings.Join(differences, "; "))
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
