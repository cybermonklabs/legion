//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type widgetAccepted struct {
	State string `json:"state"`
}

type widgetApproved struct {
	State string `json:"state"`
}

type widgetInboxQuery struct {
	WaitingOn *string  `query:"waiting_on"`
	Include   []string `query:"include,comma" enum:"thread,mark"`
}

type widgetAgentMark struct {
	Pinned *bool `json:"pinned"`
}

func (widgetAgentMark) SessionsAddressed(r *http.Request) []string {
	return []string{r.PathValue("id")}
}

type widgetIssueMark struct {
	Pinned *bool `json:"pinned"`
}

// The authority a value of a request needs is held before the handler runs (R1.8): a state, a
// body member's presence and a query value, each refused 403 OAUTH_SCOPE_REQUIRED naming the scope
// for a credential that lacks it, and admitted for one that holds it, and a value that needs
// nothing admitted for either. A refused write claims no idempotency key, so the person who holds
// the scope is answered by a run under the same key, not by the stored refusal.
func TestTheV2AuthorityGateHoldsEachDeclaredValue(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	person, approve := core.RouteScopeSetForTest{model.ScopePerson}, core.RouteScopeSetForTest{model.ScopePerson, model.ScopeApprove}

	transition := testserver.MadeUpRow()
	transition.Versions, transition.Method, transition.Pattern, transition.Kind = core.OnlyV2ForTest, http.MethodPut, "/widgets/{id}/state", core.KindStateForTest
	transition.Scope = core.ScopeDeploymentForTest
	transition.Body = core.RequestBodyForTest{Kind: core.BodyStateUnionForTest, Arms: map[string]any{
		"resolved": apitest.WidgetResolved{}, "accepted": widgetAccepted{}, "approved": widgetApproved{},
	}}
	transition.Authorities = []core.AuthorityRuleForTest{
		{Where: core.AuthorityWhereForTest{In: core.PartBodyForTest, Name: "state"}, Value: "accepted", Scopes: person},
		{Where: core.AuthorityWhereForTest{In: core.PartBodyForTest, Name: "state"}, Value: "approved", Scopes: approve},
	}
	change := testserver.MadeUpRow()
	change.Versions, change.Method, change.Pattern, change.Kind = core.OnlyV2ForTest, http.MethodPatch, "/widgets/{id}", core.KindItemForTest
	change.Scope = core.ScopeDeploymentForTest
	change.Body = core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: apitest.WidgetBody{}}
	change.Authorities = []core.AuthorityRuleForTest{{Where: core.AuthorityWhereForTest{In: core.PartBodyForTest, Name: "owner"}, Scopes: person}}
	inbox := testserver.MadeUpRow()
	inbox.Versions, inbox.Query, inbox.List = core.OnlyV2ForTest, widgetInboxQuery{}, core.ListBoundsForTest{}
	inbox.Authorities = []core.AuthorityRuleForTest{
		{Where: core.AuthorityWhereForTest{In: core.PartQueryForTest, Name: "waiting_on"}, Value: "me", Scopes: person},
		{Where: core.AuthorityWhereForTest{In: core.PartQueryForTest, Name: "include"}, Value: "mark", Scopes: person},
	}
	var runs atomic.Int32
	handler := testserver.MountMadeUpRows(served, &runs, transition, change, inbox)
	if faults := api.UndecodableRoutesForTest(append(append(api.MountRowForTest(transition), api.MountRowForTest(change)...), api.MountRowForTest(inbox)...)); len(faults) > 0 {
		t.Fatalf("the made-up rows are refused: %q", faults)
	}

	scopeless := testserver.PersonalTokenOwnedBy(t, database, "alice")
	personOnly := testserver.PersonalTokenOwnedBy(t, database, "alice", model.ScopePerson)
	for _, refused := range []struct {
		what   string
		method string
		target string
		body   any
		token  string
		scope  string
	}{
		{"a state that needs person", http.MethodPut, "/api/v2/widgets/w1/state", map[string]any{"state": "accepted"}, scopeless, model.ScopePerson},
		{"a state that needs approve", http.MethodPut, "/api/v2/widgets/w1/state", map[string]any{"state": "approved"}, personOnly, model.ScopeApprove},
		{"a member that needs person", http.MethodPatch, "/api/v2/widgets/w1", map[string]any{"title": "Renamed", "owner": "bob"}, scopeless, model.ScopePerson},
		{"that member set to null", http.MethodPatch, "/api/v2/widgets/w1", map[string]any{"owner": nil}, scopeless, model.ScopePerson},
		{"that member spelled in capitals", http.MethodPatch, "/api/v2/widgets/w1", map[string]any{"OWNER": "bob"}, scopeless, model.ScopePerson},
		{"a query value that needs person", http.MethodGet, "/api/v2/widgets?waiting_on=me", nil, scopeless, model.ScopePerson},
		{"a comma-list member that needs person", http.MethodGet, "/api/v2/widgets?include=thread,mark", nil, scopeless, model.ScopePerson},
	} {
		before := runs.Load()
		testserver.AssertScopeRefused(t, refused.what, apitest.TokenRequest(t, handler, refused.method, refused.target, refused.body, refused.token, ""), refused.scope)
		if runs.Load() != before {
			t.Errorf("%s: the handler ran behind the refusal", refused.what)
		}
	}
	for _, admitted := range []struct {
		what   string
		method string
		target string
		body   any
		token  string
	}{
		{"a state that needs nothing", http.MethodPut, "/api/v2/widgets/w1/state", map[string]any{"state": "resolved"}, scopeless},
		{"a state that needs person, with it", http.MethodPut, "/api/v2/widgets/w1/state", map[string]any{"state": "accepted"}, personOnly},
		{"a member that needs nothing", http.MethodPatch, "/api/v2/widgets/w1", map[string]any{"title": "Renamed"}, scopeless},
		{"a member that needs person, with it", http.MethodPatch, "/api/v2/widgets/w1", map[string]any{"owner": "bob"}, personOnly},
		{"a query value that needs nothing", http.MethodGet, "/api/v2/widgets?waiting_on=bob&include=thread", nil, scopeless},
		{"a query value that needs person, with it", http.MethodGet, "/api/v2/widgets?waiting_on=me&include=mark", nil, personOnly},
	} {
		if response := apitest.TokenRequest(t, handler, admitted.method, admitted.target, admitted.body, admitted.token, ""); response.Code != http.StatusOK {
			t.Errorf("%s: answered %d %s, want the handler's 200", admitted.what, response.Code, response.Body.String())
		}
	}
	if browser := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/widgets/w1/state", map[string]any{"state": "approved"}, "alice"); browser.Code != http.StatusOK {
		t.Errorf("a person at a browser approving: answered %d %s, want 200", browser.Code, browser.Body.String())
	}
	if anonymous := apitest.TokenRequest(t, handler, http.MethodGet, "/api/v2/widgets?waiting_on=me", nil, "", ""); anonymous.Code != http.StatusUnauthorized {
		t.Errorf("a caller with no credential asking for waiting_on=me: answered %d %s, want 401", anonymous.Code, anonymous.Body.String())
	}

	accept := map[string]any{"state": "accepted"}
	testserver.AssertScopeRefused(t, "an accept under a key", apitest.TokenRequest(t, handler, http.MethodPut, "/api/v2/widgets/w2/state", accept, scopeless, "gate-key-1"), model.ScopePerson)
	if run := apitest.KeyedRequest(t, handler, http.MethodPut, "/api/v2/widgets/w2/state", accept, "alice", "gate-key-1"); run.Code != http.StatusOK || apitest.Replayed(run) {
		t.Fatalf("the person's accept under the refused request's key: answered %d %s (replayed %v), want a run of its own",
			run.Code, run.Body.String(), apitest.Replayed(run))
	}
}

