//go:build testhooks

package sight_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const repeatedWords = "The gateway answers in ninety milliseconds."

type resultNodeRoute struct {
	method, path string
	body         any
}

func resultNodeRoutes(issue string) []resultNodeRoute {
	const ref, name = "dispatch://result/{id}", "result/{id}"
	query, lens := strings.ReplaceAll(url.QueryEscape(ref), "%7Bid%7D", "{id}"), map[string]any{"on": ref, "kind": "trade-off", "findings": []string{"It costs a wait."}}
	node := func(version, route string) string {
		return "/api/" + version + "/issues/" + issue + strings.ReplaceAll(apitest.NodePath(name, route), "%7Bid%7D", "{id}")
	}
	finding, pointer := map[string]any{"text": "It costs a wait."}, map[string]any{"kind": "triggered_by", "action": "append", "to": "dispatch://" + issue}
	return []resultNodeRoute{
		{http.MethodGet, "/api/v1/reference-targets?ref=" + query, nil},
		{http.MethodGet, "/api/v2/reference-targets?ref=" + query, nil},
		{http.MethodGet, "/api/v1/references?to=" + query, nil},
		{http.MethodGet, "/api/v2/references?to=" + query, nil},
		{http.MethodGet, "/api/v1/lenses?on=" + query, nil},
		{http.MethodGet, "/api/v2/lenses?on=" + query, nil},
		{http.MethodPost, "/api/v1/issues/" + issue + "/lenses", lens},
		{http.MethodPost, "/api/v2/issues/" + issue + "/lenses", lens},
		{http.MethodPost, node("v1", "findings"), finding},
		{http.MethodPost, node("v2", "findings"), finding},
		{http.MethodPost, node("v1", "pointers"), pointer},
		{http.MethodPost, node("v2", "pointers"), pointer},
		{http.MethodPost, node("v1", "settle"), nil},
		{http.MethodPost, node("v1", "state"), map[string]any{"state": "gone"}},
		{http.MethodPut, node("v2", "state"), map[string]any{"state": "gone"}},
	}
}

func (route resultNodeRoute) of(id string) resultNodeRoute {
	route.path = strings.ReplaceAll(route.path, "{id}", id)
	if body, object := route.body.(map[string]any); object {
		named := map[string]any{}
		for member, value := range body {
			if text, isText := value.(string); isText {
				value = strings.ReplaceAll(text, "{id}", id)
			}
			named[member] = value
		}
		route.body = named
	}
	return route
}

func TestTheNodeOfACarriedPassFollowsTheRuleOfTheLists(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	hidden := results.record(t, results.child, "hidden", hiddenResultRun).ID
	results.record(t, results.child, "both", shownResultRun)
	results.record(t, results.parent, "both", shownResultRun)
	repeats := map[string]string{"both": shownResultRun, "hidden": hiddenResultRun}
	for check, run := range repeats {
		id := results.record(t, results.parent, check, run).ID
		apitest.SeedExec(t, results.Rig.Database, "make "+id+" a carried pass", `update check_results set carried_from = commit_sha, observed = $2 where id = $1::uuid`, id, repeatedWords)
		repeats[check] = id
	}
	callers := map[string]func(route resultNodeRoute) *httptest.ResponseRecorder{
		"an outsider": func(route resultNodeRoute) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, results.Rig.Handler, route.method, route.path, route.body, apitest.SightOutsider)
		},
		agentNamingSeen: func(route resultNodeRoute) *httptest.ResponseRecorder {
			return results.asAgent(t, route.method, route.path, route.body, apitest.SightControl, apitest.SightSeen)
		},
	}
	nobodys, capitals := uuid.NewString(), strings.ToUpper
	for _, route := range resultNodeRoutes(results.parent) {
		for caller, asks := range callers {
			name := route.method + " " + route.path + " by " + caller
			for _, id := range []string{hidden, repeats["hidden"]} {
				for _, form := range []func(string) string{strings.Clone, capitals} {
					got, want := asks(route.of(form(id))), asks(route.of(form(nobodys)))
					body := strings.ReplaceAll(strings.ReplaceAll(got.Body.String(), id, nobodys), capitals(id), capitals(nobodys))
					if got.Code != want.Code || body != want.Body.String() {
						t.Errorf("%s: %d %s, want the answer to an id that no result has: %d %s", name, got.Code, got.Body, want.Code, want.Body)
					}
					if want.Code == http.StatusUnauthorized || strings.Contains(got.Body.String(), repeatedWords) {
						t.Errorf("%s: %d %s, want the caller admitted and none of the result's words", name, got.Code, got.Body)
					}
				}
			}
		}
	}
	targets := resultNodeRoutes(results.parent)[:2]
	for _, route := range targets {
		for reader, id := range map[string]string{apitest.SightOutsider: repeats["both"], apitest.SightControl: repeats["hidden"]} {
			answer := apitest.DispatchRequest(t, results.Rig.Handler, route.method, route.of(id).path, nil, reader)
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), repeatedWords) {
				t.Errorf("%s names a carried pass that the lists show them at %s: %d %s, want its words", reader, route.path, answer.Code, answer.Body)
			}
		}
	}
}
