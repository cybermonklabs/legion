//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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

type widgetSessionWrite struct {
	Session string `json:"session"`
	State   string `json:"state"`
}

func (body *widgetSessionWrite) SessionsAddressed(*http.Request) []string {
	return []string{body.Session}
}

var _ routing.SessionAddressing = (*widgetSessionWrite)(nil)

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
	transition.Body = core.RequestBodyForTest{Kind: core.BodyStateUnionForTest, Arms: map[string]reflect.Type{
		"resolved": reflect.TypeFor[apitest.WidgetResolved](), "accepted": reflect.TypeFor[widgetAccepted](), "approved": reflect.TypeFor[widgetApproved](),
	}}
	transition.Authorities = []core.AuthorityRuleForTest{
		{Where: core.AuthorityWhereForTest{In: core.PartBodyForTest, Name: "state"}, Value: "accepted", Scopes: person},
		{Where: core.AuthorityWhereForTest{In: core.PartBodyForTest, Name: "state"}, Value: "approved", Scopes: approve},
	}
	change := testserver.MadeUpRow()
	change.Versions, change.Method, change.Pattern, change.Kind = core.OnlyV2ForTest, http.MethodPatch, "/widgets/{id}", core.KindItemForTest
	change.Scope = core.ScopeDeploymentForTest
	change.Body = core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: apitest.WidgetBody{}}
	change.Authorities = append(core.AnyoneChanges("title"), core.AuthorityRuleForTest{Where: core.AuthorityWhereForTest{In: core.PartBodyForTest, Name: "owner"}, Scopes: person})
	inbox := testserver.MadeUpRow()
	inbox.Versions, inbox.Query, inbox.List = core.OnlyV2ForTest, widgetInboxQuery{}, core.ListBoundsForTest{}
	inbox.Authorities = []core.AuthorityRuleForTest{
		{Where: core.AuthorityWhereForTest{In: core.PartQueryForTest, Name: "waiting_on"}, Value: "me", Scopes: person},
		{Where: core.AuthorityWhereForTest{In: core.PartQueryForTest, Name: "include"}, Value: "mark", Scopes: person},
	}
	var runs atomic.Int32
	handler := testserver.MountMadeUpRows(served, &runs, transition, change, inbox)
	if faults := usecases.UndecodableRoutesForTest(append(append(requestkit.MountRowForTest(transition), requestkit.MountRowForTest(change)...), requestkit.MountRowForTest(inbox)...)); len(faults) > 0 {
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
		response := apitest.TokenRequest(t, handler, refused.method, refused.target, refused.body, refused.token, "")
		testserver.AssertScopeRefused(t, refused.what, response, refused.scope)
		if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response); refusal.Code != "OAUTH_SCOPE_REQUIRED" || !strings.Contains(refusal.Error, refused.scope) {
			t.Errorf("%s: refused %+v, want OAUTH_SCOPE_REQUIRED naming %s", refused.what, refusal, refused.scope)
		}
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
	keyed := apitest.TokenRequest(t, handler, http.MethodPut, "/api/v2/widgets/w2/state", accept, scopeless, "gate-key-1")
	testserver.AssertScopeRefused(t, "an accept under a key", keyed, model.ScopePerson)
	if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, keyed); refusal.Code != "OAUTH_SCOPE_REQUIRED" || !strings.Contains(refusal.Error, model.ScopePerson) {
		t.Errorf("an accept under a key: refused %+v, want OAUTH_SCOPE_REQUIRED naming %s", refusal, model.ScopePerson)
	}
	if run := apitest.KeyedRequest(t, handler, http.MethodPut, "/api/v2/widgets/w2/state", accept, "alice", "gate-key-1"); run.Code != http.StatusOK || apitest.Replayed(run) {
		t.Fatalf("the person's accept under the refused request's key: answered %d %s (replayed %v), want a run of its own",
			run.Code, run.Body.String(), apitest.Replayed(run))
	}
}

