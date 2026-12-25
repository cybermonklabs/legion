package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type repositoryProxyFacts struct{ calls atomic.Int64 }

func (f *repositoryProxyFacts) PullRequest(context.Context, string, int) (githubapi.PullRequest, bool, error) {
	f.calls.Add(1)
	return githubapi.PullRequest{State: "open", Title: "stored repository answer"}, true, nil
}

func (f *repositoryProxyFacts) Head(context.Context, string, string) (githubapi.Head, bool, error) {
	f.calls.Add(1)
	return githubapi.Head{}, true, nil
}

func TestGitHubProxyEnforcesViewerRepositories(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into people (email, member_kind) values
			('inside@example.com', 'full'), ('outside@example.com', 'full'), ('limited@example.com', 'restricted');
		insert into projects (key, name, default_assignee) values
			('SEEN', 'Seen', 'inside@example.com'), ('OPEN', 'Open', 'inside@example.com');
		insert into project_access (project_key, principal_kind, principal, added_by)
			values ('OPEN', 'person', 'limited@example.com', '{"kind":"user","id":"inside@example.com"}');
		insert into repo_projects (repo, project, created_by) values
			('acme/secret', 'SEEN', '{"kind":"user","id":"inside@example.com"}'),
			('acme/owned', 'OPEN', '{"kind":"user","id":"inside@example.com"}');
	`); err != nil {
		t.Fatal(err)
	}
	var calls, secretCalls atomic.Int64
	upstream := githubtest.Server(t, githubtest.Spec{Record: func(r *http.Request) {
		calls.Add(1)
		if strings.HasPrefix(r.URL.Path, "/repos/acme/secret/") {
			secretCalls.Add(1)
		}
	}, Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/installation"):
			if strings.Contains(r.URL.Path, "/missing/") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{"id":101,"permissions":{"contents":"read","pull_requests":"read","issues":"read","checks":"read","actions":"read"}}`))
		case r.URL.Path == "/app/installations/101/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"test-token","expires_at":"2099-01-01T00:00:00Z","permissions":{"contents":"read","pull_requests":"read","issues":"read","checks":"read","actions":"read"}}`))
		case r.URL.Path == "/repos/acme/redirect/pulls/1":
			http.Redirect(w, r, githubtest.URL(r, "/repos/acme/secret/pulls/1"), http.StatusMovedPermanently)
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			_, _ = w.Write([]byte(`{"check_runs":[]}`))
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			_, _ = w.Write([]byte(`{"total_count":0,"workflow_runs":[]}`))
		default:
			_, _ = w.Write([]byte(`{"number":1,"title":"upstream repository answer"}`))
		}
	}})
	_, key := githubtest.Key(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	facts := &repositoryProxyFacts{}
	ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
		SigningKey: testSigningKey, Store: database, People: people,
		Identity: identity.HeaderIdentity{People: people}, Lifetime: t.Context(),
		App: &auth.AppConfig{ID: 4242, ClientID: "Iv1.repository", PEM: key}, GitHubAPIBase: upstream,
		GitHubFacts: facts,
	}))
	if err != nil {
		t.Fatal(err)
	}
	handler, background := New(ctx)
	cleanupRouterBackground(t, background)
	read := func(person, path string, forceGitHub bool) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://dispatch.test"+path, nil)
		req.Header.Set("X-Dispatch-User", person)
		if forceGitHub {
			req.Header.Set(githubapi.SourceHeader, githubapi.SourceGitHub)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	const headSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	paths := func(repository string) []string {
		return []string{
			githubapi.Prefix + "repos/" + repository + "/pulls/1",
			githubapi.Prefix + "repos/" + repository + "/issues/1",
			githubapi.Prefix + "repos/" + repository + "/commits/" + headSHA + "/check-runs",
			githubapi.Prefix + "repos/" + repository + "/actions/runs?head_sha=" + headSHA,
		}
	}
	for _, target := range paths("acme/secret") {
		for _, force := range []bool{false, true} {
			if response := read("inside@example.com", target, force); response.Code != http.StatusOK {
				t.Fatalf("warm visible answers for %s: %d %s", target, response.Code, response.Body.String())
			}
		}
	}
	if err := database.PrepareRepositoryPrivacy(t.Context(), "SEEN"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'SEEN'`); err != nil {
		t.Fatal(err)
	}
	beforeCalls, beforeFacts := calls.Load(), facts.calls.Load()
	for _, person := range []string{"outside@example.com", "limited@example.com"} {
		for _, target := range paths("acme/secret") {
			for _, force := range []bool{false, true} {
				response := read(person, target, force)
				var answer map[string]string
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusNotFound || answer["code"] != "GITHUB_APP_NOT_INSTALLED" || response.Header().Get("Location") != "" {
					t.Errorf("hidden %s for %s: %d %s %v", target, person, response.Code, response.Body.String(), response.Header())
				}
			}
		}
		for _, version := range []string{"/api/v1/github/app-installation/acme/secret", "/api/v2/repositories/acme/secret/app-installation"} {
			response := read(person, version, false)
			if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != `{"installed":false}` {
				t.Errorf("hidden installation: %d %s", response.Code, response.Body.String())
			}
		}
	}
	if calls.Load() != beforeCalls || facts.calls.Load() != beforeFacts {
		t.Fatalf("hidden reads reached GitHub %d times and stored facts %d times", calls.Load()-beforeCalls, facts.calls.Load()-beforeFacts)
	}
	for _, target := range paths("acme/owned") {
		if response := read("limited@example.com", target, true); response.Code != http.StatusOK {
			t.Fatalf("limited member reading owned %s: %d %s", target, response.Code, response.Body.String())
		}
	}
	for _, target := range paths("acme/unowned") {
		if response := read("outside@example.com", target, true); response.Code != http.StatusOK {
			t.Fatalf("full member reading unowned %s: %d %s", target, response.Code, response.Body.String())
		}
	}
	beforeCalls, beforeFacts = calls.Load(), facts.calls.Load()
	for _, target := range paths("acme/unowned") {
		if response := read("limited@example.com", target, false); response.Code != http.StatusNotFound {
			t.Fatalf("limited member reading unowned %s: %d %s", target, response.Code, response.Body.String())
		}
	}
	if calls.Load() != beforeCalls || facts.calls.Load() != beforeFacts {
		t.Fatal("limited member's unowned reads reached GitHub or stored facts")
	}
	beforeSecret := secretCalls.Load()
	response := read("outside@example.com", githubapi.Prefix+"repos/acme/redirect/pulls/1", true)
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"GITHUB_APP_NOT_INSTALLED"`) || response.Header().Get("Location") != "" || strings.Contains(response.Body.String(), "acme/secret") {
		t.Fatalf("redirect to hidden repository: %d %s %v", response.Code, response.Body.String(), response.Header())
	}
	if secretCalls.Load() != beforeSecret {
		t.Fatal("redirect sent a request to the hidden repository")
	}
}
