package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// specSourceRead is a spec source as the routes answer it, decoded by its JSON members so the test
// reads the wire, not the server's type.
type specSourceRead struct {
	Project   string `json:"project"`
	Repo      string `json:"repo"`
	Branch    string `json:"branch"`
	Enabled   bool   `json:"enabled"`
	CreatedBy struct {
		ID string `json:"id"`
	} `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// A project names the repositories whose approved spec it holds (D5 of the work-units plan): a
// PUT names a repository a source on a branch and answers the source, a second PUT moves it to
// another branch and keeps one row, the list answers each source by repository, and a DELETE takes
// it out. A blank branch, a project that does not exist and the removal of a repository that is no
// source are refused, and none of them writes a row.
func TestAProjectNamesItsSpecSources(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "CORE")
	list := func(t *testing.T) []specSourceRead {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/spec-sources", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list the spec sources of CORE: status=%d body=%s", response.Code, response.Body.String())
		}
		return decodeBody[[]specSourceRead](t, response)
	}
	if sources := list(t); len(sources) != 0 {
		t.Fatalf("a new project lists the spec sources %+v, want none", sources)
	}
	put := func(t *testing.T, repo, branch string) specSourceRead {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/spec-sources/"+repo, map[string]any{"branch": branch}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("name %s a spec source of CORE on %s: status=%d body=%s", repo, branch, response.Code, response.Body.String())
		}
		return decodeBody[specSourceRead](t, response)
	}
	app := put(t, "acme/app", "main")
	if app.Project != "CORE" || app.Repo != "acme/app" || app.Branch != "main" || !app.Enabled || app.CreatedBy.ID != "alice" {
		t.Errorf("the source of acme/app reads %+v, want CORE's enabled source on main, written by alice", app)
	}
	put(t, "acme/lib", "main")
	if moved := put(t, "acme/app", "release"); moved.Branch != "release" || !moved.CreatedAt.Equal(app.CreatedAt) {
		t.Errorf("the second PUT of acme/app reads %+v, want the same source on release", moved)
	}
	repos := func(sources []specSourceRead) []string {
		var names []string
		for _, source := range sources {
			names = append(names, source.Repo+"@"+source.Branch)
		}
		return names
	}
	if got, want := repos(list(t)), []string{"acme/app@release", "acme/lib@main"}; !slices.Equal(got, want) {
		t.Errorf("CORE lists the spec sources %v, want %v", got, want)
	}

	for _, refused := range []struct {
		name, method, path, code string
		body                     any
		status                   int
	}{
		{"a blank branch", http.MethodPut, "/api/v1/projects/CORE/spec-sources/acme/web", "SOURCE_INPUT", map[string]any{"branch": " "}, http.StatusBadRequest},
		{"a project that does not exist", http.MethodPut, "/api/v1/projects/NOPE/spec-sources/acme/web", "", map[string]any{"branch": "main"}, http.StatusNotFound},
		{"a repository that is no source", http.MethodDelete, "/api/v1/projects/CORE/spec-sources/acme/web", "SOURCE_NOT_FOUND", nil, http.StatusNotFound},
	} {
		response := dispatchRequest(t, handler, refused.method, refused.path, refused.body, "alice")
		if response.Code != refused.status || !strings.Contains(response.Body.String(), refused.code) {
			t.Errorf("%s answers %d %s, want %d %s", refused.name, response.Code, response.Body.String(), refused.status, refused.code)
		}
	}
	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/NOPE/spec-sources", nil, "alice"); response.Code != http.StatusNotFound {
		t.Errorf("the list of a project that does not exist answers %d %s, want 404", response.Code, response.Body.String())
	}

	if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/projects/CORE/spec-sources/acme/lib", nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("remove acme/lib from CORE's spec sources: status=%d body=%s", response.Code, response.Body.String())
	}
	if got, want := repos(list(t)), []string{"acme/app@release"}; !slices.Equal(got, want) {
		t.Errorf("after the removal CORE lists the spec sources %v, want %v", got, want)
	}
}