func TestRegisterRefusesSessionAddressingBeforeItsBodyCanBeRead(t *testing.T) {
	t.Parallel()
	registration := func(t *testing.T, body core.RequestBodyForTest, unread bool) string {
		t.Helper()
		rows := append(slices.Clone(core.RouteRegistryRowBuildersForTest(core.ApiRegistryForTest)), func(*core.Server) core.RouteRow {
			row := testserver.MadeUpRow()
			row.Method, row.Pattern = http.MethodPost, "/widget-session-writes"
			row.Scope, row.Sight = core.ScopeDeploymentForTest, core.SightDeploymentForTest
			row.Body, row.OfINFRA979 = body, unread
			return row
		})
		registries := testserver.WithRouteRegistry(core.RouteRegistriesDeclarationsForTest(core.PackageRegistriesForTest()))
		withRow := core.NewRouteRegistryForTest(core.RouteRegistryFieldsForTest{Module: core.RouteRegistryModuleForTest(core.ApiRegistryForTest),
			Defaults: *core.RouteRegistryDefaultsForTest(core.ApiRegistryForTest), Rows: rows})
		*core.RouteRegistryDeclsForTest(withRow) = *core.RouteRegistryDeclsForTest(registries.Api)
		registries.Api = withRow
		return testserver.RegisterRefusalOf(t, registries)
	}
	for _, body := range []core.RequestBodyForTest{
		{Kind: core.BodyJSONForTest, Type: widgetSessionWrite{}},
		{Kind: core.BodyJSONForTest, Type: widgetAgentMark{}},
		{Kind: core.BodyJSONForTest, Type: widgetSessionWrite{}, Optional: true},
		{Kind: core.BodyStateUnionForTest, Arms: map[string]reflect.Type{"written": reflect.TypeFor[widgetSessionWrite]()}},
		{Kind: core.BodyKindUnionForTest, Arms: map[string]reflect.Type{"session": reflect.TypeFor[widgetSessionWrite]()}},
		{Kind: core.BodyUploadForTest, Type: widgetIssueMark{}},
		{Kind: core.BodyJSONForTest, Type: widgetIssueMark{}, Sensitive: true},
	} {
		if refusal := registration(t, body, false); refusal != "" {
			t.Fatalf("api.Register refused a supported body declaration %+v: %s", body, refusal)
		}
	}
	for _, test := range []struct {
		name   string
		body   core.RequestBodyForTest
		unread bool
	}{
		{"upload", core.RequestBodyForTest{Kind: core.BodyUploadForTest, Type: widgetSessionWrite{}}, false},
		{"sensitive JSON", core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: widgetSessionWrite{}, Sensitive: true}, false},
		{"sensitive state union", core.RequestBodyForTest{Kind: core.BodyStateUnionForTest, Arms: map[string]reflect.Type{"written": reflect.TypeFor[widgetSessionWrite]()}, Sensitive: true}, false},
		{"sensitive kind union", core.RequestBodyForTest{Kind: core.BodyKindUnionForTest, Arms: map[string]reflect.Type{"session": reflect.TypeFor[widgetSessionWrite]()}, Sensitive: true}, false},
		{"no body", core.RequestBodyForTest{Kind: core.BodyNone, Type: widgetSessionWrite{}}, false},
		{"raw bytes", core.RequestBodyForTest{Kind: core.BodyBytes, Type: widgetSessionWrite{}, Opaque: "application/octet-stream"}, false},
		{"undecoded row", core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: widgetSessionWrite{}}, true},
		{"pointer upload", core.RequestBodyForTest{Kind: core.BodyUploadForTest, Type: &widgetSessionWrite{}}, false},
		{"pointer sensitive JSON", core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: &widgetSessionWrite{}, Sensitive: true}, false},
		{"pointer sensitive state union", core.RequestBodyForTest{Kind: core.BodyStateUnionForTest, Arms: map[string]reflect.Type{"written": reflect.TypeFor[*widgetSessionWrite]()}, Sensitive: true}, false},
		{"pointer sensitive kind union", core.RequestBodyForTest{Kind: core.BodyKindUnionForTest, Arms: map[string]reflect.Type{"session": reflect.TypeFor[*widgetSessionWrite]()}, Sensitive: true}, false},
		{"pointer no body", core.RequestBodyForTest{Kind: core.BodyNone, Type: &widgetSessionWrite{}}, false},
		{"pointer raw bytes", core.RequestBodyForTest{Kind: core.BodyBytes, Type: &widgetSessionWrite{}, Opaque: "application/octet-stream"}, false},
		{"pointer undecoded row", core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: &widgetSessionWrite{}}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			refusal := registration(t, test.body, test.unread)
			if !strings.Contains(refusal, "routing.SessionAddressing") {
				t.Fatalf("api.Register refused %q, want the unread SessionAddressing declaration refused", refusal)
			}
			for _, operation := range []string{"POST /api/v1/widget-session-writes:", "POST /api/v2/widget-session-writes:"} {
				if !strings.Contains(refusal, operation) {
					t.Errorf("api.Register refused %q without identifying %s", refusal, operation)
				}
			}
		})
	}
}

