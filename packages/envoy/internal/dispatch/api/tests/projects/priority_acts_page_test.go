//go:build testhooks

package projects_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type actPage struct {
	core.Page[displaymodel.PriorityAct]
	Next *string `json:"next"`
}

func priorityActsOf(id, query string) string { return "/api/v2/priorities/" + id + "/acts?" + query }

func readPriorityActs(t *testing.T, handler http.Handler, target, login string) actPage {
	t.Helper()
	return apitest.DecodeBody[actPage](t, apitest.WantStatus(t, "GET "+target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login), http.StatusOK))
}

func followPriorityActs(t *testing.T, handler http.Handler, target, login string, between func(page int)) []displaymodel.PriorityAct {
	t.Helper()
	var acts []displaymodel.PriorityAct
	for page := 1; page <= 50; page++ {
		read := readPriorityActs(t, handler, target, login)
		acts = append(acts, read.Items...)
		if read.Next == nil {
			return acts
		}
		if between != nil {
			between(page)
		}
		target = *read.Next
	}
	t.Fatal("the acts name a next page after 50 pages")
	return nil
}

func actsText(t *testing.T, acts []displaymodel.PriorityAct) string {
	t.Helper()
	body, err := json.MarshalIndent(acts, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func issuesOfActs(acts []displaymodel.PriorityAct) []string {
	var issues []string
	for _, act := range acts {
		if act.Issue != "" {
			issues = append(issues, fmt.Sprintf("%s %t", act.Issue, act.Asserted))
		}
	}
	return issues
}

// The pages of a priority's acts hold what /api/v1 answers as its history, in both directions, while the
// priority is live and once it is deleted. Two acts of one issue are two rows, also where a page ends
// between them.
func TestThePagesOfAPrioritysActsHoldItsHistory(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	const id = "ship-the-daemon"
	apitest.CreateTestPriority(t, handler, map[string]any{"id": "another", "title": "Another"}, "alice")
	apitest.CreateTestPriority(t, handler, map[string]any{"id": id, "title": "Ship the daemon", "owner": "alice"}, "alice")
	first := apitest.CreateIssue(t, handler, map[string]any{"project": "CORE", "title": "Daemon work", "advances": []string{id}}, "alice").Key
	advance := func(priorities ...string) {
		t.Helper()
		mustPriorityWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+first, map[string]any{
			"advances": append([]string{}, priorities...), "advances_revision": apitest.ReadIssue(t, handler, first, "alice").AdvancesRevision,
		}, http.StatusOK)
	}
	advance()
	advance(id)
	second := apitest.CreateIssue(t, handler, map[string]any{"project": "CORE", "title": "Print the release notes", "advances": []string{id}}, "alice").Key
	patchTestPriority(t, handler, id, map[string]any{"title": "Ship the daemon everywhere", "description": "# Why\n\nIt runs every workspace."}, "bob")

	same := func(want int) {
		t.Helper()
		history := readPriorityHistory(t, handler, id)
		if len(history) != want {
			t.Fatalf("the history holds %d acts, want %d\n%s", len(history), want, actsText(t, history))
		}
		for _, sort := range []string{"", "&sort=-at", "&sort=at"} {
			if sort == "&sort=at" {
				slices.Reverse(history)
			}
			for _, limit := range []int{1, 2, 5, 200} {
				target := priorityActsOf(id, fmt.Sprintf("limit=%d%s", limit, sort))
				if got, want := actsText(t, followPriorityActs(t, handler, target, "alice", nil)), actsText(t, history); got != want {
					t.Errorf("the pages of GET %s hold\n%s\nwant\n%s", target, got, want)
				}
			}
			target := priorityActsOf(id, "limit=3&offset=4"+sort)
			page := readPriorityActs(t, handler, target, "alice")
			if got, want := actsText(t, page.Items), actsText(t, history[4:7]); got != want || page.Total != len(history) || page.Limit != 3 || page.Offset != 4 || page.Next == nil {
				t.Errorf("GET %s holds %d acts in all, limit %d, offset %d, next %v, and\n%s\nwant three behind the first four\n%s", target, page.Total, page.Limit, page.Offset, page.Next, got, want)
			}
		}
		if count := readPriorityActs(t, handler, priorityActsOf(id, "limit=0"), "alice"); count.Items == nil || len(count.Items) != 0 || count.Total != want || count.Next != nil {
			t.Errorf("limit=0 answers %+v, want the total %d alone", count, want)
		}
	}
	same(12)
	mustPriorityWrite(t, handler, http.MethodDelete, "/api/v2/priorities/"+id, nil, http.StatusNoContent)
	same(13)
	issues := issuesOfActs(readPriorityActs(t, handler, priorityActsOf(id, "sort=at"), "alice").Items)
	if want := []string{first + " true", first + " false", first + " true", second + " true"}; !slices.Equal(issues, want) {
		t.Errorf("the acts of issues are %q, want %q", issues, want)
	}
}

// A reader who follows the pages of a priority's acts while acts arrive reads each act that was there at
// the first page, once.
func TestThePagesOfActsHoldEachActOnceWhileActsArrive(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	const id = "busy"
	apitest.CreateTestPriority(t, handler, map[string]any{"id": id, "title": "Title 0"}, "alice")
	for number := range 5 {
		patchTestPriority(t, handler, id, map[string]any{"title": fmt.Sprintf("Title %d", number+1)}, "alice")
	}
	before := readPriorityActs(t, handler, priorityActsOf(id, ""), "alice")
	read := followPriorityActs(t, handler, priorityActsOf(id, "limit=2"), "alice", func(page int) {
		patchTestPriority(t, handler, id, map[string]any{"title": fmt.Sprintf("Title while page %d is read", page)}, "bob")
	})
	if got, want := actsText(t, read), actsText(t, before.Items); got != want {
		t.Errorf("the pages hold\n%s\nwant the acts of before the first page\n%s", got, want)
	}
	if after := readPriorityActs(t, handler, priorityActsOf(id, ""), "alice"); after.Total <= before.Total {
		t.Fatalf("no act arrived while the pages were read: %d acts before and %d after", before.Total, after.Total)
	}
}

func TestAPageOfActsIsReadByTheTokenOfItsOwnList(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	for _, id := range []string{"one", "two"} {
		apitest.CreateTestPriority(t, handler, map[string]any{"id": id, "title": "Priority " + id}, "alice")
	}
	first := readPriorityActs(t, handler, priorityActsOf("one", "limit=1"), "alice")
	if first.Next == nil {
		t.Fatal("the first page of one act names no next page")
	}
	next, err := url.Parse(*first.Next)
	if err != nil {
		t.Fatal(err)
	}
	token := "page_token=" + next.Query().Get("page_token")
	for _, refused := range []struct {
		target, code string
		status       int
	}{
		{priorityActsOf("one", "page_token=none"), "PAGE_TOKEN_INVALID", http.StatusBadRequest},
		{priorityActsOf("two", token), "PAGE_TOKEN_INVALID", http.StatusBadRequest},
		{priorityActsOf("one", token+"&sort=at"), "PAGE_TOKEN_FILTERS", http.StatusBadRequest},
		{priorityActsOf("one", token+"&offset=0"), "PAGE_TOKEN_OFFSET", http.StatusBadRequest},
		{priorityActsOf("one", "limit=201"), "INVALID_LIMIT", http.StatusBadRequest},
		{priorityActsOf("three", ""), "PRIORITY_NOT_FOUND", http.StatusNotFound},
		{priorityActsOf("three", "limit=0"), "PRIORITY_NOT_FOUND", http.StatusNotFound},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, refused.target, nil, "alice")
		if response.Code != refused.status || apitest.RefusalCode(response.Body.Bytes()) != refused.code {
			t.Errorf("GET %s: %d %s, want %d %s", refused.target, response.Code, response.Body, refused.status, refused.code)
		}
	}
	if larger := readPriorityActs(t, handler, priorityActsOf("one", token+"&limit=50"), "alice"); len(larger.Items) != first.Total-1 || larger.Next != nil {
		t.Errorf("the page behind the first act with a limit of 50 holds %d acts, want the other %d", len(larger.Items), first.Total-1)
	}
}

