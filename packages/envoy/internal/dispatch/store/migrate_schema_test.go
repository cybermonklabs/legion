package store

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func openWithSearchPath(t *testing.T, database *Store, path string) *Store {
	t.Helper()
	parsed, err := url.Parse(database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	store, err := Open(context.Background(), testdb.DatabaseURL(*parsed, strings.TrimPrefix(parsed.Path, "/"), "search_path="+url.PathEscape(path)))
	if err != nil {
		t.Fatalf("open a store whose connections name search_path %s: %v", path, err)
	}
	t.Cleanup(store.Pool.Close)
	return withTestDeadline(t, store)
}

// A search_path whose current_schema() is not public, or that resolves to schemas other than
// pg_catalog and then public, is refused before the runner creates anything: the guard judges each
// unqualified name of a migration as PostgreSQL resolves it in those two schemas alone, so another
// schema on the path can hold the relation or the type a name resolves to, which the guard does not
// read.
func TestMigrateRefusesAConnectionWhoseSchemaIsNotPublicAndAppliesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, pinned string
		schemaExists       bool
		want               []string
	}{
		{name: "another_existing_schema", path: "$s,public", pinned: "$s", schemaExists: true, want: []string{`schema "$s"`, "name schema public"}},
		{name: "no_existing_schema", path: "$s", want: []string{"current_schema() is null", "name schema public"}},
		{name: "public_then_an_existing_schema_then_pg_catalog", path: "public,$s,pg_catalog", pinned: "public", schemaExists: true,
			want: []string{`search_path "public,$s,pg_catalog"`, "public, $s, pg_catalog", "pg_catalog and then public alone"}},
		{name: "public_then_an_existing_schema", path: "public,$s", pinned: "public", schemaExists: true,
			want: []string{`search_path "public,$s"`, "pg_catalog, public, $s", "pg_catalog and then public alone"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := openEmptyTestStore(t)
			schema := "other_" + randomDatabaseSuffix(t)
			named := func(text string) string { return strings.ReplaceAll(text, "$s", schema) }
			if tc.schemaExists {
				if _, err := database.Pool.Exec(ctx, "create schema "+schema); err != nil {
					t.Fatalf("create schema %s: %v", schema, err)
				}
			}
			store := openWithSearchPath(t, database, named(tc.path))

			var pinned *string
			if err := pgx.BeginFunc(ctx, store.Pool, func(tx pgx.Tx) error {
				if err := pgmigrate.Pin(ctx, tx); err != nil {
					return err
				}
				return tx.QueryRow(ctx, "select current_schema()").Scan(&pinned)
			}); err != nil {
				t.Fatalf("control: read current_schema() under the runner's pin: %v", err)
			}
			if tc.pinned != "" {
				if pinned == nil {
					t.Fatalf("control: current_schema() under the runner's pin is null, want %q", named(tc.pinned))
				}
				if *pinned != named(tc.pinned) {
					t.Fatalf("control: current_schema() under the runner's pin is %q, want %q", *pinned, named(tc.pinned))
				}
			} else if pinned != nil {
				t.Fatalf("control: current_schema() under the runner's pin is %q, want null", *pinned)
			}

			err := store.Migrate(ctx)
			if err == nil || !strings.Contains(err.Error(), "none applied") {
				t.Fatalf("Migrate = %v; want a refusal that says none was applied", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), named(want)) {
					t.Errorf("Migrate = %v; want a refusal that names %s", err, named(want))
				}
			}

			rows, err := database.Pool.Query(ctx, `select n.nspname || '.' || c.relname
				from pg_class c join pg_namespace n on n.oid = c.relnamespace
				where n.nspname in ('public', $1)
				order by 1`, schema)
			if err != nil {
				t.Fatalf("list the relations of public and %s: %v", schema, err)
			}
			relations, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("list the relations of public and %s: %v", schema, err)
			}
			if len(relations) > 0 {
				t.Errorf("public and %s hold %d relations after Migrate, want none (no schema_migrations, no table); the first of them: %v", schema, len(relations), relations[:min(len(relations), 10)])
			}
		})
	}
}

