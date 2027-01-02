//go:build testhooks

package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

var agentTables = []struct{ name, agent string }{{"agent_sessions", "id"}, {"session_owners", "session_id"}, {"session_titles", "session_id"}}

// seedAgents stores agents of one full member, dave, and of two limited ones, erin and frank, each with a row in each
// table. SEEDB is private. An agent's name says what places it there, or what makes it somebody's.
func seedAgents(t *testing.T, database *Store) []string {
	t.Helper()
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	changeRow(t, database, `insert into session_projects_filled default values on conflict do nothing`)
	changeRow(t, database, `insert into agent_sessions (id, person, project_key, placed_by_broker, target_project_keys) values
		('belongs', 'dave', 'SEEDB', true, '{}'), ('listed', 'dave', null, false, '{SEEDB}'), ('wrote', 'dave', 'SEEDA', true, '{}'), ('reached', 'dave', null, false, '{}'),
		('open', 'dave', 'SEEDA', true, '{SEEDA}'), ('nowhere', 'dave', null, false, '{}'),
		('erin-open', 'erin', 'SEEDA', true, '{SEEDA}'), ('erin-nowhere', 'erin', null, false, '{}'),
		('erin-belongs', 'erin', 'SEEDB', true, '{}'), ('erin-listed', 'erin', 'SEEDA', true, '{SEEDA,SEEDB}'), ('erin-wrote', 'erin', null, false, '{}'), ('erin-reached', 'erin', null, false, '{}'),
		('erin-by-tie', null, null, false, '{}'), ('erin-before-dave', null, null, false, '{}'), ('erin-after-dave', null, null, false, '{}'), ('erin-with-dave', null, null, false, '{}'),
		('erin-tie-wrote', null, null, false, '{}'), ('frank-open', 'frank', null, false, '{}')`)
	changeRow(t, database, `insert into session_projects (session_id, project_key) values ('wrote', 'SEEDB'), ('wrote', 'SEEDA'), ('erin-wrote', 'SEEDB'), ('erin-tie-wrote', 'SEEDB'), ('erin-open', 'SEEDA')`)
	changeRow(t, database, `insert into session_reached_projects (session_id, project_key) values ('reached', 'SEEDB'), ('erin-reached', 'SEEDB')`)
	changeRow(t, database, `insert into session_owners (session_id, login, first_at) values
		('erin-by-tie', 'erin', now()), ('erin-tie-wrote', 'erin', now()),
		('erin-before-dave', 'erin', now() - interval '1 hour'), ('erin-before-dave', 'dave', now()),
		('erin-after-dave', 'dave', now() - interval '1 hour'), ('erin-after-dave', 'erin', now()),
		('erin-with-dave', 'erin', now()), ('erin-with-dave', 'dave', now())`)
	changeRow(t, database, `insert into session_owners (session_id, login) select id, person from agent_sessions where person is not null`)
	changeRow(t, database, `insert into session_titles (session_id, title, titled_at) select id, 'the title of ' || id, now() from agent_sessions`)
	return readNames(t, database.Pool, `select id from agent_sessions order by id`)
}

// TestARequestReadsTheRowsOfTheAgentsThatItIsShown: each of the three tables about agents gives a request the rows of an
// agent exactly where dispatch_session_hidden does not hide that agent from it.
func TestARequestReadsTheRowsOfTheAgentsThatItIsShown(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	agents := seedAgents(t, database)
	everyone := agents
	outside := []string{"erin-after-dave", "erin-before-dave", "erin-by-tie", "erin-nowhere", "erin-open", "erin-with-dave", "frank-open", "nowhere", "open"}
	ofErin := []string{"erin-after-dave", "erin-by-tie", "erin-nowhere", "erin-open"}
	for _, reader := range []struct {
		name   string
		viewer Viewer
		seen   []string
	}{
		{"a full member of every project", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, everyone},
		{"a full member outside the private project", Viewer{Sees: []string{"SEEDA"}, Person: "carol", Open: true}, outside},
		{"an agent of that member, which worked in it", Viewer{Sees: []string{"SEEDA"}, Person: "carol", Session: "wrote", Open: true}, sorted(append(slices.Clone(outside), "wrote"))},
		{"a limited person", Viewer{Sees: []string{"SEEDA"}, Person: "erin"}, ofErin},
		{"an agent of theirs, which worked in the private project", Viewer{Sees: []string{"SEEDA"}, Person: "erin", Session: "erin-wrote"}, sorted(append(slices.Clone(ofErin), "erin-wrote"))},
		{"a limited person who sees no project", Viewer{Person: "erin"}, ofErin},
		{"a limited person of the private project", Viewer{Sees: []string{"SEEDB"}, Person: "erin"},
			sorted(append(slices.Clone(ofErin), "erin-belongs", "erin-listed", "erin-reached", "erin-tie-wrote", "erin-wrote"))},
		{"a limited person without an agent", Viewer{Sees: []string{"SEEDA"}, Person: "grace"}, nil},
	} {
		t.Run(reader.name, func(t *testing.T) { requireAgentRows(t, database, reader.viewer, agents, reader.seen) })
	}

	t.Run("while it is unknown where agents wrote", func(t *testing.T) {
		changeRow(t, database, `delete from session_projects_filled`)
		requireAgentRows(t, database, Viewer{Sees: []string{"SEEDA"}, Person: "erin", Session: "erin-open"}, agents, []string{"erin-open"})
		requireAgentRows(t, database, Viewer{Sees: []string{"SEEDA"}, Person: "carol", Open: true}, agents, outside)
	})
	t.Run("while every project is public", func(t *testing.T) {
		changeRow(t, database, `update projects set visibility = 'public'`)
		requireAgentRows(t, database, Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "carol", Open: true}, agents, everyone)
		requireAgentRows(t, database, Viewer{Sees: []string{"SEEDA"}, Person: "erin"}, agents,
			sorted(append(slices.Clone(ofErin), "erin-belongs", "erin-listed", "erin-reached", "erin-tie-wrote", "erin-wrote")))
	})
}

