//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model/payloadcases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var specSourceVersions = []string{"v1", "v2"}

func specSourcePath(version, project, repo string) string {
	return "/api/" + version + "/projects/" + project + "/spec-sources/" + repo
}

func listSpecSources(t *testing.T, handler http.Handler, version, project string) []apitest.SpecSourceRead {
	t.Helper()
	if version == "v1" {
		return apitest.ListSpecSources(t, handler, project)
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/"+project+"/spec-sources", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list the spec sources of %s on /api/v2: status=%d body=%s", project, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[core.PageForTest[apitest.SpecSourceRead]](t, response).Items
}

func listedSource(t *testing.T, handler http.Handler, project, kind, repo string) any {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/"+kind, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list the %s of %s: status=%d body=%s", kind, project, response.Code, response.Body.String())
	}
	switch kind {
	case "architecture-sources":
		for _, source := range apitest.DecodeBody[[]model.ArchitectureSource](t, response) {
			if source.Repo == repo {
				return source
			}
		}
	case "spec-sources":
		for _, source := range apitest.DecodeBody[[]model.SpecSource](t, response) {
			if source.Repo == repo {
				return source
			}
		}
	}
	t.Fatalf("%s holds no %s of %s: %s", project, kind, repo, response.Body.String())
	return nil
}

func requireSourceEvent(t *testing.T, database *store.Store, recording string, source any, deleted bool) {
	t.Helper()
	encoded, err := json.Marshal(source)
	if err != nil {
		t.Fatalf("encode the listed source: %v", err)
	}
	var members map[string]any
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatalf("decode the listed source %s: %v", encoded, err)
	}
	own := map[string]any{"deleted": deleted}
	for member, value := range members {
		own["source."+member] = value
	}
	payloadcases.RequireNewest(t, database.Pool, apitest.RecordedPayloads+recording, own)
}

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

// A project names the repositories whose approved spec it holds: a PUT names a repository a
// source on a branch and answers the source, a second PUT moves it to another branch and keeps one
// row, the list answers each source by repository, and a DELETE takes it out. Each of those writes
// appends settings.spec_source.updated naming the source and its writer. A blank branch, a project
// that does not exist and the removal of a repository that is no source are refused, and none of
// them writes a row or an event.
// If this test fails because it is brittle, delete it.
func TestAProjectNamesItsSpecSources(t *testing.T) {
	t.Parallel()
	for _, version := range specSourceVersions {
		t.Run(version, func(t *testing.T) { aProjectNamesItsSpecSources(t, version) })
	}
}

