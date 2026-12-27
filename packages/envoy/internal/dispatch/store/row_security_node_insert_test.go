package store

import "testing"

func TestANodeWrittenBeforeItsItemTakesTheItemsProtection(t *testing.T) {
	t.Parallel()
	const (
		quoted       = "5e000000-0000-4000-8000-000000000001"
		message      = "5e000000-0000-4000-8000-000000000002"
		publicWriter = `{"kind":"user","id":"carol","project":"LOCK"}`
		hiddenWriter = `{"kind":"user","id":"dave","project":"LATE"}`
	)
	for _, item := range []struct{ name, kind, id, writer, table, insert string }{
		{"a direct message from a private project", "message", message, hiddenWriter, "messages",
			`insert into messages (id, author, body, target) values ('` + message + `', '` + hiddenWriter + `', 'private words', 'person:erin')`},
		{"a reply that quotes a hidden message", "message", message, publicWriter, "messages",
			`insert into messages (id, issue_key, author, body, in_reply_to, replies_to_quote)
				values ('` + message + `', 'LOCK-1', '` + publicWriter + `', 'An answer.', '` + quoted + `', 'private words')`},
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
				changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
					('LOCK-1', 'LOCK', 1, 'Visible', 'U', '{"kind":"user","id":"carol"}'),
					('LATE-1', 'LATE', 1, 'Hidden', 'U', '{"kind":"user","id":"dave"}')`)
				changeRow(t, database, `insert into messages (id, issue_key, author, body) values ($1, 'LATE-1', '`+hiddenWriter+`', 'private words')`, quoted)
				if !passes {
					changeRow(t, database, withoutInsertStep(item.table))
				}
				changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
					values ($1::text, $2, $1::text, 'project', 'live', now(), '`+item.writer+`', -1)`, item.kind, item.id)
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

// withoutInsertStep makes the inserts of a table pass no keys on, as a control.
func withoutInsertStep(table string) string {
	return `create or replace trigger zz_row_security_propagate after update on public.` + table + ` for each row
		execute function public.` + table + `_row_security_propagate()`
}
