//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type writeAnswersFixture struct {
	handler  http.Handler
	database *store.Store
}

func newWriteAnswersFixture(t *testing.T) writeAnswersFixture {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no holder for role reviewer"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	testcleanup.Add(t, listener.Close)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	return writeAnswersFixture{handler: handler, database: database}
}

func (f writeAnswersFixture) mentioningComment(t *testing.T, issueKey string, input map[string]any) string {
	t.Helper()
	input["mentions"] = []map[string]any{{"target": "role:reviewer"}}
	created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, f.handler, issueKey, input))
	testserver.SettledCommentDeliveries(t, f.database, created.ID)
	return created.ID
}

func requireAnswerListsTheRead(t *testing.T, write, read string, answer *httptest.ResponseRecorder, stored map[string]json.RawMessage, fields ...string) {
	t.Helper()
	answered := apitest.JsonFields(t, "the answer of "+write, answer.Body.Bytes())
	for _, field := range fields {
		got, listed := answered[field]
		if !listed {
			t.Fatalf("the answer of %s has no %s, want %s, what %s lists", write, field, stored[field], read)
		}
		if want := stored[field]; !bytes.Equal(got, want) {
			t.Fatalf("the answer of %s lists %s %s, want %s, what %s lists", write, field, got, want, read)
		}
	}
}

func (f writeAnswersFixture) requireCommentAnswerListsTheRead(t *testing.T, write, id string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", write, answer.Code, answer.Body.String())
	}
	response := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v1/comments/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read comment %s after %s: status=%d body=%s", id, write, response.Code, response.Body.String())
	}
	stored := apitest.JsonFields(t, "the comment read", apitest.JsonFields(t, "the comment read", response.Body.Bytes())["comment"])
	var mentions []apitest.CommentMentionRead
	var deliveries []apitest.CommentDeliveryRead
	if err := json.Unmarshal(stored["mentions"], &mentions); err != nil {
		t.Fatalf("decode the read's mentions %s: %v", stored["mentions"], err)
	}
	if err := json.Unmarshal(stored["deliveries"], &deliveries); err != nil {
		t.Fatalf("decode the read's deliveries %s: %v", stored["deliveries"], err)
	}
	if len(mentions) != 1 || mentions[0].Target != "role:reviewer" ||
		len(deliveries) != 1 || deliveries[0].Target != "role:reviewer" || deliveries[0].Attempt != 1 {
		t.Fatalf("the read after %s lists mentions %s and deliveries %s, want the mention of role:reviewer and its one attempt",
			write, stored["mentions"], stored["deliveries"])
	}
	requireAnswerListsTheRead(t, write, "GET /api/v1/comments/"+id, answer, stored, "mentions", "deliveries")
}

func (f writeAnswersFixture) requireMessageAnswerListsTheRead(t *testing.T, write, id string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", write, answer.Code, answer.Body.String())
	}
	response := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v1/messages/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read message %s after %s: status=%d body=%s", id, write, response.Code, response.Body.String())
	}
	stored := apitest.JsonFields(t, "the message read", apitest.JsonFields(t, "the message read", response.Body.Bytes())["message"])
	var deliveries []model.MessageDelivery
	if err := json.Unmarshal(stored["deliveries"], &deliveries); err != nil {
		t.Fatalf("decode the read's deliveries %s: %v", stored["deliveries"], err)
	}
	if len(deliveries) != 1 || deliveries[0].MessageID != id || deliveries[0].Attempt != 1 {
		t.Fatalf("the read after %s lists deliveries %s, want the message's one attempt", write, stored["deliveries"])
	}
	requireAnswerListsTheRead(t, write, "GET /api/v1/messages/"+id, answer, stored, "deliveries")
}

