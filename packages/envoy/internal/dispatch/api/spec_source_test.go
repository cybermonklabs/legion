package api

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// specSourcePath addresses project's spec source from repo ("owner/name").
func specSourcePath(project, repo string) string {
	return "/api/v1/projects/" + project + "/spec-sources/" + repo
}

// listSpecSources is project's spec sources as alice lists them.
func listSpecSources(t *testing.T, handler http.Handler, project string) []specSourceRead {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/spec-sources", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list the spec sources of %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	return decodeBody[[]specSourceRead](t, response)
}

// specSourceStrings names each source as repo@branch.
func specSourceStrings(sources []specSourceRead) []string {
	names := []string{}
	for _, source := range sources {
		names = append(names, source.Repo+"@"+source.Branch)
	}
	return names
}

// specSourceEvents lists every settings.spec_source.updated event as
// "<project> <repo>@<branch> deleted=<bool> by <actor id>", in order.
func specSourceEvents(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select coalesce(project_key, '') || ' ' || (payload->'source'->>'repo') || '@' || (payload->'source'->>'branch') ||
		       ' deleted=' || (payload->>'deleted') || ' by ' || (actor->>'id')
		from events where type = 'settings.spec_source.updated' order by id
	`)
	if err != nil {
		t.Fatalf("query the spec source events: %v", err)
	}
	defer rows.Close()
	events := []string{}
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatalf("scan a spec source event: %v", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the spec source events: %v", err)
	}
	return events
}

// specSourceFake is a GitHub where the App reads each of repos, every one with the branches
// fixtureBranches names.
func specSourceFake(repos ...string) *fakeGitHubApp {
	fake := &fakeGitHubApp{installations: map[string]string{}, repos: map[string]*fakeArchitectureRepo{}}
	for _, repo := range repos {
		fake.installations[repo] = "read"
		fake.repos[repo] = &fakeArchitectureRepo{commit: shaOne}
	}
	return fake
}

// A project names the repositories whose approved spec it holds: a PUT names a repository a
// source on a branch and answers the source, a second PUT moves it to another branch and keeps one
// row, the list answers each source by repository, and a DELETE takes it out. Each of those writes
// appends settings.spec_source.updated naming the source and its writer. A blank branch, a project
// that does not exist and the removal of a repository that is no source are refused, and none of
// them writes a row or an event.
func TestAProjectNamesItsSpecSources(t *testing.T) {
	t.Parallel()
	handler, database := newArchitectureSourceServer(t, specSourceFake("acme/app", "acme/lib", "acme/web"))
	createReferenceAPIProject(t, handler, "CORE")
	if sources := listSpecSources(t, handler, "CORE"); len(sources) != 0 {
		t.Fatalf("a new project lists the spec sources %+v, want none", sources)
	}
	put := func(t *testing.T, repo, branch string) specSourceRead {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPut, specSourcePath("CORE", repo), map[string]any{"branch": branch}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("name %s a spec source of CORE on %s: status=%d body=%s", repo, branch, response.Code, response.Body.String())
		}
		return decodeBody[specSourceRead](t, response)
	}
	app := put(t, "acme/app", "main")
	if app.Project != "CORE" || app.Repo != "acme/app" || app.Branch != "main" || !app.Enabled || app.CreatedBy.ID != "alice" {
		t.Errorf("the source of acme/app reads %+v, want CORE's source on main, written by alice", app)
	}
	put(t, "acme/lib", "main")
	if moved := put(t, "acme/app", "release"); moved.Branch != "release" || !moved.CreatedAt.Equal(app.CreatedAt) {
		t.Errorf("the second PUT of acme/app reads %+v, want the same source on release", moved)
	}
	if got, want := specSourceStrings(listSpecSources(t, handler, "CORE")), []string{"acme/app@release", "acme/lib@main"}; !slices.Equal(got, want) {
		t.Errorf("CORE lists the spec sources %v, want %v", got, want)
	}

	for _, refused := range []struct {
		name, method, path, code string
		body                     any
		status                   int
	}{
		{"a blank branch", http.MethodPut, specSourcePath("CORE", "acme/web"), "SOURCE_INPUT", map[string]any{"branch": " "}, http.StatusBadRequest},
		{"a project that does not exist", http.MethodPut, specSourcePath("NOPE", "acme/web"), "", map[string]any{"branch": "main"}, http.StatusNotFound},
		{"a repository that is no source", http.MethodDelete, specSourcePath("CORE", "acme/web"), "SOURCE_NOT_FOUND", nil, http.StatusNotFound},
	} {
		response := dispatchRequest(t, handler, refused.method, refused.path, refused.body, "alice")
		if response.Code != refused.status || !strings.Contains(response.Body.String(), refused.code) {
			t.Errorf("%s answers %d %s, want %d %s", refused.name, response.Code, response.Body.String(), refused.status, refused.code)
		}
	}
	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/NOPE/spec-sources", nil, "alice"); response.Code != http.StatusNotFound {
		t.Errorf("the list of a project that does not exist answers %d %s, want 404", response.Code, response.Body.String())
	}

	if response := dispatchRequest(t, handler, http.MethodDelete, specSourcePath("CORE", "acme/lib"), nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("remove acme/lib from CORE's spec sources: status=%d body=%s", response.Code, response.Body.String())
	}
	if got, want := specSourceStrings(listSpecSources(t, handler, "CORE")), []string{"acme/app@release"}; !slices.Equal(got, want) {
		t.Errorf("after the removal CORE lists the spec sources %v, want %v", got, want)
	}
	if got, want := specSourceEvents(t, database), []string{
		"CORE acme/app@main deleted=false by alice",
		"CORE acme/lib@main deleted=false by alice",
		"CORE acme/app@release deleted=false by alice",
		"CORE acme/lib@main deleted=true by alice",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the spec source events are %q, want %q", got, want)
	}
}

// A save takes only the name of a branch of a repository the GitHub App reads, as an
// architecture source's save does (checkSourceAccess): a full commit SHA, HEAD, a refs/ path and a
// branch the repository does not have are each 409 SOURCE_ACCESS in Dispatch's own sentence
// (sourceAccessMessage), naming the branch and the repository, and so is a repository the App is
// not installed on. None writes a row or an event, and re-pointing a saved source at one leaves it
// on its branch.
func TestASpecSourceIsReadFromABranchTheAppReads(t *testing.T) {
	t.Parallel()
	handler, database := newArchitectureSourceServer(t, specSourceFake("acme/app"))
	createReferenceAPIProject(t, handler, "CORE")
	refuse := func(t *testing.T, repo, branch, says string) {
		t.Helper()
		refused := dispatchRequest(t, handler, http.MethodPut, specSourcePath("CORE", repo), map[string]any{"branch": branch}, "alice")
		if code := responseCode(t, refused); refused.Code != http.StatusConflict || code != "SOURCE_ACCESS" || !strings.Contains(refused.Body.String(), says) {
			t.Fatalf("a save of %s on %q answers %d %s, want 409 SOURCE_ACCESS naming %q", repo, branch, refused.Code, refused.Body.String(), says)
		}
	}
	notBranches := []string{shaOne, "HEAD", "refs/heads/main", "gone"}
	for _, branch := range notBranches {
		refuse(t, "acme/app", branch, "Dispatch cannot read branch "+branch+" of acme/app: the branch does not exist")
	}
	refuse(t, "acme/missing", "main", "Dispatch cannot read branch main of acme/missing: the GitHub App is not installed")
	if sources := listSpecSources(t, handler, "CORE"); len(sources) != 0 {
		t.Fatalf("the refused saves wrote the spec sources %v", specSourceStrings(sources))
	}
	if events := specSourceEvents(t, database); len(events) != 0 {
		t.Fatalf("the refused saves wrote the events %q", events)
	}

	if response := dispatchRequest(t, handler, http.MethodPut, specSourcePath("CORE", "acme/app"), map[string]any{"branch": "main"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("name acme/app a spec source of CORE on main: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, branch := range notBranches {
		refuse(t, "acme/app", branch, "Dispatch cannot read branch "+branch+" of acme/app: the branch does not exist")
	}
	if got, want := specSourceStrings(listSpecSources(t, handler, "CORE")), []string{"acme/app@main"}; !slices.Equal(got, want) {
		t.Errorf("after the refused moves CORE lists the spec sources %v, want %v", got, want)
	}
	if got, want := specSourceEvents(t, database), []string{"CORE acme/app@main deleted=false by alice"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the spec source events are %q, want %q", got, want)
	}
}

// Every write of a spec source is a write of a setting, so each needs the settings scope. The
// shared token, which holds no scope, is refused 403 OAUTH_SCOPE_REQUIRED naming settings for a
// new source, for a move and for a removal, each leaving the sources as they stood and appending
// no event. A token holding settings alone names a source, saves it again, moves it to another
// branch, which needs no person scope any more, and removes it, naming its session in the body or
// in the session query parameter.
func TestEverySpecSourceWriteNeedsTheSettingsScope(t *testing.T) {
	t.Parallel()
	handler, database := newArchitectureSourceServer(t, specSourceFake("acme/app"))
	createReferenceAPIProject(t, handler, "CORE")
	const writer = "ses-names-a-spec-source"
	session := map[string]any{"kind": "session", "id": writer}
	path := specSourcePath("CORE", "acme/app")
	for _, refusal := range []struct {
		what, method string
		body         any
	}{
		{"names acme/app a spec source on main", http.MethodPut, map[string]any{"branch": "main", "actor": session}},
		{"moves acme/app to release", http.MethodPut, map[string]any{"branch": "release", "actor": session}},
		{"removes acme/app", http.MethodDelete, nil},
	} {
		response := agentRequest(t, handler, refusal.method, path, refusal.body, "agent-token")
		if code := responseCode(t, response); response.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.V1Name() ||
			response.Header().Get("WWW-Authenticate") != insufficientScopeChallenge(model.ScopeSettings) {
			t.Errorf("the shared token %s: status=%d body=%s, want 403 %s naming settings", refusal.what, response.Code, response.Body.String(), apicode.OAuthScopeRequired.V1Name())
		}
		if got := specSourceStrings(listSpecSources(t, handler, "CORE")); len(got) != 0 {
			t.Errorf("after the shared token %s, CORE lists the spec sources %v, want none", refusal.what, got)
		}
	}
	token := personalTokenHolding(t, database, model.ScopeSettings)
	for _, write := range []struct {
		what, method, path string
		body               any
		status             int
	}{
		{"names acme/app a spec source on main", http.MethodPut, path, map[string]any{"branch": "main", "actor": session}, http.StatusOK},
		{"saves acme/app on main again", http.MethodPut, path, map[string]any{"branch": "main", "actor": session}, http.StatusOK},
		{"moves acme/app to release", http.MethodPut, path, map[string]any{"branch": "release", "actor": session}, http.StatusOK},
		{"removes acme/app", http.MethodDelete, path + "?session=" + writer, nil, http.StatusNoContent},
	} {
		if response := agentRequest(t, handler, write.method, write.path, write.body, token); response.Code != write.status {
			t.Fatalf("the settings-scoped token %s: status=%d body=%s", write.what, response.Code, response.Body.String())
		}
	}
	if got, want := specSourceEvents(t, database), []string{
		"CORE acme/app@main deleted=false by " + writer,
		"CORE acme/app@main deleted=false by " + writer,
		"CORE acme/app@release deleted=false by " + writer,
		"CORE acme/app@release deleted=true by " + writer,
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the spec source events are %q, want %q", got, want)
	}
}
