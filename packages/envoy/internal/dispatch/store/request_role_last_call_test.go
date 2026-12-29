package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestTheLastCallOfARunStopsNoRead: the runner makes the rights of a request's two roles equal once more after its last
// file, in one transaction. A policy that a file left to that call would hold its table against every read until the end.
func TestTheLastCallOfARunStopsNoRead(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	stopped := func() (tables []string) {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if err := equalRequestRoles(t.Context(), tx); err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(t.Context(), `select distinct relation::regclass::text from pg_locks
			where pid = pg_backend_pid() and locktype = 'relation' and mode = 'AccessExclusiveLock' order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		if tables, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
		return tables
	}
	if tables := stopped(); len(tables) != 0 {
		t.Errorf("the last call stops the reads of %v: a file that opens a table to requests makes dispatch_open_role too", tables)
	}
	changeRow(t, database, `drop policy dispatch_open_role on public.pull_request_heads`)
	if tables, want := stopped(), []string{"pull_request_heads"}; !slices.Equal(tables, want) {
		t.Errorf("control: without one open policy the call stops the reads of %v, want %v", tables, want)
	}
}
