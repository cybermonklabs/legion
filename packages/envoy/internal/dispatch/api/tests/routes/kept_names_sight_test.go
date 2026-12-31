//go:build testhooks

package routes_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func TestAKeptAnswerShowsNoAgentOfAHiddenProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	testserver.SeedProject(t, rig, repeatsHidden, "Hidden")
	open := testserver.SeedProject(t, rig, repeatsOpen, "Open")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	writer := agentHolding(t, rig, "the hidden project's agent", func(says *ciphertoken.Introspection) {
		says.ProjectScope, says.Projects = ciphertoken.ProjectScopeNamed, []string{repeatsHidden}
	})
	person, other := personAtSignIn(rig.Handler), agentOfThePerson(t, rig, "an agent with a token for another project", repeatsOpen)
	var named []string
	for _, write := range repeatedWrites(open) {
		key := uuid.NewString()
		first := writer.send(t, write.path, write.body, key)
		if first.Code != http.StatusCreated || !write.names || !strings.Contains(first.Body.String(), repeatsHidden) {
			t.Logf("%s by an agent of HIDDEN: %d %s", write.name, first.Code, first.Body.String())
			continue
		}
		named = append(named, write.name)
		if again := person.send(t, write.path, write.body, key); !isKeptAnswer(again, http.StatusCreated) || !strings.Contains(again.Body.String(), repeatsHidden) {
			t.Errorf("%s: the person repeats: %d %s, want the kept answer with its agent", write.name, again.Code, again.Body.String())
		}
		again := other.send(t, write.path, write.body, key)
		if !isKeptAnswer(again, http.StatusCreated) || strings.Contains(again.Body.String(), repeatsHidden) || !strings.Contains(again.Body.String(), `"id":"dispatch"`) {
			t.Errorf("%s: %s repeats: %d %s, want the kept answer with Dispatch in the agent's place", write.name, other.name, again.Code, again.Body.String())
		}
	}
	if want := []string{"a comment on v1", "a comment on v2", "a question of the project"}; !slices.Equal(named, want) {
		t.Errorf("the answers %q name the agent's project, want %q", named, want)
	}
}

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
