//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestGoingRegistryFollowsLiveToolSpec(t *testing.T) {
	// Not parallel: Temporarily replaces the shared issue-update tool arguments.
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
		catalogue := goingCatalogue(t)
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

func personsRoutes(t *testing.T, handler http.Handler, login string) candidateTestDoer {
	return func(r *http.Request) (*http.Response, error) {
		if !strings.HasPrefix(r.URL.Path, "/api/v2/") {
			t.Errorf("the command bar reads %s %s, want /api/v2 alone", r.Method, r.URL)
		}
		return apitest.DispatchRequest(t, handler, r.Method, r.URL.RequestURI(), nil, login).Result(), nil
	}
}

func seedPersonPastRow200(t *testing.T, database *store.Store) (name, email string) {
	t.Helper()
	apitest.SeedExec(t, database, "more people than one page holds", `insert into people (email, name)
		select 'person-' || lpad(n::text, 3, '0') || '@example.test', 'Reader ' || n from generate_series(1, 230) n`)
	name, email = "Grace Hopper", "zz-harbour@example.test"
	apitest.SeedExec(t, database, "the last person", `insert into people (email, name) values ($1, $2)`, email, name)
	return name, email
}

func TestGoingPeopleCandidatesReadEveryPage(t *testing.T) {
	t.Parallel()
	handler, database, _, server := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	name, email := seedPersonPastRow200(t, database)
	got, err := api.ServerGoingPeopleCandidatesForTest(server, t.Context(), personsRoutes(t, handler, "alice"), "hopper", 5)
	var people []core.DirectoryPerson
	if err != nil || got.Status != http.StatusOK || got.Cut || json.Unmarshal(got.Body, &people) != nil {
		t.Fatalf("people candidates: status=%d cut=%t body=%s, %v", got.Status, got.Cut, got.Body, err)
	}
	if len(people) != 1 || people[0].Email != email || people[0].Name == nil || *people[0].Name != name {
		t.Fatalf("a search for %q answers %s, want %s alone", "hopper", got.Body, email)
	}
}

