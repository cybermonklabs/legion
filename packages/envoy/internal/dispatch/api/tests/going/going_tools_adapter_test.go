//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

//nolint:paralleltest // it replaces the arguments of a tool spec that every catalogue of the process reads.
func TestGoingRegistryFollowsLiveToolSpec(t *testing.T) {
	goingRegistryFollowsLiveToolSpec(t, composedRows(t, apptest.WithoutTestHooks()))
}

func goingRegistryFollowsLiveToolSpec(t *testing.T, routes []core.ApiRouteForTest) {
	for i := range toolspec.DispatchTools {
		spec := &toolspec.DispatchTools[i]
		if spec.Name != "dispatch_issue_update" {
			continue
		}
		original := spec.Arguments
		testcleanup.Add(t, func() { spec.Arguments = original })
		fields := append([]toolspec.ToolField{}, original...)
		spec.Arguments = append(fields, toolspec.ToolField{Name: "planted_field", Kind: toolspec.ToolFieldString})
		tool, ok := goingtools.Lookup(spec.Name)
		if !ok || !reflect.DeepEqual(tool.Spec.Arguments, spec.Arguments) || len(tool.Routes) == 0 {
			t.Fatalf("shared registry lost the live field or its route: %+v", tool)
		}
		catalogue, err := api.BuildGoingCatalogueForTest(routes, core.ApiV2ForTest)
		if err != nil {
			t.Fatal(err)
		}
		action, ok := catalogue.Lookup(spec.Name)
		if !ok || !reflect.DeepEqual(action.Request, spec.Arguments) {
			t.Fatalf("served catalogue lost the planted field: %+v", action)
		}
		return
	}
	t.Fatal("generated tool inventory does not contain dispatch_issue_update")
}

type candidateTestDoer func(*http.Request) (*http.Response, error)

func (d candidateTestDoer) Do(r *http.Request) (*http.Response, error) { return d(r) }

func candidateReadForTest(ctx context.Context, doer core.GoingDoer, name string, raw json.RawMessage) (agentwire.CallAnswer, error) {
	allowIssue := func(keys []string) (map[string]bool, error) {
		return map[string]bool{"TEST-1": len(keys) == 1 && keys[0] == "TEST-1"}, nil
	}
	return api.ServerGoingReadCandidatesForTest((&api.ServerForTest{Server: &core.Server{}}), ctx, doer, name, raw, allowIssue)
}

func TestGoingCandidateReadsGrantNoWrite(t *testing.T) {
	t.Parallel()
	var calls int
	doer := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/TEST-1" || r.URL.Query().Get("exclude") != "artifacts" {
			t.Fatalf("candidate read sent %s %s", r.Method, r.URL)
		}
		w := httptest.NewRecorder()
		http.NotFound(w, r)
		return w.Result(), nil
	})
	for _, name := range []string{"dispatch_issue_update", "GET /api/v2/issues/TEST-1", "dispatch_people"} {
		if _, err := candidateReadForTest(t.Context(), doer, name, json.RawMessage(`{"issue":"TEST-1"}`)); err == nil {
			t.Errorf("%s was admitted as a read", name)
		}
	}
	for _, call := range []struct{ name, args, reason string }{
		{"dispatch_read", `{"ref":"https://untrusted.example/issues/TEST-1"}`, "reference does not name a candidate of this tool"},
		{"dispatch_read", `{"issue":"TEST-1","project":"TEST"}`, "name an issue or a project, not both"},
		{"dispatch_search", `{"query":"harbour","as_of":"2026-01-01T00:00:00Z"}`, "candidate reads use the current records, not as_of"},
		{"dispatch_search", `{"query":"harbour","limit":50.5}`, "limit must be a whole number within its bounds"},
		{"dispatch_search", `{"query":"harbour","limit":9007199254740993}`, "limit must be a whole number within its bounds"},
		{"dispatch_search", `null`, "arguments must be an object"},
		{"dispatch_search", `{"query":"harbour","limit":1e999}`, "arguments must be an object"},
		{"dispatch_search", `{"query":"harbour","limit":1e999,"limit":2}`, "arguments must be an object"},
		{"dispatch_search", `{"query":null}`, `argument "query" is null, which it may not be`},
		{"dispatch_search", `{"query":"harbour","kind":"issue"}`, `argument "kind" must be an array`},
		{"dispatch_search", `{"query":"harbour","kind":["issue",5]}`, `argument "kind" item 1 must be one of issue, document, comment, ask, message`},
		{"dispatch_search", `{"query":"harbour","kind":[]}`, "name one or both candidate kinds: issue and document"},
	} {
		if _, err := candidateReadForTest(t.Context(), doer, call.name, json.RawMessage(call.args)); err == nil || err.Error() != call.name+": "+call.reason {
			t.Errorf("%s of %s answered %v, want the refusal %q", call.name, call.args, err, call.reason)
		}
	}
	if calls != 0 {
		t.Fatalf("refused reads reached the doer %d times", calls)
	}
	got, err := candidateReadForTest(t.Context(), doer, "dispatch_read", json.RawMessage(`{"issue":"TEST-1"}`))
	if err != nil || calls != 1 || got.Status != http.StatusNotFound || len(got.Body) != 0 {
		t.Fatalf("person's refused read: calls=%d got=%+v err=%v", calls, got, err)
	}
}

