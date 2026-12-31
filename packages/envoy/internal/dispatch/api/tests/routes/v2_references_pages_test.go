//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func TestTheReferenceSummaryAdmitsTheReadersOfTheReferencesRead(t *testing.T) {
	t.Parallel()
	declared := map[string]core.ApiRouteForTest{}
	for _, route := range api.ServerRoutesForTest(&api.ServerForTest{Server: &core.Server{}}) {
		declared[route.Method+" "+route.Pattern] = route
	}
	list, listed := declared["GET /api/v2/issues/{key}/references"]
	summary, summarized := declared["GET /api/v2/issues/{key}/reference-summary"]
	if !listed || !summarized {
		t.Fatalf("the server declares the references read (%t) and its summary (%t), want both", listed, summarized)
	}
	if !reflect.DeepEqual(summary.Caller, list.Caller) || summary.Sight != list.Sight {
		t.Fatalf("the summary admits the callers %+v at the sight %v, and the references read %+v at %v", summary.Caller, summary.Sight, list.Caller, list.Sight)
	}
}

func TestEachV2ReferencesListPagesPastItsLimit(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Clock: clocktest.New(time.Now()), GraphTestOptions: testserver.GraphTestOptions{ReferencesBound: issues.ReferencesClosureBoundForTest}})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	other := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	otherOwner := "/api/v1/issues/" + other.Key
	want := map[string]map[[2]string]bool{
		"members":     {},
		"links":       {{"issue", other.Key}: false},
		"linked_from": {},
	}
	names := map[string]string{}
	body := "It links dispatch://" + other.Key
	for _, name := range []string{"first.md", "second.md", "third.md"} {
		document := apitest.UploadDocument(t, handler, otherOwner, name, "A document the issue links to.\n").Artifact
		body += " dispatch://" + other.Key + "/artifact/" + document.Slug
		names[document.ID] = name
		want["members"][[2]string{"artifact", document.ID}] = true
		want["links"][[2]string{"artifact", document.ID}] = true
	}
	apitest.CreateReferenceAPIComment(t, handler, issue.Key, body+" here.")
	for range 2 {
		comment := apitest.CreateReferenceAPIComment(t, handler, other.Key, "It cites dispatch://"+issue.Key+" here.")
		want["linked_from"][[2]string{"comment", comment.ID}] = false
	}
	citing := apitest.UploadDocument(t, handler, otherOwner, "cites.md", "It cites dispatch://"+issue.Key+" here.\n").Artifact
	want["linked_from"][[2]string{"artifact", citing.ID}] = false

	target := "/api/v2/issues/" + issue.Key + "/references"
	read := func(t *testing.T, query string) (core.PageForTest[issues.ReferenceRowV2ForTest], string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s%s: status=%d body=%s", target, query, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[core.PageForTest[issues.ReferenceRowV2ForTest]](t, response), response.Header().Get("ETag")
	}
	etags := map[string]string{}
	for _, relation := range []string{"members", "links", "linked_from"} {
		t.Run(relation, func(t *testing.T) {
			nodes := want[relation]
			first, firstTag := read(t, "?relation="+relation+"&limit=2")
			next, nextTag := read(t, "?relation="+relation+"&limit=2&offset=2")
			if first.Total != len(nodes) || len(first.Items) != 2 || first.Limit != 2 ||
				next.Total != len(nodes) || len(next.Items) != len(nodes)-2 || next.Offset != 2 {
				t.Fatalf("%s pages: first total=%d items=%d limit=%d, next total=%d items=%d offset=%d; want %d rows paged 2 and %d",
					relation, first.Total, len(first.Items), first.Limit, next.Total, len(next.Items), next.Offset, len(nodes), len(nodes)-2)
			}
			seen := map[[2]string]bool{}
			for _, row := range slices.Concat(first.Items, next.Items) {
				node := [2]string{row.Node.Kind, row.Node.ID}
				if seen[node] {
					t.Fatalf("%s answers %s %s on two pages", relation, node[0], node[1])
				}
				seen[node] = true
				document, listed := nodes[node]
				switch {
				case !listed:
					t.Fatalf("%s answers %s %s, which the fixture does not put on it", relation, node[0], node[1])
				case document && (row.Artifact == nil || row.Artifact.ID != row.Node.ID):
					t.Fatalf("%s row %s %s carries artifact %+v; want the document's own row", relation, node[0], node[1], row.Artifact)
				case !document && row.Artifact != nil:
					t.Fatalf("%s row %s %s carries artifact %s; want null", relation, node[0], node[1], row.Artifact.ID)
				}
			}
			for _, tag := range []string{firstTag, nextTag} {
				if tag == "" {
					t.Fatalf("%s answered a page with no ETag", relation)
				}
				if owner, taken := etags[tag]; taken {
					t.Fatalf("%s answered the ETag %s that %s answered too", relation, tag, owner)
				}
				etags[tag] = relation
			}
			request := apitest.NewDispatchRequest(t, http.MethodGet, target+"?relation="+relation+"&limit=2", nil, "alice")
			request.Header.Set("If-None-Match", firstTag)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusNotModified {
				t.Fatalf("%s's first page sent its own ETag answered %d, want 304", relation, response.Code)
			}
		})
	}
	if plain, plainTag := read(t, "?limit=2"); plain.Total != len(want["members"]) || etags[plainTag] != "members" {
		t.Fatalf("a read naming no relation answered total=%d under the ETag of %q; want members' first page", plain.Total, etags[plainTag])
	}

	firstPage, secondPage := "?relation=members&limit=2", "?relation=members&limit=2&offset=2"
	first, firstTag := read(t, firstPage)
	_, secondTag := read(t, secondPage)
	var name string
	if len(first.Items) > 0 {
		name = names[first.Items[0].Node.ID]
	}
	if name == "" {
		t.Fatalf("members' first page answered %+v; want it to begin with a document the issue links to", first.Items)
	}
	apitest.UploadDocument(t, handler, otherOwner, name, "A document the issue links to, written again.\n")
	if _, tag := read(t, firstPage); tag == firstTag {
		t.Fatalf("members' first page kept the ETag %s after a new version of %s, a document it holds", firstTag, name)
	}
	if _, tag := read(t, secondPage); tag != secondTag {
		t.Fatalf("members' second page moved its ETag from %s to %s after a new version of %s, a document it does not hold", secondTag, tag, name)
	}
}
