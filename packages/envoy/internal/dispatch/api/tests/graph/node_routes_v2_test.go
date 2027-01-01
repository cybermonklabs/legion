//go:build testhooks

package graph_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func TestAV2NodeRouteAnswersAnIssueItsReaderMayNotSeeAsOneNobodyFiled(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	routes := apitest.NodeRoutes{Version: "v2"}
	lens := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	rig.WriteState(lens.Address, graphstore.StateProposed)
	testserver.HideProject(t, rig.Database, rig.Deps, "RSN")
	type request struct {
		method, path string
		body         any
	}
	state := func(asked string) func(issue string) request {
		return func(issue string) request {
			method, path, body := routes.State(issue, lens.Address, asked)
			return request{method, path, body}
		}
	}
	post := func(path string, body map[string]any) func(issue string) request {
		return func(issue string) request { return request{http.MethodPost, routes.Under(issue, path), body} }
	}
	const nobodys = "RSN-404"
	for _, route := range []struct {
		name string
		at   func(issue string) request
		held int
	}{
		{"the constraints", func(issue string) request { return request{http.MethodGet, routes.Constraints(issue), nil} }, http.StatusOK},
		{"the proposed nodes", func(issue string) request { return request{http.MethodGet, routes.Proposed(issue), nil} }, http.StatusOK},
		{"a constraint", post("/constraints", map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}), http.StatusCreated},
		{"a risk", post("/risks", map[string]any{
			"lens": lens.Address, "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.",
		}), http.StatusCreated},
		{"a finding", post(apitest.NodePath(lens.Address, "findings"), map[string]any{"text": "A finding."}), http.StatusCreated},
		{"a pointer", post(apitest.NodePath(lens.Address, "pointers"), map[string]any{
			"kind": graphstore.TupleHasKind, "action": issuekit.PointerRetargetForTest, "from": graphstore.LensKindPreMortem, "to": graphstore.LensKindPreMortem,
		}), 0},
		{"a settle", state(graphstore.StateSettled), http.StatusOK},
		{"an overtaken", state(graphstore.StateOvertaken), http.StatusOK},
	} {
		send := func(issue, login string) *httptest.ResponseRecorder {
			asked := route.at(issue)
			return apitest.DispatchRequest(t, rig.Handler, asked.method, asked.path, asked.body, login)
		}
		hidden, missing := send(rig.Issue, "bob"), send(nobodys, "bob")
		for login, answer := range map[string]*httptest.ResponseRecorder{"bob": missing, "alice": send(nobodys, "alice")} {
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); answer.Code != http.StatusNotFound || refusal.Code != apicode.IssueNotFound.Name() {
				t.Errorf("%s's %s on an issue nobody filed: status=%d body=%s, want 404 %s", login, route.name, answer.Code, answer.Body.String(), apicode.IssueNotFound.Name())
			}
		}
		if want := strings.ReplaceAll(missing.Body.String(), nobodys, rig.Issue); hidden.Code != missing.Code || hidden.Body.String() != want ||
			hidden.Header().Get("Content-Type") != missing.Header().Get("Content-Type") {
			t.Errorf("bob's %s on an issue he may not see: status=%d body=%s, want the answer to an issue nobody filed, %d %s",
				route.name, hidden.Code, hidden.Body.String(), missing.Code, want)
		}
		if answered := send(rig.Issue, "alice"); route.held != 0 && answered.Code != route.held {
			t.Errorf("alice's %s on her own issue: status=%d body=%s, want %d", route.name, answered.Code, answered.Body.String(), route.held)
		}
	}
}

