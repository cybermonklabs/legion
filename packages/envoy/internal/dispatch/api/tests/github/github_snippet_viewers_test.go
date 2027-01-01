//go:build testhooks

package github_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	noSnippetBody    = `{"snippet":null}` + "\n"
	threeLinesOfMain = `{"snippet":{"commit":"` + apitest.SnippetCommit + `","path":"main.go","lines":["line 10","line 11","line 12"]}}` + "\n"
)

func TestASnippetIsTheSameForAViewerOfOneOrOfAllOfTheProjectsThatNameItsRepository(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	const (
		seesNone          = "none@example.com"
		seesDefaultRepo   = "default-repo@example.com"
		seesIssueRepo     = "issue-repo@example.com"
		seesEveryProject  = "alice"
		namedByItsDefault = "VAULT"
		namedByAnIssue    = "DEPOT"
	)
	apitest.SeedPeople(t, rig.Database, seesNone, seesDefaultRepo, seesIssueRepo)
	rig.PrivateProjectNaming(t, namedByItsDefault, apitest.SnippetRepository)
	rig.PrivateProjectNaming(t, namedByAnIssue, "acme/elsewhere")
	if created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": namedByAnIssue, "title": "Widgets", "repo": apitest.SnippetRepository, "force": true,
	}, seesEveryProject); created.Code != http.StatusCreated {
		t.Fatalf("create an issue naming %s: %d %s", apitest.SnippetRepository, created.Code, created.Body.String())
	}
	apitest.AccessWrite(t, rig.Database, "show each project to one more person", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: seesEveryProject}
		if _, _, err := access.AddPrincipal(t.Context(), tx, rig.Deps.Events, namedByItsDefault, access.PrincipalPerson, seesDefaultRepo, by); err != nil {
			return err
		}
		_, _, err := access.AddPrincipal(t.Context(), tx, rig.Deps.Events, namedByAnIssue, access.PrincipalPerson, seesIssueRepo, by)
		return err
	})

	for _, read := range []struct {
		viewer, body string
		queries      int
	}{
		{seesNone, noSnippetBody, 0},
		{seesIssueRepo, threeLinesOfMain, 1},
		{seesDefaultRepo, threeLinesOfMain, 0},
		{seesEveryProject, threeLinesOfMain, 0},
		{seesNone, noSnippetBody, 0},
	} {
		sent := rig.Github.Sent()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12), nil, read.viewer)
		if response.Code != http.StatusOK || response.Body.String() != read.body {
			t.Errorf("%s read %d %s, want 200 %s", read.viewer, response.Code, response.Body.String(), read.body)
		}
		if queries := rig.Github.Queries(sent); queries != read.queries {
			t.Errorf("the read of %s asked GitHub %q, want %d GraphQL requests", read.viewer, rig.Github.Since(sent), read.queries)
		}
	}
}

func TestARepositoryPathThatEndsInASpaceNamesTheRepositoryWithoutIt(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	rig.Github.InstalledOn = apitest.SnippetRepository
	blob := "?blob=" + url.QueryEscape(apitest.SnippetCommit+"/main.go") + "&from=10&to=12"
	for _, read := range []struct{ target, body string }{
		{"/api/v2/repositories/acme/widgets%20/snippet" + blob, threeLinesOfMain},
		{"/api/v1/repositories/acme/widgets%20/snippet" + blob, threeLinesOfMain},
		{"/api/v2/snippets" + blob + "&repo=acme/widgets%20", threeLinesOfMain},
		{"/api/v2/repositories/acme/widgets%20/app-installation", `{"installed":true}` + "\n"},
		{"/api/v1/github/app-installation/acme/widgets%20", `{"installed":true}` + "\n"},
	} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, read.target, nil, "alice")
		if response.Code != http.StatusOK || response.Body.String() != read.body {
			t.Errorf("GET %s: %d %s, want 200 %s", read.target, response.Code, response.Body.String(), read.body)
		}
	}
	const installation = "GET /repos/acme/widgets/installation"
	asked := rig.Github.Since(0)
	if !slices.Contains(asked, installation) {
		t.Errorf("GitHub was asked %q, want %s", asked, installation)
	}
	for _, target := range []string{
		"/api/v2/repositories/acme%20/widgets/snippet" + blob,
		"/api/v2/repositories/acme%20/widgets/app-installation",
		"/api/v1/github/app-installation/acme%20/widgets",
	} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "alice")
		code, text := testserver.RefusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != "INVALID_REPOSITORY" || text != `the path must name a repository "owner/name" (got "acme /widgets")` {
			t.Errorf("GET %s: %d %s, want 400 INVALID_REPOSITORY naming the path as it came", target, response.Code, response.Body.String())
		}
	}
	if after := rig.Github.Since(0); len(after) != len(asked) {
		t.Errorf("the refused paths asked GitHub %q, want nothing", after[len(asked):])
	}
}
