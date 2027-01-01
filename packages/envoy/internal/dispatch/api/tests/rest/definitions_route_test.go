//go:build testhooks

package rest_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// GET /definitions answers the newest definitions of the caller's own, how many they have in
// all and the address of the next page, and under limit=0 that count alone. Another person's between them, and one whose document was
// deleted, take no place under limit and are not counted.
func TestTheListOfDefinitionsHoldsTheCallersNewest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, nil)
	newest := time.Now().UTC().Truncate(time.Hour)
	first := rig.DefinedAt("alice", newest)
	rig.DefinedAt("bob", newest.Add(-time.Minute))
	pair := []testserver.DefinitionRow{rig.DefinedAt("alice", newest.Add(-2*time.Minute)), rig.DefinedAt("alice", newest.Add(-2*time.Minute))}
	slices.SortFunc(pair, func(a, b testserver.DefinitionRow) int { return strings.Compare(b.ID, a.ID) })
	oldest := rig.DefinedAt("alice", newest.Add(-3*time.Minute))
	list := func(query string, total int, want ...testserver.DefinitionRow) (next string) {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/definitions"+query, nil, "alice")
		if response.Code != http.StatusOK || len(response.Header().Values("Link")) != 0 {
			t.Fatalf("GET /definitions%s: %d %s, Link %q", query, response.Code, response.Body, response.Header().Values("Link"))
		}
		var answer struct {
			Items []graphkit.DefinitionReadForTest `json:"items"`
			Total int                              `json:"total"`
			Next  *string                          `json:"next"`
		}
		decoder := json.NewDecoder(response.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&answer); err != nil {
			t.Fatalf("GET /definitions%s answers more than items, total and next: %v", query, err)
		}
		got, ids := []string{}, []string{}
		for _, read := range answer.Items {
			got = append(got, read.ID)
		}
		for _, row := range want {
			ids = append(ids, row.ID)
		}
		if answer.Items == nil || !slices.Equal(got, ids) || answer.Total != total {
			t.Errorf("GET /definitions%s = %v of %d, want %v of %d", query, got, answer.Total, ids, total)
		}
		if answer.Next != nil {
			next = strings.TrimPrefix(*answer.Next, "/api/v2/definitions")
		}
		return next
	}
	next := list("?limit=2", 4, first, pair[0])
	if last := list(next, 4, pair[1], oldest); last != "" {
		t.Errorf("the last page names the next page %q", last)
	}
	rig.TakeOffTheList(first)
	if last := list(next, 3, pair[1], oldest); last != "" {
		t.Errorf("the last page names the next page %q once a definition before it is gone", last)
	}
	list("?limit=2", 3, pair...)
	if counted := list("?limit=0", 3); counted != "" {
		t.Errorf("the count names the next page %q", counted)
	}
	if response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/definitions", nil, "carol"); strings.TrimSpace(response.Body.String()) != `{"items":[],"total":0,"next":null}` {
		t.Errorf("GET /definitions of a person who asked for none: %d %s, want an empty list and 0", response.Code, response.Body)
	}
}

func TestTheListOfDefinitionsRefusesALimitOutsideItsBounds(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, nil)
	for _, row := range []struct{ query, code, text string }{
		{"limit=-1", "INVALID_LIMIT", "from 0 to 200"},
		{"limit=201", "INVALID_LIMIT", "from 0 to 200"},
		{"offset=1", "QUERY_KEY_UNKNOWN", "offset"},
		{"page_token=no-token", "PAGE_TOKEN_INVALID", "page_token"},
	} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/definitions?"+row.query, nil, "alice")
		if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != row.code || !strings.Contains(text, row.text) {
			t.Errorf("GET /definitions?%s: %d %s %q, want 400 %s saying %q", row.query, response.Code, code, text, row.code, row.text)
		}
	}
}