// A body that names the sessions its write goes into (routing.SessionAddressing) is held to the session
// the caller's credential proved (refusesSessionOtherThanProved): a credential that proved one
// session writes into no other session's rows, and an arm whose id is no session is not held to
// it. The made-up row, whose caller rule (callerSignedIn) implies no scope, stands for the agent
// marks of PATCH /api/v2/me/marks/{kind}/{id} and PATCH /api/v2/me/marks, which need the person
// scope and which TestV2DeclaredAuthority holds to the same rule.
func TestTheV2AuthorityGateHoldsANamedSessionToTheCallersOwn(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-for-one-session"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))

	mark := testserver.MadeUpRow()
	mark.Versions, mark.Method, mark.Pattern, mark.Kind = core.OnlyV2ForTest, http.MethodPatch, "/widget-marks/{kind}/{id}", core.KindItemForTest
	mark.Scope = core.ScopeSessionForTest
	mark.Body = core.RequestBodyForTest{Kind: core.BodyKindUnionForTest, Arms: map[string]any{"agent": widgetAgentMark{}, "issue": widgetIssueMark{}}}
	var runs atomic.Int32
	handler := testserver.MountMadeUpRows(rig.Served, &runs, mark)
	pin := map[string]any{"pinned": true}
	send := func(path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, caller.Presenting(t, http.MethodPatch, path, token, pin))
		return response
	}

	if refused := send("/api/v2/widget-marks/agent/session-someone-else"); refused.Code != http.StatusForbidden {
		t.Errorf("an agent mark of another session: answered %d %s, want 403 SESSION_SCOPE", refused.Code, refused.Body.String())
	} else if code, _ := testserver.RefusalOf(t, refused); code != "SESSION_SCOPE" {
		t.Errorf("an agent mark of another session: refused %s, want SESSION_SCOPE", code)
	}
	if own := send("/api/v2/widget-marks/agent/" + apitest.BrokerTestSession); own.Code != http.StatusOK {
		t.Errorf("an agent mark of the caller's own session: answered %d %s, want 200", own.Code, own.Body.String())
	}
	if issue := send("/api/v2/widget-marks/issue/session-someone-else"); issue.Code != http.StatusOK {
		t.Errorf("an issue mark, whose id is no session: answered %d %s, want 200", issue.Code, issue.Body.String())
	}
	if runs.Load() != 2 {
		t.Errorf("the handler ran %d times, want twice", runs.Load())
	}
}
