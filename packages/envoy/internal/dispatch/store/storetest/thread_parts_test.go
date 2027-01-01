package storetest

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestOnlyARowWithAPartPassesItsCondition(t *testing.T) {
	t.Parallel()
	database := Open(t)
	insert := func(statement string, args ...any) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(t.Context(), statement+` returning id::text`, args...).Scan(&id); err != nil {
			t.Fatalf("insert: %v\n%s", err, statement)
		}
		return id
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
		t.Fatalf("seed an issue: %v", err)
	}
	comment := insert(`insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"bob"}', 'Is it lit?')`)
	ask := insert(`insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"session","id":"s1"}', 'Who lights it?')`)
	direct := insert(`insert into messages (author, body, target) values ('{"kind":"user","id":"bob"}', 'Hi', 'session:s1')`)
	LetThreadRowsLackAPart(t, database)
	PlantSnoozeAlone(t, database, "bob", "ask", ask)
	PlantConversation(t, database, "bob", direct, ConversationMark{ReadThrough: time.Now()})
	if rows := ThreadRowsOf(t, database, "bob"); len(rows) != 3 {
		t.Fatalf("bob holds the rows %v, want the comment's and the two planted ones", rows)
	}

	rows, err := database.Pool.Query(t.Context(), `select thread_id::text from user_threads u where login = $1 and `+store.ProjectThreadPartSQL("u"), "bob")
	if err != nil {
		t.Fatalf("read the threads bob has a part in: %v", err)
	}
	threads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the threads bob has a part in: %v", err)
	}
	if !slices.Equal(threads, []string{comment}) {
		t.Errorf("bob has a part in the threads %v, want %s alone: not the snoozed ask %s, not the conversation %s", threads, comment, ask, direct)
	}
}
