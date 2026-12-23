package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("parent-approvals", parentApprovalsTourSteps) }

func parentApprovalsTourSteps() []tourStep {
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/parent-approvals", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				parent := tour.issue(t)
				request, spec := parentApprovalCreateRequest(t, tour.handler, parent.Key, tour.brokerSays)
				awaitSettled(t, tour.database, spec)
				return request
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.ProjectScope}},
		},
	}
}

// A new spec with no requirements or term definitions needs no map to approved parent work.
func parentApprovalCreateRequest(t *testing.T, handler http.Handler, parent string, brokerSays func(string, ciphertoken.Introspection)) (tourRequest, string) {
	t.Helper()
	project := legionProjectOf(parent)
	child := asOfIssue(t, handler, map[string]any{
		"project": project, "parent": parent, "title": "Describe the child's context",
		"spec": "# Context\n\nNo requirement here.\n",
	})
	caller := newBrokerCaller(t)
	architect := liveNamedToken(caller.jkt)
	architect.Projects = []string{project}
	architectToken := "a-parent-approval-architect-token-" + child.Key
	brokerSays(architectToken, architect)
	daemonToken := "a-parent-approval-daemon-token-" + child.Key
	brokerSays(daemonToken, liveDaemonTokenOf(caller.jkt, project))

	published := httptest.NewRecorder()
	handler.ServeHTTP(published, caller.presenting(t, http.MethodPut, "/api/v2/issues/"+parent+"/role-holder-session-set", daemonToken,
		map[string]any{"holders": parentApprovalArchitectHolder(parent, architect.Session)}))
	requireTaken(t, "publish the parent architect of "+parent, published, http.StatusOK)

	return tourRequest{
		Path: map[string]string{"key": child.Key},
		Body: map[string]any{"spec_version": 1},
		As:   tourCaller{Token: architectToken, Broker: caller},
	}, child.PrimaryArtifactID
}
