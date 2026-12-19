package api

// spec_source_v2_test.go holds GET /api/v2/projects/{key}/spec-sources and PUT and DELETE
// /api/v2/projects/{key}/spec-sources/{owner}/{repo} to the /api/v1 routes they succeed: each
// answer beside /api/v1's for the same request, the page the list answers, the access proof and
// the person scope, each /api/v1 refusal at its status with a code the /api/v2 document declares
// on the operation, the settings.spec_source.updated event of each write, the save that changes
// nothing, the replay of a write under its Idempotency-Key, and the going catalogue, which
// performs neither write.

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// specSourceV2Path addresses project's spec source from repo ("owner/name") under /api/v2.
func specSourceV2Path(project, repo string) string {
	return "/api/v2/projects/" + project + "/spec-sources/" + repo
}

// specSourceGitHub keeps every request Dispatch sends the GitHub stand-in, as "<method> <path>".
type specSourceGitHub struct {
	mu       sync.Mutex
	requests []string
}

func (g *specSourceGitHub) record(r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = append(g.requests, r.Method+" "+r.URL.Path)
}

// count is how many requests Dispatch has sent GitHub.
func (g *specSourceGitHub) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.requests)
}

// specSourceV2Rig is a server whose GitHub App reads specSourceFake's repositories, with every
// request it sends GitHub kept, the /api/v2 spec source routes by method, and the committed
// /api/v2 document their answers are held to.
type specSourceV2Rig struct {
	handler  http.Handler
	database *store.Store
	github   *specSourceGitHub
	routes   map[string]apiRoute
	contract *tourContract
}

