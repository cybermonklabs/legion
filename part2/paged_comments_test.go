//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// pagedComments is the list of an issue's comments. No comment leaves such a list, so leave takes its row out of the table.
func pagedComments(t *testing.T) pagedList {
	t.Helper()
	handler, database, _, _ := testserver.NewInteractionServer(t, nil)
	apitest.SeedExec(t, database, "a project", `insert into projects (key, name, default_assignee) values ('PAGE', 'PAGE', 'alice')`)
	apitest.SeedExec(t, database, "an issue", `insert into issues (key, project_key, number, title, status, rank, created_by)
		values ('PAGE-1', 'PAGE', 1, 'An issue with comments', $1, 'b', '{"kind": "user", "id": "alice"}')`, model.IssueStatuses[0])
	apitest.SeedExec(t, database, "no triggers", `alter table comments disable trigger user`)
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	id := func(number int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", number) }
	put := func(number, minute int) {
		t.Helper()
		apitest.SeedExec(t, database, "a comment", `insert into comments (id, issue_key, author, body, created_at)
			values ($1, 'PAGE-1', '{"kind": "user", "id": "alice"}', 'A comment', $2) on conflict (id) do nothing`, id(number), start.Add(time.Duration(minute)*time.Minute))
	}
	leave := func(comment string) {
		t.Helper()
		apitest.SeedExec(t, database, "a comment leaves", `delete from comments where id = $1`, comment)
	}
	send := func(target string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
	}
	const first, last = 90, 91
	return pagedList{
		target: "/api/v2/comments?issue=PAGE-1", id: "id", send: send, sendAll: send, leave: leave,
		noHidden: "a reader sees every comment of one issue or none",
		seed: func() {
			for number, minute := range map[int]int{1: 1, 2: 2, 3: 2, 4: 3, 5: 4, 6: 5} {
				put(number, minute)
			}
			leave(id(first))
			leave(id(last))
		},
		join: func(atStart bool) {
			if atStart {
				put(first, 0)
			} else {
				put(last, 9)
			}
		},
		change: map[string]func(string, bool){
			"text": func(comment string, _ bool) {
				apitest.SeedExec(t, database, "a comment is edited", `update comments set body = body || '.', edited_at = now() where id = $1`, comment)
			},
		},
	}
}
