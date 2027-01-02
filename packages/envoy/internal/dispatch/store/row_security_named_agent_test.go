//go:build testhooks

package store

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestTheKeysOfASessionLeaveOutAnEntryThatHidesItsWriter: every row is of a public project, and what differs is the actor
// that wrote it. Each function that finds rows by a session's id gives a reader only those whose actor names them that
// session.
func TestTheKeysOfASessionLeaveOutAnEntryThatHidesItsWriter(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	changeRow(t, database, `insert into agent_sessions (id, project_key) values ('placed', 'SEEDA'), ('hidden', 'SEEDB')`)
	entries := []struct{ label, session, actor string }{
		{"open", "placed", `{"project":"SEEDA"}`},
		{"no project", "placed", `{}`},
		{"hidden project", "placed", `{"project":"SEEDB"}`},
		{"through a hidden agent", "placed", `{"act":{"session":"hidden"}}`},
		{"through the daemon of the hidden project", "placed", `{"act":{"session":"legion-daemon:SEEDB"}}`},
		{"a project that nobody made", "placed", `{"project":"NOPE"}`},
		{"a hidden agent", "hidden", `{}`},
		{"a hidden agent with an open credential", "hidden", `{"project":"SEEDA"}`},
		{"no stored row", "unstored", `{}`},
		{"no stored row, of dave", "unstored", `{"owner":" Dave "}`},
	}
	outside := []string{"open", "no project", "a project that nobody made", "no stored row", "no stored row, of dave"}
	limited := []string{"open", "no project", "a project that nobody made"}
	every := make([]string, len(entries))
	for index, entry := range entries {
		every[index] = entry.label
	}
	readers := []struct {
		name   string
		viewer Viewer
		want   []string
	}{
		{"a member of the hidden project", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "carol", Open: true}, every},
		{"a full member outside it", Viewer{Sees: []string{"SEEDA"}, Person: "carol", Open: true}, outside},
		{"a limited member", Viewer{Sees: []string{"SEEDA"}, Person: "carol"}, limited},
		{"a limited member who owns the unstored agent", Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, append(slices.Clone(limited), "no stored row, of dave")},
		{"the session itself", Viewer{Sees: []string{"SEEDA"}, Person: "carol", Session: "placed", Open: true}, append(slices.Clone(outside), every[2:5]...)},
	}

	reads := map[string]func(entry int) string{}
	events, asks := make([]int64, len(entries)), make([]string, len(entries))
	for index, entry := range entries {
		written := eventKeyFamilyOf(t, "dispatch_session_write_event_keys").write(t, database, []string{entry.session},
			strings.Replace(eventSeenByAll, `'{"project":"SEEDA"}'`, "'"+entry.actor+"'", 1))
		events[index] = written[0]
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), "set local session_replication_role = replica"); err != nil {
				return err
			}
			return tx.QueryRow(t.Context(), `insert into asks (issue_key, project_key, author, question)
				values ('KEYCASE-1', 'SEEDA', jsonb_build_object('kind', 'session', 'id', $1::text) || $2::jsonb, $3) returning id::text`,
				entry.session, entry.actor, entry.label).Scan(&asks[index])
		}); err != nil {
			t.Fatal(err)
		}
	}
	reads["dispatch_session_write_event_keys"] = func(entry int) string {
		return `select exists (select from public.dispatch_session_write_event_keys('KEYCASE-1', '` + entries[entry].session + `', 0, 100) found
			where found.id = ` + strconv.FormatInt(events[entry], 10) + `)`
	}
	reads["dispatch_session_ask_keys"] = func(entry int) string {
		return `select exists (select from public.dispatch_session_ask_keys(array['` + entries[entry].session + `']) found where found.id = '` + asks[entry] + `')`
	}
	for function, statement := range reads {
		for _, reader := range readers {
			t.Run(function+"/"+reader.name, func(t *testing.T) {
				readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
					for index, entry := range entries {
						var found bool
						if err := tx.QueryRow(t.Context(), statement(index)).Scan(&found); err != nil {
							t.Fatal(err)
						}
						if want := slices.Contains(reader.want, entry.label); found != want {
							t.Errorf("the entry %q is found by its session: %t, want %t", entry.label, found, want)
						}
					}
				})
			})
		}
	}
}

// TestTheLastEventOfASessionIsTheNewestThatNamesIt: the newest event of a session hides its writer from a reader outside
// the private project, who gets the one before it.
func TestTheLastEventOfASessionIsTheNewestThatNamesIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	sessions := eventKeyFamilyOf(t, "dispatch_session_last_event_keys")
	hiddenly := strings.Replace(eventSeenByAll, `"project":"SEEDA"`, `"project":"SEEDB"`, 1)
	open := sessions.write(t, database, []string{"worker"}, eventSeenByAll+", created_at = '2026-12-01T10:00:00Z'")
	hidden := sessions.write(t, database, []string{"worker", "secret"}, hiddenly+", created_at = '2026-12-01T11:00:00Z'")
	for _, reader := range []struct {
		name   string
		viewer Viewer
		want   []int64
	}{
		{"a full member outside the private project", Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, open},
		{"a limited member", Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, open},
		{"a member of it", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, hidden},
		{"the session itself", Viewer{Sees: []string{"SEEDA"}, Person: "dave", Session: "worker", Open: true}, hidden[:1]},
	} {
		readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
			if got := readEventIDs(t, tx, sessions.of("array['worker', 'secret']::text[]")); !slices.Equal(got, reader.want) {
				t.Errorf("%s: the sessions' last events are %v, want %v", reader.name, got, reader.want)
			}
		})
	}
}