func TestAConstraintOnAnIssueItsWriterMayNotSeeAnswersAsOneOnAnIssueNobodyFiled(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	const nobodys = "RSN-404"
	constraints := func() int64 {
		return apitest.CountRows(t, rig.Database, `select count(*) from graph_nodes where kind = $1`, graphstore.KindConstraint)
	}
	write := func(routes apitest.NodeRoutes, issue, login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, routes.Constraints(issue), map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}, login)
	}
	requireMissing := func(when string, routes apitest.NodeRoutes, code apicode.Code, issue, login string) *httptest.ResponseRecorder {
		t.Helper()
		answer := write(routes, issue, login)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); answer.Code != http.StatusNotFound || refusal.Code != code.Name() {
			t.Errorf("%s, %s's constraint on %s on /api/%s: status=%d body=%s, want 404 %s", when, login, issue, routes.Version, answer.Code, answer.Body.String(), code.Name())
		}
		return answer
	}
	before := constraints()
	requireMissing("while every project is open", apitest.NodeRoutes{Version: "v1"}, apicode.NotFound, nobodys, "alice")
	requireMissing("while every project is open", apitest.NodeRoutes{Version: "v2"}, apicode.IssueNotFound, nobodys, "alice")
	testserver.HideProject(t, rig.Database, rig.Deps, "RSN")
	for _, version := range []string{"v1", "v2"} {
		routes := apitest.NodeRoutes{Version: version}
		requireMissing("with RSN private", routes, apicode.IssueNotFound, nobodys, "alice")
		missing := requireMissing("with RSN private", routes, apicode.IssueNotFound, nobodys, "bob")
		hidden := requireMissing("with RSN private", routes, apicode.IssueNotFound, rig.Issue, "bob")
		if want := strings.ReplaceAll(missing.Body.String(), nobodys, rig.Issue); hidden.Body.String() != want {
			t.Errorf("bob's constraint on an issue he may not see on /api/%s answers %s, want the answer to an issue nobody filed, %s", version, hidden.Body.String(), want)
		}
	}
	if after := constraints(); after != before {
		t.Errorf("the refused writes stored %d constraints, want none", after-before)
	}
	for _, version := range []string{"v1", "v2"} {
		if written := write(apitest.NodeRoutes{Version: version}, rig.Issue, "alice"); written.Code != http.StatusCreated {
			t.Errorf("alice's constraint on her own issue on /api/%s: status=%d body=%s, want 201", version, written.Code, written.Body.String())
		}
	}
}

func TestAStateSentTwiceIsWrittenOnce(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, func(t *testing.T, routes apitest.NodeRoutes) {
		t.Parallel()
		rig := testserver.NewReasoningRig(t)
		rig.Routes = routes
		sendTwice := func(key string, request func() (method, path string, body map[string]any)) (first, second *httptest.ResponseRecorder, written int64) {
			t.Helper()
			before := apitest.StateTupleCount(t, rig.Database)
			method, path, body := request()
			first = apitest.KeyedRequest(t, rig.Handler, method, path, body, "alice", key)
			second = apitest.KeyedRequest(t, rig.Handler, method, path, body, "alice", key)
			if first.Code != http.StatusOK {
				t.Fatalf("the first %s %s: status=%d body=%s, want 200", method, path, first.Code, first.Body.String())
			}
			return first, second, apitest.StateTupleCount(t, rig.Database) - before
		}
		overtake := func(address string) func() (method, path string, body map[string]any) {
			return func() (string, string, map[string]any) {
				return routes.State(rig.Issue, address, graphstore.StateOvertaken)
			}
		}
		settle := func(address string) func() (method, path string, body map[string]any) {
			rig.WriteState(address, graphstore.StateProposed)
			return func() (string, string, map[string]any) { return routes.Settle(rig.Issue, address) }
		}
		lens := func() string { return rig.Invoke(rig.Spec, "trade-off", "alice", nil).Address }

		address := lens()
		_, again, written := sendTwice("", overtake(address))
		if held := apitest.DecodeBody[issues.NodeStateWrittenForTest](t, again); again.Code != http.StatusOK ||
			held.Previous != graphstore.StateOvertaken || held.Node.State != graphstore.StateOvertaken || written != 1 {
			t.Errorf("overtaken sent twice with no key answers %d %s the second time and writes %d state tuples, want 200 from overtaken to overtaken and 1",
				again.Code, again.Body.String(), written)
		}
		address = lens()
		_, again, written = sendTwice("", settle(address))
		apitest.RequireRefusedNaming(t, "a settle sent again with no key", again, http.StatusConflict, apicode.NodeNotProposed.V1Name(), address, graphstore.StateSettled)
		if written != 1 {
			t.Errorf("a settle sent twice with no key writes %d state tuples, want 1", written)
		}
		for name, request := range map[string]func() (method, path string, body map[string]any){
			"overtaken": overtake(lens()), "a settle": settle(lens()),
		} {
			first, again, written := sendTwice(uuid.NewString(), request)
			if again.Code != http.StatusOK || again.Body.String() != first.Body.String() || written != 1 {
				t.Errorf("%s sent twice under one key answers %s and then %d %s and writes %d state tuples, want the first answer twice and 1",
					name, first.Body.String(), again.Code, again.Body.String(), written)
			}
		}
	})
}

