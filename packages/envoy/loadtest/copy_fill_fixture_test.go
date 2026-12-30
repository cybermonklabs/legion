package main

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func fillCompatibilityServers(t *testing.T) []string {
	t.Helper()
	fixtures, err := filepath.Glob(filepath.Join("testdata", "fillcompat", "*", "database.sql.gz"))
	if err != nil || len(fixtures) == 0 {
		t.Fatalf("find target fixtures: %v, %v", fixtures, err)
	}
	servers := make([]string, 0, len(fixtures))
	for _, file := range fixtures {
		servers = append(servers, filepath.Base(filepath.Dir(file)))
	}
	return servers
}

func openFillCompatibilityDatabase(t *testing.T, commit string) *store.Store {
	t.Helper()
	admin := os.Getenv("LEGION_TEST_PG_DSN")
	if admin == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required")
	}
	dsn := testdb.DatabaseOn(t, admin, "", "fillcompat_test")
	file, err := os.Open(filepath.Join("testdata", "fillcompat", commit, "database.sql.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	sql, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Pool.Close)
	if _, err := database.Pool.Exec(t.Context(), string(sql), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("restore target %s own migrated fixture: %v", commit, err)
	}
	return database
}
