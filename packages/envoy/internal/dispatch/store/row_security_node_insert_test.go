//go:build testhooks

package store

import "testing"

func TestANodeWrittenBeforeItsItemTakesTheItemsProtection(t *testing.T) {
	t.Parallel()
	const (
		quoted       = "5e000000-0000-4000-8000-000000000001"
		post         = "5e000000-0000-4000-8000-000000000002"
		publicWriter = `{"kind":"user","id":"carol","project":"LOCK"}`
		hiddenWriter = `{"kind":"user","id":"dave","project":"LATE"}`
	)
	for _, item := range []struct{ name, kind, id, writer, table, insert string }{
		{"a direct post from a private project", "comment", post, hiddenWriter, "comments",
			`insert into comments (id, author, body, direct_session_id) values ('` + post + `', '` + hiddenWriter + `', 'private words', 'conversation')`},
		{"a reply that quotes a hidden post", "comment", post, publicWriter, "comments",
			`insert into comments (id, direct_session_id, author, body, answers, reply_to, replies_to_quote)
				values ('` + post + `', 'conversation', '` + publicWriter + `', 'An answer.', '` + quoted + `', '` + quoted + `', 'private words')`},
		{"a file of a conversation in a private project", "artifact", "agent/conversation/notes", hiddenWriter, "artifacts",
			`insert into artifacts (session_id, slug, name, kind, created_by) values ('conversation', 'notes', 'Notes', 'file', '` + hiddenWriter + `')`},
	} {
		for _, passes := range []bool{true, false} {
			t.Run(item.name+map[bool]string{true: "/the insert passes its keys", false: "/the insert passes nothing"}[passes], func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				installPropagation(t, database, graphPropagationClasses(), graphRowSecurityTables...)
				changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values
					('LOCK', 'Lock', 'carol', 'public'), ('LATE', 'Late', 'dave', 'private')`)
				changeRow(t, database, `insert into comments (id, direct_session_id, author, body) values ($1, 'conversation', '`+hiddenWriter+`', 'private words')`, quoted)
				if !passes {
					changeRow(t, database, WithoutInsertStepForTest(item.table))
				}
				changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
					values ($1::text, $2, case $1::text when 'artifact' then 'document' else $1::text end, 'project', 'live', now(), '`+item.writer+`', -1)`, item.kind, item.id)
				changeRow(t, database, item.insert)
				requireRowSecurityExpectedKeys(t, database, []string{item.table})
				metadata := rowSecurityMetadataOf(t, "graph_nodes")
				var agrees bool
				if err := database.Pool.QueryRow(t.Context(), `select (`+metadata.Complete+`) and not (`+rowSecurityExpectedKeyDifferenceSQL(metadata)+`)
					from graph_nodes t where kind = $1 and id = $2`, item.kind, item.id).Scan(&agrees); err != nil || agrees != passes {
					t.Fatalf("the node holds its item's keys: %t (%v), want %t", agrees, err, passes)
				}
			})
		}
	}
}
