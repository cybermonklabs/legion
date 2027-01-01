//go:build testhooks

package accessrule

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// TestThePeopleOfHiddenProjectsAreThoseTheRuleAdmits holds the set form of the rule equal to the rule itself.
func TestThePeopleOfHiddenProjectsAreThoseTheRuleAdmits(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	changeRow := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	changeRow(`insert into projects (key, name, default_assignee) values ('SEEDB', 'the asked project', 'owner')`)
	changeRow(`insert into people (email, member_kind) values ('owner', 'restricted'), ('named', 'restricted'), ('grouped', 'full'), ('full', 'full'), ('limited', 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`)
	changeRow(`update projects set owner = 'owner' where key = 'SEEDB'`)
	changeRow(`insert into access_groups (name, owner) values ('group', 'owner')`)
	changeRow(`insert into access_group_members (group_name, person) values ('group', 'grouped')`)
	changeRow(`insert into project_access (project_key, principal_kind, principal, added_by) values
		('SEEDB', 'group', 'group', '{"kind":"user","id":"owner"}'), ('SEEDB', 'person', 'named', '{"kind":"user","id":"owner"}')`)
	for visibility, want := range map[string][]string{"private": {"grouped", "named", "owner"}, "public": {"full", "grouped", "named", "owner"}} {
		changeRow(`update projects set visibility = '` + visibility + `' where key = 'SEEDB'`)
		for form, statement := range map[string]string{
			"the set": `select person from (` + store.PeopleSeeingProjectsSQLForTest("public.", "asked") + `) seeing where person in (select email from people)`,
			"the rule": `select m.email from people m where m.email in ('owner', 'named', 'grouped', 'full', 'limited') and exists (select from asked p where ` +
				PersonSeesProjectSQL("m.email", "m.member_kind", "p") + `)`,
		} {
			rows, err := database.Pool.Query(t.Context(), `with asked as (select key, owner, visibility from public.projects where key = 'SEEDB')
				select person from (`+statement+`) seen(person) where person in ('owner', 'named', 'grouped', 'full', 'limited') order by person`)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("%s of a %s project admits %q, %v; want %q", form, visibility, got, err, want)
			}
		}
	}
}
