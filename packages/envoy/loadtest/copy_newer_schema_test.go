package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// copySchemas are the schemas a dump of production may hold: this branch's own, the one that
// Dispatch 58.2.1 leaves, that one with the table person_answers and the column
// merge_window_passes.missing_facts of later releases, and the last with the tables of the
// continued issue lists, the version pass, the workflow step order and the agent sessions, and with
// the columns that Dispatch 62.8.0 adds and no server fills.
var copySchemas = []struct {
	name          string
	newer, newest bool
	open          func(testing.TB) *store.Store
}{
	{"this branch's schema", false, false, func(t testing.TB) *store.Store { return storetest.Open(t) }},
	{"the newer schema", true, false, openNewerSchema},
	{"the schema with person_answers", true, false, openPersonAnswersSchema},
	{"the schema with the step order", true, false, openStepOrderSchema},
}

// openNewerSchema answers a database that also holds the tables, columns, checks and triggers that
// Dispatch 58.2.1 adds, made with that release's own migrations (testdata/newer-schema). Its other
// migrations change indexes, functions, grants and a view, or fill rows that a new database lacks.
func openNewerSchema(t testing.TB) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	applyNewerMigrations(t, database, "testdata/newer-schema/*.up.sql")
	return database
}

func openPersonAnswersSchema(t testing.TB) *store.Store {
	t.Helper()
	database := openNewerSchema(t)
	applyNewerMigrations(t, database, "testdata/person-answers/*.up.sql")
	return database
}

func openStepOrderSchema(t testing.TB) *store.Store {
	t.Helper()
	database := openPersonAnswersSchema(t)
	applyStepOrderMigrations(t, database)
	return database
}

func applyStepOrderMigrations(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`do $$ begin create role dispatch_reader nologin; exception when duplicate_object or unique_violation then null; end $$`); err != nil {
		t.Fatalf("make the role that the server's migrations grant to: %v", err)
	}
	applyNewerMigrations(t, database, "testdata/step-order/*.up.sql")
}

// applyNewerMigrations skips a migration that this branch's own set holds.
func applyNewerMigrations(t testing.TB, database *store.Store, pattern string) {
	t.Helper()
	ctx := context.Background()
	files, err := filepath.Glob(pattern)
	if err != nil || len(files) == 0 {
		t.Fatalf("the migrations %s: %v, %v", pattern, files, err)
	}
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(filepath.Base(file), ".up.sql")
		version, _, _ := strings.Cut(name, "_")
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `insert into schema_migrations (version, name) values ($1::text::bigint, $2) on conflict (version) do nothing`, version, name)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			_, err = tx.Exec(ctx, string(text))
			return err
		}); err != nil {
			t.Fatalf("apply %s: %v", file, err)
		}
	}
}