func TestGoingCandidateReadsUsePersonRoutes(t *testing.T) {
	t.Parallel()
	const id = "4bba4871-2eb3-4cfc-ac9c-78a6804c5be1"
	want := []string{
		"/api/v2/search-results?kind=issue&kind=document&limit=2&project=TEST&q=harbour",
		"/api/v1/issues/TEST-1/artifacts/notes",
		"/api/v2/artifacts/" + id + "?include=blocks",
		"/api/v2/search-results?kind=document&limit=1&offset=9007199254740992&q=harbour",
		"/api/v2/artifacts/" + id,
		"/api/v2/artifacts/" + id + "/versions/2",
		"/api/v1/people",
	}
	doer := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || len(want) == 0 || r.URL.RequestURI() != want[0] {
			t.Fatalf("got %s %s; remaining reads %v", r.Method, r.URL.RequestURI(), want)
		}
		want = want[1:]
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		body := `{"id":"` + id + `","kind":"doc"}`
		if strings.HasSuffix(r.URL.Path, "/people") {
			body = `[{"name":"Ada Lovelace","email":"ada@example.test"},{"name":"Ada Byron","email":"byron@example.test"},{"name":"Grace Hopper","email":"grace@example.test"}]`
		}
		_, _ = w.WriteString(body)
		return w.Result(), nil
	})
	for _, call := range []struct{ name, args string }{
		{"dispatch_search", `{"query":"harbour","limit":2,"kind":["issue","document"],"project":"TEST"}`},
		{"dispatch_doc_read", `{"issue":"TEST-1","artifact":"notes","blocks":true}`},
		{"dispatch_search", `{"query":"tide","query":"harbour","limit":1e0,"offset":9007199254740993,"kind":["document"]}`},
		{"dispatch_doc_read", `{"artifact":"` + id + `","version":2.0,"blocks":false}`},
	} {
		if got, err := candidateReadForTest(t.Context(), doer, call.name, json.RawMessage(call.args)); err != nil || got.Status != http.StatusOK || got.Cut {
			t.Fatalf("%s: %+v, %v", call.name, got, err)
		}
	}
	got, err := api.ServerGoingPeopleCandidatesForTest((&api.ServerForTest{Server: &core.Server{}}), t.Context(), doer, "Ada", 2)
	if err != nil || got.Cut || !strings.Contains(string(got.Body), "ada@example.test") || !strings.Contains(string(got.Body), "byron@example.test") || strings.Contains(string(got.Body), "grace@example.test") || len(want) != 0 {
		t.Fatalf("people candidates: %+v, %v; remaining reads %v", got, err, want)
	}
}

