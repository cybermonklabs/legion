package store

import (
	"testing"
	"time"
)

func TestANodeWrittenBeforeItsItemTakesTheItemsProtection(t *testing.T) {
	t.Parallel()
	phase := storeCasePhases(t)
	var subtestsReady time.Time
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
			`insert into messages (id, target, author, body, in_reply_to, replies_to_quote)
				values ('` + message + `', 'session:conversation', '` + publicWriter + `', 'An answer.', '` + quoted + `', 'private words')`},
		{"a file of a conversation in a private project", "artifact", "agent/conversation/notes", hiddenWriter, "artifacts",
			`insert into artifacts (session_id, slug, name, kind, created_by) values ('conversation', 'notes', 'Notes', 'file', '` + hiddenWriter + `')`},
	} {
		for _, passes := range []bool{true, false} {
			t.Run(item.name+map[bool]string{true: "/the insert passes its keys", false: "/the insert passes nothing"}[passes], func(t *testing.T) {
				t.Parallel()
				storeCasePhaseDuration(t, "wait-for-parallel-slot", time.Since(subtestsReady))
				phase := storeCasePhases(t)
				database := openTestStore(t)
				phase("clone-and-open-store")
				installPropagation(t, database, graphPropagationClasses(), graphRowSecurityTables...)
				phase("install-propagation")
				changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values
					('LOCK', 'Lock', 'carol', 'public'), ('LATE', 'Late', 'dave', 'private')`)
				changeRow(t, database, `insert into messages (id, target, author, body) values ($1, 'session:conversation', '`+hiddenWriter+`', 'private words')`, quoted)
				if !passes {
					changeRow(t, database, WithoutInsertStepForTest(item.table))
				}
				phase("seed-projects-and-quoted-message")
				changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
					values ($1::text, $2, $1::text, 'project', 'live', now(), '`+item.writer+`', -1)`, item.kind, item.id)
				changeRow(t, database, item.insert)
				phase("insert-node-and-item")
				requireRowSecurityExpectedKeys(t, database, []string{item.table})
				metadata := rowSecurityMetadataOf(t, "graph_nodes")
				var agrees bool
				if err := database.Pool.QueryRow(t.Context(), `select (`+metadata.Complete+`) and not (`+rowSecurityExpectedKeyDifferenceSQL(metadata)+`)
					from graph_nodes t where kind = $1 and id = $2`, item.kind, item.id).Scan(&agrees); err != nil || agrees != passes {
					t.Fatalf("the node holds its item's keys: %t (%v), want %t", agrees, err, passes)
				}
				phase("verify-expected-keys")
			})
		}
	}
	subtestsReady = time.Now()
	phase("register-subtests")
}