func newSpecSourceV2Rig(t *testing.T, repos ...string) *specSourceV2Rig {
	t.Helper()
	fake := specSourceFake(repos...)
	github := &specSourceGitHub{}
	options := architectureAppOptions(t, fake)
	options.githubAPIBase = githubtest.Server(t, githubtest.Spec{Record: github.record, Handle: fake.handler(t).ServeHTTP})
	handler, database, _ := newTestServer(t, options)
	routes := map[string]apiRoute{}
	for _, route := range (&server{}).routes() {
		if route.Version == apiV2 && (route.Pattern == "/api/v2/projects/{key}/spec-sources" ||
			route.Pattern == "/api/v2/projects/{key}/spec-sources/{owner}/{repo}") {
			routes[route.Method] = route
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		if _, mounted := routes[method]; !mounted {
			t.Fatalf("the table mounts no %s of the /api/v2 spec sources", method)
		}
	}
	return &specSourceV2Rig{handler: handler, database: database, github: github, routes: routes, contract: newTourContract(t)}
}

// eventsOf is every settings.spec_source.updated event of project as specSourceEvents writes it,
// in order, without the project.
func (rig *specSourceV2Rig) eventsOf(t *testing.T, project string) []string {
	t.Helper()
	events := []string{}
	for _, event := range specSourceEvents(t, rig.database) {
		if rest, ofProject := strings.CutPrefix(event, project+" "); ofProject {
			events = append(events, rest)
		}
	}
	return events
}

// sourceAsWritten is a spec source as a route answers it, decoded, without the members two sources
// of two projects named by the same request differ in: its project, its times and the write's
// recipients (write_recipients.go), which name each write's own events.
func sourceAsWritten(source map[string]any) map[string]any {
	kept := map[string]any{}
	for member, value := range source {
		switch member {
		case "project", "created_at", "updated_at", "write_recipients":
		default:
			kept[member] = value
		}
	}
	return kept
}

// A PUT through /api/v2 names a spec source on a branch the GitHub stand-in has, and moves it to
// another, answering each time what the same PUT through /api/v1 answers for another project; the
// /api/v2 list pages the sources in {items, total, limit, offset}, its items those /api/v1 lists,
// limit 1 to 200 (default 50) and offset; a DELETE removes one with 204, and a second answers 404
// SOURCE_NOT_FOUND on both versions. Each write appends the settings.spec_source.updated event
// /api/v1's write appends.
func TestAV2SpecSourceAnswersWhatTheV1SourceAnswers(t *testing.T) {
	t.Parallel()
	rig := newSpecSourceV2Rig(t, "acme/app", "acme/lib")
	// CORE's sources are written through /api/v2, and EDGE's through /api/v1 by the same requests.
	createReferenceAPIProject(t, rig.handler, "CORE")
	createReferenceAPIProject(t, rig.handler, "EDGE")
	for _, save := range []struct{ repo, branch string }{
		{"acme/app", "main"}, {"acme/lib", "main"}, {"acme/app", "release"},
	} {
		v2 := dispatchRequest(t, rig.handler, http.MethodPut, specSourceV2Path("CORE", save.repo), map[string]any{"branch": save.branch}, "alice")
		v1 := dispatchRequest(t, rig.handler, http.MethodPut, specSourcePath("EDGE", save.repo), map[string]any{"branch": save.branch}, "alice")
		if v2.Code != http.StatusOK || v1.Code != http.StatusOK {
			t.Fatalf("PUT %s on %s answered %d %s through /api/v2 and %d %s through /api/v1, want 200 on both",
				save.repo, save.branch, v2.Code, v2.Body.String(), v1.Code, v1.Body.String())
		}
		rig.contract.hold(t, rig.routes[http.MethodPut], v2)
		answered, want := decodeBody[map[string]any](t, v2), decodeBody[map[string]any](t, v1)
		if answered["project"] != "CORE" || !reflect.DeepEqual(sourceAsWritten(answered), sourceAsWritten(want)) {
			t.Errorf("PUT %s on %s answered %v through /api/v2, want CORE's source as /api/v1 answers EDGE's, %v",
				save.repo, save.branch, answered, want)
		}
		if got, members := slices.Sorted(maps.Keys(answered)), slices.Sorted(maps.Keys(want)); !slices.Equal(got, members) {
			t.Errorf("PUT %s on %s answered the members %v through /api/v2, want /api/v1's %v", save.repo, save.branch, got, members)
		}
	}

	listedV1 := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/projects/CORE/spec-sources", nil, "alice")
	if listedV1.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/projects/CORE/spec-sources answered %d %s", listedV1.Code, listedV1.Body.String())
	}
	items := decodeBody[[]map[string]any](t, listedV1)
	for _, read := range []struct {
		query                string
		items                []map[string]any
		limit, offset, total int
	}{
		{"", items, 50, 0, 2},
		{"?limit=1", items[:1], 1, 0, 2},
		{"?limit=1&offset=1", items[1:], 1, 1, 2},
		{"?limit=200&offset=5", []map[string]any{}, 200, 5, 2},
	} {
		listed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/projects/CORE/spec-sources"+read.query, nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/projects/CORE/spec-sources%s answered %d %s, want 200", read.query, listed.Code, listed.Body.String())
		}
		rig.contract.hold(t, rig.routes[http.MethodGet], listed)
		got := decodeStrict[page[map[string]any]](t, listed)
		if !reflect.DeepEqual(got.Items, read.items) || got.Total != read.total || got.Limit != read.limit || got.Offset != read.offset {
			t.Errorf("GET /api/v2/projects/CORE/spec-sources%s answered %+v, want the items %v of /api/v1's list, total %d, limit %d, offset %d",
				read.query, got, read.items, read.total, read.limit, read.offset)
		}
	}
	for _, limit := range []string{"0", "201"} {
		refused := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/projects/CORE/spec-sources?limit="+limit, nil, "alice")
		rig.contract.holdRefusalAnswer(t, rig.routes[http.MethodGet], refused, apicode.InvalidLimit)
	}

	removeV2 := dispatchRequest(t, rig.handler, http.MethodDelete, specSourceV2Path("CORE", "acme/lib"), nil, "alice")
	removeV1 := dispatchRequest(t, rig.handler, http.MethodDelete, specSourcePath("EDGE", "acme/lib"), nil, "alice")
	if removeV2.Code != http.StatusNoContent || removeV2.Body.Len() != 0 || removeV1.Code != http.StatusNoContent {
		t.Fatalf("DELETE acme/lib answered %d %q through /api/v2 and %d %s through /api/v1, want 204 with no body on both",
			removeV2.Code, removeV2.Body.String(), removeV1.Code, removeV1.Body.String())
	}
	rig.contract.hold(t, rig.routes[http.MethodDelete], removeV2)
	againV2 := dispatchRequest(t, rig.handler, http.MethodDelete, specSourceV2Path("CORE", "acme/lib"), nil, "alice")
	againV1 := dispatchRequest(t, rig.handler, http.MethodDelete, specSourcePath("EDGE", "acme/lib"), nil, "alice")
	if code := responseCode(t, againV1); againV1.Code != apicode.SourceNotFound.V1Status() || code != apicode.SourceNotFound.V1Name() {
		t.Errorf("a second DELETE of acme/lib through /api/v1 answered %d %s, want 404 SOURCE_NOT_FOUND", againV1.Code, againV1.Body.String())
	}
	rig.contract.holdRefusalAnswer(t, rig.routes[http.MethodDelete], againV2, apicode.SourceNotFound)

	for _, project := range []string{"CORE", "EDGE"} {
		if got, want := specSourceStrings(listSpecSources(t, rig.handler, project)), []string{"acme/app@release"}; !slices.Equal(got, want) {
			t.Errorf("after the removals %s lists the spec sources %v, want %v", project, got, want)
		}
	}
	want := []string{
		"acme/app@main deleted=false by alice",
		"acme/lib@main deleted=false by alice",
		"acme/app@release deleted=false by alice",
		"acme/lib@main deleted=true by alice",
	}
	if got := rig.eventsOf(t, "EDGE"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the /api/v1 writes appended the events %q, want %q", got, want)
	}
	if got := rig.eventsOf(t, "CORE"); !reflect.DeepEqual(got, want) {
		t.Errorf("the /api/v2 writes appended the events %q, want the /api/v1 writes' %q", got, want)
	}
}