func TestGoingCandidateReadKeepsThePersonsProjectBoundary(t *testing.T) {
	t.Parallel()
	handler, database, deps, server := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	const title = "Private candidate title not visible to Bob"
	issue := apitest.CreateInteractionIssue(t, handler, "VAULT", title, "Private plan target")
	parent := apitest.CreateInteractionIssue(t, handler, "OPEN", "Public plan parent", "Public plan")
	const visibleTitle = "Public child available to Bob"
	child := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "OPEN", "title": visibleTitle, "parent": parent.Key,
	}, "alice")
	if child.Code != http.StatusCreated {
		t.Fatalf("create visible child: %d %s", child.Code, child.Body)
	}
	move := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"parent": parent.Key}, "alice")
	if move.Code != http.StatusOK {
		t.Fatalf("parent private child: %d %s", move.Code, move.Body)
	}
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	apitest.SeedExec(t, database, "make VAULT private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	readAs := func(login, tool string, arguments map[string]string) agentwire.CallAnswer {
		t.Helper()
		raw, err := json.Marshal(arguments)
		if err != nil {
			t.Fatal(err)
		}
		caller, human, err := api.ServerOptionalActorForTest(server, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/people", nil, login))
		if err != nil || !human {
			t.Fatalf("resolve %s: human=%t err=%v", login, human, err)
		}
		doer := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
			return apitest.DispatchRequest(t, handler, r.Method, r.URL.RequestURI(), nil, login).Result(), nil
		})
		got, err := api.ServerGoingCandidateReadForTest(server, t.Context(), doer, caller, tool, raw)
		if err != nil {
			t.Fatalf("read as %s: %v", login, err)
		}
		return got
	}
	issueArgs := map[string]string{"issue": issue.Key}
	if got := readAs("alice", "dispatch_read", issueArgs); got.Status != http.StatusOK || !strings.Contains(string(got.Body), title) {
		t.Fatalf("owner cannot read the seeded issue: status=%d, body=%s", got.Status, got.Body)
	}
	if got := readAs("bob", "dispatch_read", issueArgs); got.Status != http.StatusNotFound || len(got.Body) != 0 {
		t.Fatalf("nonmember's candidate read: status=%d, body=%s", got.Status, got.Body)
	}
	docArgs := map[string]string{"artifact": issue.PrimaryArtifactID}
	if got := readAs("alice", "dispatch_doc_read", docArgs); got.Status != http.StatusOK || !strings.Contains(string(got.Body), "Private plan target") {
		t.Fatalf("owner cannot read the seeded document: status=%d, body=%s", got.Status, got.Body)
	}
	if got := readAs("bob", "dispatch_doc_read", docArgs); got.Status != http.StatusNotFound || len(got.Body) != 0 {
		t.Fatalf("nonmember's document candidate read: status=%d, body=%s", got.Status, got.Body)
	}
	children := map[string]string{"ref": "dispatch://" + parent.Key + "/children"}
	if got := readAs("alice", "dispatch_read", children); got.Status != http.StatusOK || !strings.Contains(string(got.Body), title) {
		t.Fatalf("owner does not see her private child: status=%d, body=%s", got.Status, got.Body)
	}
	got := readAs("bob", "dispatch_read", children)
	var list struct{ Children []map[string]any }
	if got.Status != http.StatusOK || json.Unmarshal(got.Body, &list) != nil || len(list.Children) != 1 ||
		list.Children[0]["title"] != visibleTitle || len(list.Children[0]) != 3 || strings.Contains(string(got.Body), issue.Key) {
		t.Fatalf("nonmember should see only the public child without its subtree rollup: status=%d, body=%s", got.Status, got.Body)
	}
}

func TestGoingCandidateBindingsAreMountedReads(t *testing.T) {
	t.Parallel()
	goingCandidateBindingsAreMountedReads(t, composedRows(t, apptest.WithoutTestHooks()))
}

func goingCandidateBindingsAreMountedReads(t *testing.T, routes []core.ApiRouteForTest) {
	mounted := map[string]bool{}
	for _, route := range routes {
		if route.Method == http.MethodGet && route.Read.Writes == routing.ReadWritesNothing {
			mounted[route.Pattern] = true
		}
	}
	reads := goingtools.Reads()
	if len(reads) != 3 || !mounted[goingtools.People] {
		t.Fatalf("want three candidate tools and the people directory, got %d tools, directory=%t", len(reads), mounted[goingtools.People])
	}
	for _, tool := range reads {
		if len(tool.Routes) == 0 {
			t.Errorf("%s has no candidate route", tool.Spec.Name)
		}
		for _, route := range tool.Routes {
			if route.Method != http.MethodGet || !mounted[route.Pattern] {
				t.Errorf("%s binds %s %s, which is not a mounted read", tool.Spec.Name, route.Method, route.Pattern)
			}
		}
	}
}