func TestTheV2NodeListsAnswerTheWholeListOrThePageAsked(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	routes := apitest.NodeRoutes{Version: "v2"}
	get := func(target string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "alice")
	}
	const held = 3
	for range held {
		apitest.Created(t, "a constraint", rig.Post("/constraints", map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}, "alice"))
		rig.WriteState(rig.Invoke(rig.Spec, "trade-off", "alice", nil).Address, graphstore.StateProposed)
	}
	var constraints []string
	for _, constraint := range testserver.ConstraintsOf(t, routes, rig.Issue, get(routes.Constraints(rig.Issue))) {
		constraints = append(constraints, constraint.Address)
	}
	proposed := testserver.ProposedRefs(testserver.ProposedOf(t, routes, rig.Issue, get(routes.Proposed(rig.Issue))))
	for _, list := range []struct {
		name, target string
		whole        []string
		addresses    func(response *httptest.ResponseRecorder) []string
	}{
		{"the constraints", routes.Constraints(rig.Issue) + "?", constraints, func(response *httptest.ResponseRecorder) []string {
			var addresses []string
			for _, constraint := range apitest.DecodeBody[core.PageForTest[issues.ConstraintReadForTest]](t, response).Items {
				addresses = append(addresses, constraint.Address)
			}
			return addresses
		}},
		{"the proposed nodes", routes.Proposed(rig.Issue) + "&", proposed, func(response *httptest.ResponseRecorder) []string {
			return testserver.ProposedRefs(apitest.DecodeBody[core.PageForTest[issues.ProposedNodeForTest]](t, response).Items)
		}},
	} {
		if len(list.whole) != held {
			t.Fatalf("%s with no limit are %v, want the %d written", list.name, list.whole, held)
		}
		response := get(list.target + "limit=1&offset=1")
		page := apitest.DecodeBody[core.PageForTest[any]](t, response)
		if got := list.addresses(response); response.Code != http.StatusOK || !slices.Equal(got, list.whole[1:2]) ||
			page.Total != held || page.Limit != 1 || page.Offset != 1 {
			t.Errorf("%s at limit=1&offset=1 answer %d %s, want %v of %d", list.name, response.Code, response.Body.String(), list.whole[1:2], held)
		}
		apitest.RequireRefusedNaming(t, list.name+" at limit=0", get(list.target+"limit=0"), http.StatusBadRequest, apicode.InvalidLimit.Name(), "limit")
		apitest.RequireRefusedNaming(t, list.name+" at offset=-1", get(list.target+"offset=-1"), http.StatusBadRequest, apicode.InvalidOffset.Name(), "offset")
	}
	nodes := routes.Under(rig.Issue, "/nodes")
	for _, query := range []string{"", "?state=", "?state=settled", "?limit=1"} {
		apitest.RequireRefusedNaming(t, "GET /nodes"+query, get(nodes+query), http.StatusBadRequest, apicode.InvalidQuery.Name(), "state", graphstore.StateProposed)
	}
}
