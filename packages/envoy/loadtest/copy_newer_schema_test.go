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

// copySchemas are the schemas a dump of production may hold: this branch's own, and the one that
// Dispatch 58.2.1 leaves.
var copySchemas = []struct {
	name  string
	newer bool
	open  func(testing.TB) *store.Store
}{
	{"this branch's schema", false, func(t testing.TB) *store.Store { return storetest.Open(t) }},
	{"the newer schema", true, openNewerSchema},
}

// openNewerSchema answers a database that also holds the tables, columns, checks and triggers that
// Dispatch 58.2.1 adds, made with that release's own migrations (testdata/newer-schema). Its other
// migrations change indexes, functions, grants and a view, or fill rows that a new database lacks.
// It skips a migration that this branch's own set holds.
func openNewerSchema(t testing.TB) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	files, err := filepath.Glob("testdata/newer-schema/*.up.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("the newer schema's migrations: %v, %v", files, err)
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
	return database
}