// TestAnAgentWithoutAProjectIsFoundByWhoSeesNoProject: the reader sees no project at all, and what the two agents wrote is
// of no project, so its row is read. One agent has no project, and the other one's is private.
func TestAnAgentWithoutAProjectIsFoundByWhoSeesNoProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	changeRow(t, database, `insert into agent_sessions (id, project_key) values ('unplaced', null), ('hidden', 'SEEDB')`)
	const ofCarol = `owner = 'person:carol', parties = '{person:carol}', target_project_keys = '{}', target_owner_required = false, target_parties = '{}'`
	agents := []string{"unplaced", "hidden"}
	events := eventKeyFamilyOf(t, "dispatch_session_write_event_keys").write(t, database, agents, "subject_project = null, "+ofCarol+`, actor = actor || '{"owner":"carol"}'`)
	asks, comments := make([]string, len(agents)), make([]string, len(agents))
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), "set local session_replication_role = replica"); err != nil {
			return err
		}
		for index, agent := range agents {
			const author = `jsonb_build_object('kind', 'session', 'id', $1::text, 'owner', 'carol')`
			if err := tx.QueryRow(t.Context(), `insert into asks (issue_key, author, question) values ('KEYCASE-1', `+author+`, 'Who sees it?') returning id::text`, agent).Scan(&asks[index]); err != nil {
				return err
			}
			if err := tx.QueryRow(t.Context(), `insert into comments (issue_key, author, body) values ('KEYCASE-1', `+author+`, 'A word') returning id::text`, agent).Scan(&comments[index]); err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), `insert into search_items (kind, id, author, written_at, node_kind, node_id, text, search)
				values ('comment', $2::text, `+author+`, now(), 'comment', $2::text, 'A word', to_tsvector('english', 'A word'))`, agent, comments[index]); err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), "update search_items set subject_project = null, "+ofCarol+" where id = $1", comments[index]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reads := map[string]func(index int) string{
		"dispatch_session_write_event_keys": func(index int) string {
			return `public.dispatch_session_write_event_keys('KEYCASE-1', '` + agents[index] + `', 0, 100) found where found.id = ` + strconv.FormatInt(events[index], 10)
		},
		"dispatch_session_last_event_keys": func(index int) string {
			return `public.dispatch_session_last_event_keys(array['` + agents[index] + `']) found where found.id = ` + strconv.FormatInt(events[index], 10)
		},
		"dispatch_session_ask_keys": func(index int) string {
			return `public.dispatch_session_ask_keys(array['` + agents[index] + `']) found where found.id = '` + asks[index] + `'`
		},
		"dispatch_search_items": func(index int) string {
			return `public.dispatch_search_items('keyed', '', '', null, null, null, '` + agents[index] + `', null, null, '', 10, null, array['` + comments[index] + `'], null) found`
		},
	}
	for function, read := range reads {
		for name, viewer := range map[string]Viewer{
			"a full member":                         {Person: "carol", Open: true},
			"a limited member who owns both agents": {Person: "carol"},
		} {
			t.Run(function+"/"+name, func(t *testing.T) {
				readAsTextSearcher(t, database, viewer, func(tx pgx.Tx) {
					for index, agent := range agents {
						var found bool
						if err := tx.QueryRow(t.Context(), "select exists (select from "+read(index)+")").Scan(&found); err != nil {
							t.Fatal(err)
						}
						// Full members alone read a question of no project.
						if want := agent == "unplaced" && (viewer.Open || function != "dispatch_session_ask_keys"); found != want {
							t.Errorf("the entry of the agent %q is found: %t, want %t", agent, found, want)
						}
					}
				})
			})
		}
	}
}

// TestTheSearchByAuthorHoldsTheRuleOfANamedAgent: the function that finds what a search returns stands in a migration
// written by hand, and its condition on the author has to be the one of the generated functions, for the owner too.
func TestTheSearchByAuthorHoldsTheRuleOfANamedAgent(t *testing.T) {
	const path = "migrations/20261229080406_search_items_candidates.up.sql"
	text, err := migrationFiles.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "and ($6 = '' or s.author->>'id' = $6 and (" + ownerAgentRuleSQL("s.author", "$6") + "))"; !strings.Contains(string(text), want) {
		t.Errorf("%s does not hold the condition on the author:\n%s", path, want)
	}
}