func sorted(names []string) []string {
	slices.Sort(names)
	return names
}

func requireAgentRows(t *testing.T, database *Store, viewer Viewer, agents, seen []string) {
	t.Helper()
	readAsTextSearcher(t, database, viewer, func(tx pgx.Tx) {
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
		if got := read(`select id from unnest($1::text[]) id where not public.dispatch_session_hidden(id, null) order by id`, agents); !slices.Equal(got, seen) {
			t.Errorf("dispatch_session_hidden shows the agents %q, want %q", got, seen)
		}
		if got := read(`select hidden::text from public.dispatch_agents_hidden() hidden`); !viewer.Open && len(got) != 0 {
			t.Errorf("dispatch_agents_hidden tells a limited person of %d agents, want none", len(got))
		}
		for _, table := range agentTables {
			if got := read(`select distinct ` + table.agent + ` from public.` + table.name + ` order by 1`); !slices.Equal(got, seen) {
				t.Errorf("%s shows the agents %q, want %q", table.name, got, seen)
			}
		}
	})
}

// TestAMarkIsForItsPersonAlone: a person reads and writes their own marks on any agent, also on one that is hidden from
// them, and no other person's. A row of user_threads about a thread stays with the project of the thread.
func TestAMarkIsForItsPersonAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedAgents(t, database)
	changeRow(t, database, `insert into user_agents (login, session_id, pinned_at) values ('carol', 'wrote', now()), ('carol', 'open', now()), ('erin', 'open', now()), ('dave', 'open', now())`)
	const thread = `insert into user_threads (login, thread_id, kind, project_key, agent_session_id, read_through) values `
	changeRow(t, database, thread+`
		('carol', '00000000-0000-4000-8000-000000000001', 'comment', null, 'wrote', now()), ('erin', '00000000-0000-4000-8000-000000000002', 'comment', null, 'open', now()),
		('dave', '00000000-0000-4000-8000-000000000003', 'comment', 'SEEDA', null, now()), ('dave', '00000000-0000-4000-8000-000000000004', 'comment', 'SEEDB', null, now())`)
	for _, reader := range []struct {
		name          string
		viewer        Viewer
		marks, thread []string
	}{
		{"a full member", Viewer{Sees: []string{"SEEDA"}, Person: "carol", Open: true}, []string{"carol open", "carol wrote"}, []string{"carol wrote", "dave SEEDA"}},
		{"a limited person", Viewer{Sees: []string{"SEEDA"}, Person: "erin"}, []string{"erin open"}, []string{"dave SEEDA", "erin open"}},
		{"a request of no person", Viewer{Sees: []string{"SEEDA"}, Open: true}, nil, []string{"dave SEEDA"}},
	} {
		t.Run(reader.name, func(t *testing.T) {
			readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
				for statement, want := range map[string][]string{
					`select login || ' ' || session_id from user_agents order by 1`:                               reader.marks,
					`select login || ' ' || coalesce(agent_session_id, project_key) from user_threads order by 1`: reader.thread,
				} {
					rows, err := tx.Query(t.Context(), statement)
					if err != nil {
						t.Fatal(err)
					}
					got, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(got, want) {
						t.Errorf("%s gives %q, want %q", statement, got, want)
					}
				}
				for _, statement := range []string{
					`insert into user_agents (login, session_id, pinned_at) values ($1, 'belongs', now())`,
					`insert into user_threads (login, thread_id, kind, agent_session_id, read_through) values ($1, '00000000-0000-4000-8000-000000000005', 'comment', 'belongs', now())`,
				} {
					for _, login := range []string{"carol", "erin"} {
						write, err := tx.Begin(t.Context())
						if err != nil {
							t.Fatal(err)
						}
						_, err = write.Exec(t.Context(), statement, login)
						if own := login == reader.viewer.Person; own && err != nil || !own && !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
							t.Errorf("%s for %s: %v, want it taken for the reader alone", statement, login, err)
						}
						if err := write.Rollback(t.Context()); err != nil {
							t.Fatal(err)
						}
					}
				}
			})
		})
	}
}