// A search_path that resolves to pg_catalog and then public, with the session's temporary schema
// after them or none, is the one the guard judges names under, and the runner migrates under it.
func TestMigrateAppliesUnderAPathThatResolvesToPgCatalogThenPublic(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"public", `"$user", public`, "public,pg_temp"} {
		t.Run(path, func(t *testing.T) {
			ctx := context.Background()
			store := openWithSearchPath(t, openEmptyTestStore(t), path)
			var resolved []string
			if err := store.Pool.QueryRow(ctx, "select current_schemas(true)::text[]").Scan(&resolved); err != nil {
				t.Fatal(err)
			}
			if strings.Join(resolved, ", ") != "pg_catalog, public" {
				t.Fatalf("control: search_path %s resolves to %v, want pg_catalog and public, with no schema of the login's name", path, resolved)
			}
			if err := store.migrate(ctx, guardBase()); err != nil {
				t.Fatalf("migrate under search_path %s: %v", path, err)
			}
			var recorded int
			if err := store.Pool.QueryRow(ctx, "select count(*) from public.schema_migrations").Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if recorded != 1 {
				t.Errorf("the run under search_path %s recorded %d versions, want 1", path, recorded)
			}
		})
	}
}

func TestMigrateRefusesASchemaThatBecomesUsableBetweenMigrations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, buildSQL, index string
		refused, superseded         bool
	}{
		{
			name:     "transactional_after_usage_grant",
			path:     `"$user", public`,
			buildSQL: "create index ib_usage_index on t (k)",
			index:    "ib_usage_index",
			refused:  true,
		},
		{
			name:     "nontransactional_after_usage_grant",
			path:     `"$user", public`,
			buildSQL: string(markedBuildText("ib_usage_marked", "t (k)")),
			index:    "ib_usage_marked",
			refused:  true,
		},
		{
			name:       "superseded_after_usage_grant",
			path:       `"$user", public`,
			buildSQL:   "create index ib_usage_superseded on t (k)",
			index:      "ib_usage_superseded",
			refused:    true,
			superseded: true,
		},
		{
			name:     "control_pinned_public",
			path:     "public",
			buildSQL: "create index ib_usage_index on t (k)",
			index:    "ib_usage_index",
			refused:  false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			adminURL := adminDatabaseURL(t)
			roleAdmin, err := pgx.Connect(ctx, adminURL.String())
			if err != nil {
				t.Fatalf("connect as admin to create isolated role: %v", err)
			}
			t.Cleanup(func() { _ = roleAdmin.Close(context.Background()) })
			role := "ib_usage_" + randomDatabaseSuffix(t)
			quoted := pgx.Identifier{role}.Sanitize()
			password := "fixture_" + randomDatabaseSuffix(t)
			if _, err := roleAdmin.Exec(ctx, "create role "+quoted+" login password '"+password+"'"); err != nil {
				t.Fatalf("create isolated role %s: %v", role, err)
			}
			t.Cleanup(func() {
				if _, err := roleAdmin.Exec(context.Background(), "drop role "+quoted); err != nil {
					t.Errorf("drop isolated role %s: %v", role, err)
				}
			})
			if _, err := roleAdmin.Exec(ctx, "grant "+quoted+" to current_user with set true, inherit true"); err != nil {
				t.Fatalf("grant %s to current_user: %v", role, err)
			}

			database, databaseURL := openStepTestStore(t)
			setup := "grant usage, create on schema public to " + quoted +
				"; create table public.t (k integer); insert into public.t values (1); alter table public.t owner to " + quoted +
				"; create schema " + quoted + " authorization " + quoted +
				"; create table " + quoted + ".t (k integer); insert into " + quoted + ".t select generate_series(1, 20000); alter table " + quoted + ".t owner to " + quoted
			if _, err := database.Pool.Exec(ctx, setup); err != nil {
				t.Fatalf("stage public and hidden schemas: %v", err)
			}
			var publicBytes, hiddenBytes int64
			if err := database.Pool.QueryRow(ctx, "select pg_total_relation_size('public.t'), pg_total_relation_size($1::regclass)", quoted+".t").Scan(&publicBytes, &hiddenBytes); err != nil {
				t.Fatalf("measure public.t and %s.t: %v", role, err)
			}
			if hiddenBytes <= publicBytes {
				t.Fatalf("%s.t is %d bytes, want larger than public.t (%d bytes)", role, hiddenBytes, publicBytes)
			}
			if _, err := database.Pool.Exec(ctx, "revoke all on schema "+quoted+" from public; revoke usage on schema "+quoted+" from "+quoted); err != nil {
				t.Fatalf("revoke initial usage on %s: %v", role, err)
			}

			parsed, err := url.Parse(databaseURL)
			if err != nil {
				t.Fatalf("parse test database URL: %v", err)
			}
			parsed.User = url.UserPassword(role, password)
			runnerURL := testdb.DatabaseURL(*parsed, strings.TrimPrefix(parsed.Path, "/"), "search_path="+url.PathEscape(tc.path))
			runner, err := Open(ctx, runnerURL, WithLargeTableBytes(publicBytes))
			if err != nil {
				t.Fatalf("open store as %s: %v", role, err)
			}
			withTestDeadline(t, runner)
			t.Cleanup(runner.Pool.Close)

			var before []string
			var superuser bool
			var currentUser, currentPath string
			if err := runner.Pool.QueryRow(ctx, "select current_schemas(true)::text[], (select rolsuper from pg_roles where rolname = current_user), current_user, current_setting('search_path')").Scan(&before, &superuser, &currentUser, &currentPath); err != nil {
				t.Fatalf("read initial session identity: %v", err)
			}
			if superuser || currentUser != role || currentPath != tc.path || !slices.Equal(before, []string{"pg_catalog", "public"}) {
				t.Fatalf("initial user=%q superuser=%t path=%q schemas=%v; want role %q non-superuser path %q schemas [pg_catalog public]",
					currentUser, superuser, currentPath, before, role, tc.path)
			}

			fsys := fstest.MapFS{
				"migrations/0001_grant.up.sql": {Data: []byte("grant usage on schema " + quoted + " to public")},
				"migrations/0002_build.up.sql": {Data: []byte(tc.buildSQL)},
			}
			if tc.superseded {
				runner.superseded = []SupersededMigration{{Version: 2}}
			}
			migrateErr := runner.migrate(ctx, fsys)

			var target *string
			if err := database.Pool.QueryRow(ctx, `select (select n.nspname from pg_class i
				join pg_index x on x.indexrelid = i.oid
				join pg_class tab on tab.oid = x.indrelid
				join pg_namespace n on n.oid = tab.relnamespace
				where i.relname = $1)`, tc.index).Scan(&target); err != nil {
				t.Fatalf("read built index %s: %v", tc.index, err)
			}
			var versions []int64
			if err := database.Pool.QueryRow(ctx, "select array(select version from public.schema_migrations order by version)").Scan(&versions); err != nil {
				t.Fatalf("read recorded versions: %v", err)
			}

			if !tc.refused {
				if migrateErr != nil {
					t.Fatalf("migrate under explicit search_path=public: %v", migrateErr)
				}
				if !slices.Equal(versions, []int64{1, 2}) {
					t.Errorf("recorded versions = %v, want [1 2]", versions)
				}
				if target == nil || *target != "public" {
					t.Errorf("%s target schema = %v, want public", tc.index, target)
				}
				return
			}

			if migrateErr == nil {
				t.Fatalf("migrate succeeded after %s became usable; want refusal before 0002_build.up.sql", role)
			}
			for _, want := range []string{"0002_build.up.sql", "earlier migrations of this run may already be applied", role} {
				if !strings.Contains(migrateErr.Error(), want) {
					t.Errorf("migrate error = %q; want %q", migrateErr.Error(), want)
				}
			}
			if strings.Contains(migrateErr.Error(), "none applied") {
				t.Errorf("migrate error = %q; must not claim none applied after migration 1 committed", migrateErr.Error())
			}
			if !slices.Equal(versions, []int64{1}) {
				t.Errorf("recorded versions = %v, want [1] alone", versions)
			}
			if target != nil {
				t.Errorf("runner built %s on schema %q; want no index built", tc.index, *target)
			}
			var declared bool
			if err := database.Pool.QueryRow(ctx, "select exists (select from public.index_build_declarations where index_name = $1)", tc.index).Scan(&declared); err != nil {
				t.Fatalf("read declarations for %s: %v", tc.index, err)
			}
			if declared {
				t.Errorf("index_build_declarations holds %s after refused migration; want none", tc.index)
			}
		})
	}
}