// Each refusal of the /api/v1 routes is answered by its /api/v2 route at the same status with a
// code the /api/v2 document declares on the operation (holdRefusalAnswer): a blank branch and a
// repository that is not owner/name (400 SOURCE_INPUT); a missing branch, a commit SHA, HEAD, a
// refs/ path and a repository the App is not installed on (409 SOURCE_ACCESS naming the value and
// the repository), for a new source and for a move of one; and a repository that is no source of
// the project (404 SOURCE_NOT_FOUND). A project that does not exist takes the code another /api/v2
// route answers it with, 404 PROJECT_NOT_FOUND, where /api/v1 answers 404 NOT_FOUND, or
// SOURCE_NOT_FOUND for a removal. None of them writes a source or an event.
func TestTheV2SpecSourceRoutesRefuseAsTheV1RoutesRefuse(t *testing.T) {
	t.Parallel()
	rig := newSpecSourceV2Rig(t, "acme/app", "acme/web")
	createReferenceAPIProject(t, rig.handler, "CORE")
	if named := dispatchRequest(t, rig.handler, http.MethodPut, specSourcePath("CORE", "acme/app"), map[string]any{"branch": "main"}, "alice"); named.Code != http.StatusOK {
		t.Fatalf("name acme/app a spec source of CORE on main: status=%d body=%s", named.Code, named.Body.String())
	}
	for _, test := range []struct {
		name, method, project, repo string
		body                        any
		v1, v2                      apicode.Code
		// says is a text the answer names on both versions; empty for none.
		says string
		// rootsCode marks a condition /api/v2 answers with the code another /api/v2 route gives
		// it, at that code's status, rather than /api/v1's code.
		rootsCode bool
	}{
		{name: "a blank branch", method: http.MethodPut, project: "CORE", repo: "acme/web",
			body: map[string]any{"branch": " "}, v1: apicode.SourceInput, v2: apicode.SourceInput},
		{name: "a repository that is not owner/name", method: http.MethodPut, project: "CORE", repo: "acme/bad%20repo",
			body: map[string]any{"branch": "main"}, v1: apicode.SourceInput, v2: apicode.SourceInput},
		{name: "a missing branch", method: http.MethodPut, project: "CORE", repo: "acme/web", body: map[string]any{"branch": "gone"},
			v1: apicode.SourceAccess, v2: apicode.SourceAccess, says: "the branch does not exist: gone on acme/web"},
		{name: "a commit SHA", method: http.MethodPut, project: "CORE", repo: "acme/web", body: map[string]any{"branch": shaOne},
			v1: apicode.SourceAccess, v2: apicode.SourceAccess, says: "the branch does not exist: " + shaOne + " on acme/web"},
		{name: "HEAD", method: http.MethodPut, project: "CORE", repo: "acme/web", body: map[string]any{"branch": "HEAD"},
			v1: apicode.SourceAccess, v2: apicode.SourceAccess, says: "the branch does not exist: HEAD on acme/web"},
		{name: "a refs/ path", method: http.MethodPut, project: "CORE", repo: "acme/web", body: map[string]any{"branch": "refs/heads/main"},
			v1: apicode.SourceAccess, v2: apicode.SourceAccess, says: "the branch does not exist: refs/heads/main on acme/web"},
		{name: "a move of a source to a missing branch", method: http.MethodPut, project: "CORE", repo: "acme/app", body: map[string]any{"branch": "gone"},
			v1: apicode.SourceAccess, v2: apicode.SourceAccess, says: "the branch does not exist: gone on acme/app"},
		{name: "a move of a source to a commit SHA", method: http.MethodPut, project: "CORE", repo: "acme/app", body: map[string]any{"branch": shaOne},
			v1: apicode.SourceAccess, v2: apicode.SourceAccess, says: "the branch does not exist: " + shaOne + " on acme/app"},
		{name: "a repository the App is not installed on", method: http.MethodPut, project: "CORE", repo: "acme/missing",
			body: map[string]any{"branch": "main"}, v1: apicode.SourceAccess, v2: apicode.SourceAccess, says: "not installed on acme/missing"},
		{name: "a save in a project that does not exist", method: http.MethodPut, project: "NOPE", repo: "acme/web",
			body: map[string]any{"branch": "main"}, v1: apicode.NotFound, v2: apicode.ProjectNotFound, rootsCode: true},
		{name: "the list of a project that does not exist", method: http.MethodGet, project: "NOPE",
			v1: apicode.NotFound, v2: apicode.ProjectNotFound, rootsCode: true},
		{name: "a removal in a project that does not exist", method: http.MethodDelete, project: "NOPE", repo: "acme/app",
			v1: apicode.SourceNotFound, v2: apicode.ProjectNotFound, rootsCode: true},
		{name: "the removal of a repository that is no source", method: http.MethodDelete, project: "CORE", repo: "acme/web",
			v1: apicode.SourceNotFound, v2: apicode.SourceNotFound},
		{name: "the removal of a repository that is not owner/name", method: http.MethodDelete, project: "CORE", repo: "acme/bad%20repo",
			v1: apicode.SourceInput, v2: apicode.SourceInput},
	} {
		t.Run(test.name, func(t *testing.T) {
			targets := map[string]string{
				"/api/v1": "/api/v1/projects/" + test.project + "/spec-sources",
				"/api/v2": "/api/v2/projects/" + test.project + "/spec-sources",
			}
			if test.repo != "" {
				targets["/api/v1"], targets["/api/v2"] = specSourcePath(test.project, test.repo), specSourceV2Path(test.project, test.repo)
			}
			v1 := dispatchRequest(t, rig.handler, test.method, targets["/api/v1"], test.body, "alice")
			if code := responseCode(t, v1); v1.Code != test.v1.V1Status() || code != test.v1.V1Name() || !strings.Contains(v1.Body.String(), test.says) {
				t.Fatalf("%s %s answered %d %s, want %d %s naming %q", test.method, targets["/api/v1"], v1.Code, v1.Body.String(),
					test.v1.V1Status(), test.v1.V1Name(), test.says)
			}
			if !test.rootsCode && test.v2.Status() != test.v1.V1Status() {
				t.Fatalf("the case wants %s on /api/v2 and %s on /api/v1, two statuses", test.v2, test.v1)
			}
			v2 := dispatchRequest(t, rig.handler, test.method, targets["/api/v2"], test.body, "alice")
			if !strings.Contains(v2.Body.String(), test.says) {
				t.Errorf("%s %s answered %s, which does not name %q", test.method, targets["/api/v2"], v2.Body.String(), test.says)
			}
			rig.contract.holdRefusalAnswer(t, rig.routes[test.method], v2, test.v2)
		})
	}
	if got, want := specSourceStrings(listSpecSources(t, rig.handler, "CORE")), []string{"acme/app@main"}; !slices.Equal(got, want) {
		t.Errorf("after the refusals CORE lists the spec sources %v, want %v", got, want)
	}
	if got, want := rig.eventsOf(t, "CORE"), []string{"acme/app@main deleted=false by alice"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after the refusals the spec source events are %q, want %q", got, want)
	}
}