// Each write to a comment answers the comment with the mention it carries and the attempt that
// mention wrote, as a read made right after the write lists them: the author's edit and delete,
// a thread's resolve and its reopen, and a suggestion's accept and its reject.
// If this test fails because it is brittle, delete it.
func TestCommentWriteAnswersListTheMentionsAndDeliveriesAReadLists(t *testing.T) {
	t.Parallel()
	f := newWriteAnswersFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.handler, "TEST", "A comment's writes answer", "before")
	type write struct {
		method, route string
		body          any
	}
	for _, test := range []struct {
		name    string
		comment map[string]any
		writes  []write
	}{
		{
			name:    "edit",
			comment: map[string]any{"body": "Reviewers, read the spec."},
			writes:  []write{{method: http.MethodPatch, body: map[string]any{"body": "Reviewers, read the new spec."}}},
		},
		{
			name:    "delete",
			comment: map[string]any{"body": "Reviewers, read the spec."},
			writes:  []write{{method: http.MethodDelete}},
		},
		{
			name:    "resolve and reopen",
			comment: map[string]any{"body": "Reviewers, is this settled?"},
			writes:  []write{{method: http.MethodPost, route: "/resolve"}, {method: http.MethodPost, route: "/reopen"}},
		},
		{
			name: "accept",
			comment: map[string]any{
				"body": "Say after.", "anchor": map[string]any{"artifact": "spec", "quote": "before"},
				"suggestion": map[string]string{"replace_with": "after"},
			},
			writes: []write{{method: http.MethodPost, route: "/accept"}},
		},
		{
			name:    "reject",
			comment: map[string]any{"body": "Say ignored.", "suggestion": map[string]string{"replace_with": "ignored"}},
			writes:  []write{{method: http.MethodPost, route: "/reject"}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			id := f.mentioningComment(t, issue.Key, test.comment)
			for _, write := range test.writes {
				path := "/api/v1/comments/" + id + write.route
				answer := apitest.DispatchRequest(t, f.handler, write.method, path, write.body, "alice")
				f.requireCommentAnswerListsTheRead(t, write.method+" "+path, id, answer)
			}
		})
	}
}

// The edit and the delete of an issue message sent to a role answer the message with the attempt
// that send wrote, as a read made right after each lists it.
// If this test fails because it is brittle, delete it.
func TestMessageCorrectionAnswersListTheDeliveriesAReadLists(t *testing.T) {
	t.Parallel()
	f := newWriteAnswersFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.handler, "TEST", "A message's corrections answer", "before")
	message := apitest.CreateIssueMessage(t, f.handler, issue.Key, map[string]any{
		"body": "Who reviews this?", "target": "role:reviewer", "delivery": "btw",
	}, "alice")
	path := "/api/v1/messages/" + message.ID

	edited := apitest.DispatchRequest(t, f.handler, http.MethodPatch, path, map[string]any{"body": "Who reviews this now?"}, "alice")
	f.requireMessageAnswerListsTheRead(t, "PATCH "+path, message.ID, edited)

	deleted := apitest.DispatchRequest(t, f.handler, http.MethodDelete, path, nil, "alice")
	f.requireMessageAnswerListsTheRead(t, "DELETE "+path, message.ID, deleted)
}

