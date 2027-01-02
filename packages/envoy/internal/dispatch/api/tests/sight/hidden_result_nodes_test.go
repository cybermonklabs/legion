//go:build testhooks

package sight_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	repeat := func(check, run string) string {
		id := results.carried(t, results.parent, check, run)
		apitest.SeedExec(t, results.Rig.Database, "give "+id+" words of its own", `update check_results set observed = $2 where id = $1::uuid`, id, repeatedWords)
		return id
	}
	seen := repeat("both", shownResultRun)
	unseen, repeatOfUnseen := repeat("hidden", hiddenResultRun), repeat("hidden", hiddenResultRun)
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
			for _, id := range []string{hidden, unseen, repeatOfUnseen} {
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
		for id, reader := range map[string]string{seen: apitest.SightOutsider, unseen: apitest.SightControl, repeatOfUnseen: apitest.SightControl} {
			answer := apitest.DispatchRequest(t, results.Rig.Handler, route.method, route.of(id).path, nil, reader)
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), repeatedWords) {
				t.Errorf("%s names a carried pass that the lists show them at %s: %d %s, want its words", reader, route.path, answer.Code, answer.Body)
			}
		}
	}
	list := "/api/v1/issues/" + results.parent + "/results"
	for reader, shown := range map[string]bool{apitest.SightOutsider: false, apitest.SightControl: true} {
		checks, _ := results.checks(t, list, reader)
		for _, id := range []string{unseen, repeatOfUnseen} {
			if listed := slices.Contains(resultIDs(checks["hidden"]), id); listed != shown {
				t.Errorf("GET %s lists the carried pass %s to %s: %t, want %t", list, id, reader, listed, shown)
			}
		}
	}
}

func TestANodeThatStandsOnACarriedPassFollowsTheRuleOfTheLists(t *testing.T) {
	t.Parallel()
	const seenEarlier, hiddenEarlier, noEarlier = "an earlier pass that everyone sees", "an earlier pass of HIDDEN", "no earlier pass"
	results := newHiddenResults(t, testserver.TestServerOptions{})
	results.record(t, results.child, "hidden", hiddenResultRun)
	results.record(t, results.parent, "both", shownResultRun)
	passes := map[string]string{
		seenEarlier:   results.carried(t, results.parent, "both", shownResultRun),
		hiddenEarlier: results.carried(t, results.parent, "hidden", hiddenResultRun),
		noEarlier:     results.carried(t, results.parent, "role", shownResultRun),
	}
	results.HiddenNoLonger(t)
	lenses := map[string]issues.LensInvokedForTest{}
	for earlier, id := range passes {
		lenses[earlier] = apitest.DecodeBody[issues.LensInvokedForTest](t, apitest.WantStatus(t, "write a lens on a carried pass with "+earlier,
			apitest.DispatchRequest(t, results.Rig.Handler, http.MethodPost, "/api/v2/issues/"+results.parent+"/lenses",
				map[string]any{"on": "dispatch://result/" + id, "kind": "trade-off", "findings": []string{"It costs a wait."}}, apitest.SightControl), http.StatusCreated))
	}
	requireShown := func(reader string, shown ...string) {
		t.Helper()
		read := func(path string) *httptest.ResponseRecorder {
			return apitest.WantStatus(t, "GET "+path+" as "+reader, apitest.DispatchRequest(t, results.Rig.Handler, http.MethodGet, path, nil, reader), http.StatusOK)
		}
		listed := apitest.DecodeBody[core.PageForTest[graph.PersonNodeForTest]](t, read("/api/v2/nodes?person="+url.QueryEscape(apitest.SightControl)))
		for earlier, lens := range lenses {
			want := slices.Contains(shown, earlier)
			if got := slices.ContainsFunc(listed.Items, func(row graph.PersonNodeForTest) bool { return row.ID == lens.ID }); got != want {
				t.Errorf("the nodes of its author hold the lens on a carried pass with %s for %s: %t, want %t", earlier, reader, got, want)
			}
			parent := apitest.DecodeBody[model.GraphReferences](t, read("/api/v1/references?to="+url.QueryEscape(lens.Address))).Node.Parent
			if got := parent != nil && parent.ID == passes[earlier]; got != want {
				t.Errorf("the lens on a carried pass with %s names it to %s: %t, want %t", earlier, reader, got, want)
			}
		}
	}
	requireShown(apitest.SightOutsider, seenEarlier, hiddenEarlier, noEarlier)
	results.hideAgain(t)
	requireShown(apitest.SightControl, seenEarlier, hiddenEarlier)
	requireShown(apitest.SightOutsider, seenEarlier)
}
