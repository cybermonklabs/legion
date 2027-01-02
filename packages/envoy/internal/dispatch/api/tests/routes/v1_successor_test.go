//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func unfilledLinkOf(route string) string {
	return `</api/v2>; rel="successor-version"; title="` + route + `"`
}

func TestAV1AnswerLinksTheV2RouteThatAnswersForIt(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	key := testserver.CreateTestIssue(t, handler, "LINK", "Linked")
	notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+key, "notes.md", "# Notes\n\nOne.\n").Artifact
	handoffs := uuid.NewString() + "," + uuid.NewString()
	for _, test := range []struct{ what, method, target, want string }{
		{"a route of its own", http.MethodGet, "/api/v1/issues/" + key, "/api/v2/issues/" + key},
		{"a list whose successor asks one state of it", http.MethodGet, "/api/v1/issues/" + key + "/proposed", "/api/v2/issues/" + key + "/nodes?state=proposed"},
		{"a row that became a filter", http.MethodGet, "/api/v1/issues/" + key + "/artifacts/" + notes.Slug,
			"/api/v2/issues/" + key + "/artifacts?slug=" + url.QueryEscape(notes.Slug)},
		{"a row whose successor binds its path", http.MethodGet, "/api/v1/me/documents/" + notes.ID + "/read",
			"/api/v2/me/marks/document/" + notes.ID},
		{"a list", http.MethodGet, "/api/v1/issues/" + key + "/asks?thread=1", "/api/v2/issues/" + key + "/asks"},
		{"a form of a list that became a log", http.MethodGet, "/api/v1/issues/" + key + "/asks?thread=1&order=activity", "/api/v2/issues/" + key + "/ask-threads"},
		{"the threads of the comments by their last activity", http.MethodGet, "/api/v1/issues/" + key + "/comments?order=activity", "/api/v2/issues/" + key + "/comment-threads"},
		{"the threads of the messages by their last activity", http.MethodGet, "/api/v1/issues/" + key + "/messages?order=activity", "/api/v2/issues/" + key + "/message-threads"},
		{"a refusal of a route of its own", http.MethodGet, "/api/v1/issues/LINK-404", "/api/v2/issues/LINK-404"},
		{"a row the INFRA-979 tree serves in both versions", http.MethodGet, "/api/v1/settings/delivery", "/api/v2/settings/delivery"},
		{"the bodies of its handoffs", http.MethodGet, "/api/v1/issues/" + key + "/handoffs/bodies?ids=" + handoffs,
			"/api/v2/issues/" + key + "/handoffs/bodies?ids=" + url.QueryEscape(handoffs)},
		{"a project's spec check results", http.MethodGet, "/api/v1/projects/LINK/results?commit=" + apitest.HeadCommit,
			"/api/v2/projects/LINK/spec-check-results?commit=" + apitest.HeadCommit},
		{"the write of a spec check result", http.MethodPost, "/api/v1/projects/LINK/results", "/api/v2/projects/LINK/spec-check-results"},
		{"a path that became a query", http.MethodGet, "/api/v1/merge-window/repos/acme/window/tail", "/api/v2/merge-window/tail?repo=acme/window"},
		{"the index", http.MethodGet, "/api/v1", "/api/v2"},
	} {
		response := apitest.DispatchRequest(t, handler, test.method, test.target, nil, "alice")
		if got := response.Header().Values("Link"); !slices.Equal(got, []string{apitest.SuccessorLinkOf(test.want)}) {
			t.Errorf("%s: %s %s answered %d with Link %q, want %q", test.what, test.method, test.target, response.Code, got, apitest.SuccessorLinkOf(test.want))
		}
		if test.method != http.MethodGet {
			continue
		}
		linked, _, _ := strings.Cut(strings.TrimPrefix(response.Header().Get("Link"), "<"), ">")
		if followed := apitest.DispatchRequest(t, handler, http.MethodGet, linked, nil, "alice"); followed.Code == http.StatusBadRequest {
			t.Errorf("%s: GET %s links %s, which answers 400 %s", test.what, test.target, linked, followed.Body.String())
		}
	}
	v2 := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key, nil, "alice")
	if v2.Code != http.StatusOK {
		t.Errorf("GET /api/v2/issues/%s answered %d, want 200", key, v2.Code)
	}
	for _, link := range v2.Header().Values("Link") {
		if strings.Contains(link, core.SuccessorRelForTest) {
			t.Errorf("GET /api/v2/issues/%s has a successor-version Link %q, want none", key, link)
		}
	}
	if got := v2.Header().Values("Deprecation"); len(got) != 0 {
		t.Errorf("GET /api/v2/issues/%s has Deprecation %q, want none", key, got)
	}
}

