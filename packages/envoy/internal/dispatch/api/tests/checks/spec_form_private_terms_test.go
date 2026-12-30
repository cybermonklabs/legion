//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

// TestAPrivateProjectsTermsCountForThatProjectAlone: a term that an approved document of a private project defines stops
// no document outside the project, whoever approves it, and still stops a second definition inside it. The list is read
// as store.OwnerJudgesSpecForm, so the answer does not follow what the approver sees. While the project is public its
// term counts for everybody's documents.
func TestAPrivateProjectsTermsCountForThatProjectAlone(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	apitest.CreateTestProject(t, tree.Handler, "HUSH")
	file := func(project, title string, lines ...string) apitest.FormIssue {
		t.Helper()
		response := apitest.DispatchRequest(t, tree.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": title, "spec": apitest.SpecWithTerms(lines...), "parent": tree.Root, "force": true,
		}, "alice")
		apitest.RequireTaken(t, "file "+title, response, http.StatusCreated)
		return apitest.DecodeBody[apitest.FormIssue](t, response)
	}
	approve := func(login string, issue apitest.FormIssue) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, tree.Handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews",
			map[string]any{"state": "approved"}, login)
	}
	const heartbeat, otherHeartbeat = "The registration that a session sends again every 90 seconds.", "The sign that a session is there."
	defined := file("HUSH", "The terms of another project", apitest.TermLine("lease", apitest.LeaseDefinition), apitest.TermLine("heartbeat", heartbeat))
	apitest.ApproveFormDocument(t, tree.Handler, defined.PrimaryArtifactID)
	where := alreadyDefines("spec.md version 1 of " + defined.Key)
	type second struct {
		reader, login, term, definition string
		issue                           apitest.FormIssue
	}
	outside := []second{
		{reader: "a person outside the project", login: "bob", term: "lease", definition: apitest.OtherLease,
			issue: file("ACME", "Defines lease again", apitest.TermLine("lease", apitest.OtherLease))},
		{reader: "a member of the project", login: "alice", term: "heartbeat", definition: otherHeartbeat,
			issue: file("ACME", "Defines heartbeat again", apitest.TermLine("heartbeat", otherHeartbeat))},
	}
	inside := file("HUSH", "Defines lease again beside its own project", apitest.TermLine("lease", apitest.OtherLease))
	requireRefused := func(what string, response *httptest.ResponseRecorder, issue apitest.FormIssue, term, definition string) {
		t.Helper()
		requireFormRefusal(t, what, response, specform.ActApproval,
			definitionFinding("spec.md", issue.PrimaryArtifactID, 1, term, definition, "term-second-definition", where))
	}
	for _, each := range outside {
		requireRefused(each.reader+" while nothing is private", approve(each.login, each.issue), each.issue, each.term, each.definition)
	}

	testserver.HideProject(t, tree.Database, tree.Deps, "HUSH")
	requireRefused("a second definition inside the private project", approve("alice", inside), inside, "lease", apitest.OtherLease)
	for _, each := range outside {
		testserver.RequireTerms(t, tree.Handler, each.issue.PrimaryArtifactID)
	}
	for _, each := range outside {
		apitest.RequireTaken(t, each.reader+" approves a term that a private document defines", approve(each.login, each.issue), http.StatusCreated)
	}
}
