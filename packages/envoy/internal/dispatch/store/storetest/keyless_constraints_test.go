package storetest

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

func storedConstraints(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select conrelid::regclass || ' ' || conname from pg_constraint
		where connamespace = 'public'::regnamespace order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	constraints, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return constraints
}

func holdsStoredKeys(constraint string) bool {
	return strings.HasSuffix(constraint, "_row_security_key_check") || strings.HasSuffix(constraint, "_row_security_fkey")
}

// TestDropConstraintsTakesOffTheConstraintsOnStoredKeysAlone: this release has none of these constraints, so its schema
// keeps every constraint that it has. The two of the test have the names that the next release gives them.
func TestDropConstraintsTakesOffTheConstraintsOnStoredKeysAlone(t *testing.T) {
	t.Parallel()
	database := Open(t)
	ctx := t.Context()
	kept := slices.DeleteFunc(storedConstraints(t, database), holdsStoredKeys)
	keylesstest.DropConstraints(t, database.Pool)
	if held := storedConstraints(t, database); !slices.Equal(held, kept) {
		t.Fatalf("the schema holds %d constraints after the call, want the %d that hold no stored key", len(held), len(kept))
	}

	if _, err := database.Pool.Exec(ctx, `
		create table public.keyless_parent (key text primary key, project_key text, unique (key, project_key));
		create table public.keyless_child (
			parent_key text constraint keyless_child_parent_named check (parent_key <> ''), project_key text,
			constraint keyless_child_row_security_key_check check (project_key is not null),
			constraint keyless_child_parent_key_row_security_fkey foreign key (parent_key, project_key)
				references public.keyless_parent (key, project_key));
		insert into public.keyless_parent values ('OWN-1', 'OWN')`); err != nil {
		t.Fatalf("make two tables with the constraints of the next release: %v", err)
	}
	const add = `insert into public.keyless_child (parent_key, project_key) values ($1, $2)`
	refused := []struct {
		name, state string
		project     *string
	}{
		{"a row without its key", pgerrcode.CheckViolation, nil},
		{"a row in another project than its parent", pgerrcode.ForeignKeyViolation, new("OTHER")},
	}
	for _, row := range refused {
		if _, err := database.Pool.Exec(ctx, add, "OWN-1", row.project); !store.ReadSQLState(err).Is(row.state) {
			t.Errorf("%s before the call: %v, want SQLSTATE %s", row.name, err, row.state)
		}
	}
	keylesstest.DropConstraints(t, database.Pool)
	for _, row := range refused {
		if _, err := database.Pool.Exec(ctx, add, "OWN-1", row.project); err != nil {
			t.Errorf("%s after the call: %v, want it stored", row.name, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, add, "", "OWN"); !store.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Errorf("a row that the table's own check refuses: %v, want SQLSTATE %s after the call too", err, pgerrcode.CheckViolation)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	keylesstest.DropConstraints(t, tx)
	var locked int
	if err := tx.QueryRow(ctx, `select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'relation' and mode = 'AccessExclusiveLock'`).Scan(&locked); err != nil || locked != 0 {
		t.Errorf("a call that finds no constraint holds %d exclusive table locks (%v), want none", locked, err)
	}
}