func candidateReadAs(t *testing.T, server *api.ServerForTest, handler http.Handler, tool string, arguments any) agentwire.CallAnswer {
	t.Helper()
	raw, err := json.Marshal(arguments)
	if err != nil {
		t.Fatal(err)
	}
	caller, _, err := api.ServerOptionalActorForTest(server, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/me", nil, "alice"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := api.ServerGoingCandidateReadForTest(server, t.Context(), personsRoutes(t, handler, "alice"), caller, tool, raw)
	if err != nil {
		t.Fatalf("%s %s: %v", tool, raw, err)
	}
	return got
}

func TestGoingCandidateReadTakesTheOneIssueOfARepositoryReference(t *testing.T) {
	t.Parallel()
	handler, database, _, server := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	first := testserver.CreateTestIssue(t, handler, "PIER", "Inspect the ferry manifest")
	second := testserver.CreateProjectIssue(t, handler, "PIER", "Repaint the harbour wall", "")
	for _, link := range []struct{ issue, url string }{
		{first, "https://github.com/acme/harbour/issues/7"},
		{first, "https://github.com/acme/harbour/issues/8"},
		{second, "https://github.com/acme/harbour/pull/8"},
	} {
		apitest.SeedExec(t, database, "a link", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, link.issue, link.url)
	}
	for _, tc := range []struct {
		name, ref string
		status    int
	}{
		{"one issue", "acme/harbour#7", http.StatusOK},
		{"two issues", "acme/harbour#8", http.StatusBadRequest},
		{"no issue", "acme/harbour#9", http.StatusNotFound},
	} {
		got := candidateReadAs(t, server, handler, "dispatch_read", map[string]string{"issue": tc.ref})
		var issue struct{ Key string }
		if got.Status != tc.status || got.Status != http.StatusOK && len(got.Body) != 0 {
			t.Errorf("%s: %s answers %d %s, want %d", tc.name, tc.ref, got.Status, got.Body, tc.status)
		} else if tc.status == http.StatusOK && (json.Unmarshal(got.Body, &issue) != nil || issue.Key != first) {
			t.Errorf("%s: %s reads %s, want %s", tc.name, tc.ref, got.Body, first)
		}
	}
}

func TestGoingCandidateDocumentReadTakesTheDocumentItsOwnerNames(t *testing.T) {
	t.Parallel()
	handler, database, _, server := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "PIER", "Inspect the ferry manifest")
	for _, owner := range []struct{ argument, key string }{
		{"issue", issue},
		{"project", "PIER"},
	} {
		t.Run(owner.argument, func(t *testing.T) {
			upload := func(name string) string {
				t.Helper()
				made := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts?"+owner.argument+"="+owner.key,
					map[string]string{"name": name, "content": "The text of " + name + " of the " + owner.argument + "."}, "alice")
				if made.Code != http.StatusCreated {
					t.Fatalf("store %s: %d %s", name, made.Code, made.Body)
				}
				return apitest.DecodeBody[struct {
					Artifact struct{ ID string }
				}](t, made).Artifact.ID
			}
			rename := func(id, name string) {
				t.Helper()
				apitest.SeedExec(t, database, "the file name "+name, `update artifacts set name = $2 where id = $1::uuid`, id, name)
			}
			rename(upload("older.md"), "tides-md")
			tides := upload("tides.md")
			rename(upload("berth-one.md"), "berths.md")
			rename(upload("berth-two.md"), "berths.md")
			retired := upload("ledger.md")
			rename(retired, "accounts.md")
			apitest.SeedExec(t, database, "a retirement",
				`insert into artifact_retirements (artifact_id, retired_at, last_retired_at) values ($1::uuid, now(), now())`, retired)
			apitest.SeedExec(t, database, "a deletion", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
				values ($1::uuid, now(), '{"kind":"user","id":"alice"}', 1)`, upload("wreck.md"))
			for _, tc := range []struct {
				name, artifact string
				status         int
				id             string
			}{
				{"a slug that is an older document's file name", "tides-md", http.StatusOK, tides},
				{"a file name", "tides.md", http.StatusOK, tides},
				{"a file name of two documents", "berths.md", http.StatusBadRequest, ""},
				{"a retired document's slug", "ledger-md", http.StatusOK, retired},
				{"a retired document's file name", "accounts.md", http.StatusNotFound, ""},
				{"a deleted document's slug", "wreck-md", http.StatusGone, ""},
				{"a deleted document's file name", "wreck.md", http.StatusGone, ""},
				{"no document", "fog-md", http.StatusNotFound, ""},
			} {
				got := candidateReadAs(t, server, handler, "dispatch_doc_read", map[string]string{owner.argument: owner.key, "artifact": tc.artifact})
				var document struct{ ID string }
				if got.Status != tc.status || got.Status != http.StatusOK && len(got.Body) != 0 {
					t.Errorf("%s: %s answers %d %s, want %d", tc.name, tc.artifact, got.Status, got.Body, tc.status)
				} else if tc.status == http.StatusOK && (json.Unmarshal(got.Body, &document) != nil || document.ID != tc.id) {
					t.Errorf("%s: %s reads %s, want document %s", tc.name, tc.artifact, got.Body, tc.id)
				}
			}
		})
	}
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
		{"dispatch_read", `{"issue":"TEST-1","references":"in"}`, "candidate issue reads name one issue or its children"},
		{"dispatch_read", `{"issue":"TEST-1","offset":50}`, "candidate issue reads name one issue or its children"},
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
		"/api/v2/artifacts?issue=TEST-1&include_deleted=true&limit=200&slug=notes",
		"/api/v2/artifacts/" + id + "?include=blocks",
		"/api/v2/search-results?kind=document&limit=1&offset=9007199254740992&q=harbour",
		"/api/v2/artifacts/" + id + "?include=text&version=2",
		"/api/v2/users?limit=200&offset=0",
	}
	doer := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || len(want) == 0 || r.URL.RequestURI() != want[0] {
			t.Fatalf("got %s %s; remaining reads %v", r.Method, r.URL.RequestURI(), want)
		}
		want = want[1:]
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		body := `{"id":"` + id + `","kind":"doc"}`
		switch r.URL.Path {
		case "/api/v2/artifacts":
			body = `{"items":[{"id":"` + id + `","slug":"notes","name":"notes.md","kind":"doc"}],"total":1,"next":null}`
		case "/api/v2/artifacts/" + id:
			body = `{"id":"` + id + `","kind":"doc","markdown":"Second.","selected_version":{"number":2}}`
		case "/api/v2/users":
			body = `{"items":[{"login":"ada@example.test","name":"Ada Lovelace"},{"login":"byron@example.test","name":"Ada Byron"},{"login":"grace@example.test","name":"Grace Hopper"}],"total":3,"limit":200,"offset":0}`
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

// TestGoingCandidateDocumentReadFollowsTheListsPages: a document is found by its file name on a
// page after the first, and the address of that page is sent as the page before it gave it.
func TestGoingCandidateDocumentReadFollowsTheListsPages(t *testing.T) {
	t.Parallel()
	const id, next = "4bba4871-2eb3-4cfc-ac9c-78a6804c5be1", "/api/v2/artifacts?project=TEST&issue=none&limit=200&page_token=b2Zm"
	pages := []struct{ address, answer string }{
		{"/api/v2/artifacts?project=TEST&include_deleted=true&issue=none&limit=200&slug=berths.md", `{"items":[{"id":"1","slug":"berths-md","name":"berths.txt","kind":"doc"}],"total":1,"next":null}`},
		{"/api/v2/artifacts?project=TEST&include_deleted=true&issue=none&limit=200", `{"items":[{"id":"1","slug":"berths-md","name":"berths.txt","kind":"doc"}],"total":2,"next":"` + next + `"}`},
		{next, `{"items":[{"id":"` + id + `","slug":"berths-md-2","name":"berths.md","kind":"doc"}],"total":2,"next":null}`},
		{"/api/v2/artifacts/" + id + "?include=text", `{"id":"` + id + `","kind":"doc"}`},
	}
	doer := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
		if len(pages) == 0 || r.URL.RequestURI() != pages[0].address {
			t.Fatalf("got %s %s; remaining reads %v", r.Method, r.URL.RequestURI(), pages)
		}
		w := httptest.NewRecorder()
		_, _ = w.WriteString(pages[0].answer)
		pages = pages[1:]
		return w.Result(), nil
	})
	got, err := candidateReadForTest(t.Context(), doer, "dispatch_doc_read", json.RawMessage(`{"project":"TEST","artifact":"berths.md"}`))
	if err != nil || got.Status != http.StatusOK || !strings.Contains(string(got.Body), id) || len(pages) != 0 {
		t.Fatalf("the read answered %+v, %v; remaining reads %v", got, err, pages)
	}
}

// TestGoingCandidateReadOfAVersionHoldsWhatTheVersionsAddressAnswers: the read of a version
// answers the artifact's row beside it, and a run is told the version alone.
func TestGoingCandidateReadOfAVersionHoldsWhatTheVersionsAddressAnswers(t *testing.T) {
	t.Parallel()
	handler, _, _, server := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "QUAY", "Inspect the ferry manifest")
	notes := testserver.UploadIssueDocument(t, handler, issue, "notes.md", "First.\n").ID
	testserver.UploadIssueDocument(t, handler, issue, "notes.md", "Second.\n")
	for _, arguments := range []map[string]any{
		{"artifact": notes, "version": 1}, {"issue": issue, "artifact": "notes-md", "version": 1}, {"artifact": notes, "version": 2}, {"artifact": notes, "version": 3},
	} {
		want := apitest.DispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v2/artifacts/%s/versions/%d", notes, arguments["version"]), nil, "alice")
		got := candidateReadAs(t, server, handler, "dispatch_doc_read", arguments)
		if got.Status != want.Code {
			t.Errorf("%v: %d %s, want %d", arguments, got.Status, got.Body, want.Code)
			continue
		}
		if want.Code != http.StatusOK {
			continue
		}
		if held, wanted := decodedJSON(t, got.Body), decodedJSON(t, want.Body.Bytes()); !reflect.DeepEqual(held, wanted) {
			t.Errorf("%v: a run is told %v, want %v as the version's own address answers", arguments, held, wanted)
		}
	}
}

func decodedJSON(t *testing.T, body []byte) any {
	t.Helper()
	var held any
	if err := json.Unmarshal(body, &held); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return held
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
	mounted := map[string]bool{}
	for _, route := range servedRoutes() {
		if route.Method == http.MethodGet && !slices.ContainsFunc(core.RoutesAndEntries([]core.ApiRouteForTest{route}), func(answering core.ApiRouteForTest) bool {
			return answering.Read.Writes != core.ReadWritesNothingForTest
		}) {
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
			if address, _, _ := strings.Cut(route.Pattern, "?"); route.Method != http.MethodGet || !mounted[address] {
				t.Errorf("%s binds %s %s, which is not a mounted read", tool.Spec.Name, route.Method, route.Pattern)
			}
		}
	}
}
