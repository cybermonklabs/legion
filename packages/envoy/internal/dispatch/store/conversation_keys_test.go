//go:build testhooks

package store

import "testing"

// TestAConversationHasTheKeysOfItsFirstPost: the row of a person's conversation has the readers of its first post, also after
// these change. It is a mark on an agent, so the person alone reads and writes it.
func TestAConversationHasTheKeysOfItsFirstPost(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	writer := Viewer{Person: "carol", Open: true, Sees: everyDirectProject}
	outsider := Viewer{Person: "erin", Open: true, Sees: publicProjectAlone}
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('DIRPRIV-1', 'DIRPRIV', 1, 'hidden', '00000000000000000001', '{"kind":"user","id":"carol"}')`)
	store := func(statement string, args ...any) (id string) {
		t.Helper()
		if err := request.QueryRow(WithViewer(t.Context(), writer), statement+` returning id::text`, args...).Scan(&id); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		return id
	}
	hidden := store(`insert into comments (issue_key, author, body) values ('DIRPRIV-1', $1::jsonb, 'On the issue.')`, carolWrites)
	const post = `insert into comments (author, direct_session_id, body) values ($1::jsonb, $2, 'Words.')`
	conversations := []struct{ name, root string }{
		{"to an agent of a public project", store(post, carolWrites, agentOfPublic)},
		{"that quotes a block of a hidden comment", store(`insert into comments (author, direct_session_id, body, answers, replies_to_block) values ($1::jsonb, $2, 'Words.', $3::uuid, 'dispatch://DIRPRIV-1/comment/' || $3::uuid)`,
			carolWrites, agentOfPublic, hidden)},
		{"that quotes the words of a hidden comment", store(`insert into comments (author, direct_session_id, body, answers, replies_to_quote) values ($1::jsonb, $2, 'Words.', $3, 'On the issue.')`,
			carolWrites, agentOfPublic, hidden)},
		{"to an agent of a private project", store(post, carolWrites, agentOfPrivate)},
		{"to an agent without a project", store(post, carolWrites, agentUnplaced)},
	}
	const row = "login = 'carol' and thread_id = $1::uuid"
	requireKeys := func(when string) map[string]bool {
		t.Helper()
		different := map[string]bool{}
		for _, conversation := range conversations {
			held, want := keysHeldIn(t, database, "user_threads", row, conversation.root), keysHeldIn(t, database, "comments", "id = $1::uuid", conversation.root)
			if held != want {
				t.Errorf("%s, the conversation %s holds\n%s\nwant the keys of its first post\n%s", when, conversation.name, held, want)
			}
			different[want] = true
		}
		return different
	}
	for _, conversation := range conversations {
		if _, err := request.Exec(WithViewer(t.Context(), writer), `insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
			select 'carol', id, 'comment', direct_session_id, created_at, now() from comments where id = $1::uuid`, conversation.root); err != nil {
			t.Fatalf("the person dismisses the conversation %s: %v", conversation.name, err)
		}
	}
	if keys := requireKeys("after the dismissal"); len(keys) < 4 {
		t.Errorf("the first posts have %d different sets of keys, too few to tell a wrong one", len(keys))
	}

	const restore, dismiss = `update user_threads set dismissed_at = null where ` + row, `update user_threads set dismissed_at = now() where ` + row
	requireAccess := func(when string) (hidden int) {
		t.Helper()
		for _, conversation := range conversations {
			for name, viewer := range map[string]Viewer{"the person": writer, "an outsider": outsider} {
				sees := readsRow(t, request, viewer, "comments", "id = $1::uuid", conversation.root)
				if !sees {
					hidden++
				}
				own := viewer.Person == writer.Person
				if reads := readsRow(t, request, viewer, "user_threads", row, conversation.root); reads != own {
					t.Errorf("%s, %s reads the person's mark on the conversation %s: %t, want %t", when, name, conversation.name, reads, own)
				}
				for _, statement := range []string{restore, dismiss} {
					if written, err := request.Exec(WithViewer(t.Context(), viewer), statement, conversation.root); err != nil || (written.RowsAffected() == 1) != own {
						t.Errorf("%s, %s writes %d of the person's marks on the conversation %s (%v), want it: %t", when, name, written.RowsAffected(), conversation.name, err, own)
					}
				}
			}
		}
		return hidden
	}
	before := requireAccess("after the dismissal")
	if before == 0 || before >= len(conversations) {
		t.Fatalf("the outsider may not read %d of the %d first posts, want some", before, len(conversations))
	}

	changeRow(t, database, `update comments set answers = $2::uuid, replies_to_quote = 'On the issue.' where id = $1::uuid`, conversations[0].root, hidden)
	requireKeys("after a first post came to quote a hidden comment")
	if after := requireAccess("after a first post came to quote a hidden comment"); after != before+1 {
		t.Errorf("after a first post came to quote a hidden comment, %d first posts are hidden, want %d", after, before+1)
	}
}
