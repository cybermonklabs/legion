package routes

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestGitHubProxyEnforcesViewerRepositories(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into people (email, member_kind) values
			('alice@rls.example','full'), ('bob@rls.example','full'), ('lena@rls.example','restricted');
		insert into projects (key,name,owner,default_assignee,visibility) values
			('PUB','Public','alice@rls.example','alice@rls.example','public'),
			('HIDDEN','Private','alice@rls.example','alice@rls.example','private');
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('PUB','person','lena@rls.example','{"kind":"user","id":"alice@rls.example"}');
		insert into repo_projects (repo,project,created_by) values
			('acme/public','PUB','{"kind":"user","id":"alice@rls.example"}'),
			('acme/hidden','HIDDEN','{"kind":"user","id":"alice@rls.example"}');
	`); err != nil {
		t.Fatal(err)
	}

	// Count installations independently of reads so a late denial cannot pass.
	var hiddenLookups, unmappedLookups atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.ToLower(r.URL.Path)
		switch {
		case r.Method == http.MethodGet && path == "/repos/acme/uninstalled/installation":
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/installation"):
			switch path {
			case "/repos/acme/hidden/installation":
				hiddenLookups.Add(1)
			case "/repos/acme/unmapped/installation":
				unmappedLookups.Add(1)
			case "/repos/acme/public/installation":
			default:
				t.Errorf("unexpected installation lookup %s", path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			fmt.Fprint(w, `{"id":11,"app_slug":"envoy","permissions":{"pull_requests":"read"}}`)
		case r.Method == http.MethodPost && path == "/app/installations/11/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_rls","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/pulls/1"):
			fmt.Fprintf(w, `{"sentinel":%q}`, path)
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)
	_, pem := githubtest.Key(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	app, err := BuildAppContext(withDocuments(t, AppContextOptions{
		SigningKey: testSigningKey, People: people, Identity: identity.HeaderIdentity{People: people},
		Store: storetest.Request(t, database), System: database, App: &auth.AppConfig{ClientID: "Iv1.rls", PEM: pem},
		GitHubAPIBase: upstream.URL, Lifetime: t.Context(),
	}))
	if err != nil {
		t.Fatal(err)
	}
	handler, background := New(app)
	t.Cleanup(background.Wait)
	read := func(login, repo string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://dispatch.test"+githubapi.Prefix+"repos/"+repo+"/pulls/1", nil)
		req.Header.Set("X-Dispatch-User", login+"@rls.example")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	missing := read("bob", "acme/uninstalled")
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"GITHUB_APP_NOT_INSTALLED"`) {
		t.Fatalf("uninstalled repository = %d %s; want the actual not-installed response", missing.Code, missing.Body)
	}
	for _, row := range []struct{ login, repo string }{
		{"bob", "Acme/Hidden"}, {"lena", "acme/hidden"}, {"lena", "acme/unmapped"},
	} {
		beforeHidden, beforeUnmapped := hiddenLookups.Load(), unmappedLookups.Load()
		response := read(row.login, row.repo)
		if hiddenLookups.Load() != beforeHidden || unmappedLookups.Load() != beforeUnmapped {
			t.Errorf("%s reached the GitHub App installation lookup for %s without repository access", row.login, row.repo)
		}
		if got := strings.ReplaceAll(response.Body.String(), row.repo, "<repo>"); response.Code != missing.Code || got != strings.ReplaceAll(missing.Body.String(), "acme/uninstalled", "<repo>") {
			t.Errorf("%s reading %s = %d %s; want the same response as an uninstalled repository", row.login, row.repo, response.Code, response.Body)
		}
	}
	for _, row := range []struct{ login, repo string }{
		{"bob", "acme/unmapped"}, {"alice", "acme/hidden"}, {"lena", "acme/public"},
	} {
		response := read(row.login, row.repo)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"sentinel":"/repos/`+row.repo+`/pulls/1"`) {
			t.Errorf("%s reading %s = %d %s; want GitHub's successful read", row.login, row.repo, response.Code, response.Body)
		}
	}
	// A privileged read must not make the shared proxy cache bypass the repository gate.
	before := hiddenLookups.Load()
	if response := read("bob", "acme/hidden"); response.Code != missing.Code || hiddenLookups.Load() != before {
		t.Errorf("cached hidden repository reached bob or GitHub: %d %s", response.Code, response.Body)
	}
}
