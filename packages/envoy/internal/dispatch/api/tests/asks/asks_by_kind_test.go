//go:build testhooks

package asks_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

// TestTheListOfAsksKeepsTheAsksOfOneKind reads the asks of a person, of an issue and of a past time by
// kind=: the requests for an approval, and all other asks. The counts are those of the asks that it keeps.
func TestTheListOfAsksKeepsTheAsksOfOneKind(t *testing.T) {
	t.Parallel()
	const project = "KINDS"
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, project, "Work with a spec", "Build it.")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"default_assignee": "alice"}, "alice")
	approval := testserver.OpenApprovalAsk(t, handler, issue.PrimaryArtifactID)
	question := testserver.OpenAskAs(t, handler, issue.Key, "ses_acacacacacac", "Which day?")
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	for _, list := range []string{
		"waiting_on=me&state=open&sort=created_at", "waiting_on=me&state=open&project=" + project + "&sort=created_at",
		"issue=" + issue.Key, "project=" + project + "&sort=created_at&as_of=" + cut.String(),
	} {
		for kind, want := range map[string][]string{"": {approval, question}, "&kind=approval": {approval}, "&kind=question": {question}} {
			target := "/api/v2/asks?" + list + kind
			answer := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			apitest.RequireTaken(t, "GET "+target, answer, http.StatusOK)
			page := apitest.DecodeBody[askroutes.AskListV2](t, answer)
			listed := idsOfAsks(page)
			slices.Sort(listed)
			slices.Sort(want)
			if !slices.Equal(listed, want) || page.Total != len(want) || page.Count != len(want) || page.WaitingOnHuman != len(want) || page.WaitingOnAgent != 0 {
				t.Errorf("GET %s lists %v, total %d, count %d, %d waiting on a person and %d on an agent, want %v, all waiting on a person",
					target, listed, page.Total, page.Count, page.WaitingOnHuman, page.WaitingOnAgent, want)
			}
		}
	}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks?kind=action", nil, "alice"), http.StatusBadRequest, "INVALID_QUERY", "kind")
}
