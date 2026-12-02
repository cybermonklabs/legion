package pgmigrate

import (
	"context"
	"testing"
)

// A pending statement that names an existing table with quotes, with its schema, or with both,
// is read against that table, its size and its lock holders, as the bare name is: Postgres
// resolves each spelling below to the table, and the census refuses each statement on a table
// over the limit. Only a quoted spelling reaches "Wide", and no table wide exists.
func TestCensusSizesATableNamedWithQuotesOrItsSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := renameCensusDatabase(t, ctx, `
create table big (id integer);
insert into big values (1), (2);
create table "Wide" (id integer);
insert into "Wide" values (1), (2);`)
	for _, statement := range []string{
		`delete from big`,
		`delete from "big"`,
		`delete from public.big`,
		`delete from public."big"`,
		`delete from "public"."big"`,
		`delete from "Wide"`,
		`delete from public."Wide"`,
	} {
		t.Run(statement, func(t *testing.T) {
			if _, err := conn.Exec(ctx, "begin; "+statement+"; rollback;"); err != nil {
				t.Fatalf("Postgres refuses %q, so the row proves nothing: %v", statement, err)
			}
			entry := censusWithOptions(t, ctx, conn, []string{statement}, CensusOptions{TableLimit: 1})[0]
			if len(entry.Refusals) == 0 || !sizesATableAboveTheLimit(entry) {
				t.Fatalf("the census admitted %q, which deletes every row of a table above the limit; want a size refusal (tables %+v, refusals %q)",
					statement, entry.Tables, entry.Refusals)
			}
		})
	}
}