// sort=rank names the order that the list has without a sort, and -rank reads it from its end.
func TestThePrioritiesNameTheirOrder(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	for _, id := range []string{"a", "b", "c", "d"} {
		apitest.CreateTestPriority(t, handler, map[string]any{"id": id, "title": "Priority " + id}, "alice")
	}
	patchTestPriority(t, handler, "d", map[string]any{"rank": map[string]any{"before": "b"}}, "alice")
	read := func(query string) ([]string, string) {
		t.Helper()
		response := apitest.WantStatus(t, "the list with "+query, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/priorities?"+query, nil, "alice"), http.StatusOK)
		var ids []string
		for _, item := range apitest.DecodeBody[priorityRowsPage](t, response).Items {
			ids = append(ids, item.ID)
		}
		return ids, response.Body.String()
	}
	ranked := listedPriorityIDs(t, handler)
	if slices.IsSorted(ranked) {
		t.Fatalf("the priorities stand in the order of their ids, %v, so the test tells no order by rank", ranked)
	}
	ids, unsorted := read("")
	if !slices.Equal(ids, ranked) {
		t.Errorf("the list without a sort holds %v, want the rank order %v", ids, ranked)
	}
	if _, named := read("sort=rank"); named != unsorted {
		t.Errorf("sort=rank answers\n%s\nwant what the list answers without a sort\n%s", named, unsorted)
	}
	slices.Reverse(ranked)
	if ids, _ := read("sort=-rank"); !slices.Equal(ids, ranked) {
		t.Errorf("sort=-rank holds %v, want %v", ids, ranked)
	}
	if ids, _ := read("sort=-rank&limit=2&offset=1"); !slices.Equal(ids, ranked[1:3]) {
		t.Errorf("the page of two behind the first by -rank holds %v, want %v", ids, ranked[1:3])
	}
}

type priorityRowsPage struct {
	Items []displaymodel.PriorityRow `json:"items"`
}

// The admission of the request reads project access before the acts are read, so the commit waits for the
// statement that resolves the reader of the acts.
func TestAPageOfActsDoesNotMixOldAccessWithNewActs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads(access.ResolveArgumentSQL("$1"), access.ResolveArgumentSQL("$2"))
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
	writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	apitest.CreateTestProject(t, writer, "CORE")
	const id = "release"
	apitest.CreateTestPriority(t, writer, map[string]any{"id": id, "title": "Release"}, "alice")
	var hidden string
	commits.Arm(func() {
		hidden = apitest.CreateIssue(t, writer, map[string]any{"project": "CORE", "title": "Private work", "advances": []string{id}}, "alice").Key
		testserver.MakeProjectPrivate(t, database, deps, "CORE")
	})
	acts := readPriorityActs(t, handler, priorityActsOf(id, ""), "bob")
	if !commits.Fired() || hidden == "" {
		t.Fatal("no act landed while the request read project access")
	}
	if issues := issuesOfActs(acts.Items); len(issues) != 0 || acts.Total != 6 {
		t.Errorf("Bob reads the acts of %v and a total of %d, want no issue and the 6 acts of the priority itself", issues, acts.Total)
	}
	owned := readPriorityActs(t, handler, priorityActsOf(id, ""), "alice")
	if issues := issuesOfActs(owned.Items); !slices.Equal(issues, []string{hidden + " true"}) || owned.Total != 7 {
		t.Errorf("the owner reads the acts of %v and a total of %d, want %s and 7", issues, owned.Total, hidden)
	}
}