// TestEachV1RouteNamesAServedSuccessor holds each route that the Link of an /api/v1 answer can name to
// the routes that a deployment of this build serves.
func TestEachV1RouteNamesAServedSuccessor(t *testing.T) {
	t.Parallel()
	mounted, served := api.ComposedRoutesForTest(composed(t, apptest.WithoutTestHooks()), nil), map[string]bool{}
	for _, route := range mounted {
		served[route.Method+" "+route.Pattern] = true
	}
	for _, route := range mounted {
		for _, pattern := range []string{route.Successor.Pattern, route.Successor.None, route.Successor.Threads} {
			if name := route.Successor.Method + " /api/v2" + pattern; pattern != "" && !served[name] {
				t.Errorf("the Successor of %s %s is %s, which this build does not serve: name the route that took its place", route.Method, route.Pattern, name)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARouteAwaitingItsV2RouteLinksV2(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	testserver.CreateTestIssue(t, handler, "AWAIT", "Awaiting")
	for _, test := range []struct {
		what, method, target string
		status               int
		code                 string
	}{
		{"the read", http.MethodGet, "/api/v1/projects/AWAIT/spec-sources", http.StatusOK, ""},
		{"the read of no project", http.MethodGet, "/api/v1/projects/NOPE/spec-sources", http.StatusNotFound, "NOT_FOUND"},
	} {
		response := apitest.DispatchRequest(t, handler, test.method, test.target, nil, "alice")
		if refusal := apitest.GateRefusalOf(response); response.Code != test.status || refusal.Code != test.code {
			t.Errorf("%s: %s %s answered %d %s, want %d %s", test.what, test.method, test.target, response.Code, response.Body.String(), test.status, test.code)
		}
		if got, want := response.Header().Values("Link"), []string{apitest.SuccessorLinkOf("/api/v2")}; !slices.Equal(got, want) {
			t.Errorf("%s: %s %s answered %d with Link %q, want %q", test.what, test.method, test.target, response.Code, got, want)
		}
	}
}

func TestASlugRowLinksTheValueItsHandlerResolved(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	key := testserver.CreateTestIssue(t, handler, "SLUG", "Slugged")
	owner := "/api/v1/issues/" + key + "/artifacts/"
	plan := apitest.UploadDocument(t, handler, "/api/v1/issues/"+key, "rollout.md", "# Rollout\n\nOne.\n").Artifact

	read := apitest.DispatchRequest(t, handler, http.MethodGet, owner+plan.Slug+"/versions/1", nil, "alice")
	if want := apitest.SuccessorLinkOf("/api/v2/artifacts/" + plan.ID + "/versions/1"); read.Code != http.StatusOK || read.Header().Get("Link") != want {
		t.Errorf("GET %s%s/versions/1 answered %d with Link %q, want 200 and %q", owner, plan.Slug, read.Code, read.Header().Get("Link"), want)
	}
	named := apitest.DispatchRequest(t, handler, http.MethodPost, owner+plan.Slug+"/versions", map[string]string{"summary": "First draft"}, "alice")
	if want := apitest.SuccessorLinkOf("/api/v2/artifacts/" + plan.ID + "/versions"); named.Code != http.StatusCreated || named.Header().Get("Link") != want {
		t.Errorf("POST %s%s/versions answered %d %s with Link %q, want 201 and %q", owner, plan.Slug, named.Code, named.Body.String(), named.Header().Get("Link"), want)
	}

	missing := apitest.DispatchRequest(t, handler, http.MethodGet, owner+"no-such-document/versions/1", nil, "alice")
	if want := unfilledLinkOf("GET /api/v2/artifacts/{id}/versions/{number}"); missing.Code != http.StatusNotFound || missing.Header().Get("Link") != want {
		t.Errorf("GET %sno-such-document/versions/1 answered %d with Link %q, want 404 and %q", owner, missing.Code, missing.Header().Get("Link"), want)
	}
	keep := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+plan.ID+"/blocks/b-heading/keep", map[string]string{}, "alice")
	if want := unfilledLinkOf("PUT /api/v2/issues/{key}/decisions/{block_id}/state"); keep.Code != http.StatusBadRequest || keep.Header().Get("Link") != want {
		t.Errorf("POST /api/v1/artifacts/%s/blocks/b-heading/keep {} answered %d %s with Link %q, want 400 and %q", plan.ID, keep.Code, keep.Body.String(), keep.Header().Get("Link"), want)
	}
}

func TestAKeyedReplayOfASlugWriteLinksWhatItsFirstAnswerLinked(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	key := testserver.CreateTestIssue(t, handler, "REPLAY", "Replayed")
	plan := apitest.UploadDocument(t, handler, "/api/v1/issues/"+key, "rollout.md", "# Rollout\n\nOne.\n").Artifact
	target := "/api/v1/issues/" + key + "/artifacts/" + plan.Slug + "/edits"
	edit := map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Two."}}}
	idempotencyKey := uuid.NewString()
	first := apitest.KeyedRequest(t, handler, http.MethodPost, target, edit, "alice", idempotencyKey)
	again := apitest.KeyedRequest(t, handler, http.MethodPost, target, edit, "alice", idempotencyKey)
	want := []string{apitest.SuccessorLinkOf("/api/v2/artifacts/" + plan.ID + "/edits")}
	if first.Code != http.StatusOK || !slices.Equal(first.Header().Values("Link"), want) {
		t.Fatalf("POST %s answered %d %s with Link %q, want 200 and %q", target, first.Code, first.Body.String(), first.Header().Values("Link"), want)
	}
	if !apitest.Replayed(again) || again.Code != first.Code || again.Body.String() != first.Body.String() || !slices.Equal(again.Header().Values("Link"), want) {
		t.Fatalf("the same POST under its key answered %d with Link %q (replayed %v), want the first answer replayed with Link %q",
			again.Code, again.Header().Values("Link"), apitest.Replayed(again), want)
	}
	for name := range again.Header() {
		if strings.HasPrefix(name, core.StoredSuccessorValueForTest) {
			t.Errorf("the replay carries the stored value %q, which no answer sends", name)
		}
	}
}

func TestEveryProjectsSourcesLinkEachProjectTheyHold(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	const target = "/api/v1/settings/architecture-sources"

	none := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if want := []string{apitest.SuccessorLinkOf("/api/v2/projects")}; none.Code != http.StatusOK || !slices.Equal(none.Header().Values("Link"), want) {
		t.Errorf("GET %s with no source answered %d %s with Link %q, want 200 and %q", target, none.Code, none.Body.String(), none.Header().Values("Link"), want)
	}
	for _, project := range []string{"CORE", "OPS"} {
		if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": project}, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values
			('CORE', 'acme/core', 'main', 1, '{"kind":"user","id":"alice"}'),
			('CORE', 'acme/infra', 'main', 1, '{"kind":"user","id":"alice"}'),
			('OPS', 'acme/ops', 'main', 1, '{"kind":"user","id":"alice"}')
	`); err != nil {
		t.Fatalf("add the sources: %v", err)
	}
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	want := []string{
		apitest.SuccessorLinkOf("/api/v2/projects/CORE/architecture-sources"),
		apitest.SuccessorLinkOf("/api/v2/projects/OPS/architecture-sources"),
	}
	if listed.Code != http.StatusOK || !slices.Equal(listed.Header().Values("Link"), want) {
		t.Errorf("GET %s over CORE's two sources and OPS's one answered %d with Link %q, want 200 and %q", target, listed.Code, listed.Header().Values("Link"), want)
	}
	refused := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "")
	if want := unfilledLinkOf("GET /api/v2/projects/{key}/architecture-sources"); refused.Code != http.StatusUnauthorized || refused.Header().Get("Link") != want {
		t.Errorf("GET %s with no credential answered %d with Link %q, want 401 and %q", target, refused.Code, refused.Header().Get("Link"), want)
	}
}

func TestTheV1StreamFlushesThroughItsSuccessorLink(t *testing.T) {
	t.Parallel()
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{
		RouteRow:  core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v1/widgets/{id}/stream"},
		Version:   core.ApiV1ForTest,
		Successor: core.SuccessorIsForTest(http.MethodGet, "/widgets/{id}/stream"),
	})
	handler := requestkit.LinkSuccessorForTest(route,
		func(w http.ResponseWriter, _ *http.Request) {
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Fatalf("flush through successor writer: %v", err)
			}
			if _, err := w.Write([]byte("data: {}\n\n")); err != nil {
				t.Fatalf("write through successor writer: %v", err)
			}
		})

	sink := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/widgets/demo/stream", nil)
	request.SetPathValue("id", "demo")
	handler(sink, request)
	if !sink.Flushed {
		t.Fatal("the successor writer did not flush the connection")
	}
	if got := sink.Body.String(); got != "data: {}\n\n" {
		t.Errorf("the stream wrote %q, want its frame", got)
	}
	if got, want := sink.Result().Header.Values("Link"), []string{apitest.SuccessorLinkOf("/api/v2/widgets/demo/stream")}; !slices.Equal(got, want) {
		t.Errorf("the stream's head carries Link %q, want %q", got, want)
	}
}
