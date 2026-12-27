// Package keylesstest gives a test a database that can hold what the constraints on stored keys refuse.
package keylesstest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// DropConstraints leaves the test's database as the release before the constraints on stored keys had it. They refuse
// a row without its keys and an issue that moves to another project. A test needs a database without them to store
// such a row, or to move an issue and see its keys follow.
func DropConstraints(t testing.TB, database interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}) {
	t.Helper()
	if _, err := database.Exec(t.Context(), `do $$
declare held record;
begin
  for held in select conrelid::regclass as relation, conname from pg_constraint
    where connamespace = 'public'::regnamespace and conislocal and conparentid = 0
      and (conname like '%\_row\_security\_key\_check' or conname like '%\_row\_security\_fkey')
    order by coninhcount loop
    execute format('alter table %s drop constraint %I', held.relation, held.conname);
  end loop;
end $$`); err != nil {
		t.Fatalf("drop the constraints on stored keys: %v", err)
	}
}
