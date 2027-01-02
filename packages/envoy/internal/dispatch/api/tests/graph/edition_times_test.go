//go:build testhooks

package graph_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// An edition has no time of its own where the copy found none. The edition before it says when it was replaced, and every
// read of the parts and of the earlier words answers as it does with the time.
func TestAnEditionWithNoTimeBeganWhenTheOneBeforeItWasReplaced(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Edition times", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha.\n\nBeta.\n\nGamma."}, "alice")
	apitest.RequireEdit(t, "reword b2", apitest.EditCommentAs(t, handler, comment.ID, "Alpha.\n\nBeta, reworded.\n\nGamma.", nil, nil))
	apitest.RequireEdit(t, "remove b3", apitest.EditCommentAs(t, handler, comment.ID, "Alpha.\n\nBeta, reworded.", nil, nil))

	block := "dispatch://" + issue.Key + "/comment/" + comment.ID + "#b-"
	routes := []string{
		"/api/v1/references?to=" + url.QueryEscape(block+"b2"),
		"/api/v1/references?to=" + url.QueryEscape(block+"b3@v1"),
		"/api/v1/comments/" + comment.ID + "/blocks",
		"/api/v1/comments/" + comment.ID + "/history",
		"/api/v2/comments/" + comment.ID + "/corrections",
	}
	read := func(route string) string {
		t.Helper()
		return apitest.WantStatus(t, "GET "+route, apitest.DispatchRequest(t, handler, http.MethodGet, route, nil, "alice"), http.StatusOK).Body.String()
	}
	setTimes := func(what, at string) {
		t.Helper()
		apitest.SeedExec(t, database, what, `
			with no_copy as (select set_config('dispatch.copy_mirrors', 'on', true) as set)
			update text_editions e set at = `+at+` from no_copy, text_editions prior
			where no_copy.set = 'on' and e.comment_id = $1::uuid and prior.comment_id = e.comment_id and prior.place = e.place - 1`, comment.ID)
	}
	setTimes("give each later edition the time at which the one before it was replaced", "prior.replaced_at")
	timed := make([]string, len(routes))
	for index, route := range routes {
		timed[index] = read(route)
	}
	setTimes("take those times away", "null")
	for index, route := range routes {
		if untimed := read(route); untimed != timed[index] {
			t.Errorf("GET %s answers %s, want the answer with the times, %s", route, untimed, timed[index])
		}
	}
}
