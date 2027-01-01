//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
)

func TestAMentionListIsReadAlone(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{GraphTestOptions: testserver.GraphTestOptions{ReferencesBound: issues.ReferencesClosureBoundForTest}})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	other := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	body := "It links dispatch://" + other.Key
	for name, text := range map[string]string{"linked.md": "A document the issue links to.\n", "both.md": "It cites dispatch://" + issue.Key + " here.\n"} {
		body += " dispatch://" + other.Key + "/artifact/" + apitest.UploadDocument(t, handler, "/api/v1/issues/"+other.Key, name, text).Artifact.Slug
	}
	apitest.CreateReferenceAPIComment(t, handler, issue.Key, body+" here.")
	apitest.CreateReferenceAPIComment(t, handler, other.Key, "It cites dispatch://"+issue.Key+" here.")

	read := func(t *testing.T, key, query string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"/references?"+query, nil, "alice")
	}
	lists := []string{"members", "links", "linked_from", "mentions_out", "mentions_in"}
	kinds := map[string]map[string]int{
		"members":      {"artifact": 2},
		"links":        {"artifact": 2, "issue": 1},
		"linked_from":  {"artifact": 1, "comment": 1},
		"mentions_out": {"artifact": 2, "issue": 1},
		"mentions_in":  {"comment": 1},
	}
	for _, list := range lists {
		alone := read(t, issue.Key, "relation="+list)
		if alone.Code != http.StatusOK {
			t.Fatalf("relation=%s answers %d %s, want 200", list, alone.Code, alone.Body.String())
		}
		page := apitest.DecodeBody[core.PageForTest[struct {
			Relation string         `json:"relation"`
			Node     map[string]any `json:"node"`
			Artifact map[string]any `json:"artifact"`
		}]](t, alone)
		got := map[string]int{}
		for _, row := range page.Items {
			kind, _ := row.Node["kind"].(string)
			got[kind]++
			if row.Relation != list {
				t.Errorf("a row of relation=%s says that it is of %q", list, row.Relation)
			}
			if held, want := row.Artifact != nil, kind == "artifact" && (list == "members" || list == "links"); held != want {
				t.Errorf("a row of relation=%s of kind %s holds an artifact: %t, want %t", list, kind, held, want)
			}
		}
		if !reflect.DeepEqual(got, kinds[list]) || page.Total != len(page.Items) {
			t.Errorf("relation=%s answers the kinds %v and a total of %d, want %v", list, got, page.Total, kinds[list])
		}
		for _, repeated := range []string{"relation=" + list + "," + list, "relation=" + list + "&relation=" + list} {
			if again := read(t, issue.Key, repeated); again.Code != http.StatusOK || again.Body.String() != alone.Body.String() || again.Header().Get("ETag") != alone.Header().Get("ETag") {
				t.Errorf("%s answers %d %s, want the answer of the name given once: %s", repeated, again.Code, again.Body.String(), alone.Body.String())
			}
		}
	}

	var mixtures []string
	for _, mentions := range []string{"mentions_out", "mentions_in"} {
		for _, list := range lists {
			if list != mentions {
				mixtures = append(mixtures, "relation="+mentions+","+list, "relation="+list+","+mentions, "relation="+list+"&relation="+mentions)
			}
		}
		mixtures = append(mixtures, "relation=members,links,linked_from,"+mentions+"&limit=5&offset=5")
	}
	for _, mixture := range mixtures {
		var refusals []string
		for _, key := range []string{issue.Key, "CORE-999999"} {
			response := read(t, key, mixture)
			code, message := testserver.RefusalOf(t, response)
			if response.Code != http.StatusBadRequest || code != "INVALID_QUERY" || !strings.Contains(message, "alone") {
				t.Errorf("%s of %s answers %d %s %q, want 400 INVALID_QUERY that says a mention list is read alone", mixture, key, response.Code, code, message)
			}
			refusals = append(refusals, fmt.Sprint(response.Code, code, message))
		}
		if refusals[0] != refusals[1] {
			t.Errorf("%s answers %s for an issue and %s for one that does not exist, want one answer", mixture, refusals[0], refusals[1])
		}
	}

	summary := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/reference-summary", nil, "alice")
	if summary.Code != http.StatusOK || !strings.Contains(summary.Body.String(), `"kinds"`) || strings.Contains(summary.Body.String(), `"relation"`) {
		t.Errorf("the summary answers %d %s, want rows that name no relation", summary.Code, summary.Body.String())
	}
	alone := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/reference-summary?mentions=false", nil, "alice")
	const unread = `{"links":{"deliberate":[],"mentions":null},"linked_from":{"deliberate":[],"mentions":null}}`
	if got := strings.TrimSpace(alone.Body.String()); alone.Code != http.StatusOK || got != unread {
		t.Errorf("mentions=false answers %d %s, want %s", alone.Code, got, unread)
	}
}