func aProjectNamesItsSpecSources(t *testing.T, version string) {
	t.Parallel()
	handler, database := testserver.NewArchitectureSourceServer(t, apitest.SpecSourceFake("acme/app", "acme/lib", "acme/web"))
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	list := func() []string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/projects/CORE/spec-sources", nil, "alice")
		apitest.RequireTaken(t, "list the spec sources of CORE", response, http.StatusOK)
		var sources []model.SpecSource
		if version == "v1" {
			sources = apitest.DecodeBody[[]model.SpecSource](t, response)
		} else {
			sources = apitest.DecodeBody[core.PageForTest[model.SpecSource]](t, response).Items
		}
		names := []string{}
		for _, source := range sources {
			names = append(names, source.Repo+"@"+source.Branch)
		}
		return names
	}
	if sources := list(); len(sources) != 0 {
		t.Fatalf("a new project lists the spec sources %v, want none", sources)
	}
	put := func(t *testing.T, repo, branch string) model.SpecSource {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPut, specSourcePath(version, "CORE", repo), map[string]any{"branch": branch}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("name %s a spec source of CORE on %s: status=%d body=%s", repo, branch, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.SpecSource](t, response)
	}
	app := put(t, "acme/app", "main")
	if app.Project != "CORE" || app.Repo != "acme/app" || app.Branch != "main" || !app.Enabled || app.CreatedBy.ID != "alice" {
		t.Errorf("the source of acme/app reads %+v, want CORE's source on main, written by alice", app)
	}
	requireSourceEvent(t, database, "settings.spec_source.updated-writer.json", listedSource(t, handler, "CORE", "spec-sources", "acme/app"), false)
	put(t, "acme/lib", "main")
	if moved := put(t, "acme/app", "release"); moved.Branch != "release" || !moved.CreatedAt.Equal(app.CreatedAt) {
		t.Errorf("the second PUT of acme/app reads %+v, want the same source on release", moved)
	}
	if got, want := list(), []string{"acme/app@release", "acme/lib@main"}; !slices.Equal(got, want) {
		t.Errorf("CORE lists the spec sources %v, want %v", got, want)
	}

	missingProject := map[string]struct{ named, removal string }{"v1": {"NOT_FOUND", "SOURCE_NOT_FOUND"}, "v2": {"PROJECT_NOT_FOUND", "PROJECT_NOT_FOUND"}}[version]
	for _, refused := range []struct {
		name, method, path, code string
		body                     any
		status                   int
	}{
		{"a blank branch", http.MethodPut, specSourcePath(version, "CORE", "acme/web"), "SOURCE_INPUT", map[string]any{"branch": " "}, http.StatusBadRequest},
		{"a project that does not exist", http.MethodPut, specSourcePath(version, "NOPE", "acme/web"), missingProject.named, map[string]any{"branch": "main"}, http.StatusNotFound},
		{"a removal from a project that does not exist", http.MethodDelete, specSourcePath(version, "NOPE", "acme/app"), missingProject.removal, nil, http.StatusNotFound},
		{"a repository that is not owner/name", http.MethodPut, specSourcePath(version, "CORE", "acme/bad%20repo"), "SOURCE_INPUT", map[string]any{"branch": "main"}, http.StatusBadRequest},
		{"a repository that is no source", http.MethodDelete, specSourcePath(version, "CORE", "acme/web"), "SOURCE_NOT_FOUND", nil, http.StatusNotFound},
	} {
		response := apitest.DispatchRequest(t, handler, refused.method, refused.path, refused.body, "alice")
		refusal := apitest.DecodeBody[apirefusal.ErrorBody](t, response)
		if response.Code != refused.status || refusal.Code != refused.code {
			t.Errorf("%s answers %d %s, want %d %s", refused.name, response.Code, response.Body.String(), refused.status, refused.code)
		}
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/projects/NOPE/spec-sources", nil, "alice"); response.Code != http.StatusNotFound || apitest.ResponseCode(t, response) != missingProject.named {
		t.Errorf("the list of a project that does not exist answers %d %s, want 404 %s", response.Code, response.Body.String(), missingProject.named)
	}

	removed := listedSource(t, handler, "CORE", "spec-sources", "acme/lib")
	if response := apitest.DispatchRequest(t, handler, http.MethodDelete, specSourcePath(version, "CORE", "acme/lib"), nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("remove acme/lib from CORE's spec sources: status=%d body=%s", response.Code, response.Body.String())
	}
	requireSourceEvent(t, database, "settings.spec_source.updated-writer.json", removed, true)
	if got, want := list(), []string{"acme/app@release"}; !slices.Equal(got, want) {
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

func TestASpecSourceShowsNoAgentOfAHiddenProject(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewArchitectureSourceServer(t, apitest.SpecSourceFake("acme/app"))
	apitest.CreateTestProject(t, handler, "CORE")
	apitest.CreateTestProject(t, handler, "HIDDEN")
	branch := map[string]any{"branch": "main"}
	apitest.RequireTaken(t, "add a source", apitest.DispatchRequest(t, handler, http.MethodPut, specSourcePath("v2", "CORE", "acme/app"), branch, "alice"), http.StatusOK)
	apitest.SeedExec(t, database, "HIDDEN's agent added it", `update spec_sources
		set created_by = '{"kind":"session","id":"session-of-hidden","project":"HIDDEN","origin":{"session_title":"At work in HIDDEN"}}'`)
	require := func(when string, names bool) {
		t.Helper()
		for _, route := range []struct {
			method, target string
			body           any
		}{
			{http.MethodGet, "/api/v1/projects/CORE/spec-sources", nil},
			{http.MethodPut, specSourcePath("v1", "CORE", "acme/app"), branch},
			{http.MethodGet, "/api/v2/projects/CORE/spec-sources", nil},
			{http.MethodPut, specSourcePath("v2", "CORE", "acme/app"), branch},
		} {
			answer := apitest.DispatchRequest(t, handler, route.method, route.target, route.body, "alice")
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "acme/app") {
				t.Fatalf("%s, %s %s: %d %s", when, route.method, route.target, answer.Code, answer.Body.String())
			}
			if got := strings.Contains(answer.Body.String(), "At work in HIDDEN") || strings.Contains(answer.Body.String(), "session-of-hidden"); got != names {
				t.Errorf("%s, %s %s names HIDDEN's agent: %t, want %t", when, route.method, route.target, got, names)
			}
		}
	}
	require("while every project is public", true)
	apitest.SeedExec(t, database, "HIDDEN is a stranger's", `update projects set owner = 'stranger@example.com', visibility = 'private' where key = 'HIDDEN'`)
	require("while HIDDEN is a stranger's", false)
}

