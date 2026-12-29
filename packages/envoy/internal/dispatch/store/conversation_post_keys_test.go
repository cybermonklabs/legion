package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestAPostOnAConversationsFileIsReadAsItsFile reads an ask and a comment on a file of a hidden agent's conversation, a row that
// takes its project from the ask, and the kept version of each text, which names no project. Whoever reads the file reads them,
// and nobody else does.
func TestAPostOnAConversationsFileIsReadAsItsFile(t *testing.T) {
	t.Parallel()
	const (
		file    = "9b000000-0000-4000-8000-000000000001"
		ask     = "9b000000-0000-4000-8000-000000000002"
		comment = "9b000000-0000-4000-8000-000000000003"
		agent   = `{"kind": "session", "id": "hidden-agent", "project": "HIDDEN"}`
	)
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values
		('SEEN', 'Seen', 'carol', 'public'), ('HIDDEN', 'Hidden', 'dave', 'private')`)
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys)
		values ('hidden-agent', 'HIDDEN', true, 'dave', '{HIDDEN}')`)
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'hidden-agent', 'notes', 'notes.md', 'doc', $2)`, file, agent)
	changeRow(t, database, `insert into asks (id, artifact_id, question, author) values ($1, $2, 'Where does the okapi sleep?', $3)`, ask, file, agent)
	changeRow(t, database, `insert into comments (id, artifact_id, body, author) values ($1, $2, 'The okapi sleeps standing.', $3)`, comment, file, agent)
	changeRow(t, database, `insert into ask_followers (ask_id, session_id) values ($1, 'hidden-agent')`, ask)
	for index, version := range []struct{ kind, id string }{{"ask", ask}, {"comment", comment}} {
		changeRow(t, database, `insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
			values ($1, $2, '', $3, 1, now(), 'okapi', 'event', to_tsvector('english', 'okapi'))`, version.kind, version.id, index+1)
	}
	requireRowSecurityExpectedKeys(t, database, []string{"artifacts", "ask_followers", "asks", "comments", "search_text_versions"})

	places := map[string]string{
		"the file":                        `select count(*) from artifacts where id = '` + file + `'`,
		"the ask":                         `select count(*) from asks where id = '` + ask + `'`,
		"the follower of the ask":         `select count(*) from ask_followers where ask_id = '` + ask + `'`,
		"the comment":                     `select count(*) from comments where id = '` + comment + `'`,
		"the kept version of the ask":     `select count(*) from search_text_versions where kind = 'ask' and id = '` + ask + `'`,
		"the kept version of the comment": `select count(*) from search_text_versions where kind = 'comment' and id = '` + comment + `'`,
		"the search of the kept ask": `select count(*) from public.dispatch_text_version_search_keys(to_tsquery('english', 'okapi'), null, null)
			where kind = 'ask' and id = '` + ask + `'`,
		"the search of the kept comment": `select count(*) from public.dispatch_text_version_search_keys(to_tsquery('english', 'okapi'), null, null)
			where kind = 'comment' and id = '` + comment + `'`,
	}
	for _, reader := range []struct {
		name   string
		viewer Viewer
		reads  int
	}{
		{"the file's session", Viewer{Session: "hidden-agent", Sees: []string{"HIDDEN"}}, 1},
		{"the session's person", Viewer{Person: "dave", Open: true, Sees: []string{"HIDDEN", "SEEN"}}, 1},
		{"a full member outside", Viewer{Person: "erin", Open: true, Sees: []string{"SEEN"}}, 0},
		{"a limited member", Viewer{Person: "carol", Sees: []string{"SEEN"}}, 0},
	} {
		readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
			for place, query := range places {
				var rows int
				if err := tx.QueryRow(t.Context(), query).Scan(&rows); err != nil {
					t.Fatalf("read %s as %s: %v", place, reader.name, err)
				}
				if rows != reader.reads {
					t.Errorf("%s reads %d rows of %s, want %d", reader.name, rows, place, reader.reads)
				}
			}
		})
	}
}
