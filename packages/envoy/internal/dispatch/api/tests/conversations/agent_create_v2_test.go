//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAgentV2CreatesUnassignedIssueAndNamedAsk(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateAssigneeProject(t, handler)
	apitest.SeedPeople(t, database, "bob@example.com")
	issueResponse := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": "CORE", "title": "V2 agent create", "unassigned": true, "actor": apitest.SessionActor(),
	}, "agent-token")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("issue: %d %s", issueResponse.Code, issueResponse.Body.String())
	}
	issue := apitest.DecodeBody[apitest.AssigneeIssue](t, issueResponse)
	apitest.ExpectAssignee(t, issue.Assignee, "")
	askResponse := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "V2 named recipient?", "asked_of": "bob@example.com", "actor": apitest.SessionActor(),
	}, "agent-token")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("ask: %d %s", askResponse.Code, askResponse.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, askResponse)
	if ask.AskedOf == nil || *ask.AskedOf != "bob@example.com" || ask.WaitingOnPerson != "bob@example.com" {
		t.Fatalf("ask: asked_of=%v waiting_on_person=%q", ask.AskedOf, ask.WaitingOnPerson)
	}
	invalid := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "V2 unknown recipient?", "asked_of": "unknown@example.com", "actor": apitest.SessionActor(),
	}, "agent-token")
	apitest.ExpectRefusal(t, "v2 unknown recipient", invalid, http.StatusBadRequest, "ASSIGNEE_NOT_ALLOWED")
	conflict := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": "CORE", "title": "V2 conflict", "unassigned": true, "assignee": "bob@example.com", "actor": apitest.SessionActor(),
	}, "agent-token")
	apitest.ExpectRefusal(t, "v2 unassigned with assignee", conflict, http.StatusBadRequest, "INVALID_ISSUE")
}