func TestTheV2AuthorityGateHoldsANamedSessionToTheCallersOwn(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-for-one-session"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))

	mark := testserver.MadeUpRow()
	mark.Versions, mark.Method, mark.Pattern, mark.Kind = core.OnlyV2ForTest, http.MethodPatch, "/widget-marks/{kind}/{id}", core.KindItemForTest
	mark.Scope = core.ScopeSessionForTest
	mark.Body = core.RequestBodyForTest{Kind: core.BodyKindUnionForTest, Arms: map[string]reflect.Type{"agent": reflect.TypeFor[widgetAgentMark](), "issue": reflect.TypeFor[widgetIssueMark]()}}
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
	} else if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, refused); refusal.Code != "SESSION_SCOPE" {
		t.Errorf("an agent mark of another session: refused %s, want SESSION_SCOPE", refusal.Code)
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

func TestTheV2AuthorityGateHoldsAPointerReceiversNamedSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-for-one-session"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	for _, test := range []struct {
		name string
		body core.RequestBodyForTest
	}{
		{"JSON", core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: widgetSessionWrite{}}},
		{"optional JSON", core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: widgetSessionWrite{}, Optional: true}},
		{"state union", core.RequestBodyForTest{Kind: core.BodyStateUnionForTest, Arms: map[string]reflect.Type{"written": reflect.TypeFor[widgetSessionWrite]()}}},
		{"kind union", core.RequestBodyForTest{Kind: core.BodyKindUnionForTest, Arms: map[string]reflect.Type{"session": reflect.TypeFor[widgetSessionWrite]()}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			row := testserver.MadeUpRow()
			row.Versions, row.Method, row.Pattern, row.Kind = core.OnlyV2ForTest, http.MethodPost, "/widget-session-writes/{kind}", core.KindItemForTest
			row.Scope, row.Body = core.ScopeSessionForTest, test.body
			var runs atomic.Int32
			handler := testserver.MountMadeUpRows(rig.Served, &runs, row)
			send := func(session string) *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				body := map[string]any{"session": session, "state": "written"}
				handler.ServeHTTP(response, caller.Presenting(t, http.MethodPost, "/api/v2/widget-session-writes/session", token, body))
				return response
			}
			refused := send("session-someone-else")
			if refused.Code != http.StatusForbidden {
				t.Fatalf("a write naming another session: answered %d %s, want 403 SESSION_SCOPE", refused.Code, refused.Body.String())
			}
			if code, _ := testserver.RefusalOf(t, refused); code != "SESSION_SCOPE" {
				t.Errorf("a write naming another session: refused %s, want SESSION_SCOPE", code)
			}
			if runs.Load() != 0 {
				t.Fatal("the handler ran behind the session refusal")
			}
			if own := send(apitest.BrokerTestSession); own.Code != http.StatusOK {
				t.Errorf("a write naming the proved session: answered %d %s, want 200", own.Code, own.Body.String())
			}
			if runs.Load() != 1 {
				t.Errorf("the handler ran %d times, want once", runs.Load())
			}
		})
	}
}

