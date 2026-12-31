//go:build testhooks

package github_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func (rig *snippetRig) publicProject(t *testing.T, key string) {
	t.Helper()
	apitest.RequireTaken(t, "create project "+key, apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": key, "name": key}, "alice"), http.StatusCreated)
}

// A source and a pull request each name the repository to the forward merges and the proxy, and to a snippet neither does.
func TestASnippetNeedsAProjectDefaultOrAnIssuesRepository(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.handler, "OPEN", "Widgets", "# Spec\n\nThe widgets.\n")
	const actor = `'{"kind":"user","id":"alice"}'`
	for _, link := range []struct{ kind, insert string }{
		{"an architecture source", `insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values ('OPEN', 'acme/widgets', 'main', 1, ` + actor + `)`},
		{"a spec source", `insert into spec_sources (project_key, repo, branch, created_by) values ('OPEN', 'acme/widgets', 'main', ` + actor + `)`},
		{"a linked pull request", `insert into issue_external_links (issue_key, url, kind) values ('` + issue.Key + `', 'https://github.com/acme/widgets/pull/8', 'url')`},
		{"an attributed pull request", `insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ('acme/widgets', 5, repeat('c', 40), 'open', '` + issue.Key + `')`},
	} {
		apitest.SeedExec(t, rig.database, link.kind, link.insert)
		sent := rig.github.Sent()
		for _, login := range []string{"alice", "bob"} {
			answer, body := rig.snippet(t, login, snippetRepository, snippetCommit, "main.go", 3, 0)
			requireNoSnippet(t, login+"'s read once "+link.kind+" of a visible project names the repository", answer, body)
		}
		requireQueries(t, rig.github, sent, 0, "a read that only "+link.kind+" could open")
	}
	apitest.SeedExec(t, rig.database, "the project's default repository", `update projects set default_repo = 'acme/widgets' where key = 'OPEN'`)
	answer, _ := rig.snippet(t, "bob", snippetRepository, snippetCommit, "main.go", 3, 0)
	requireLines(t, answer, snippetCommit, 3, 3)
}

func TestASnippetIsReadBesideAPrivateProjectThatNamesItsRepository(t *testing.T) {
	t.Parallel()
	const admitted, outside = "admitted@example.com", "outside@example.com"
	rig := newSnippetRig(t)
	rig.publicProject(t, "OPEN")
	rig.publicProject(t, "OTHER")
	apitest.SeedExec(t, rig.database, "the project's default repository", `update projects set default_repo = $1 where key = 'OPEN'`, snippetRepository)
	testserver.SeedMember(t, rig.database, rig.deps, admitted, "restricted", "OPEN")
	testserver.SeedMember(t, rig.database, rig.deps, outside, "restricted", "OTHER")

	check := func(when string) {
		t.Helper()
		for _, login := range []string{"alice", "bob", admitted} {
			response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, snippetTarget(snippetRepository, snippetCommit, "main.go", 3, 4), nil, login)
			answer, body := snippetAnswer(t, response)
			if answer.Snippet == nil {
				t.Errorf("%s, %s reads %s, want the lines", when, login, body)
				continue
			}
			requireLines(t, answer, snippetCommit, 3, 4)
		}
		answer, body := rig.snippet(t, outside, snippetRepository, snippetCommit, "main.go", 3, 4)
		requireNoSnippet(t, when+", a limited member of another project", answer, body)
	}
	check("with one public project that names the repository")
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	check("once a private project names it too")
}

// Whether the App is installed on a repository is GitHub's to say, and says nothing of what Dispatch holds. So the answer
// for a repository that only a private project names stays what it was for everybody.
func TestTheInstallationAnswersStayTheSameWhenAProjectTurnsPrivate(t *testing.T) {
	t.Parallel()
	const limited = "limited@example.com"
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		App: &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)},
		GithubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repos/acme/widgets/installation" {
				fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{}}`)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}}),
	})
	apitest.CreateTestProject(t, handler, "VAULT")
	testserver.SeedMember(t, database, deps, limited, "restricted", "VAULT")
	apitest.SeedExec(t, database, "the project's default repository", `update projects set default_repo = 'acme/widgets' where key = 'VAULT'`)

	readers := map[string]func(path string) *httptest.ResponseRecorder{
		"the shared agent token": func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, handler, http.MethodGet, path, nil, "agent-token")
		},
	}
	for name, login := range map[string]string{"the project's owner": "alice", "a full member outside the project": "bob", "a limited member": limited, "nobody": ""} {
		readers[name] = func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		}
	}
	answers := func() map[string]*httptest.ResponseRecorder {
		read := map[string]*httptest.ResponseRecorder{}
		for name, reader := range readers {
			for _, path := range []string{"/api/v1/github/app-installation/%s", "/api/v2/repositories/%s/app-installation"} {
				for _, repository := range []string{"acme/widgets", "acme/gadgets"} {
					target := fmt.Sprintf(path, repository)
					read[name+", GET "+target] = reader(target)
				}
			}
		}
		return read
	}
	public := answers()
	for who, want := range map[string]int{
		"the project's owner": http.StatusOK, "a full member outside the project": http.StatusOK, "the shared agent token": http.StatusOK,
		"a limited member": http.StatusForbidden, "nobody": http.StatusUnauthorized,
	} {
		if got := public[who+", GET /api/v2/repositories/acme/widgets/app-installation"]; got.Code != want {
			t.Errorf("with every project public, %s is answered %d %s, want %d", who, got.Code, got.Body, want)
		}
	}
	apitest.SeedExec(t, database, "make the project private to its owner", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
	for what, got := range answers() {
		if differences := apitest.AnswerDifferences(got, public[what], strings.NewReplacer()); len(differences) > 0 {
			t.Errorf("once the project is private, %s is answered otherwise: %s", what, strings.Join(differences, "; "))
		}
	}
}
