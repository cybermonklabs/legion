//go:build testhooks

package conversations_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestAPostHasThePartsThatItsReaderAsksFor reads a comment with an answer, a mention and no delivery.
func TestAPostHasThePartsThatItsReaderAsksFor(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "QUAY", "name": "Quay"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the project: %d %s", created.Code, created.Body)
	}
	issue := apitest.CreatedIssue(t, "file an issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": "QUAY", "title": "Paint the quay", "force": true}, "alice"))
	write := func(method, path string, body map[string]any) string {
		t.Helper()
		return testserver.CreatedID(t, apitest.DispatchRequest(t, handler, method, path, body, "alice"))
	}
	comments := "/api/v2/issues/" + issue.Key + "/comments"
	root := write(http.MethodPost, comments, map[string]any{"body": "Which **colour**?"})
	answer := write(http.MethodPost, comments, map[string]any{"body": "Green.", "reply_to": root})
	second := write(http.MethodPost, comments, map[string]any{"body": "Or blue.", "reply_to": answer})
	ctx := testserver.WithAdmittedCaller(t, served, apitest.NewDispatchRequest(t, http.MethodGet, comments, nil, "alice")).Context()
	read := func(parts conversations.PostParts, ids ...string) []conversations.PostRead {
		t.Helper()
		posts, err := conversations.Of(served.Server).ReadPosts(ctx, core.Queryer(database.Pool), ids, parts)
		if err != nil {
			t.Fatal(err)
		}
		return posts
	}

	plain := read(conversations.PostParts{}, root)
	if len(plain) != 1 || plain[0].Body != "Which **colour**?" || plain[0].BodyTree != nil || plain[0].Deliveries != nil || plain[0].Replies != nil || plain[0].Mentions == nil {
		t.Errorf("without a part, the post is %+v, want its text and its mentions alone", plain)
	}
	whole := read(conversations.PostParts{Trees: true, Deliveries: true, Replies: true}, answer, root)
	if len(whole) != 2 || whole[0].ID != answer || whole[1].ID != root {
		t.Fatalf("the posts are %+v, want the answer and then the first comment", whole)
	}
	below := func(replies []displaymodel.CommentItem) []string {
		ids := []string{}
		for _, reply := range replies {
			ids = append(ids, reply.ID)
			if reply.BodyTree == nil || reply.Deliveries == nil || reply.State != nil || reply.WordsRevision == nil {
				t.Errorf("a reply is %+v, want its tree, its deliveries, its revision and no state", reply)
			}
		}
		return ids
	}
	if got, want := [][]string{below(whole[0].Replies), below(whole[1].Replies)}, [][]string{{second}, {answer, second}}; !reflect.DeepEqual(got, want) {
		t.Errorf("below the posts stand %v, want %v", got, want)
	}
	if whole[1].BodyTree == nil || whole[1].Deliveries == nil || *whole[1].State != "open" {
		t.Errorf("the first comment is %+v, want its tree, no delivery in an empty list, and open", whole[1])
	}
	if got := read(conversations.PostParts{Replies: true}); got == nil || len(got) != 0 {
		t.Errorf("no id gives %v, want an empty list", got)
	}

	edit := func(revision string) int {
		return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+root, map[string]any{"body": "Which colour, then?", "words_revision": revision}, "alice").Code
	}
	if first, repeated := edit(*plain[0].WordsRevision), edit(*plain[0].WordsRevision); first != http.StatusOK || repeated != http.StatusConflict {
		t.Errorf("an edit from the post's words_revision: %d, and a second one from it: %d, want 200 and 409", first, repeated)
	}
}