// A removal, and a save that moves a source to another branch, need the person scope on /api/v2 as
// on /api/v1. The shared token, which holds no scope, names a new source through /api/v2, and is
// refused 403 OAUTH_SCOPE_REQUIRED on both versions for the move and for the removal, each leaving
// the source as it stood and appending no event. A person then does both through /api/v2.
func TestOnlyAPersonMovesOrRemovesAV2SpecSource(t *testing.T) {
	t.Parallel()
	rig := newSpecSourceV2Rig(t, "acme/app")
	createReferenceAPIProject(t, rig.handler, "CORE")
	session := map[string]any{"kind": "session", "id": "ses-names-a-v2-spec-source"}
	if named := agentRequest(t, rig.handler, http.MethodPut, specSourceV2Path("CORE", "acme/app"), map[string]any{"branch": "main", "actor": session}, "agent-token"); named.Code != http.StatusOK {
		t.Fatalf("the shared token names acme/app a spec source on main through /api/v2: status=%d body=%s", named.Code, named.Body.String())
	}
	for _, refusal := range []struct {
		what, method string
		body         any
	}{
		{"moves acme/app to release", http.MethodPut, map[string]any{"branch": "release", "actor": session}},
		{"removes acme/app", http.MethodDelete, nil},
	} {
		t.Run(refusal.what, func(t *testing.T) {
			v1 := agentRequest(t, rig.handler, refusal.method, specSourcePath("CORE", "acme/app"), refusal.body, "agent-token")
			if code := responseCode(t, v1); v1.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.V1Name() {
				t.Errorf("the shared token %s through /api/v1: status=%d body=%s, want 403 %s", refusal.what, v1.Code, v1.Body.String(), apicode.OAuthScopeRequired.V1Name())
			}
			v2 := agentRequest(t, rig.handler, refusal.method, specSourceV2Path("CORE", "acme/app"), refusal.body, "agent-token")
			rig.contract.holdRefusalAnswer(t, rig.routes[refusal.method], v2, apicode.OAuthScopeRequired)
			if got, want := specSourceStrings(listSpecSources(t, rig.handler, "CORE")), []string{"acme/app@main"}; !slices.Equal(got, want) {
				t.Errorf("after the shared token %s, CORE lists the spec sources %v, want %v", refusal.what, got, want)
			}
		})
	}
	if moved := dispatchRequest(t, rig.handler, http.MethodPut, specSourceV2Path("CORE", "acme/app"), map[string]any{"branch": "release"}, "alice"); moved.Code != http.StatusOK {
		t.Fatalf("alice moves acme/app to release through /api/v2: status=%d body=%s", moved.Code, moved.Body.String())
	}
	if removed := dispatchRequest(t, rig.handler, http.MethodDelete, specSourceV2Path("CORE", "acme/app"), nil, "alice"); removed.Code != http.StatusNoContent {
		t.Fatalf("alice removes acme/app through /api/v2: status=%d body=%s", removed.Code, removed.Body.String())
	}
	if got, want := rig.eventsOf(t, "CORE"), []string{
		"acme/app@main deleted=false by ses-names-a-v2-spec-source",
		"acme/app@release deleted=false by alice",
		"acme/app@release deleted=true by alice",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the spec source events are %q, want %q", got, want)
	}
}

