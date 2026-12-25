package graphstore

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Every stored message is a comment with the same id, and the mirror names a going request's moved
// post on a comment_id row beside its message_id row, so a run is read withdrawn through its posts'
// comments alone. With every message table renamed away, so that a statement naming one fails as
// it will once the release after this one drops them, the run whose moved post its author deleted
// reads withdrawn, and the run whose moved post stands does not, though its message_id row names
// no comment.
func TestARunReadsItsMovedPostsCommentsWithTheMessageTablesGone(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("seed issue CORE-1", `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`)
	run := func(body string) (request, message string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			insert into messages (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1) returning id::text
		`, body).Scan(&message); err != nil {
			t.Fatalf("write the message %q: %v", body, err)
		}
		if err := database.Pool.QueryRow(ctx, `
			insert into going_requests (author, project, words, ends_at)
			values ('{"kind":"user","id":"alice"}', 'CORE', 'what was said', now() + interval '1 hour') returning id::text
		`).Scan(&request); err != nil {
			t.Fatalf("write the run that read %q: %v", body, err)
		}
		exec("record the message the run read", `
			insert into going_request_posts (request_id, message_id) values ($1::uuid, $2::uuid)`, request, message)
		return request, message
	}
	standing, _ := run("A post that stands.")
	withdrawn, deleted := run("A post its author deleted.")
	exec("delete the message", `
		update messages set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, deleted)
	for _, table := range []string{"messages", "message_deliveries", "message_blocks", "message_block_state",
		"message_block_refs", "message_send_request_keys", "user_agent_thread_dismissed"} {
		exec("hide "+table, `alter table `+table+` rename to hidden_`+table)
	}

	for request, want := range map[string]bool{standing: false, withdrawn: true} {
		var got bool
		if err := database.Pool.QueryRow(ctx, `select `+RunWithdrawnSQL("$1::uuid"), request).Scan(&got); err != nil {
			t.Fatalf("read whether run %s is withdrawn: %v", request, err)
		}
		if got != want {
			t.Errorf("run %s reads withdrawn: %t, want %t", request, got, want)
		}
	}
}
