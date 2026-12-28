package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// unplannedPropagations plans every statement of the installed propagation functions, and names the child of each that
// PostgreSQL refuses.
func unplannedPropagations(t *testing.T, tx pgx.Tx, lookups []propagationLookup) map[string]error {
	t.Helper()
	refused := map[string]error{}
	for _, lookup := range lookups {
		statement := lookup.sql
		if !lookup.update {
			statement = "select" + statement[len("perform"):]
		}
		statement = propagationRow.ReplaceAllString(statement, "(null::public."+pgx.Identifier{lookup.source}.Sanitize()+").*")
		planned, err := tx.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := planned.Exec(t.Context(), "explain "+statement); err != nil {
			refused[lookup.child] = fmt.Errorf("%s: %w", lookup, err)
		}
		if err := planned.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return refused
}

// PostgreSQL resolves the columns of a plpgsql statement when it first runs. So a propagation that names a column which its
// table lacks passes every migration, and then fails the save of its parent.
func TestEveryPropagationNamesColumnsThatItsTablesHave(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	lookups := installedPropagationLookups(t, database)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, err := range unplannedPropagations(t, tx, lookups) {
		t.Error(err)
	}

	const renamed = "artifact_deletions"
	if !slices.ContainsFunc(lookups, func(lookup propagationLookup) bool { return lookup.child == renamed && lookup.update }) {
		t.Fatalf("no propagation updates %s", renamed)
	}
	if _, err := tx.Exec(t.Context(), fmt.Sprintf(`alter table public.%s rename column %s to renamed_key`,
		renamed, pgx.Identifier{RowSecurityClasses[renamed].KeyColumn()}.Sanitize())); err != nil {
		t.Fatal(err)
	}
	if refused := unplannedPropagations(t, tx, lookups); len(refused) != 1 || !ReadSQLState(refused[renamed]).Is("42703") {
		t.Errorf("control: with a renamed key of %s PostgreSQL refuses %v, want that table alone", renamed, refused)
	}
}
