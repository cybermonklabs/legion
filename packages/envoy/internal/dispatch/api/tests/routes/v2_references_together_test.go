//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func TestSeveralReferenceListsInOneReadEqualTheirSingleReads(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Clock: clocktest.New(time.Now()), GraphTestOptions: testserver.GraphTestOptions{ReferencesBound: issues.ReferencesClosureBoundForTest}})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	apitest.CreateReferenceAPIProject(t, handler, "BARE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	other := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	body := "It links dispatch://" + other.Key
	for name, text := range map[string]string{"linked.md": "A document the issue links to.\n", "both.md": "It cites dispatch://" + issue.Key + " here.\n"} {
		body += " dispatch://" + other.Key + "/artifact/" + apitest.UploadDocument(t, handler, "/api/v1/issues/"+other.Key, name, text).Artifact.Slug
	}
	apitest.CreateReferenceAPIComment(t, handler, issue.Key, body+" here.")
	apitest.CreateReferenceAPIComment(t, handler, other.Key, "It cites dispatch://"+issue.Key+" here.")
	want := map[string]int{"members": 2, "links": 3, "linked_from": 2}

	send := func(key, query, trees, etag string) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+key+"/references?"+query, nil, "alice")
		if trees != "" {
			request.Header.Set("Dispatch-Trees", trees)
		}
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	read := func(t *testing.T, query, trees string) (core.PageForTest[map[string]any], string) {
		t.Helper()
		response := send(issue.Key, query, trees, "")
		if response.Code != http.StatusOK {
			t.Fatalf("GET references?%s: status=%d body=%s", query, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[core.PageForTest[map[string]any]](t, response), response.Header().Get("ETag")
	}

	for _, trees := range []string{"", "1"} {
		single, singleTags := map[string][]map[string]any{}, map[string]string{}
		for relation, count := range want {
			page, tag := read(t, "relation="+relation, trees)
			if page.Total != count || len(page.Items) != count {
				t.Fatalf("relation=%s answers %d of %d rows, want all of %d", relation, len(page.Items), page.Total, count)
			}
			for _, row := range page.Items {
				if row["relation"] != relation {
					t.Errorf("a row of relation=%s says that it is of %v", relation, row["relation"])
				}
			}
			single[relation], singleTags[tag] = page.Items, relation
		}
		for _, form := range []struct {
			queries []string
			lists   []string
		}{
			{[]string{"relation=members,links,linked_from", "relation=linked_from,links,members", "relation=links,members,links,linked_from",
				"relation=linked_from&relation=members&relation=links"}, []string{"members", "links", "linked_from"}},
			{[]string{"relation=links,linked_from", "relation=linked_from,links"}, []string{"links", "linked_from"}},
		} {
			var rows []map[string]any
			for _, relation := range form.lists {
				rows = slices.Concat(rows, single[relation])
			}
			var tags []string
			for _, query := range form.queries {
				whole, tag := read(t, query, trees)
				if whole.Total != len(rows) || !reflect.DeepEqual(whole.Items, rows) {
					t.Errorf("%s with trees %q answers %d rows %v, want the rows of the single reads of %v: %v", query, trees, whole.Total, whole.Items, form.lists, rows)
				}
				var paged []map[string]any
				for offset := 0; offset < len(rows); offset += 2 {
					page, _ := read(t, fmt.Sprintf("%s&limit=2&offset=%d", query, offset), trees)
					if page.Total != len(rows) {
						t.Errorf("%s from offset %d says that the lists have %d rows, want %d", query, offset, page.Total, len(rows))
					}
					paged = append(paged, page.Items...)
				}
				if !reflect.DeepEqual(paged, rows) {
					t.Errorf("%s in pages of 2 answers %v, want %v", query, paged, rows)
				}
				if again := send(issue.Key, query, trees, tag); again.Code != http.StatusNotModified {
					t.Errorf("%s with its own ETag answers %d, want 304", query, again.Code)
				}
				tags = append(tags, tag)
			}
			if relation, taken := singleTags[tags[0]]; taken || tags[0] == "" || len(slices.Compact(slices.Clone(tags))) != 1 {
				t.Errorf("the reads %v answer the ETags %v (one is the tag of %q), want one tag that no single read has", form.queries, tags, relation)
			}
		}
	}

	bare := apitest.CreateReferenceAPIIssue(t, handler, "BARE")
	var empty struct{ Items json.RawMessage }
	if response := send(bare.Key, "relation=members,links,linked_from", "", ""); json.Unmarshal(response.Body.Bytes(), &empty) != nil || string(empty.Items) != "[]" {
		t.Errorf("the three lists of an issue with no reference answer %d %s, want an empty page", response.Code, response.Body.String())
	}
	for query, want := range map[string]string{
		"relation=": "INVALID_QUERY", "relation=links,": "INVALID_QUERY", "relation=links&relation=": "INVALID_QUERY",
		"relation=links,sideways": "INVALID_QUERY", "relation=members,links,linked_from&limit=201": "INVALID_LIMIT",
	} {
		response := send(issue.Key, query, "", "")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != want {
			t.Errorf("%s answers %d %s, want 400 %s", query, response.Code, code, want)
		}
	}
}
