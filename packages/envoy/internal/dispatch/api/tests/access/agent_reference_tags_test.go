//go:build testhooks

package access_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestAReferencesTagEndsWithItsReadersSightOfAnAgent: a reader holds the answers of the graph's tagged routes, each of
// which names an agent. Once the agent's project is private, no tag from before keeps that name on the reader's page. The
// tag of the new answer holds, and while everything is public the first one does.
//
// Control: tag each answer by its content alone, before the agent is taken out of it.
func TestAReferencesTagEndsWithItsReadersSightOfAnAgent(t *testing.T) {
	t.Parallel()
	const reader = "bob"
	rig := newAgentAuthorRig(t)
	apitest.PlaceSession(t, rig.Database, agentOfHidden, apitest.PrivateTestProject, apitest.BrokerTestPerson)
	citing := rig.Issue(t, apitest.BrokerTestProject, "Cites the other", nil)
	comment := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+citing+"/comments",
		map[string]any{"body": "See dispatch://" + rig.issue + " first."}))
	author := `{"kind":"session","id":"` + agentOfHidden + `"}`
	apitest.SeedExec(t, rig.Database, "the agent wrote the comment", `update comments set author = $2::jsonb where id = $1::uuid`, comment, author)
	apitest.SeedExec(t, rig.Database, "the agent filed the issue", `update issues set created_by = $2::jsonb where key = $1`, citing, author)

	ref := url.QueryEscape("dispatch://" + citing + "/comment/" + comment)
	paths := []string{
		"/api/v1/issues/" + rig.issue + "/references",
		"/api/v1/issues/" + rig.issue + "/references?versions=latest&direction=in",
		"/api/v2/issues/" + rig.issue + "/references?relation=linked_from",
		"/api/v1/reference-targets?ref=" + ref,
		"/api/v2/reference-targets?ref=" + ref,
	}
	read := func(path, tag, what string, status int) (string, string) {
		t.Helper()
		response := testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: reader, Etag: tag})
		if response.Code != status {
			t.Fatalf("%s: GET %s is %d %s, want %d", what, path, response.Code, response.Body, status)
		}
		return response.Header().Get("ETag"), response.Body.String()
	}
	named := map[string]string{}
	for _, path := range paths {
		tag, body := read(path, "", "while everything is public", http.StatusOK)
		if tag == "" || !strings.Contains(body, agentOfHidden) {
			t.Fatalf("while everything is public, GET %s has the tag %q and answers %s, want a tag and the agent's name", path, tag, body)
		}
		read(path, tag, "a repeat while everything is public", http.StatusNotModified)
		named[path] = tag
	}

	rig.MakePrivate(t)
	for _, path := range paths {
		tag, body := read(path, named[path], "a repeat of the tag from before", http.StatusOK)
		if strings.Contains(body, agentOfHidden) || !strings.Contains(body, `"id":"`+contracts.DispatchHiddenWorkflowActorID+`"`) {
			t.Errorf("once the agent is hidden, GET %s answers %s, want Dispatch in its place", path, body)
		}
		if tag == "" || tag == named[path] {
			t.Errorf("once the agent is hidden, GET %s has the tag %q, want another than %q", path, tag, named[path])
		}
		read(path, tag, "a repeat once the agent is hidden", http.StatusNotModified)
	}
}