func TestTheMarkRoutesHoldAProvenSessionToItsOwn(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-persons-token-proving-one-session"
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
	request := caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil)
	actor, human, err := api.ServerOptionalActorForTest(rig.Served, request)
	if err != nil {
		t.Fatal(err)
	}
	proved, err := api.ServerCallerOfForTest(rig.Served, core.AdmitCallerForTest(request, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: actor, Human: human})))
	if err != nil {
		t.Fatal(err)
	}
	if core.RuleCallerSessionForTest(&proved) != apitest.BrokerTestSession || !core.RuleCallerCredentialForTest(&proved).Holds(model.ScopePerson) {
		t.Fatalf("the caller proves session %q with credential %+v, want %s and the person scope", core.RuleCallerSessionForTest(&proved), core.RuleCallerCredentialForTest(&proved), apitest.BrokerTestSession)
	}
	routes := api.ServerRoutesForTest(rig.Served)
	for _, write := range []struct {
		name    string
		pattern string
		input   func(string) (string, any)
	}{
		{"single", "/api/v2/me/marks/{kind}/{id}", func(session string) (string, any) {
			return "/api/v2/me/marks/agent/" + session, map[string]any{"pinned": true}
		}},
		{"bulk", "/api/v2/me/marks", func(session string) (string, any) {
			return "/api/v2/me/marks", map[string]any{"items": []map[string]any{{"kind": "agent", "id": session, "pinned": true}}}
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			route := api.RouteMountedAtForTest(routes, http.MethodPatch, write.pattern)
			if route == nil {
				t.Fatalf("the server mounts no PATCH %s", write.pattern)
			}
			for _, input := range []struct {
				name    string
				session string
				refused bool
			}{
				{"another session", "session-someone-else", true},
				{"the proven session", apitest.BrokerTestSession, false},
			} {
				t.Run(input.name, func(t *testing.T) {
					target, body := write.input(input.session)
					t.Run("judge", func(t *testing.T) {
						data, err := json.Marshal(body)
						if err != nil {
							t.Fatal(err)
						}
						step := core.NewRuleStepForTest(core.RuleStepFieldsForTest{
							Route: route, Path: core.StepPathForTest{"kind": "agent", "id": input.session},
							SentPath: target,
						})
						decoded, err := api.ServerJudgeV2BodyForTest(rig.Served, t.Context(), rig.Database.Pool, proved, step, data)
						if err != nil || requestkit.LayerJudgementRefusalForTest(&decoded) != nil {
							t.Fatalf("decode the mark's body: %+v, %v", decoded, err)
						}
						judged, err := api.ServerJudgeV2AuthoritiesForTest(rig.Served, t.Context(), rig.Database.Pool, proved, step, data)
						request := testserver.VersionedRequest(*route, httptest.NewRequest(route.Method, target, nil))
						got := testserver.JudgeVerdict(t, rig.Served, request, judged, err)
						if input.refused {
							if got.Passed || requestkit.HandlerRefusalStatusForTest(&got.Refusal) != http.StatusForbidden || requestkit.HandlerRefusalCodeForTest(&got.Refusal) != "SESSION_SCOPE" {
								t.Errorf("the authority judge answered %+v, want 403 SESSION_SCOPE", got)
							}
						} else if !got.Passed {
							t.Errorf("the authority judge refused the proven session: %+v", got)
						}
					})
					t.Run("mounted route", func(t *testing.T) {
						response := rig.Serve(caller.Presenting(t, route.Method, target, token, body))
						if input.refused {
							if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusForbidden || code != "SESSION_SCOPE" {
								t.Errorf("the mounted mark route answered %d %s, want 403 SESSION_SCOPE", response.Code, response.Body.String())
							}
							return
						}
						if response.Code != http.StatusOK {
							t.Fatalf("the mounted mark route answered %d %s for the proven session, want 200", response.Code, response.Body.String())
						}
						if write.name == "single" {
							mark := apitest.DecodeBody[apiinbox.MarkV2ForTest](t, response)
							if mark.Kind != "agent" || mark.ID != apitest.BrokerTestSession || mark.Pinned == nil || !*mark.Pinned {
								t.Errorf("the own-session pin answered %+v, want the proven session pinned", mark)
							}
						} else {
							if updates := apitest.DecodeBody[apiinbox.MarkUpdatesV2ForTest](t, response); updates.Updated != 1 {
								t.Errorf("the own-session bulk pin updated %d marks, want 1", updates.Updated)
							}
							read := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me/marks/agent/"+apitest.BrokerTestSession, token, nil))
							if read.Code != http.StatusOK {
								t.Fatalf("read the own-session mark: %d %s", read.Code, read.Body.String())
							}
							if mark := apitest.DecodeBody[apiinbox.MarkV2ForTest](t, read); mark.Pinned == nil || !*mark.Pinned {
								t.Errorf("the own-session bulk pin left %+v, want the mark pinned", mark)
							}
						}
					})
				})
			}
		})
	}
}
