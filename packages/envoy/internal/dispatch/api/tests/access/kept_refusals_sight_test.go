//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const wordsOfAnyKeptRefusal = "this request was refused when it was first sent: send it under a new Idempotency-Key to read why"

func TestAKeptRefusalNamesNoIssueThatItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	root := apitest.SightHidden + "-1"
	f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, SpecRoots: root}), func(f *testserver.SightFixture) {
		terms := testserver.UploadFormDocument(t, f.Rig.Handler, f.Hidden.Issue, "terms.md", apitest.TermsMd(apitest.TermLine("gale", "A strong wind.")))
		apitest.ApproveFormDocument(t, f.Rig.Handler, terms.ID)
		testserver.SeedProject(t, f.Rig, "THIRD", "Third")
	})
	apitest.SeedExec(t, f.Rig.Database, "a second private project, which the person doesn't see",
		`update projects set owner = 'stranger@example.com', visibility = 'private' where key = 'THIRD'`)
	under := apitest.CreatedIssue(t, "file SEEN's issue that defines gale again", apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Defines gale again", "parent": root, "force": true,
			"spec": apitest.SpecWithTerms(apitest.TermLine("gale", "A light wind."))}, "alice"))
	testserver.AwaitSettled(t, f.Rig.Database, under.PrimaryArtifactID)

	agent, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	says := apitest.PersonScopedTokenAnswer(agent.Jkt)
	says.Person, says.Session, says.Projects = apitest.SightControl, "ses-"+uuid.NewString(), []string{apitest.SightSeen}
	f.Rig.Broker.Says(token, says)

	paths := []string{"/api/v1/artifacts/" + under.PrimaryArtifactID + "/approval-requests", "/api/v2/artifacts/" + under.PrimaryArtifactID + "/approval-requests"}
	keys := []string{uuid.NewString(), uuid.NewString()}
	byThePerson := func(at int) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, f.Rig.Handler, http.MethodPost, paths[at], map[string]any{}, apitest.SightControl, keys[at])
	}
	requireCodeAlone := func(who string, at int, answer *httptest.ResponseRecorder) {
		t.Helper()
		code, words := testserver.RefusalOf(t, answer)
		if !apitest.Replayed(answer) || answer.Code != http.StatusConflict || code != "SPEC_FORM" || words != wordsOfAnyKeptRefusal ||
			strings.Contains(answer.Body.String(), apitest.SightHidden) || strings.Contains(answer.Body.String(), "gale") {
			t.Errorf("%s: %s repeats: %d %s, want the kept 409 SPEC_FORM without its reason", paths[at], who, answer.Code, answer.Body.String())
		}
	}
	for at, path := range paths {
		first := byThePerson(at)
		if first.Code != http.StatusConflict || apitest.Replayed(first) || !strings.Contains(first.Body.String(), root) {
			t.Fatalf("%s: %d %s, want 409 SPEC_FORM that names %s", path, first.Code, first.Body.String(), root)
		}
		if again := byThePerson(at); !apitest.Replayed(again) || again.Code != first.Code || again.Body.String() != first.Body.String() {
			t.Errorf("%s: the person, who sees each issue that it names, repeats: %d %s, want the first answer %s", path, again.Code, again.Body.String(), first.Body.String())
		}
		request := agent.Presenting(t, http.MethodPost, path, token, map[string]any{})
		request.Header.Set(contracts.IdempotencyKeyHeader, keys[at])
		requireCodeAlone("an agent of the person with a token for SEEN", at, f.Rig.Serve(request))
	}
	for _, planted := range []struct {
		names, words string
		status       int
		whole        bool
	}{
		{"a public issue", "see " + under.Key, http.StatusConflict, true},
		{"a project that the person sees", "see the project " + apitest.SightHidden, http.StatusConflict, true},
		{"a project that the person doesn't see", "see the project THIRD", http.StatusConflict, false},
		{"the document of the path", "see " + under.PrimaryArtifactID, http.StatusConflict, true},
		{"an item by an id that says nothing of its place", "see " + uuid.NewString(), http.StatusConflict, false},
		{"an item that the request named and that isn't there", "no comment " + uuid.NewString(), http.StatusNotFound, true},
	} {
		apitest.SeedExec(t, f.Rig.Database, "a kept refusal that names "+planted.names, `update request_keys
			set status = $2, response = convert_to($3, 'UTF8') where idempotency_key = $1`, keys[0], planted.status, `{"code":"SPEC_FORM","error":"`+planted.words+`"}`)
		if _, words := testserver.RefusalOf(t, byThePerson(0)); (words == planted.words) != planted.whole || !planted.whole && words != wordsOfAnyKeptRefusal {
			t.Errorf("a kept refusal that names %s comes back as %q, want its own words: %t", planted.names, words, planted.whole)
		}
	}
	apitest.SeedExec(t, f.Rig.Database, "the person loses HIDDEN", `delete from project_access where project_key = $1 and principal = $2`, apitest.SightHidden, apitest.SightControl)
	requireCodeAlone("the person, who has lost HIDDEN,", 1, byThePerson(1))
}

func TestAKeptApprovalRequestNamesNoRootThatItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	root := apitest.SightHidden + "-1"
	f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, SpecRoots: root}), nil)
	under := apitest.CreatedIssue(t, "file SEEN's issue under the root", apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Breaks no rule", "parent": root, "force": true,
			"spec": "# The Spec\n\nThe design of the written account.\n"}, "alice"))
	testserver.AwaitSettled(t, f.Rig.Database, under.PrimaryArtifactID)
	agent, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	says := apitest.PersonScopedTokenAnswer(agent.Jkt)
	says.Person, says.Session, says.Projects = apitest.SightControl, "ses-"+uuid.NewString(), []string{apitest.SightSeen}
	f.Rig.Broker.Says(token, says)

	path, key := "/api/v1/artifacts/"+under.PrimaryArtifactID+"/approval-requests", uuid.NewString()
	first := apitest.KeyedRequest(t, f.Rig.Handler, http.MethodPost, path, map[string]any{}, apitest.SightControl, key)
	apitest.RequireTaken(t, "ask for the approval", first, http.StatusCreated)
	if !strings.Contains(first.Body.String(), `"spec_form"`) || !strings.Contains(first.Body.String(), root) {
		t.Fatalf("the approval request answers %s, want its spec_form with the root %s", first.Body.String(), root)
	}
	again := apitest.KeyedRequest(t, f.Rig.Handler, http.MethodPost, path, map[string]any{}, apitest.SightControl, key)
	if !apitest.Replayed(again) || !strings.Contains(again.Body.String(), root) {
		t.Errorf("the person, who sees every project, repeats: %d %s, want the root %s", again.Code, again.Body.String(), root)
	}
	request := agent.Presenting(t, http.MethodPost, path, token, map[string]any{})
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	repeated := f.Rig.Serve(request)
	if !apitest.Replayed(repeated) || repeated.Code != http.StatusCreated || strings.Contains(repeated.Body.String(), "spec_form") ||
		strings.Contains(repeated.Body.String(), apitest.SightHidden) || !strings.Contains(repeated.Body.String(), `"ask"`) {
		t.Errorf("an agent of the person with a token for SEEN repeats: %d %s, want the kept request without spec_form", repeated.Code, repeated.Body.String())
	}
}
