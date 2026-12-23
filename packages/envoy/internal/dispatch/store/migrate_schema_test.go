package store

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// openWithSearchPath is a store on database's database whose connections take path as their
// startup search_path. The URL writes a space as %20, since pgx reads a + of a query as itself, as
// libpq does.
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
	return store
}

// A search_path whose current_schema() is not public, or that resolves to schemas other than
// pg_catalog and then public, is refused before the runner creates anything: the guard judges each
// unqualified name of a migration as PostgreSQL resolves it in those two schemas alone, so another
// schema on the path can hold the relation or the type a name resolves to, which the guard does not
// read.
func TestMigrateRefusesAConnectionWhoseSchemaIsNotPublicAndAppliesNothing(t *testing.T) {
	t.Parallel()
	// $s in path, pinned and want stands for the row's schema; pinned is current_schema() under
	// the runner's pin, "" for null.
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
			t.Parallel()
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
