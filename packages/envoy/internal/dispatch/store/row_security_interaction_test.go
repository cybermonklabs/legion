package store

import (
	"strings"
	"testing"
)

const (
	askedQuestion = "7b000000-0000-4000-8000-000000000001"
	asksOfAgent   = `insert into going_requests (id, author, project, words, ends_at)
		values ('<id>', '{"kind":"session","id":"asking"}', '', 'why is PRIV-7 late?', now());`
	nodeOfAgent = `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('interaction', '<id>', 'interaction', 'author', 'live', '{"words":"why is PRIV-7 late?","source":"<source>"}', now(),
			'{"kind":"session","id":"asking"}', 0);`
	wordsOfAgent = `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('interaction', '<id>', 'words', 'value', 'why is PRIV-7 late?', now(), '{"kind":"session","id":"asking"}', 0, true);`
)

// openAskingAgent opens a store in which the agent asking works for the private project PRIV.
func openAskingAgent(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "HOME"})
	plant(t, database, "projects", map[string]any{"key": "PRIV", "visibility": "private"})
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker) values ('asking', 'PRIV', true)`)
	return database
}

func askedAs(source string, statements ...string) string {
	return strings.NewReplacer("<id>", askedQuestion, "<source>", source).Replace(strings.Join(statements, "\n"))
}

// TestAnInteractionsNodeBelongsWhereItsQuestionDoes: the agent names no project, so only its question says where the words belong.
func TestAnInteractionsNodeBelongsWhereItsQuestionDoes(t *testing.T) {
	t.Parallel()
	const (
		gone = `update graph_nodes set state = 'gone' where kind = 'interaction'; delete from going_requests;`
		held = `select string_agg(concat_ws(' ', place, coalesce(project, 'none'), targets), ', ' order by place) from (
			select 'node' as place, subject_project as project, target_project_keys as targets from graph_nodes where kind = 'interaction'
			union all select 'words', project_key, target_project_keys from graph_tuples where from_kind = 'interaction') stored`
	)
	for _, row := range []struct{ name, stored, want string }{
		{"the question first, as the server stores it", askedAs("going_requests", asksOfAgent, nodeOfAgent, wordsOfAgent), "node PRIV {}, words PRIV {}"},
		{"the node first, as an older server stores it", askedAs("going_requests", nodeOfAgent, asksOfAgent), "node PRIV {}"},
		{"a question that is gone after its hour", askedAs("going_requests", asksOfAgent, nodeOfAgent, wordsOfAgent, gone), "node PRIV {}, words PRIV {}"},
		{"a node whose question nobody stores", askedAs("going_requests", nodeOfAgent, wordsOfAgent), "node none {!}, words none {!}"},
		{"a run of the command bar, which has no question", askedAs("going_runs", nodeOfAgent), "node none {}"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openAskingAgent(t)
			changeRow(t, database, row.stored)
			contentWant(t, database, held, row.want)
		})
	}
}

// TestANoteOnAQuestionReachesItsWholeAnswer: the server notes on a question or a run the projects of what the answer quotes, also
// after the answer has begun. The note rewrites the answer once, and neither another frame nor the same note does.
func TestANoteOnAQuestionReachesItsWholeAnswer(t *testing.T) {
	t.Parallel()
	const (
		question = `insert into going_requests (id, author, project, words, ends_at)
			values ('<id>', '{"kind":"user","id":"carol"}', '', 'what is late?', now());`
		run = `insert into going_runs (id, author_login, words, context, issues, state)
			values ('<id>', 'carol', 'what is late?', '{}', '{}', 'working');`
		node = `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('interaction', '<id>', 'interaction', 'author', 'live', '{"source":"<source>"}', now(), '{"kind":"user","id":"carol"}', 0);`
		frame = `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('interaction', '<id>', 'frame', 'value', gen_random_uuid()::text, now(), '{"kind":"system","id":"going"}', 0, true);`
		note = `update <source> set copied_project_keys = '{PRIV}', copied_owner_required = false, copied_parties = '{}' where id = '<id>';`
		held = `select (select target_project_keys::text from graph_nodes where kind = 'interaction') || ' ' ||
			coalesce((select string_agg(distinct target_project_keys::text, ' ') from graph_tuples where from_kind = 'interaction'), 'no frame')`
	)
	for source, asked := range map[string]string{"going_requests": question, "going_runs": run} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			database := openAskingAgent(t)
			written := func() string {
				t.Helper()
				var versions string
				if err := database.Pool.QueryRow(t.Context(), `select string_agg(xmin::text, ',' order by seq) from (
					select seq, xmin from graph_tuples where from_kind = 'interaction' order by seq limit 2) first`).Scan(&versions); err != nil {
					t.Fatal(err)
				}
				return versions
			}
			changeRow(t, database, askedAs(source, asked, node, frame, frame))
			contentWant(t, database, held, "{} {}")
			before := written()
			changeRow(t, database, askedAs(source, frame))
			if after := written(); after != before {
				t.Errorf("another frame rewrites the first two: versions %s, then %s", before, after)
			}
			changeRow(t, database, askedAs(source, note))
			contentWant(t, database, held, "{PRIV} {PRIV}")
			noted := written()
			if noted == before {
				t.Errorf("control: the note rewrites no frame, so the versions %s prove nothing", before)
			}
			changeRow(t, database, askedAs(source, frame))
			contentWant(t, database, held, "{PRIV} {PRIV}")
			changeRow(t, database, askedAs(source, note))
			if after := written(); after != noted {
				t.Errorf("a further frame or the same note rewrites the first two: versions %s, then %s", noted, after)
			}
		})
	}
}

// TestAnAgentsQuestionIsReadWhereItBelongs: the control gives the node and the tuple the keys that they have without the question.
func TestAnAgentsQuestionIsReadWhereItBelongs(t *testing.T) {
	t.Parallel()
	database := openAskingAgent(t)
	changeRow(t, database, askedAs("going_requests", asksOfAgent, nodeOfAgent, wordsOfAgent))
	const (
		read = `select 'node' from graph_nodes where kind = 'interaction' union all
			select 'words' from graph_tuples where from_kind = 'interaction' order by 1`
		withoutQuestion = `set local session_replication_role = replica;
			update graph_nodes set subject_project = null, owner = 'session:asking' where kind = 'interaction';
			update graph_tuples set project_key = null, owner = 'session:asking' where from_kind = 'interaction';
			set local session_replication_role = origin`
	)
	outsider := repositoryReader{"an open viewer outside PRIV", "HOME", true}
	requireRepositoryRows(t, database, outsider, "as stored", "", read)
	requireRepositoryRows(t, database, repositoryReader{"an open member of PRIV", "HOME,PRIV", true}, "as stored", "", read, "node", "words")
	requireRepositoryRows(t, database, outsider, "with the keys of the agent alone", withoutQuestion, read, "node", "words")

	const noted = `update going_requests set copied_project_keys = '{PRIV}', copied_owner_required = false, copied_parties = '{}'`
	changeRow(t, database, `delete from graph_tuples; delete from graph_nodes; delete from going_requests`)
	changeRow(t, database, strings.ReplaceAll(askedAs("going_requests", asksOfAgent, nodeOfAgent, wordsOfAgent), `{"kind":"session","id":"asking"}`, `{"kind":"user","id":"carol"}`))
	requireRepositoryRows(t, database, outsider, "before a person's answer quotes PRIV", "", read, "node", "words")
	requireRepositoryRows(t, database, outsider, "after it has quoted PRIV", noted, read)
}