// A save through /api/v2 of the branch a source already has, by another caller than the one that
// named it, changes nothing: it answers 200 with the source as it stands, beside the write's own
// recipients (write_recipients.go), sends GitHub no request, since there is nothing to prove, and
// appends no event. The same save through /api/v1 saves the source again, proving its branch with
// GitHub, and appends one.
func TestAV2SpecSourceSaveOfItsBranchByAnotherCallerWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newSpecSourceV2Rig(t, "acme/app")
	createReferenceAPIProject(t, rig.handler, "CORE")
	named := dispatchRequest(t, rig.handler, http.MethodPut, specSourceV2Path("CORE", "acme/app"), map[string]any{"branch": "main"}, "alice")
	if named.Code != http.StatusOK {
		t.Fatalf("alice names acme/app a spec source of CORE on main through /api/v2: status=%d body=%s", named.Code, named.Body.String())
	}
	body := map[string]any{"branch": "main", "actor": map[string]any{"kind": "session", "id": "ses-saves-a-v2-spec-source"}}
	requests, events := rig.github.count(), rig.eventsOf(t, "CORE")

	again := agentRequest(t, rig.handler, http.MethodPut, specSourceV2Path("CORE", "acme/app"), body, "agent-token")
	if again.Code != http.StatusOK {
		t.Fatalf("the shared token saves acme/app on main again through /api/v2: status=%d body=%s", again.Code, again.Body.String())
	}
	rig.contract.hold(t, rig.routes[http.MethodPut], again)
	got, want := decodeBody[map[string]any](t, again), decodeBody[map[string]any](t, named)
	delete(got, "write_recipients")
	delete(want, "write_recipients")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the save of the branch acme/app has answered %v through /api/v2, want the source as it stands, %v", got, want)
	}
	if sent := rig.github.count() - requests; sent != 0 {
		t.Errorf("the save of the branch acme/app has sent GitHub %d requests through /api/v2, want none", sent)
	}
	if got := rig.eventsOf(t, "CORE"); !reflect.DeepEqual(got, events) {
		t.Errorf("the save of the branch acme/app has left the events %q through /api/v2, want %q as they stood", got, events)
	}

	requests = rig.github.count()
	if saved := agentRequest(t, rig.handler, http.MethodPut, specSourcePath("CORE", "acme/app"), body, "agent-token"); saved.Code != http.StatusOK {
		t.Fatalf("the shared token saves acme/app on main again through /api/v1: status=%d body=%s", saved.Code, saved.Body.String())
	}
	if rig.github.count() == requests {
		t.Errorf("the save of the branch acme/app through /api/v1 sent GitHub no request, want its branch proved again")
	}
	if got, want := rig.eventsOf(t, "CORE"), append(slices.Clone(events), "acme/app@main deleted=false by ses-saves-a-v2-spec-source"); !reflect.DeepEqual(got, want) {
		t.Errorf("after the save through /api/v1 the events are %q, want %q", got, want)
	}
}

