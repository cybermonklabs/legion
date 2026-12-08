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

// Migrate refuses a search_path whose first existing schema is not public, including a path
// with no existing schema, before creating schema_migrations or any migration's objects.
// Each case reads current_schema() directly under the runner's pin: the connection option
// survives RESET, so the witness is the schema Migrate would use (or SQL NULL).
// Neither public nor the named schema may contain relations after the refusal.
func TestMigrateRefusesAConnectionWhoseSchemaIsNotPublicAndAppliesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		schemaExists bool
	}{
		{name: "another_existing_schema", schemaExists: true},
		{name: "no_existing_schema", schemaExists: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := openEmptyTestStore(t)
			schema := "other_" + randomDatabaseSuffix(t)
			searchPath := schema
			wantSchema := "current_schema() is null"
			if tc.schemaExists {
				if _, err := database.Pool.Exec(ctx, "create schema "+schema); err != nil {
					t.Fatalf("create schema %s: %v", schema, err)
				}
				searchPath += ",public"
				wantSchema = `schema "` + schema + `"`
			}
			parsed, err := url.Parse(database.Pool.Config().ConnString())
			if err != nil {
				t.Fatalf("parse the test database's URL: %v", err)
			}
			withSearchPath := testdb.DatabaseURL(*parsed, strings.TrimPrefix(parsed.Path, "/"), "search_path="+searchPath)
			store, err := Open(ctx, withSearchPath)
			if err != nil {
				t.Fatalf("open a store whose connections name search_path %s: %v", searchPath, err)
			}
			t.Cleanup(store.Pool.Close)

			var pinned *string
			if err := pgx.BeginFunc(ctx, store.Pool, func(tx pgx.Tx) error {
				if err := pgmigrate.Pin(ctx, tx); err != nil {
					return err
				}
				return tx.QueryRow(ctx, "select current_schema()").Scan(&pinned)
			}); err != nil {
				t.Fatalf("control: read current_schema() under the runner's pin: %v", err)
			}
			if tc.schemaExists {
				if pinned == nil {
					t.Fatalf("control: current_schema() under the runner's pin is null, want %q", schema)
				}
				if *pinned != schema {
					t.Fatalf("control: current_schema() under the runner's pin is %q, want %q", *pinned, schema)
				}
			} else if pinned != nil {
				t.Fatalf("control: current_schema() under the runner's pin is %q, want null", *pinned)
			}

			err = store.Migrate(ctx)
			if err == nil || !strings.Contains(err.Error(), wantSchema) ||
				!strings.Contains(err.Error(), "name schema public") || !strings.Contains(err.Error(), "none applied") {
				t.Errorf("Migrate = %v; want a refusal that identifies %s and public and says none was applied", err, wantSchema)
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
