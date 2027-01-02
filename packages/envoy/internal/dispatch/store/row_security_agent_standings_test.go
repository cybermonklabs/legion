//go:build testhooks

package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestAnAgentStandsByTheProjectThatDispatchStoresForIt: the function says of each asked agent whether its stored project
// is hidden from the reader. An agent without a row has no title where any project is hidden, and the function says nothing
// of one whose uses hide nothing. The table alone shows an outsider neither a hidden agent nor one without a row, so it
// cannot tell them apart. To a limited member it shows no agent of somebody else. In the same way a hidden project is told from a name that no project has.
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
			[]string{"agent-of-seeda " + AgentPlaced, "agent-of-seedb " + AgentHidden, "agent-without-a-row " + AgentUntitled}, []string{"SEEDB"}, nil},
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
