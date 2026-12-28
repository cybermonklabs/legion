// Package keylesstest lets a test store a row without its keys, or with other keys than its parents give it. The schema
// of this release takes such a row, and the schema of the next release refuses it. So the package is for a test of a
// suite that also runs on the schema of the next release.
package keylesstest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// DropConstraints takes the constraints on stored keys off the test's database, which leaves it as this release has it.
// They refuse a row without its keys, a document or another row in another project than its issue, and an issue that
// moves to another project. A schema without them stays as it is, and the call then locks no table.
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