// A page of GET /me/definitions is named by its place or by offset, and not by both, and a token of one of
// the two lists is none of the other.
func TestTheListOfMyDefinitionsNamesItsNextPage(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, nil)
	newest := time.Now().UTC().Truncate(time.Hour)
	var defined []string
	for minute := range 3 {
		defined = append(defined, rig.DefinedAt("alice", newest.Add(-time.Duration(minute)*time.Minute)).ID)
	}
	type page struct {
		Items                []struct{ ID string }
		Total, Limit, Offset int
		Next                 *string
	}
	read := func(target string, want ...string) page {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "alice")
		apitest.RequireTaken(t, "the page "+target, response, http.StatusOK)
		answer := apitest.DecodeBody[page](t, response)
		var got []string
		for _, item := range answer.Items {
			got = append(got, item.ID)
		}
		if !slices.Equal(got, want) || answer.Total != len(defined) {
			t.Errorf("GET %s = %v of %d, want %v of %d", target, got, answer.Total, want, len(defined))
		}
		return answer
	}
	refused := func(target, code string) {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "alice")
		if got, text := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || got != code {
			t.Errorf("GET %s: %d %s %q, want 400 %s", target, response.Code, got, text, code)
		}
	}
	const mine = "/api/v2/me/definitions"
	first := read(mine+"?limit=1", defined[0])
	if first.Next == nil || first.Limit != 1 || first.Offset != 0 {
		t.Fatalf("the first page: %+v, want limit 1, offset 0 and a next page", first)
	}
	if last := read(strings.Replace(*first.Next, "limit=1", "limit=2", 1), defined[1:]...); last.Next != nil {
		t.Errorf("the last page names the next page %s", *last.Next)
	}
	second := read(mine+"?limit=1&offset=1", defined[1])
	if second.Next == nil || strings.Contains(*second.Next, "offset") {
		t.Fatalf("the page at offset 1 names the next page %v, want one without offset", second.Next)
	}
	read(*second.Next, defined[2])
	if counted := read(mine + "?limit=0"); counted.Next != nil {
		t.Errorf("the count names the next page %s", *counted.Next)
	}
	refused(*first.Next+"&offset=1", "PAGE_TOKEN_OFFSET")
	refused(strings.Replace(*first.Next, mine, "/api/v2/definitions", 1), "PAGE_TOKEN_INVALID")
}

// A definition is its asker's alone at the one address: another person's read and stream of it
// answer as those of a definition that does not exist.
func TestAnotherPersonsReadAndStreamOfADefinitionFindNone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, nil)
	held := rig.DefinedAt("alice", time.Now())
	for _, accept := range []string{"application/json", apitest.EventStream} {
		read := func(id string) (int, string) {
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, apitest.Accepting(accept, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/definitions/"+id, nil, "bob")))
			code, _ := testserver.RefusalOf(t, response)
			return response.Code, code
		}
		for _, id := range []string{held.ID, "00000000-0000-4000-8000-000000000001", "no-uuid"} {
			if status, code := read(id); status != http.StatusNotFound || code != "DEFINITION_NOT_FOUND" {
				t.Errorf("bob's GET of definition %s accepting %s: %d %s, want 404 DEFINITION_NOT_FOUND", id, accept, status, code)
			}
		}
	}
}

func TestTheReadOfADefinitionStreamsWhenItsAcceptNamesAStream(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, nil)
	held := rig.DefinedAt("alice", time.Now())
	apitest.RequireStreamWhenNamed(t, rig.Handler, "/api/v2/definitions/"+held.ID, "alice")
}

// The definitions of a page and their total are read at one moment: one that is stored between the two is
// in neither.
func TestAPageOfDefinitionsAndItsTotalAreOfOneMoment(t *testing.T) {
	t.Parallel()
	world := newPagedDocuments(t)
	document := pagedRow{number: 1, project: "PAGE"}
	world.putFile(document, "", "")
	define := func(count int) {
		t.Helper()
		world.exec("definitions", `
			insert into definitions (id, person, artifact_id, words)
			select gen_random_uuid(), 'bob', $1, '{gate}' from generate_series(1, $2::int)`, document.id(), count)
	}
	define(3)
	commits := storetest.NewCommitBetweenReads("select count(*) from definitions")
	reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, world.database, commits)})
	read := func(want int) {
		t.Helper()
		response := apitest.DispatchRequest(t, reader, http.MethodGet, "/api/v2/definitions", nil, "bob")
		apitest.RequireTaken(t, "the definitions", response, http.StatusOK)
		answer := apitest.DecodeBody[struct {
			Items []json.RawMessage
			Total int
		}](t, response)
		if len(answer.Items) != want || answer.Total != want {
			t.Errorf("GET /definitions: %d definitions and the total %d, want %d and %d", len(answer.Items), answer.Total, want, want)
		}
	}
	commits.Arm(func() { define(1) })
	read(3)
	if !commits.Fired() {
		t.Fatal("GET /definitions counted no definition")
	}
	read(4)
}