// A save takes only the name of a branch of a repository the GitHub App reads, as an
// architecture source's save does (checkSourceAccess): a full commit SHA, HEAD, a refs/ path and a
// branch the repository does not have are each 409 SOURCE_ACCESS naming the value and the
// repository, and so is a repository the App is not installed on. None writes a row or an event,
// and re-pointing a saved source at one leaves it on its branch.
func TestASpecSourceIsReadFromABranchTheAppReads(t *testing.T) {
	t.Parallel()
	for _, version := range specSourceVersions {
		t.Run(version, func(t *testing.T) { aSpecSourceIsReadFromABranchTheAppReads(t, version) })
	}
}

func aSpecSourceIsReadFromABranchTheAppReads(t *testing.T, version string) {
	t.Parallel()
	handler, database := testserver.NewArchitectureSourceServer(t, apitest.SpecSourceFake("acme/app"))
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	refuse := func(t *testing.T, repo, branch string) {
		t.Helper()
		refused := apitest.DispatchRequest(t, handler, http.MethodPut, specSourcePath(version, "CORE", repo), map[string]any{"branch": branch}, "alice")
		if code := apitest.ResponseCode(t, refused); refused.Code != http.StatusConflict || code != "SOURCE_ACCESS" {
			t.Fatalf("a save of %s on %q answers %d %s, want 409 SOURCE_ACCESS", repo, branch, refused.Code, refused.Body.String())
		}
	}
	notBranches := []string{apitest.ShaOne, "HEAD", "refs/heads/main", "gone"}
	for _, branch := range notBranches {
		refuse(t, "acme/app", branch)
	}
	refuse(t, "acme/missing", "main")
	if sources := listSpecSources(t, handler, version, "CORE"); len(sources) != 0 {
		t.Fatalf("the refused saves wrote the spec sources %v", apitest.SpecSourceStrings(sources))
	}
	if events := specSourceEvents(t, database); len(events) != 0 {
		t.Fatalf("the refused saves wrote the events %q", events)
	}

	if response := apitest.DispatchRequest(t, handler, http.MethodPut, specSourcePath(version, "CORE", "acme/app"), map[string]any{"branch": "main"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("name acme/app a spec source of CORE on main: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, branch := range notBranches {
		refuse(t, "acme/app", branch)
	}
	if got, want := apitest.SpecSourceStrings(listSpecSources(t, handler, version, "CORE")), []string{"acme/app@main"}; !slices.Equal(got, want) {
		t.Errorf("after the refused moves CORE lists the spec sources %v, want %v", got, want)
	}
	if got, want := specSourceEvents(t, database), []string{"CORE acme/app@main deleted=false by alice"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the spec source events are %q, want %q", got, want)
	}
}

// The log line of a spec source's refused access check names the file of the save that asked, though
// an architecture source's save shares the check: where the App has no installation, and where the
// repository has no such branch.
//
// Control: with checkSourceAccess or sourceAccessError off apirefusal.Forwards, the line names
// architecture_source.go.
func TestASpecSourcesRefusedAccessCheckLogsItsOwnFile(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	options := testserver.ArchitectureAppOptions(t, apitest.SpecSourceFake("acme/app"))
	options.Logger = logger
	handler, _, _ := testserver.NewTestServer(t, options)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	for _, refused := range []struct{ repo, branch string }{{"acme/missing", "main"}, {"acme/app", "gone"}} {
		before := len(logged.String())
		if response := apitest.DispatchRequest(t, handler, http.MethodPut, specSourcePath("v2", "CORE", refused.repo), map[string]any{"branch": refused.branch}, "alice"); response.Code != http.StatusConflict {
			t.Fatalf("a save of %s on %q answers %d %s, want 409", refused.repo, refused.branch, response.Code, response.Body.String())
		}
		var lines []string
		for _, line := range strings.Split(logged.String()[before:], "\n") {
			if strings.Contains(line, " code=SOURCE_ACCESS ") {
				lines = append(lines, line)
			}
		}
		if len(lines) != 1 || !strings.Contains(lines[0], "/spec_source.go:") {
			t.Errorf("the refused save of %s on %q logs %q, want one line whose site is in spec_source.go", refused.repo, refused.branch, lines)
		}
	}
}

// Every write of a spec source is a write of a setting, so each needs the settings scope. The
// shared token, which holds no scope, is refused 403 OAUTH_SCOPE_REQUIRED naming settings for a
// new source, for a move and for a removal, each leaving the sources as they stood and appending
// no event. A token holding settings alone names a source, saves it again, moves it to another
// branch and removes it, naming its session in the body or in the session query parameter. Its
// removal is refused 400 ACTOR_KIND where it names no session, and 403 ACTOR_SESSION_MISMATCH
// where it names one that another person's credential proved. The save that changes nothing
// appends its event on /api/v1 alone.
func TestEverySpecSourceWriteNeedsTheSettingsScope(t *testing.T) {
	t.Parallel()
	for _, version := range specSourceVersions {
		t.Run(version, func(t *testing.T) { everySpecSourceWriteNeedsTheSettingsScope(t, version) })
	}
}

func everySpecSourceWriteNeedsTheSettingsScope(t *testing.T, version string) {
	t.Parallel()
	handler, database := testserver.NewArchitectureSourceServer(t, apitest.SpecSourceFake("acme/app"))
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	const writer = "ses-names-a-spec-source"
	session := map[string]any{"kind": "session", "id": writer}
	path := specSourcePath(version, "CORE", "acme/app")
	for _, refusal := range []struct {
		what, method string
		body         any
	}{
		{"names acme/app a spec source on main", http.MethodPut, map[string]any{"branch": "main", "actor": session}},
		{"moves acme/app to release", http.MethodPut, map[string]any{"branch": "release", "actor": session}},
		{"removes acme/app", http.MethodDelete, nil},
	} {
		response := apitest.AgentRequest(t, handler, refusal.method, path, refusal.body, "agent-token")
		if code := apitest.ResponseCode(t, response); response.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.V1Name() ||
			response.Header().Get("WWW-Authenticate") != core.InsufficientScopeChallengeForTest(model.ScopeSettings) {
			t.Errorf("the shared token %s: status=%d body=%s, want 403 %s naming settings", refusal.what, response.Code, response.Body.String(), apicode.OAuthScopeRequired.V1Name())
		}
		if got := apitest.SpecSourceStrings(listSpecSources(t, handler, version, "CORE")); len(got) != 0 {
			t.Errorf("after the shared token %s, CORE lists the spec sources %v, want none", refusal.what, got)
		}
	}
	token := testserver.PersonalTokenHolding(t, database, model.ScopeSettings)
	const another = "ses-of-another-person"
	apitest.SeedExec(t, database, "tie a session to bob", `insert into session_owners (session_id, login) values ($1, 'bob')`, another)
	for _, write := range []struct {
		what, method, path string
		body               any
		status             int
		code               string
	}{
		{"names acme/app a spec source on main", http.MethodPut, path, map[string]any{"branch": "main", "actor": session}, http.StatusOK, ""},
		{"saves acme/app on main again", http.MethodPut, path, map[string]any{"branch": "main", "actor": session}, http.StatusOK, ""},
		{"moves acme/app to release", http.MethodPut, path, map[string]any{"branch": "release", "actor": session}, http.StatusOK, ""},
		{"removes acme/app and names no session", http.MethodDelete, path, nil, http.StatusBadRequest, apicode.ActorKind.V1Name()},
		{"removes acme/app as another person's session", http.MethodDelete, path + "?session=" + another, nil, http.StatusForbidden, apicode.ActorSessionMismatch.V1Name()},
		{"removes acme/app", http.MethodDelete, path + "?session=" + writer, nil, http.StatusNoContent, ""},
	} {
		response := apitest.AgentRequest(t, handler, write.method, write.path, write.body, token)
		if response.Code != write.status || write.code != "" && apitest.ResponseCode(t, response) != write.code {
			t.Fatalf("the settings-scoped token %s: status=%d body=%s, want %d %s", write.what, response.Code, response.Body.String(), write.status, write.code)
		}
	}
	want := []string{
		"CORE acme/app@main deleted=false by " + writer,
		"CORE acme/app@release deleted=false by " + writer,
		"CORE acme/app@release deleted=true by " + writer,
	}
	if version == "v1" {
		want = slices.Insert(want, 0, want[0])
	}
	if got := specSourceEvents(t, database); !reflect.DeepEqual(got, want) {
		t.Errorf("the spec source events are %q, want %q", got, want)
	}
}

func TestTheV2SpecSourcesArePagedAsV1ListsThem(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewArchitectureSourceServer(t, apitest.SpecSourceFake("acme/app", "acme/lib"))
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	for _, repo := range []string{"acme/lib", "acme/app"} {
		if saved := apitest.DispatchRequest(t, handler, http.MethodPut, specSourcePath("v2", "CORE", repo), map[string]any{"branch": "main"}, "alice"); saved.Code != http.StatusOK {
			t.Fatalf("name %s a spec source of CORE: status=%d body=%s", repo, saved.Code, saved.Body.String())
		}
	}
	listed := apitest.DecodeBody[[]map[string]any](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/spec-sources", nil, "alice"))
	if len(listed) != 2 {
		t.Fatalf("GET /api/v1/projects/CORE/spec-sources lists %v, want both sources", listed)
	}
	for query, want := range map[string]core.PageForTest[map[string]any]{
		"":                  {Items: listed, Total: 2, Limit: 50},
		"?limit=1&offset=1": {Items: listed[1:], Total: 2, Limit: 1, Offset: 1},
		"?limit=200":        {Items: listed, Total: 2, Limit: 200},
	} {
		page := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/CORE/spec-sources"+query, nil, "alice")
		if got := apitest.DecodeBody[core.PageForTest[map[string]any]](t, page); page.Code != http.StatusOK || !reflect.DeepEqual(got, want) {
			t.Errorf("GET /api/v2/projects/CORE/spec-sources%s answers %d %s, want %v", query, page.Code, page.Body.String(), want)
		}
	}
	if past := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/CORE/spec-sources?limit=201", nil, "alice"); past.Code != http.StatusBadRequest {
		t.Errorf("GET /api/v2/projects/CORE/spec-sources?limit=201 answers %d %s, want 400", past.Code, past.Body.String())
	}
}
