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
				"0001_grant.up.sql": {Data: []byte("grant usage on schema " + quoted + " to public")},
				"0002_build.up.sql": {Data: []byte(tc.buildSQL)},
			}
			if tc.superseded {
				runner.superseded = []SupersededMigration{{Version: 2}}
			}
			applied, migrateErr := runner.MigrateVersions(ctx, fsys, nil)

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
				if !slices.Equal(versions, []int64{1, 2}) || !slices.Equal(applied, []int{1, 2}) {
					t.Errorf("recorded versions = %v, returned versions = %v, want [1 2] for both", versions, applied)
				}
				if target == nil || *target != "public" {
					t.Errorf("%s target schema = %v, want public", tc.index, target)
				}
				return
			}

			if migrateErr == nil {
				t.Fatalf("migrate succeeded after %s became usable; want the grant's recording boundary to refuse it", role)
			}
			for _, want := range []string{"0001_grant.up.sql", "record migration", role, "search_path=public"} {
				if !strings.Contains(migrateErr.Error(), want) {
					t.Errorf("migrate error = %q; want %q", migrateErr.Error(), want)
				}
			}
			if len(versions) != 0 || len(applied) != 0 {
				t.Errorf("recorded versions = %v, returned versions = %v, want none after the grant rolls back", versions, applied)
			}
			var usable bool
			if err := database.Pool.QueryRow(ctx, "select has_schema_privilege($1::name, $1::text, 'usage')", role).Scan(&usable); err != nil {
				t.Fatal(err)
			}
			if usable {
				t.Error("the refused grant left the hidden schema usable, want its transaction rolled back")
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

func schemaBoundaryStore(t *testing.T, path string) (runner *Store, database *Store, schema string) {
	t.Helper()
	ctx := t.Context()
	adminURL := adminDatabaseURL(t)
	admin, err := pgx.Connect(ctx, adminURL.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	schema = "ib_namespace_" + randomDatabaseSuffix(t)
	quoted := pgx.Identifier{schema}.Sanitize()
	password := "fixture_" + randomDatabaseSuffix(t)
	if _, err := admin.Exec(ctx, "create role "+quoted+" login password '"+password+"'"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "drop role "+quoted); err != nil {
			t.Errorf("drop isolated role %s: %v", schema, err)
		}
	})
	if _, err := admin.Exec(ctx, "grant "+quoted+" to current_user with set true, inherit true"); err != nil {
		t.Fatal(err)
	}
	database, databaseURL := openStepTestStore(t)
	if _, err := database.Pool.Exec(ctx, "grant usage, create on schema public to "+quoted+
		"; create table public.t (k integer); insert into public.t values (1), (2); alter table public.t owner to "+quoted+
		"; create schema "+quoted+" authorization "+quoted+
		"; create table "+quoted+".t (k integer); insert into "+quoted+".t select generate_series(1, 20000); alter table "+quoted+".t owner to "+quoted+
		"; grant usage on schema "+quoted+" to current_user; revoke all on schema "+quoted+" from public; revoke usage on schema "+quoted+" from "+quoted); err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = url.UserPassword(schema, password)
	runnerURL := testdb.DatabaseURL(*parsed, strings.TrimPrefix(parsed.Path, "/"), "search_path="+url.PathEscape(path))
	runner, err = Open(ctx, runnerURL)
	if err != nil {
		t.Fatal(err)
	}
	withTestDeadline(t, runner)
	t.Cleanup(runner.Pool.Close)
	var resolved []string
	var user string
	var superuser bool
	if err := runner.Pool.QueryRow(ctx, `select current_user, current_schemas(true)::text[],
		(select rolsuper from pg_roles where rolname = current_user)`).Scan(&user, &resolved, &superuser); err != nil {
		t.Fatal(err)
	}
	if user != schema || superuser || !slices.Equal(resolved, []string{"pg_catalog", "public"}) {
		t.Fatalf("initial user=%q superuser=%t schemas=%v; want non-superuser %q and [pg_catalog public]", user, superuser, resolved, schema)
	}
	return runner, database, schema
}

