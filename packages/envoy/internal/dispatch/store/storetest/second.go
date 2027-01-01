package storetest

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func SecondProcess(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	return Reopened(t, database, func(*pgxpool.Config) {})
}

func TracedStore(t testing.TB, database *store.Store, tracer pgx.QueryTracer) *store.Store {
	t.Helper()
	traced := &store.Store{Pool: Traced(t, database.Pool, tracer, nil)}
	traced.FileSearch = database.FileSearch
	return withTestDeadline(t, traced)
}
