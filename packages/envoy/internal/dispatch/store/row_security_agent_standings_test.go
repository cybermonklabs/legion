package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

// TestAnAgentStandsByTheProjectThatDispatchStoresForIt: the function says of each asked agent whether its stored project
// is hidden from the reader. An agent without a row has no title where any project is hidden, and the function says nothing
// of one whose uses hide nothing. The table alone shows an outsider neither a hidden agent nor one without a row, so it
// cannot tell them apart. In the same way a hidden project is told from a name that no project has.
func TestAnAgentStandsByTheProjectThatDispatchStoresForIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, person, used_without_list_by)
		values ('agent-of-seeda', 'SEEDA', true, 'dave', null), ('agent-of-seedb', 'SEEDB', true, 'dave', null), ('agent-nowhere', null, false, 'dave', '{}')`)
	for _, reader := range []struct {
		name             string
		viewer           Viewer
		agents, projects []string
		table            []string
	}{
		{"a full member who sees every project", Viewer{Sees: readNames(t, database.Pool, `select key from projects`), Person: "dave", Open: true},
			[]string{"agent-of-seeda " + AgentPlaced, "agent-of-seedb " + AgentPlaced}, nil, []string{"agent-nowhere", "agent-of-seeda", "agent-of-seedb"}},
		{"a full member outside it", Viewer{Sees: []string{"SEEDA"}, Person: "erin", Open: true},
			[]string{"agent-of-seeda " + AgentPlaced, "agent-of-seedb " + AgentHidden, "agent-without-a-row " + AgentUntitled}, []string{"SEEDB"}, []string{"agent-nowhere", "agent-of-seeda"}},
		{"a limited member", Viewer{Sees: []string{"SEEDA"}, Person: "erin"},
			[]string{"agent-of-seeda " + AgentPlaced, "agent-of-seedb " + AgentHidden, "agent-without-a-row " + AgentUntitled}, []string{"SEEDB"}, []string{"agent-of-seeda"}},
	} {
		t.Run(reader.name, func(t *testing.T) {
			readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
				read := func(statement string, arguments ...any) []string {
					t.Helper()
					rows, err := tx.Query(t.Context(), statement, arguments...)
					if err != nil {
						t.Fatal(err)
					}
					got, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						t.Fatal(err)
					}
					return got
				}
				agents := []string{"agent-of-seeda", "agent-of-seedb", "agent-nowhere", "agent-without-a-row"}
				if got := read(`select id || ' ' || standing from public.dispatch_agent_standings($1, array['dave', null, 'dave', null]) order by id`, agents); !slices.Equal(got, reader.agents) {
					t.Errorf("the agents stand as %q, want %q", got, reader.agents)
				}
				if got := read(`select id from public.agent_sessions where id = any($1) order by id`, agents); !slices.Equal(got, reader.table) {
					t.Errorf("the table shows the agents %q, want %q", got, reader.table)
				}
				if got := read(`select key from public.dispatch_hidden_projects($1) order by key`, []string{"SEEDA", "SEEDB", "NOPROJECT"}); !slices.Equal(got, reader.projects) {
					t.Errorf("the hidden projects are %q, want %q", got, reader.projects)
				}
			})
		})
	}
}

func TestOnlyARequestAndTheOwnerRunTheAgentStandingFunctions(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, function := range []string{"public.dispatch_agent_standings(text[], text[])", "public.dispatch_hidden_projects(text[])"} {
		var definer, pinned, limited bool
		var grantees []string
		if err := database.Pool.QueryRow(t.Context(), `select p.prosecdef,
			coalesce(p.proconfig = array['search_path=pg_catalog, public, pg_temp'], false),
			has_function_privilege($2::name, p.oid, 'EXECUTE'),
			array(select distinct case when granted.grantee = 0 then 'PUBLIC' else granted.grantee::regrole::text end
				from aclexplode(p.proacl) granted where granted.grantee <> p.proowner order by 1)
			from pg_catalog.pg_proc p where p.oid = $1::text::regprocedure`, function, LimitedReaderRole).
			Scan(&definer, &pinned, &limited, &grantees); err != nil {
			t.Fatal(err)
		}
		if !definer || !pinned || limited || !slices.Equal(grantees, []string{RequestRole, OpenRole}) {
			t.Errorf("%s: owner-run %t, pinned %t, read login %t, granted to %v; want true, true, false and the two request roles alone", function, definer, pinned, limited, grantees)
		}
	}
}

func TestAgentStandingMigrationMatchesItsGenerator(t *testing.T) {
	matchContentMigration(t, "migrations/20261229080522_agent_standings.up.sql", RowSecurityAgentStandingsSQL())
	matchContentMigration(t, "migrations/20261229080522_agent_standings.down.sql", RowSecurityAgentStandingsDownSQL())
}

// TestThePeopleOfHiddenProjectsAreThoseTheRuleAdmits holds the set form of the rule equal to the rule itself.
func TestThePeopleOfHiddenProjectsAreThoseTheRuleAdmits(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into people (email, member_kind) values ('owner', 'restricted'), ('named', 'restricted'), ('grouped', 'full'), ('full', 'full'), ('limited', 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`)
	changeRow(t, database, `update projects set owner = 'owner' where key = 'SEEDB'`)
	changeRow(t, database, `insert into access_groups (name, owner) values ('group', 'owner')`)
	changeRow(t, database, `insert into access_group_members (group_name, person) values ('group', 'grouped')`)
	changeRow(t, database, `insert into project_access (project_key, principal_kind, principal, added_by) values
		('SEEDB', 'group', 'group', '{"kind":"user","id":"owner"}'), ('SEEDB', 'person', 'named', '{"kind":"user","id":"owner"}')`)
	for visibility, want := range map[string][]string{"private": {"grouped", "named", "owner"}, "public": {"full", "grouped", "named", "owner"}} {
		changeRow(t, database, `update projects set visibility = '`+visibility+`' where key = 'SEEDB'`)
		for form, statement := range map[string]string{
			"the set": `select person from (` + accessrule.PeopleSeeingProjectsSQLIn("public.", "asked") + `) seeing where person in (select email from people)`,
			"the rule": `select m.email from people m where m.email in ('owner', 'named', 'grouped', 'full', 'limited') and exists (select from asked p where ` +
				accessrule.PersonSeesProjectSQL("m.email", "m.member_kind", "p") + `)`,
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
