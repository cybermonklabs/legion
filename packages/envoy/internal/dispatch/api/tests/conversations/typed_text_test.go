//go:build testhooks

package conversations_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// TestTextThatNamesAHiddenIssueStaysAsTyped writes a comment that names an issue of another project by its key and by its address.
// Once that project is private, a reader outside it finds the comment as it was typed, on each route that gives it, and nothing else
// of the issue: no title, and its key nowhere beside the text.
func TestTextThatNamesAHiddenIssueStaysAsTyped(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue, hidden := testserver.CreatePlainIssue(t, handler, "OPEN"), testserver.CreatePlainIssue(t, handler, "VAULT")
	const title = "Sealed work"
	apitest.RequireTaken(t, "title the hidden issue", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+hidden,
		map[string]any{"title": title}, "alice"), http.StatusOK)
	testserver.SeedMember(t, database, deps, "full@example.com", "full", "")
	testserver.SeedMember(t, database, deps, "limited@example.com", "restricted", "OPEN")
	typed := "Blocked by " + hidden + " until Monday, see dispatch://" + hidden + " first."
	comment := apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": typed}, "alice")
	apitest.TakeProjectFromTheReader(t, database, deps.Events, "VAULT")
	for _, login := range []string{"full@example.com", "limited@example.com"} {
		for _, path := range []string{
			"/api/v1/issues/" + issue + "/comments", "/api/v2/issues/" + issue + "/comments", "/api/v2/comments/" + comment.ID,
			"/api/v1/issues/" + issue + "/events",
		} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
			apitest.RequireTaken(t, login+" reads "+path, response, http.StatusOK)
			body := response.Body.String()
			if !strings.Contains(body, typed) {
				t.Errorf("%s gives %s no text as it was typed: %s", path, login, body)
			}
			if beside := strings.ReplaceAll(body, typed, ""); strings.Contains(beside, hidden) || strings.Contains(beside, title) {
				t.Errorf("%s names the hidden issue to %s beside the text: %s", path, login, beside)
			}
		}
	}
}
