package store

import (
	"strconv"
	"testing"
)

const (
	stateAsk       = "90000000-0000-4000-8000-000000000011"
	stateReply     = "80000000-0000-4000-8000-000000000011"
	stateProject   = "STATE"
	stateAsker     = "alice@example.com"
	stateReader    = "bob@example.com"
	stateAnswerer  = "carol@example.com"
	stateDismisser = "erin@example.com"
	stateAskedAt   = "2026-12-01T09:00:00Z"
	stateRepliedAt = "2026-12-01T09:30:00Z"
)

const stateAuthorSQL = `'{"kind":"user","id":"` + stateAsker + `"}'`

func stateNodeSQL(ask string) string {
	return `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values
		('ask', '` + ask + `', 'ask', 'project', 'live', '` + stateAskedAt + `', ` + stateAuthorSQL + `, 0, '` + stateProject + `');`
}

func stateRowSQL(ask, state string) string {
	return `insert into asks (id, issue_key, question, options, state, author, created_at) values
		('` + ask + `', 'STATE-1', 'which animal', '[{"label":"Yes"}]', '` + state + `', ` + stateAuthorSQL + `, '` + stateAskedAt + `');`
}

func seedStateQuestion(t *testing.T, database *Store) {
	t.Helper()
	execFixture(t, t.Context(), database, "seed a question with a thread", `
		insert into projects (key, name, default_assignee) values ('`+stateProject+`', 'state', '`+stateAsker+`');
		insert into issues (key, project_key, number, title, status, created_by, rank) values ('STATE-1', '`+stateProject+`', 1, 't', 'todo', '{}', 'a0');`+
		stateNodeSQL(stateAsk)+stateRowSQL(stateAsk, "open")+`
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through) values
			('`+stateReader+`', '`+stateAsk+`', 'comment', '`+stateProject+`', 'STATE-1', '`+stateRepliedAt+`');
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, last_reply_id, dismissed_at, version) values
			('`+stateAnswerer+`', '`+stateAsk+`', 'ask', '`+stateProject+`', 'STATE-1', '`+stateAskedAt+`', '`+stateRepliedAt+`', '`+stateReply+`', null, 3),
			('`+stateDismisser+`', '`+stateAsk+`', 'ask', '`+stateProject+`', 'STATE-1', '`+stateRepliedAt+`', '`+stateRepliedAt+`', '`+stateReply+`', '`+stateRepliedAt+`', 5);`)
}

func TestTheStateFollowsItsFactsWithNoAnswerInTheRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedStateQuestion(t, database)
	for event, state := range []string{"answered", "resolved", "open"} {
		t.Run(state, func(t *testing.T) {
			if err := commitOf(t.Context(), database, askStateSQL(stateAsk, state)+numberedStateSQL(stateAsk, 1000000+event, state)); err != nil {
				t.Fatal(err)
			}
			var held string
			if err := database.Pool.QueryRow(t.Context(), `select state from asks where id = $1 and answer is null and resolution is null`, stateAsk).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != state {
				t.Errorf("the question is %s, want %s", held, state)
			}
		})
	}
}

func askStateSQL(ask, state string) string {
	return `update asks set state = '` + state + `' where id = '` + ask + `';`
}

func numberedStateSQL(ask string, number int, state string) string {
	return `insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
		(` + strconv.Itoa(number) + `, 'ask', '` + ask + `', 'answer_state', 'value', '` + state + `', '` + stateAskedAt + `', '{}', ` + strconv.Itoa(number) + `);`
}
