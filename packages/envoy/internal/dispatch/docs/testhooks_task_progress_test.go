package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// workerHolds is how many transactions the worker's connections (workerApplication) hold open on
// database now, and how many advisory locks they hold there.
func workerHolds(t *testing.T, database *store.Store) (transactions, advisoryLocks int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from pg_stat_activity
		        where datname = current_database() and application_name = $1 and xact_start is not null),
		       (select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
		        where l.database = (select oid from pg_database where datname = current_database())
		          and a.application_name = $1 and l.locktype = 'advisory')
	`, workerApplication).Scan(&transactions, &advisoryLocks); err != nil {
		t.Fatalf("read what the worker holds: %v", err)
	}
	return transactions, advisoryLocks
}