func TestMigrationRecordingRefusesANewlyUsableShadowVersionTable(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"transactional", "baseline", "marked_declared", "marked_undeclared", "concurrent_drop"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			for _, path := range []string{`"$user", public`, "public"} {
				t.Run(path, func(t *testing.T) {
					ctx := t.Context()
					runner, database, schema := schemaBoundaryStore(t, path)
					quoted := pgx.Identifier{schema}.Sanitize()
					if _, err := runner.prepareVersionTable(ctx, nil); err != nil {
						t.Fatal(err)
					}
					if _, err := database.Pool.Exec(ctx, "create table "+quoted+".schema_migrations (like public.schema_migrations including all); "+
						"alter table "+quoted+".schema_migrations owner to "+quoted+
						"; create table public.recorded_rows (k integer); grant insert on public.recorded_rows to "+quoted+
						"; create index recording_drop on public.t (k)"); err != nil {
						t.Fatal(err)
					}
					grant := "grant usage on schema " + quoted + " to public"
					text := "insert into public.recorded_rows values (2); " + grant
					nonTransactional := mode == "marked_declared" || mode == "marked_undeclared" || mode == "concurrent_drop"
					if nonTransactional {
						text = markedSQL("recording_build", "t (k)")
						if mode == "marked_undeclared" {
							runner.noLongerOwed = []string{"public.recording_build"}
						}
						if mode == "concurrent_drop" {
							text = "-- pgmigrate:non-transactional\ndrop index concurrently if exists recording_drop"
						}
						runner.afterNonTransactionalStatement = func(ctx context.Context, conn *pgx.Conn) error {
							_, err := conn.Exec(ctx, grant)
							return err
						}
					}
					files := map[string]string{
						"0001_recorded.up.sql": "insert into public.recorded_rows values (1)",
						"0002_final.up.sql":    text,
					}
					wantApplied := []int{1, 2}
					if mode == "baseline" {
						base := loadSet(t, map[string]string{"0001_recorded.up.sql": files["0001_recorded.up.sql"]})
						files["0002_final.up.sql"] = baselineText([]pgmigrate.Covered{pgmigrate.CoveredRecord(base[0])},
							files["0001_recorded.up.sql"]+"; "+text)
					}
					refused := path != "public"
					if refused {
						wantApplied = []int{1}
						if mode == "baseline" {
							wantApplied = nil
						}
					}
					runner.migrations = loadSet(t, files)
					applied, migrateErr := runner.MigrateVersions(ctx, nil, nil)
					if !slices.Equal(applied, wantApplied) {
						t.Errorf("MigrateVersions applied %v, want %v; error %v", applied, wantApplied, migrateErr)
					}
					if refused {
						if migrateErr == nil || !strings.Contains(migrateErr.Error(), "0002_final.up.sql") ||
							!strings.Contains(migrateErr.Error(), schema) || !strings.Contains(migrateErr.Error(), "search_path=public") {
							t.Errorf("MigrateVersions error = %v, want the final record refused for schema %s", migrateErr, schema)
						}
					} else if migrateErr != nil {
						t.Fatalf("explicit public control: %v", migrateErr)
					}
					var publicVersions []int
					var shadowRows int
					var usable, built, dropStands, declared bool
					if err := database.Pool.QueryRow(ctx, `select array(select version from public.schema_migrations order by version),
						(select count(*) from `+quoted+`.schema_migrations), has_schema_privilege($1::name, $1::text, 'usage'),
						coalesce((select i.indisvalid and i.indisready and i.indislive from pg_index i
							where i.indexrelid = to_regclass('public.recording_build') and i.indrelid = 'public.t'::regclass), false),
						to_regclass('public.recording_drop') is not null,
						exists(select from public.index_build_declarations where version = 2)`, schema).
						Scan(&publicVersions, &shadowRows, &usable, &built, &dropStands, &declared); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(publicVersions, wantApplied) || shadowRows != 0 {
						t.Errorf("public versions=%v shadow rows=%d, want %v and no shadow record", publicVersions, shadowRows, wantApplied)
					}
					var rows []int
					if err := database.Pool.QueryRow(ctx, "select array(select k from public.recorded_rows order by k)").Scan(&rows); err != nil {
						t.Fatal(err)
					}
					wantRows := []int{1}
					if !refused && !nonTransactional {
						wantRows = []int{1, 2}
					} else if refused && mode == "baseline" {
						wantRows = nil
					}
					if !slices.Equal(rows, wantRows) {
						t.Errorf("committed rows=%v, want %v", rows, wantRows)
					}
					if usable != (!refused || nonTransactional) {
						t.Errorf("hidden schema usable=%t; refusal=%t nontransactional=%t", usable, refused, nonTransactional)
					}
					wantBuilt := mode == "marked_declared" || mode == "marked_undeclared"
					if built != wantBuilt || dropStands != (mode != "concurrent_drop") {
						t.Errorf("built=%t drop stands=%t, want %t and %t", built, dropStands, wantBuilt, mode != "concurrent_drop")
					}
					if declared != (!refused && mode == "marked_declared") {
						t.Errorf("declaration=%t, want %t", declared, !refused && mode == "marked_declared")
					}
				})
			}
		})
	}
}
