package pgmigrate

import (
	"context"
	"strings"
	"testing"
)

// The census follows a foreign key to its other table when a statement drops the key, drops or
// retypes a column the key holds, or drops the key's table, since Postgres then takes ACCESS
// EXCLUSIVE on that other table too. A key whose constraint, column or table an earlier statement
// of the pending migrations renamed, or which an earlier pending migration added, is still that
// key: Postgres takes the same ACCESS EXCLUSIVE on the other table, so where the list holds that
// table the census refuses the migration and names the table, whether it reads the key or fails
// closed. Each row is one census over heldFixtureSQL with asks_base held, where asks_ref's key
// asks_ref_base_id_fkey references asks_base; the drop of the key under its own name is the
// control.
func TestCensusFollowsAForeignKeyThatAPendingStatementRenamedOrAdded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := fixtureDatabase(t, ctx, "pgmigrate_held", "held-relation tests", heldFixtureSQL)
	held := HeldRelations{Relations: []HeldRelation{{Name: "asks_base", Measurement: "measured in this test: a holder in every sample"}}}
	for _, row := range []struct {
		name       string
		migrations []string
	}{
		{name: "the key dropped under its own name (control)", migrations: []string{
			"alter table asks_ref drop constraint asks_ref_base_id_fkey"}},
		{name: "the key renamed, then dropped", migrations: []string{
			"alter table asks_ref rename constraint asks_ref_base_id_fkey to asks_ref_k; alter table asks_ref drop constraint asks_ref_k"}},
		{name: "the key renamed in one pending migration and dropped in the next", migrations: []string{
			"alter table asks_ref rename constraint asks_ref_base_id_fkey to asks_ref_k",
			"alter table asks_ref drop constraint asks_ref_k"}},
		{name: "the key's column renamed, then dropped", migrations: []string{
			"alter table asks_ref rename column base_id to base; alter table asks_ref drop column base"}},
		{name: "the key's column renamed, then retyped", migrations: []string{
			"alter table asks_ref rename column base_id to base; alter table asks_ref alter column base type bigint"}},
		{name: "the key's table renamed, then dropped", migrations: []string{
			"alter table asks_ref rename to asks_ref_old; drop table asks_ref_old"}},
		{name: "a key a pending migration added, dropped in the next", migrations: []string{
			"create table asks_new_ref (id int primary key, base_id int); alter table asks_new_ref add constraint asks_new_ref_k foreign key (base_id) references asks_base (id)",
			"alter table asks_new_ref drop constraint asks_new_ref_k"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			report := heldCensus(t, ctx, conn, held, row.migrations...)
			var out strings.Builder
			report.Write(&out)
			last := report.Pending[len(report.Pending)-1].Refusals
			if !report.Refused() || !strings.Contains(strings.Join(last, "\n"), "asks_base") {
				t.Errorf("the census admits a migration on which Postgres takes ACCESS EXCLUSIVE on asks_base, which the list holds; its last migration's refusals are %q:\n%s", last, out.String())
			}
		})
	}
}
