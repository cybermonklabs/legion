package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TracedTestStoreForTest is a second store on database's own database whose pool sends each
// statement through tracer, for a test of package store_test that reads what a call sent. This
// package's TestMain is not storetest's, so its tests cannot open a store through storetest.
func TracedTestStoreForTest(t *testing.T, database *Store, tracer pgx.QueryTracer) *Store {
	t.Helper()
	return storeWithPool(t, database.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = tracer
	})
}
