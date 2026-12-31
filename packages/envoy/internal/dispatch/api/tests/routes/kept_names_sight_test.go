//go:build testhooks

package routes_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func TestAKeptResultOfAHiddenCheckIsNotRepeated(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	hidden := testserver.SeedProject(t, rig, repeatsHidden, "Hidden")
	testserver.SeedProject(t, rig, repeatsOpen, "Open")
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+hidden.Issue, "verification.md", apitest.TwoChecks)
	child := apitest.CreatedIssue(t, "a child of the hidden issue", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": repeatsOpen, "title": "An open child", "parent": hidden.Issue, "force": true}, apitest.BrokerTestPerson)).Key
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	member := agentOfThePerson(t, rig, "an agent whose token lists both projects", repeatsHidden, repeatsOpen)
	other := agentOfThePerson(t, rig, "an agent with a token for another project", repeatsOpen)
	path, key := "/api/v1/issues/"+child+"/results", uuid.NewString()
	result := apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)
	first := member.send(t, path, result, key)
	requireWritten(t, "a result of the parent's check", first, http.StatusCreated)
	if !strings.Contains(first.Body.String(), hidden.Issue) {
		t.Fatalf("the result names no check of the parent: %s", first.Body.String())
	}
	if again := member.send(t, path, result, key); !isKeptAnswer(again, http.StatusCreated) || again.Body.String() != first.Body.String() {
		t.Errorf("%s repeats: %d %s, want the first answer %s", member.name, again.Code, again.Body.String(), first.Body.String())
	}
	if again := other.send(t, path, result, key); !strings.Contains(again.Body.String(), "ANSWER_NOT_KEPT") || strings.Contains(again.Body.String(), repeatsHidden) {
		t.Errorf("%s repeats: %d %s, want ANSWER_NOT_KEPT without the parent", other.name, again.Code, again.Body.String())
	}
}
