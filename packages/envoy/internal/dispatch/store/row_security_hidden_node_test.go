package store

import (
	"testing"
)

// TestAnOutsiderReadsNoNodeOfAHiddenItem writes each node before its item, as the store's lock order does. The control, in
// which the item's insert passes nothing on, shows that an outsider would read the node.
func TestAnOutsiderReadsNoNodeOfAHiddenItem(t *testing.T) {
	t.Parallel()
	const (
		id     = "7d000000-0000-4000-8000-000000000001"
		writer = `{"kind":"user","id":"dave"}`
	)
	for _, item := range []struct{ name, kind, id, table, insert string }{
		{"a comment", "comment", id, "comments",
			`insert into comments (id, issue_key, author, body) values ('` + id + `', 'HIDE-1', '` + writer + `', 'private words')`},
		{"an ask", "ask", id, "asks",
			`insert into asks (id, issue_key, author, question, options, urgency) values ('` + id + `', 'HIDE-1', '` + writer + `', 'private words?', '[]', 'med')`},
		{"a message", "message", id, "messages",
			`insert into messages (id, issue_key, author, body) values ('` + id + `', 'HIDE-1', '` + writer + `', 'private words')`},
		{"a document", "artifact", "HIDE/plan", "artifacts",
			`insert into artifacts (project_key, slug, name, kind, created_by) values ('HIDE', 'plan', 'Private words', 'doc', '` + writer + `')`},
		{"an issue", "issue", "HIDE-2", "issues",
			`insert into issues (key, project_key, number, title, rank, created_by) values ('HIDE-2', 'HIDE', 2, 'Private words', 'V', '` + writer + `')`},
	} {
		for _, passes := range []bool{true, false} {
			t.Run(item.name+map[bool]string{true: "/the insert passes its keys", false: "/the insert passes nothing"}[passes], func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values
					('VISA', 'Visible', 'carol', 'public'), ('HIDE', 'Hidden', 'dave', 'private')`)
				changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('HIDE-1', 'HIDE', 1, 'Hidden', 'U', '`+writer+`')`)
				if !passes {
					changeRow(t, database, WithoutInsertStepForTest(item.table))
				}
				changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
					values ($1::text, $2, $1::text, 'project', 'live', now(), '`+writer+`', -1)`, item.kind, item.id)
				changeRow(t, database, item.insert)
				read := `select id from graph_nodes where kind = '` + item.kind + `' and id = '` + item.id + `'`
				var leaked []string
				if !passes {
					leaked = []string{item.id}
				}
				requireRepositoryRows(t, database, openOutsider, "after "+item.name, "", read, leaked...)
				requireRepositoryRows(t, database, limitedOutsider, "after "+item.name, "", read)
				requireRepositoryRows(t, database, openMember, "after "+item.name, "", read, item.id)
			})
		}
	}
}

func requireRepositoryRows(t *testing.T, database *Store, reader repositoryReader, when, before, query string, want ...string) {
	t.Helper()
	if read := readRepositoryRows(t, database, reader, before, query); !slices.Equal(read, want) {
		t.Errorf("%s: %s reads %q, want %q", when, reader.name, read, want)
	}
}
