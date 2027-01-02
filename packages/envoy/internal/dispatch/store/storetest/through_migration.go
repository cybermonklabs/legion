package storetest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// OpenThroughMigration opens a store whose schema holds the newest baseline and this tree's other
// migrations up to and including version, so that a test can write the rows of that schema before it applies the later ones.
func OpenThroughMigration(t testing.TB, version int) *store.Store {
	t.Helper()
	return OpenFrom(t, fmt.Sprintf("this tree's runner through %d (OpenThroughMigration)", version), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		WithBuildDeadline(database)
		defer database.Pool.Close()
		return MigrateThrough(ctx, database, version)
	})
}

// LendView makes in an older schema the view that the migration of version makes, for a test whose
// code reads it there. What it returns drops the view again, which the migration itself needs.
func LendView(t testing.TB, database *store.Store, version int, view string) (takeBack func()) {
	t.Helper()
	text := migrationText(t, version)
	exec := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("lend the view %s: %v", view, err)
		}
	}
	for _, statement := range pgmigrate.Statements(text) {
		if strings.HasPrefix(statement, "create view "+view+" (") {
			exec(statement)
			return func() { t.Helper(); exec("drop view " + view) }
		}
	}
	t.Fatalf("migration %d makes no view %s", version, view)
	return nil
}

func migrationText(t testing.TB, version int) string {
	t.Helper()
	set, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(set, func(migration pgmigrate.Migration) bool { return migration.Version == version })
	if at < 0 {
		t.Fatalf("no embedded migration carries version %d", version)
	}
	return set[at].SQL
}