// A PUT and a DELETE sent again under their Idempotency-Key answer the answer the key keeps,
// marked a replay, and write nothing: a save on main replayed after a move to release leaves the
// source on release, and a removal replayed after the source was named again leaves it named.
func TestAV2SpecSourceWriteReplaysUnderItsIdempotencyKey(t *testing.T) {
	t.Parallel()
	rig := newSpecSourceV2Rig(t, "acme/app")
	createReferenceAPIProject(t, rig.handler, "CORE")
	path := specSourceV2Path("CORE", "acme/app")
	send := func(t *testing.T, method, branch, key string, status int) *httptest.ResponseRecorder {
		t.Helper()
		var body any
		if branch != "" {
			body = map[string]any{"branch": branch}
		}
		response := keyedRequest(t, rig.handler, method, path, body, "alice", key)
		if response.Code != status {
			t.Fatalf("%s %s on %q under %q answered %d %s, want %d", method, path, branch, key, response.Code, response.Body.String(), status)
		}
		return response
	}
	sources := func(t *testing.T) []string {
		t.Helper()
		return specSourceStrings(listSpecSources(t, rig.handler, "CORE"))
	}

	saveKey, removeKey := uuid.NewString(), uuid.NewString()
	saved := send(t, http.MethodPut, "main", saveKey, http.StatusOK)
	send(t, http.MethodPut, "release", uuid.NewString(), http.StatusOK)
	events := rig.eventsOf(t, "CORE")
	again := send(t, http.MethodPut, "main", saveKey, http.StatusOK)
	if !replayed(again) || again.Body.String() != saved.Body.String() {
		t.Errorf("the save again under its key answered %s (replayed %v), want its first answer %s replayed", again.Body.String(), replayed(again), saved.Body.String())
	}
	if got, want := sources(t), []string{"acme/app@release"}; !reflect.DeepEqual(rig.eventsOf(t, "CORE"), events) || !slices.Equal(got, want) {
		t.Errorf("the replayed save left the events %q and the sources %v, want %q and %v", rig.eventsOf(t, "CORE"), got, events, want)
	}

	send(t, http.MethodDelete, "", removeKey, http.StatusNoContent)
	send(t, http.MethodPut, "main", uuid.NewString(), http.StatusOK)
	events = rig.eventsOf(t, "CORE")
	if removed := send(t, http.MethodDelete, "", removeKey, http.StatusNoContent); !replayed(removed) {
		t.Errorf("the removal again under its key answered %d %q not marked a replay, want its 204 replayed", removed.Code, removed.Body.String())
	}
	if got, want := sources(t), []string{"acme/app@main"}; !reflect.DeepEqual(rig.eventsOf(t, "CORE"), events) || !slices.Equal(got, want) {
		t.Errorf("the replayed removal left the events %q and the sources %v, want %q and %v", rig.eventsOf(t, "CORE"), got, events, want)
	}
}

