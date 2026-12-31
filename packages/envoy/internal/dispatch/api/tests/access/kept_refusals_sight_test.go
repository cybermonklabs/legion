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
	})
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
			t.Errorf("%s: the person, who sees every project, repeats: %d %s, want the first answer %s", path, again.Code, again.Body.String(), first.Body.String())
		}
		request := agent.Presenting(t, http.MethodPost, path, token, map[string]any{})
		request.Header.Set(contracts.IdempotencyKeyHeader, keys[at])
		requireCodeAlone("an agent of the person with a token for SEEN", at, f.Rig.Serve(request))
	}
	apitest.SeedExec(t, f.Rig.Database, "the person loses HIDDEN", `delete from project_access where project_key = $1 and principal = $2`, apitest.SightHidden, apitest.SightControl)
	for at := range paths {
		requireCodeAlone("the person, who has lost HIDDEN,", at, byThePerson(at))
	}
}
