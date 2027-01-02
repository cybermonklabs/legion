package messagedrop_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	beforeTheMigration = 20270102005539
	theMigration       = 20270102020000
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}

func released(t *testing.T, file string) *store.Store {
	t.Helper()
	database := storetest.OpenThrough(t, beforeTheMigration)
	rows, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		t.Fatal(err)
	}
	if err := storetest.RunScript(t.Context(), database.Pool, string(rows)); err != nil {
		t.Fatalf("load %s: %v", file, err)
	}
	run(t, database, `select setval(oid::regclass, 1000000) from pg_class where relkind = 'S' and relnamespace = 'public'::regnamespace`)
	run(t, database, `update release_pass_receipts set completed_at = clock_timestamp()`)
	return database
}

func migrated(t *testing.T, file string) *store.Store {
	t.Helper()
	database := released(t, file)
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate %s: %v", file, err)
	}
	return database
}

func run(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func read[T any](t *testing.T, database *store.Store, query string, args ...any) (value T) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return value
}
