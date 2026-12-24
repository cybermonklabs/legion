package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// removedChecksStatement lists what a database holds of the read floors, the storage guard, the
// guarded parts' reads and the Legion daemons' declarations, one line each: their two tables, the
// three columns the guarded parts' reads add to doc_guarded_ranges, and every function and trigger
// whose name the storage guard's begin with.
const removedChecksStatement = `
	select 'table ' || name from unnest(array['document_read_floors', 'legion_daemon_declarations']) name
	where to_regclass('public.' || name) is not null
	union all
	select 'column doc_guarded_ranges.' || column_name from information_schema.columns
	where table_schema = 'public' and table_name = 'doc_guarded_ranges'
	  and column_name in ('read_rows', 'read_declared', 'read_at')
	union all
	select 'function ' || p.proname from pg_proc p join pg_namespace n on n.oid = p.pronamespace
	where n.nspname = 'public' and p.proname like 'dispatch\_storage\_guard%'
	union all
	select 'trigger ' || t.tgrelid::regclass::text || '.' || t.tgname from pg_trigger t
	where not t.tgisinternal and t.tgname like 'dispatch\_storage\_guard%'
	order by 1`

// The lists' release reads no read floor, guards no stored row, judges no guarded part and reads no
// daemon's declaration, so a database this tree's migrations build holds no table, column,
// trigger or function of any of them.
func TestTheMigratedDatabaseHoldsNothingOfTheRemovedChecks(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	rows, err := store.Pool.Query(context.Background(), removedChecksStatement)
	if err != nil {
		t.Fatalf("read the migrated database's catalog: %v", err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the migrated database's catalog: %v", err)
	}
	if len(left) > 0 {
		t.Errorf("the database this tree's migrations build holds %q, want nothing of the read floors, the storage guard, the guarded parts' reads or the daemons' declarations", left)
	}
}
