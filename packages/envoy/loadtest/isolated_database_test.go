package main

import (
	"context"
	"net/url"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func isolatedTestDatabaseURL(t *testing.T, ctx context.Context, database *store.Store) string {
	t.Helper()
	raw := os.Getenv(storetest.DatabaseURLEnv)
	if raw == "" {
		t.Fatalf("%s is unset", storetest.DatabaseURLEnv)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %s: %v", storetest.DatabaseURLEnv, err)
	}
	var dbName string
	if err := database.Pool.QueryRow(ctx, `select current_database()`).Scan(&dbName); err != nil {
		t.Fatalf("read current_database(): %v", err)
	}
	u.Path = "/" + dbName
	return u.String()
}

func missingPostgresForProbe(t *testing.T) string {
	t.Helper()
	q := url.Values{"host": {t.TempDir()}, "sslmode": {"disable"}}
	return "postgres:///dispatch?" + q.Encode()
}