func (f writeAnswersFixture) unreadableAttempt(t *testing.T, attempts, owner, id string) {
	t.Helper()
	tag, err := f.database.Pool.Exec(context.Background(), `
		update `+attempts+` set created_at = 'infinity' where `+owner+` = $1 and state <> 'pending'
	`, id)
	if err != nil {
		t.Fatalf("make the attempt of %s unreadable: %v", id, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("made %d settled attempts of %s unreadable, want its one", tag.RowsAffected(), id)
	}
}

func (f writeAnswersFixture) rowColumns(t *testing.T, rows, columns, id string) string {
	t.Helper()
	var read string
	if err := f.database.Pool.QueryRow(context.Background(), `
		select to_jsonb(r)::text from (select `+columns+` from `+rows+` where id = $1) r
	`, id).Scan(&read); err != nil {
		t.Fatalf("read %s of %s %s: %v", columns, rows, id, err)
	}
	return read
}

// A write whose answer cannot be read answers an error and leaves the post as it was: the edit
// and the delete of a comment and of an issue message, and a comment's resolve, reopen, accept
// and reject. A write that read the attempts its answer lists after its commit answered 500 for
// a write that had landed, and a retried delete then met 409 POST_DELETED. Each row reads, before
// and after the write, columns of the post's row that show whether the write landed, and wants
// them equal: for the edits and the deletes body, edited_at and deleted_at, of which each write
// moves some.
func TestAWriteWhoseAnswerCannotBeReadDoesNotLand(t *testing.T) {
	t.Parallel()
	f := newWriteAnswersFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.handler, "TEST", "A write whose answer cannot be read", "before")
	type post struct {
		route, rows, attempts, owner string
	}
	comments := post{route: "/api/v1/comments/", rows: "comments", attempts: "comment_deliveries", owner: "comment_id"}
	messages := post{route: "/api/v1/messages/", rows: "messages", attempts: "message_deliveries", owner: "message_id"}
	remark := func(t *testing.T) string {
		return f.mentioningComment(t, issue.Key, map[string]any{"body": "Reviewers, read the spec."})
	}
	message := func(t *testing.T) string {
		return apitest.CreateIssueMessage(t, f.handler, issue.Key, map[string]any{
			"body": "Reviewers, read the spec.", "target": "role:reviewer", "delivery": "btw",
		}, "alice").ID
	}
	resolvedRemark := func(t *testing.T) string {
		id := remark(t)
		path := "/api/v1/comments/" + id + "/resolve"
		if answer := apitest.DispatchRequest(t, f.handler, http.MethodPost, path, nil, "alice"); answer.Code != http.StatusOK {
			t.Fatalf("POST %s with its attempt readable: status=%d body=%s", path, answer.Code, answer.Body.String())
		}
		return id
	}
	anchoredSuggestion := func(t *testing.T) string {
		return f.mentioningComment(t, issue.Key, map[string]any{
			"body": "Say after.", "anchor": map[string]any{"artifact": "spec", "quote": "before"},
			"suggestion": map[string]string{"replace_with": "after"},
		})
	}
	suggestion := func(t *testing.T) string {
		return f.mentioningComment(t, issue.Key, map[string]any{
			"body": "Say ignored.", "suggestion": map[string]string{"replace_with": "ignored"},
		})
	}
	const (
		correction = "body, edited_at, deleted_at"
		resolution = "resolved, resolved_by, resolved_at"
		decision   = "suggestion->>'accepted' as accepted, resolved, resolved_by, resolved_at"
	)
	edit := map[string]any{"body": "Reviewers, read the new spec."}
	for _, test := range []struct {
		name           string
		post           post
		create         func(t *testing.T) string
		method, action string
		body           any
		columns        string
	}{
		{name: "comment delete", post: comments, create: remark, method: http.MethodDelete, columns: correction},
		{name: "comment edit", post: comments, create: remark, method: http.MethodPatch, body: edit, columns: correction},
		{name: "message delete", post: messages, create: message, method: http.MethodDelete, columns: correction},
		{name: "message edit", post: messages, create: message, method: http.MethodPatch, body: edit, columns: correction},
		{name: "resolve", post: comments, create: remark, method: http.MethodPost, action: "/resolve", columns: resolution},
		{name: "reopen", post: comments, create: resolvedRemark, method: http.MethodPost, action: "/reopen", columns: resolution},
		{name: "accept", post: comments, create: anchoredSuggestion, method: http.MethodPost, action: "/accept", columns: decision},
		{name: "reject", post: comments, create: suggestion, method: http.MethodPost, action: "/reject", columns: decision},
	} {
		t.Run(test.name, func(t *testing.T) {
			id := test.create(t)
			f.unreadableAttempt(t, test.post.attempts, test.post.owner, id)
			path := test.post.route + id + test.action
			write := test.method + " " + path
			before := f.rowColumns(t, test.post.rows, test.columns, id)
			answer := apitest.DispatchRequest(t, f.handler, test.method, path, test.body, "alice")
			if answer.Code != http.StatusInternalServerError {
				t.Fatalf("%s with its attempt unreadable: status=%d body=%s, want 500, the answer's read failing",
					write, answer.Code, answer.Body.String())
			}
			if after := f.rowColumns(t, test.post.rows, test.columns, id); after != before {
				t.Fatalf("%s answered %d and landed: the row reads %s, want %s, as before the write",
					write, answer.Code, after, before)
			}
		})
	}
}
