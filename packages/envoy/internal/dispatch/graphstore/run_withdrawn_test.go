package graphstore

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// A run reads its posts through the comments its going_request_posts rows name: the run whose post
// its author deleted reads withdrawn, and the run whose post stands does not.
func TestARunReadsWithdrawnOnceAPostItReadIsDeleted(t *testing.T) {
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
	run := func(body string) (request, post string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1) returning id::text
		`, body).Scan(&post); err != nil {
			t.Fatalf("write the post %q: %v", body, err)
		}
		facts.RowWithoutFacts(t, database.Pool, &request, `
			insert into going_requests (author, project, words, ends_at)
			values ('{"kind":"user","id":"alice"}', 'CORE', 'what was said', now() + interval '1 hour') returning id::text`)
		exec("record the post the run read", `
			insert into going_request_posts (request_id, comment_id) values ($1::uuid, $2::uuid)`, request, post)
		return request, post
	}
	standing, _ := run("A post that stands.")
	withdrawn, deleted := run("A post its author deleted.")
	exec("delete the post", `
		update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, deleted)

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