// Neither catalogue of the going loop holds dispatch_spec_source, which names which repositories'
// approved spec a project holds (goingToolsLeftOut), and neither names a spec source route: GET
// /api/v2/going-actions and GET /api/v1/going/catalogue each leave both writes out.
func TestTheGoingCataloguesLeaveOutTheSpecSourceWrites(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	v2 := dispatchRequest(t, handler, http.MethodGet, goingActionsPath, nil, "alice")
	if v2.Code != http.StatusOK {
		t.Fatalf("GET %s answered %d %s", goingActionsPath, v2.Code, v2.Body.String())
	}
	for _, action := range decodeBody[page[goingActionV2]](t, v2).Items {
		if action.Action == "dispatch_spec_source" {
			t.Errorf("GET %s holds dispatch_spec_source", goingActionsPath)
		}
		for _, route := range action.Routes {
			if strings.Contains(route.Pattern, "/spec-sources") {
				t.Errorf("GET %s's %s names %s %s", goingActionsPath, action.Action, route.Method, route.Pattern)
			}
		}
	}
	v1 := dispatchRequest(t, handler, http.MethodGet, goingCataloguePath, nil, "alice")
	if v1.Code != http.StatusOK {
		t.Fatalf("GET %s answered %d %s", goingCataloguePath, v1.Code, v1.Body.String())
	}
	for _, action := range decodeBody[goingCatalogueBody](t, v1).Actions {
		if action.Action == "dispatch_spec_source" {
			t.Errorf("GET %s holds dispatch_spec_source", goingCataloguePath)
		}
	}
}
