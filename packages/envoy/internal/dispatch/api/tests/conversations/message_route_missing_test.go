//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each message route of /api/v1 answers a message its caller may not see, and an id no message has,
// with the code it gave before a message was a comment, which a client of the release before reads:
// NOT_FOUND where it reads, edits or deletes a message, and MESSAGE_NOT_FOUND on every other. The
// comment route of /api/v2 that does the same act answers both COMMENT_NOT_FOUND.
// A missing id is asked for twice, since another layer answers it once a project is private. There
// each route that a session answers a delivery on names a message it hides in as many statements as
// an id no message has, so the cost of an answer does not tell the two apart. No pointer among a
// statement's arguments is read: one is a batch's own clock, which the batch writes while it is sent.
func TestEachMessageRouteNamesAMessageItDoesNotShowAsItAlwaysHas(t *testing.T) {
	t.Parallel()
	statements := &storetest.StatementArgsRecorder{}
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{Tracer: statements})
	issue := f.Project(t, "HUSHED")
	created := f.Send(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "Who may read this?"}, apitest.AccessOwner)
	if created.Code != http.StatusCreated {
		t.Fatalf("write the message: %d %s", created.Code, created.Body.String())
	}
	hidden := apitest.DecodeBody[model.Message](t, created).ID

	session := map[string]any{"kind": "session", "id": "s-asks"}
	edit, retry := map[string]any{"body": "Edited."}, map[string]any{"delivery": "steer"}
	take := map[string]any{"actor": session}
	takeState := map[string]any{"actor": session, "state": "accepted"}
	reply := map[string]any{"actor": session, "attempt": 1, "body": "Done."}
	routes := []struct {
		method, path string
		body         any
		asSession    bool
		code         apicode.Code
	}{
		{http.MethodGet, "/api/v1/messages/{id}", nil, false, apicode.NotFound},
		{http.MethodPatch, "/api/v1/messages/{id}", edit, false, apicode.NotFound},
		{http.MethodDelete, "/api/v1/messages/{id}", nil, false, apicode.NotFound},
		{http.MethodGet, "/api/v1/messages/{id}/history", nil, false, apicode.NotFound},
		{http.MethodGet, "/api/v1/messages/{id}/blocks", nil, false, apicode.NotFound},
		{http.MethodPost, "/api/v1/messages/{id}/deliveries", retry, false, apicode.MessageNotFound},
		{http.MethodPost, "/api/v1/messages/{id}/deliveries/1/accept", take, true, apicode.MessageNotFound},
		{http.MethodPost, "/api/v1/messages/{id}/reply", reply, true, apicode.MessageNotFound},
		{http.MethodGet, "/api/v2/comments/{id}", nil, false, apicode.CommentNotFound},
		{http.MethodPatch, "/api/v2/comments/{id}", edit, false, apicode.CommentNotFound},
		{http.MethodDelete, "/api/v2/comments/{id}", nil, false, apicode.CommentNotFound},
		{http.MethodGet, "/api/v2/comments/{id}/corrections", nil, false, apicode.CommentNotFound},
		{http.MethodPost, "/api/v2/comments/{id}/deliveries", retry, false, apicode.CommentNotFound},
		{http.MethodPut, "/api/v2/comments/{id}/deliveries/1/state", takeState, true, apicode.CommentNotFound},
		{http.MethodPost, "/api/v2/comments/{id}/replies", reply, true, apicode.CommentNotFound},
	}
	naming := func(id string) int {
		count := 0
		for _, statement := range statements.Matching() {
			if slices.ContainsFunc(statement.Args, func(arg any) bool {
				return reflect.ValueOf(arg).Kind() != reflect.Pointer && strings.Contains(fmt.Sprint(arg), id)
			}) {
				count++
			}
		}
		return count
	}
	ask := func(what, id, person string) []int {
		t.Helper()
		reads := make([]int, len(routes))
		for index, route := range routes {
			before := naming(id)
			path := strings.Replace(route.path, "{id}", id, 1)
			var answer *httptest.ResponseRecorder
			if route.asSession {
				answer = apitest.BearerRequest(t, f.Handler, route.method, path, route.body)
			} else {
				answer = f.Send(t, route.method, path, route.body, person)
			}
			apitest.WantAccess(t, what+", "+route.method+" "+route.path, answer, http.StatusNotFound, route.code)
			reads[index] = naming(id) - before
		}
		return reads
	}
	ask("a missing message with every project open", uuid.NewString(), apitest.AccessFull)
	f.MakePrivate(t, "HUSHED")
	ofHidden := ask("a message of a private project", hidden, apitest.AccessRestricted)
	ofMissing := ask("a missing message beside a private project", uuid.NewString(), apitest.AccessRestricted)
	for index, route := range routes {
		if route.asSession && (ofHidden[index] == 0 || ofHidden[index] != ofMissing[index]) {
			t.Errorf("%s %s names a hidden message in %d statements and a missing one in %d, want the same number",
				route.method, route.path, ofHidden[index], ofMissing[index])
		}
	}
}
