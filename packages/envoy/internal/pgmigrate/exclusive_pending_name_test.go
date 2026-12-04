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
// not the catalog holds a relation of that name, a table a truncate … cascade reaches through a
// foreign key under such a name among them; a drop or a retype of a column under a name a rename
// or an add gave, or of a table a pending statement added a foreign key from; and a drop or retype
// on a partition a pending statement detached after a pending statement added a key to its
// partitioned parent, or a drop table of that partition, whether the partition is in the catalog's
// tree (asks_gp and its partition asks_sub) or in one a pending statement created, if exists or
// not, and whether the dropped or retyped column is already in the catalog or added, since the
// census records the key on the partitioned table alone. In each of the first thirteen rows a
// statement drops or rebuilds a foreign key to asks_base, or empties asks_base through a key from
// it, and PostgreSQL 18.7, running the row's migrations in one transaction, held
// AccessExclusiveLock on asks_base after the last statement and not before it; with asks_base
// held, the census refuses the last migration as one it cannot read, naming asks_base among the
// held relations the database holds. It refuses so too two rows on which PostgreSQL 18.7 took no
// ACCESS EXCLUSIVE on asks_base: a drop table of the partition while it is still attached, which
// the census does not tell from the drop after a detach; and a drop constraint of a name the
// catalog does not hold on the table, without if exists, which Postgres refuses itself. With if
// exists, on asks_part, a table in no partition or inheritance tree, Postgres drops nothing, and
// on PostgreSQL 18.7 each of the three such rows took no lock on asks_base, a constraint the same
// migration adds after the drop under the dropped name among them, so the census admits them; and
// it admits the drop of a column no key holds under the name the catalog holds, which takes no
// lock on asks_base. Each row is one census over heldFixtureSQL.
func TestCensusFailsClosedOnANameAPendingStatementGave(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := fixtureDatabase(t, ctx, "pgmigrate_held", "held-relation tests", heldFixtureSQL)
	held := HeldRelations{Relations: []HeldRelation{{Name: "asks_base", Measurement: "measured in this test: a holder in every sample"}}}
	const tree = ", a table in a partition or inheritance tree in the catalog or one the census reads as a changed tree"
	for _, row := range []struct {
		name       string
		migrations []string
		admitted   bool
		// says, where set, is words the unread refusal holds.
		says string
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
		{name: "a truncate cascade that reaches asks_base through a table under a name a rename gave it", migrations: []string{
			"create table asks_tr_x (id int primary key); alter table asks_base add foreign key (id) references asks_tr_x (id)",
			"alter table asks_tr_x rename to asks_tr_y; create table asks_tr_z (id int primary key); alter table asks_tr_y add foreign key (id) references asks_tr_z (id); truncate asks_tr_z cascade"},
			says: `the truncate … cascade that reaches, through a foreign key, the relation "asks_tr_y", a name that a pending statement gave`},
		{name: "a key added to a partitioned table of the catalog, its partition detached, the key's copy dropped if exists", migrations: []string{
			"alter table asks_gp add constraint asks_gp_k foreign key (id) references asks_base (id)",
			"alter table asks_gp detach partition asks_sub; alter table asks_sub drop constraint if exists asks_gp_k"},
			says: `that names the constraint "asks_gp_k" of "asks_sub"` + tree},
		{name: "a column with a key added to a partitioned table of the catalog, its partition detached, the column's copy dropped if exists", migrations: []string{
			"alter table asks_gp add column b int references asks_base (id)",
			"alter table asks_gp detach partition asks_sub; alter table asks_sub drop column if exists b"},
			says: `that names the column "b" of "asks_sub"` + tree},
		{name: "a key added to a partitioned table a pending migration created, its partition detached, the key's copy dropped if exists", migrations: []string{
			"create table asks_pp (id int, b int) partition by range (id); create table asks_pc partition of asks_pp for values from (0) to (10); alter table asks_pp add constraint asks_pp_k foreign key (b) references asks_base (id)",
			"alter table asks_pp detach partition asks_pc; alter table asks_pc drop constraint if exists asks_pp_k"},
			says: `that names the constraint "asks_pp_k" of "asks_pc"` + tree},
		{name: "a column with a key added to a partitioned table a pending migration created, its partition detached, the column's copy dropped if exists", migrations: []string{
			"create table asks_pp (id int) partition by range (id); create table asks_pc partition of asks_pp for values from (0) to (10); alter table asks_pp add column b int references asks_base (id)",
			"alter table asks_pp detach partition asks_pc; alter table asks_pc drop column if exists b"},
			says: `that names the column "b" of "asks_pc"` + tree},
		{name: "a key added to a partitioned table of the catalog, its partition detached, the key's held column dropped", migrations: []string{
			"alter table asks_gp add constraint k foreign key (id) references asks_base (id); alter table asks_gp detach partition asks_sub; alter table asks_sub drop column id"},
			says: `that names the column "id" of "asks_sub"` + tree},
		{name: "a key added to a partitioned table of the catalog, its partition detached, the key's held column retyped", migrations: []string{
			"alter table asks_gp add constraint k foreign key (id) references asks_base (id); alter table asks_gp detach partition asks_sub; alter table asks_sub alter column id type bigint"},
			says: `that names the column "id" of "asks_sub"` + tree},
		{name: "a key added to a partitioned table of the catalog, its partition detached, the partition dropped", migrations: []string{
			"alter table asks_gp add constraint k foreign key (id) references asks_base (id); alter table asks_gp detach partition asks_sub; drop table asks_sub"},
			says: `the drop table that names the relation "asks_sub"` + tree},
		{name: "a key added to a partitioned table of the catalog, its partition dropped while attached", migrations: []string{
			"alter table asks_gp add constraint k foreign key (id) references asks_base (id); drop table asks_sub"},
			says: `the drop table that names the relation "asks_sub"` + tree},
		{name: "a constraint the catalog does not hold dropped without if exists", migrations: []string{
			"alter table asks_part drop constraint nope"}},
		{name: "a constraint the catalog does not hold dropped if exists", admitted: true, migrations: []string{
			"alter table asks_part drop constraint if exists nope"}},
		{name: "a column the catalog does not hold dropped if exists", admitted: true, migrations: []string{
			"alter table asks_part drop column if exists nope"}},
		{name: "a constraint the catalog does not hold dropped if exists, then added under that name", admitted: true, migrations: []string{
			"alter table asks_part drop constraint if exists nope; alter table asks_part add constraint nope check (id > 0)"}},
		{name: "a column no key holds dropped under the name the catalog holds", admitted: true, migrations: []string{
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
				t.Errorf("the census does not fail closed on a migration it cannot read every ACCESS EXCLUSIVE lock of, naming asks_base, which the list holds; its last migration's refusals are %q:\n%s", last, out.String())
			} else if !strings.Contains(last[unread], row.says) {
				t.Errorf("the census's unread refusal lacks %q:\n%s", row.says, last[unread])
			} else {
				t.Log(last[unread])
			}
		})
	}
}
