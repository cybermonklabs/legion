package store

import (
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// TestNoItemChangesItsProjectUnseen: the database refuses to delete a project, and another key for it, also where only its own
// first event names it. It refuses an issue another project and another key, together or alone. A comment, a question, a message
// and a document can move. Then a reader who does not see the new project no longer reads the item or the copy of its words, and
// a member of both projects still reads the two.
func TestNoItemChangesItsProjectUnseen(t *testing.T) {
	t.Parallel()
	const (
		carol = `{"kind":"user","id":"carol"}`
		item  = "98000000-0000-4000-8000-000000000001"
	)
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('ALPHA', 'Alpha', 'carol'), ('BETA', 'Beta', 'carol'), ('EMPTY', 'Empty', 'carol')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
		('ALPHA-1', 'ALPHA', 1, 'A public issue', '1', $1), ('BETA-1', 'BETA', 1, 'A private issue', '2', $1)`, carol)
	changeRow(t, database, `insert into events (project_key, seq, type, actor, payload, notify) values ('EMPTY', 1, 'project.created', $1, '{}', false)`, carol)
	changeRow(t, database, `insert into events (issue_key, seq, type, actor, payload, notify) values ('ALPHA-1', 1, 'issue.created', $1, '{}', false)`, carol)

	for what, refused := range map[string]struct{ write, state string }{
		"the delete of a project":                     {`delete from projects where key = 'EMPTY'`, pgerrcode.ForeignKeyViolation},
		"another key for a project":                   {`update projects set key = 'OTHER' where key = 'EMPTY'`, pgerrcode.ForeignKeyViolation},
		"another key for a project with an issue":     {`update projects set key = 'OTHER' where key = 'ALPHA'`, pgerrcode.ForeignKeyViolation},
		"another key for an issue":                    {`update issues set key = 'ALPHA-2' where key = 'ALPHA-1'`, pgerrcode.ForeignKeyViolation},
		"another project for an issue":                {`update issues set project_key = 'BETA', number = 2 where key = 'ALPHA-1'`, pgerrcode.CheckViolation},
		"another project for an issue, and a new key": {`update issues set project_key = 'BETA', key = 'BETA-2', number = 2 where key = 'ALPHA-1'`, pgerrcode.ForeignKeyViolation},
	} {
		if _, err := database.Pool.Exec(t.Context(), refused.write); !ReadSQLState(err).Is(refused.state) {
			t.Errorf("%s is answered %v, want a refusal with %s", what, err, refused.state)
		}
	}

	changeRow(t, database, `update projects set visibility = 'private', owner = 'carol@example.com' where key = 'BETA'`)
	outsider := Viewer{Person: "dave", Sees: []string{"ALPHA"}, Open: true}
	member := Viewer{Person: "carol", Sees: []string{"ALPHA", "BETA"}, Open: true}
	for _, moved := range []struct{ table, insert, move, kind, window string }{
		{"comments", `insert into comments (id, issue_key, author, body) values ($1, 'ALPHA-1', $2, 'a word')`,
			`update comments set issue_key = 'BETA-1' where id = $1`, "comment_block", "comment/" + item + "#w1"},
		{"asks", `insert into asks (id, issue_key, author, question) values ($1, 'ALPHA-1', $2, 'a word?')`,
			`update asks set issue_key = 'BETA-1' where id = $1`, "ask_part", "ask/" + item + "#w1"},
		{"messages", `insert into messages (id, issue_key, author, body) values ($1, 'ALPHA-1', $2, 'a word')`,
			`update messages set issue_key = 'BETA-1' where id = $1`, "message_block", "message/" + item + "#w1"},
		{"artifacts", `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1, 'ALPHA', 'words', 'Words', 'doc', $2)`,
			`update artifacts set project_key = 'BETA' where id = $1`, "document_block", item + "#w1"},
	} {
		changeRow(t, database, moved.insert, item, carol)
		changeRow(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values ($1, $2, 'a word', 'hash')`, moved.kind, moved.window)
		requireRead := func(when string, viewer Viewer, want bool) {
			t.Helper()
			readAsTextSearcher(t, database, viewer, func(tx pgx.Tx) {
				var row, window bool
				if err := tx.QueryRow(t.Context(), `select exists (select from `+moved.table+` where id = $1),
					exists (select from embeddings where kind = $2 and id = $3)`, item, moved.kind, moved.window).Scan(&row, &window); err != nil {
					t.Fatal(err)
				}
				if row != want || window != want {
					t.Errorf("%s of a row of %s, %s reads it: %t, and its window: %t, want %t for both", when, moved.table, viewer.Person, row, window, want)
				}
			})
		}
		requireRead("before the move", outsider, true)
		requireRead("before the move", member, true)
		changeRow(t, database, moved.move, item)
		requireRead("after the move", outsider, false)
		requireRead("after the move", member, true)
	}
	requireRowSecurityExpectedKeys(t, database, []string{"artifacts", "asks", "comments", "embeddings", "messages"})
}
