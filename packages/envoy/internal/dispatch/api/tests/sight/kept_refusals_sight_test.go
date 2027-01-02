//go:build testhooks

package sight_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const wordsOfAnyKeptRefusal = "this request was refused when it was first sent: send it under a new Idempotency-Key to read why"

func TestAKeptRefusalKeepsItsCodeAloneForWhoMissesAProject(t *testing.T) {
	t.Parallel()
	root := apitest.SightHidden + "-1"
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, SpecRoots: root}), func(f *routedrives.SightFixture) {
		terms := testserver.UploadFormDocument(t, f.Rig.Handler, f.Hidden.Issue, "terms.md", apitest.TermsMd(apitest.TermLine("gale", "A strong wind.")))
		apitest.ApproveFormDocument(t, f.Rig.Handler, terms.ID)
		testserver.SeedProject(t, f.Rig, "THIRD", "Third")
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
	apitest.SeedExec(t, f.Rig.Database, "a second private project, which the person doesn't see",
		`update projects set owner = 'stranger@example.com', visibility = 'private' where key = 'THIRD'`)
	for at := range paths {
		requireCodeAlone("the person, who misses THIRD,", at, byThePerson(at))
	}
	for _, planted := range []struct {
		says, words string
		status      int
		whole       bool
	}{
		{"names nothing", "no rule holds here", http.StatusConflict, false},
		{"names a public issue", "see " + under.Key, http.StatusConflict, false},
		{"names a hidden project", "see THIRD", http.StatusConflict, false},
		{"names a hidden issue", "see THIRD-1", http.StatusConflict, false},
		{"names a project that isn't there", "see GUESS", http.StatusConflict, false},
		{"names an issue that isn't there", "see GUESS-1", http.StatusConflict, false},
		{"says that a row isn't there", "no comment " + uuid.NewString(), http.StatusNotFound, true},
	} {
		kept, want := `{"code":"SPEC_FORM","error":"`+planted.words+`","next_step":"say more","findings":[],"steps":[]}`+"\n", `{"code":"SPEC_FORM","error":"`+wordsOfAnyKeptRefusal+`"}`+"\n"
		if planted.whole {
			want = kept
		}
		apitest.SeedExec(t, f.Rig.Database, "a kept refusal that "+planted.says,
			`update request_keys set status = $2, response = convert_to($3, 'UTF8') where idempotency_key = $1`, keys[0], planted.status, kept)
		if again := byThePerson(0); again.Code != planted.status || again.Body.String() != want {
			t.Errorf("a kept refusal that %s comes back as %d %q, want %q", planted.says, again.Code, again.Body.String(), want)
		}
	}
}

func TestAKeptApprovalRequestNamesNoRootThatItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	root := apitest.SightHidden + "-1"
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, SpecRoots: root}), nil)
	agent, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	says := apitest.PersonScopedTokenAnswer(agent.Jkt)
	says.Person, says.Session, says.Projects = apitest.SightControl, "ses-"+uuid.NewString(), []string{apitest.SightSeen}
	f.Rig.Broker.Says(token, says)

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			under := apitest.CreatedIssue(t, "file SEEN's issue under the root", apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": apitest.SightSeen, "title": "Breaks no rule on " + version, "parent": root, "force": true,
					"spec": "# The Spec\n\nThe design of the written account.\n"}, "alice"))
			testserver.AwaitSettled(t, f.Rig.Database, under.PrimaryArtifactID)
			path, key := "/api/"+version+"/artifacts/"+under.PrimaryArtifactID+"/approval-requests", uuid.NewString()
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
			if body := first.Body.String(); !strings.HasSuffix(repeated.Body.String(), body[strings.LastIndexByte(body, '}'):]) {
				t.Errorf("the repeat without spec_form ends with %q, want the end of the first answer, %q", repeated.Body.String()[repeated.Body.Len()-2:], body[len(body)-2:])
			}
		})
	}
}
