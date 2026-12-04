package pgmigrate

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// The census reads a foreign key in the catalog by the names a statement gives, as the catalog
// holds them before any pending migration applies. Where an earlier pending statement gave a name,
// the object a later statement reaches under it is not the one the catalog holds under it, so the
// census fails closed: a lock of a relation under a name a rename or a set schema gave, whether or
// not the catalog holds a relation of that name; and a drop or a retype of a column under a name a
// rename or an add gave, or of a table a pending statement added a foreign key from. In each row
// the statement drops a foreign key to asks_base, and PostgreSQL 18.7, running the row's
// migrations in one transaction, held AccessExclusiveLock on asks_base after the last statement
// and none before it. With asks_base held, the census refuses the last migration as one it cannot
// read, naming asks_base among the held relations the database holds. The control drops a column
// no key holds under the name the catalog holds: Postgres takes no lock on asks_base, and the
// census admits it. Each row is one census over heldFixtureSQL.
func TestCensusFailsClosedOnANameAPendingStatementGave(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := fixtureDatabase(t, ctx, "pgmigrate_held", "held-relation tests", heldFixtureSQL)
	held := HeldRelations{Relations: []HeldRelation{{Name: "asks_base", Measurement: "measured in this test: a holder in every sample"}}}
	for _, row := range []struct {
		name       string
		migrations []string
		admitted   bool
	}{
		{name: "a table dropped under a name a swap of names gave it, which the catalog holds for another table", migrations: []string{
			"alter table asks_ref rename to asks_ref_old; alter table asks_part rename to asks_ref; alter table asks_ref_old rename to asks_part",
			"drop table asks_part"}},
		{name: "a table dropped under the schema a set schema moved it to", migrations: []string{
			"create schema asks_moved; alter table asks_ref set schema asks_moved; drop table asks_moved.asks_ref"}},
		{name: "a column renamed away, added again with a key to asks_base, then dropped", migrations: []string{
			"alter table asks_ref rename column id to id_old; alter table asks_ref add column id int references asks_base (id); alter table asks_ref drop column id"}},
		{name: "a column renamed away, the key's column renamed to its name, then dropped", migrations: []string{
			"alter table asks_ref rename column id to id_old; alter table asks_ref rename column base_id to id; alter table asks_ref drop column id"}},
		{name: "a column the catalog holds, given an unnamed key to asks_base, then dropped", migrations: []string{
			"alter table asks_ref add foreign key (id) references asks_base (id); alter table asks_ref drop column id"}},
		{name: "a column no key holds dropped under the name the catalog holds (control)", admitted: true, migrations: []string{
			"alter table asks_ref drop column id"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			report := heldCensus(t, ctx, conn, held, row.migrations...)
			var out strings.Builder
			report.Write(&out)
			last := report.Pending[len(report.Pending)-1].Refusals
			if row.admitted {
				if len(last) > 0 {
					t.Errorf("the census refuses a migration that takes no ACCESS EXCLUSIVE on asks_base: %q:\n%s", last, out.String())
				}
				return
			}
			unread := slices.IndexFunc(last, func(r string) bool { return strings.HasPrefix(r, "the census cannot read which relations ") })
			if unread < 0 || !strings.Contains(last[unread], "the database holds asks_base,") {
				t.Errorf("the census does not fail closed on a migration on which Postgres takes ACCESS EXCLUSIVE on asks_base, which the list holds; its last migration's refusals are %q:\n%s", last, out.String())
			}
		})
	}
}
