//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// If this test fails because it is brittle, delete it.
func TestARefusedCallerIsNeitherReadOnlyNorApproveOnly(t *testing.T) {
	t.Parallel()
	readOnly := &model.Credential{ReadOnly: true}
	approveOnly := &model.Credential{ApproveOnly: true}
	refusal := core.ErrorfForTest(apicode.BrokerTokenNotActive, "the secrets broker does not hold this access token as live")
	carrying := func(caller core.ResolvedCallerForTest) *http.Request {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/widgets", nil)
		return request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, caller))
	}
	served := &api.ServerForTest{Server: &core.Server{}}
	refusedBy := func(request *http.Request) string {
		t.Helper()
		response, passed := httptest.NewRecorder(), false
		api.ServerRefuseLimitedTokenForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v1/widgets"}}),
			func(http.ResponseWriter, *http.Request) { passed = true })(response, request)
		if passed {
			return ""
		}
		code := apitest.GateRefusalOf(response).Code
		if code == "" {
			t.Errorf("the limited-token gate neither passes the request on nor names a refusal: %d %q", response.Code, response.Body.String())
		}
		return code
	}

	if got := refusedBy(carrying(*core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Credential: readOnly}, Err: refusal}))); got != "" {
		t.Errorf("the limited-token gate answers a refused caller holding a read-only credential %s; want it passed", got)
	}
	if got := refusedBy(carrying(*core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Credential: approveOnly}, Err: refusal}))); got != "" {
		t.Errorf("the limited-token gate answers a refused caller holding an approve-only credential %s; want it passed", got)
	}

	if got := refusedBy(carrying(*core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Credential: readOnly}}))); got != contracts.DispatchReadOnlyToken {
		t.Errorf("the limited-token gate answers a resolved read-only caller %q; want %s", got, contracts.DispatchReadOnlyToken)
	}
	if got := refusedBy(carrying(*core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Credential: approveOnly}}))); got != contracts.DispatchApproveOnlyToken {
		t.Errorf("the limited-token gate answers a resolved approve-only caller %q; want %s", got, contracts.DispatchApproveOnlyToken)
	}

	if got := refusedBy(httptest.NewRequest(http.MethodPost, "/api/v1/widgets", nil)); got != "" {
		t.Errorf("the limited-token gate answers a request no layer decided %s; want it passed", got)
	}
}

// TestALayerBehindTheCallerGateAnswers500ToARequestThatNeverPassedIt holds each layer behind the
// route's caller gate that reads a limited credential, to hold it to less than its route (among
// them a delegation-only token's write, GateDelegatedWrite, and a person's pod's token's decision,
// askKit.Caller) or to admit a CI job's results token alone (callerResultsToken's late
// part, RefusingGate), that admits a credential that holds person past the step writer's late part
// (gateDaemonWriter) or a
// project's own daemon alone (gateProjectDaemon), or that decides on the project or the service a
// broker token names (withinProjectScope, WriteNeedsASignedInPerson, holdToSight's write branch),
// or that builds a command-bar run's grant (gateRunGrant), names a document's writer
// (withDocumentWriter) or lists a session's conversations (listAgentMessages,
// listAgentComments), to the caller the gate admitted (admittedCredential,
// brokerCredentialActor, delegatedCaller, admittedCaller):
// sent a request whose caller a layer outside the gate decided (resolvedCallerKey), and which
// carries no caller the gate admitted, each answers the server's own fault, 500, and runs nothing
// behind it, never the refusal or the admission that decided caller would earn. The as_of gate of
// a row that admits no credential, where no caller gate runs, still reads the caller decided
// before it, and serves a read-only token at its cut.
func TestALayerBehindTheCallerGateAnswers500ToARequestThatNeverPassedIt(t *testing.T) {
	t.Parallel()
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Logger: slog.New(slog.DiscardHandler)}})
	cut := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	decidedAs := func(actor model.Actor, method, target string) *http.Request {
		request := httptest.NewRequest(method, target, nil)
		return request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: actor})))
	}
	decided := func(credential *model.Credential, method, target string) *http.Request {
		return decidedAs(model.Actor{Credential: credential}, method, target)
	}
	presented := func(actor model.Actor, method, target string) *http.Request {
		request := decidedAs(actor, method, target)
		request.Header.Set("Authorization", "DPoP presented")
		return request
	}
	namedToken := model.Actor{Kind: "session", ID: "s-job", Owner: new("alice@example.com"), Project: new("ACME"), Proven: true,
		Credential: &model.Credential{Session: "s-job", ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{"ACME"}}}
	machineToken := model.Actor{Kind: "session", ID: "s-machine", Service: new("example/machine"), Proven: true,
		Credential: &model.Credential{Session: "s-machine", ProjectScope: cipheroauth.ProjectScopePerson}}
	decodedState := func(request *http.Request, state string) *http.Request {
		return requestkit.WithDecodedV2ForTest(request, core.NewV2RequestForTest(core.V2RequestFieldsForTest{BodyRead: true, Members: map[string]json.RawMessage{"state": json.RawMessage(`"` + state + `"`)}}))
	}
	approveOnly := &model.Credential{ApproveOnly: true, Scopes: []string{model.ScopePerson, model.ScopeApprove}}
	personalCaller := model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{Scopes: []string{model.ScopePerson}, TokenID: "t"}}
	readOnlyAtCut := &model.Credential{ReadOnly: true, Cut: cut}
	read := core.ReadEntryForTest{Writes: core.ReadWritesNothingForTest, AsOf: core.AsOfAnswersForTest}
	layers := []struct {
		why     string
		layer   func(next http.HandlerFunc) http.HandlerFunc
		request func() *http.Request
	}{
		{"the approve-only state gate, for an approve-only token sending a state the list does not name",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerGateApproveOnlyStatesForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/v2/widgets/{id}/state", ApproveStates: []string{"answered"}}}), next)
			},
			func() *http.Request {
				return decodedState(decided(approveOnly, http.MethodPut, "/api/v2/widgets/w1/state"), "declined")
			}},
		{"the approve-only ask check, for an approve-only token's keyed answer of an ask no id names",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.WithAPIVersionForTest(core.ApiV2ForTest, api.ServerGateApproveOnlyAskAnswerForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/v2/asks/{id}/state", ApproveApprovalAsks: true}, Version: core.ApiV2ForTest}), next))
			},
			func() *http.Request {
				request := decided(approveOnly, http.MethodPut, "/api/v2/asks/not-an-ask/state")
				request.SetPathValue("id", "not-an-ask")
				request.Header.Set(contracts.IdempotencyKeyHeader, "fix-two-key")
				return request
			}},
		{"the credential creation state gate, for a box sign-in sending a state that approves a credential",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerGateCredentialCreationStatesForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/v2/widgets/{id}/state", CreatesCredentialStates: []string{"approved"}}}), next)
			},
			func() *http.Request {
				return decodedState(decided(&model.Credential{SignInApprove: true}, http.MethodPut, "/api/v2/widgets/w1/state"), "approved")
			}},
		{"the as_of gate of a row a caller gate holds, for a read-only token that carries a cut",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerAsOfGateForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v1/widgets", Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Read: read}}), next)
			},
			func() *http.Request { return decided(readOnlyAtCut, http.MethodGet, "/api/v1/widgets") }},
		{"the step writer's late part, for a personal token that holds person",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerGateCallerRuleLateForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/v1/issues/{key}/steps/{id}",
					Caller: core.CallerRuleForTest{Kind: core.CallerStepWriterForTest, Record: "a step record"}}}), next)
			},
			func() *http.Request {
				request := decidedAs(model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{Scopes: []string{model.ScopePerson}, TokenID: "t"}},
					http.MethodPut, "/api/v1/issues/ACME-1/steps/s1")
				request.SetPathValue("key", "ACME-1")
				return request
			}},
		{"the project daemon's late part, for the project's daemon on its own broker token",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerGateCallerRuleLateForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v2/projects/{key}/legion-outages",
					Caller: core.CallerRuleForTest{Kind: core.CallerProjectDaemonForTest}}}), next)
			},
			func() *http.Request {
				daemon := model.Actor{Kind: "session", ID: core.LegionDaemonSessionPrefixForTest + "ACME", Project: new("ACME"), Proven: true,
					Credential: &model.Credential{Session: core.LegionDaemonSessionPrefixForTest + "ACME", ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{"ACME"}, Scopes: []string{model.ScopeLegionStatus}}}
				request := presented(daemon, http.MethodPost, "/api/v2/projects/ACME/legion-outages")
				request.SetPathValue("key", "ACME")
				return request
			}},
		{"the results token's late part, for a CI job's results token writing a result",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerGateCallerRuleLateForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v1/projects/{key}/results", Caller: core.CallerRuleForTest{Kind: core.CallerResultsTokenForTest}}}), next)
			},
			func() *http.Request {
				results := &model.Credential{ResultsOnly: true, CI: &cipheroauth.Run{Repository: "example-org/example-repo", CheckRun: 1}}
				return decided(results, http.MethodPost, "/api/v1/projects/ACME/results")
			}},
		{"the project check of a write the deployment owns, for a broker token that names one project",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerWithinProjectScopeForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v1/widgets", Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Scope: core.ScopeDeploymentForTest}}), next)
			},
			func() *http.Request { return presented(namedToken, http.MethodPost, "/api/v1/widgets") }},
		{"the project check of a write whose path names a project, for a broker token that names one project",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerWithinProjectScopeForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v1/projects/{key}",
					Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Scope: core.ScopeProjectForTest, ProjectOf: core.ProjectPathProjectForTest}}), next)
			},
			func() *http.Request { return presented(namedToken, http.MethodPost, "/api/v1/projects/ACME") }},
		{"the project check of a write whose path names no project, for a broker token that names one project",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerWithinProjectScopeForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v1/widgets",
					Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Scope: core.ScopeProjectForTest}}), next)
			},
			func() *http.Request { return presented(namedToken, http.MethodPost, "/api/v1/widgets") }},
		{"the project check of a write the deployment owns, with no admitted caller and no DPoP presentation",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerWithinProjectScopeForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v1/widgets",
					Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Scope: core.ScopeDeploymentForTest}}), next)
			},
			func() *http.Request { return decided(nil, http.MethodPost, "/api/v1/widgets") }},
		{"the session check of a write, for a broker token that proves a session",
			func(next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if !api.ServerRefusesSessionOtherThanProvedForTest(served, w, r, http.MethodPost, "/api/v1/agents/{session_id}/artifacts", "s-job") {
						next(w, r)
					}
				}
			},
			func() *http.Request { return presented(namedToken, http.MethodPost, "/api/v1/agents/s-job/artifacts") }},
		{"the caller principal read, for a broker token that names one project",
			func(next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if _, err := api.ServerCallerPrincipalForTest(served, r); err != nil {
						api.ServerWriteHandlerErrorForTest(served, w, r, err)
						return
					}
					next(w, r)
				}
			},
			func() *http.Request { return presented(namedToken, http.MethodPost, "/api/v1/widgets") }},
		{"the sign-in check of a write, for a machine's broker token that names a service and no person",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerWriteNeedsASignedInPersonForTest(served, core.ApiRouteForTest{}, next)
			},
			func() *http.Request { return presented(machineToken, http.MethodPost, "/api/v1/widgets") }},
		{"the sight gate of a project's write, for a broker token that names one project",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerHoldToSightForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v1/widgets", Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest},
					Scope: core.ScopeProjectForTest, Sight: core.SightFilteredForTest}}), next)
			},
			func() *http.Request { return presented(namedToken, http.MethodPost, "/api/v1/widgets") }},
		{"the delegated write's gate, for a delegation-only token",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerGateDelegatedWriteForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/resolve",
					Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Delegation: core.DelegationResolveForTest}}), nil, next)
			},
			func() *http.Request {
				return decided(&model.Credential{Delegated: true}, http.MethodPost, "/api/v1/comments/c1/resolve")
			}},
		{"the check of a person's decision, for a token the secrets broker minted for a person's pod",
			func(next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if _, err := (*api.NewAskKitForTest(api.AskKitFieldsForTest{Server: served})).Caller(r); err != nil {
						api.ServerWriteHandlerErrorForTest(served, w, r, err)
						return
					}
					next(w, r)
				}
			},
			func() *http.Request {
				return decided(&model.Credential{PersonPod: true, Scopes: []string{model.ScopePerson}}, http.MethodPost, "/api/v1/asks/a1/answer")
			}},
		{"the document writer's read, for a personal token's document upload",
			func(next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r, ok := api.ServerWithDocumentWriterForTest(served, w, r); ok {
						next(w, r)
					}
				}
			},
			func() *http.Request {
				return decidedAs(personalCaller, http.MethodPost, "/api/v1/agents/s-1/artifacts")
			}},
		{"the command-bar run's grant gate, for a personal token that holds person",
			func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerGateCallerRuleLateForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v2/going-runs",
					Caller: core.CallerRuleForTest{Kind: core.CallerPersonalCredentialForTest}}}), next)
			},
			func() *http.Request { return decidedAs(personalCaller, http.MethodPost, "/api/v2/going-runs") }},
		{"the message list of a session's conversations, for a personal token that holds person",
			func(http.HandlerFunc) http.HandlerFunc { return api.ServerListAgentMessagesFuncForTest(served) },
			func() *http.Request { return decidedAs(personalCaller, http.MethodGet, "/api/v1/agents/s-1/messages") }},
		{"the comment list of a session's conversations, for a personal token that holds person",
			func(http.HandlerFunc) http.HandlerFunc { return api.ServerListAgentCommentsFuncForTest(served) },
			func() *http.Request { return decidedAs(personalCaller, http.MethodGet, "/api/v2/agents/s-1/comments") }},
	}
	for _, layer := range layers {
		t.Run(layer.why, func(t *testing.T) {
			t.Parallel()
			ran := 0
			response := httptest.NewRecorder()
			layer.layer(func(http.ResponseWriter, *http.Request) { ran++ })(response, layer.request())
			if response.Code != http.StatusInternalServerError || ran != 0 {
				t.Fatalf("answered %d %s and ran what is behind it %d times, want 500 and nothing run", response.Code, response.Body.String(), ran)
			}
		})
	}
	t.Run("an admitted non-broker caller names no project or proved session and needs no broker sign-in", func(t *testing.T) {
		t.Parallel()
		request := httptest.NewRequest(http.MethodPost, "/api/v1/widgets", nil)
		request = request.WithContext(context.WithValue(request.Context(), core.AdmittedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{
			Actor: model.Actor{Kind: "user", ID: "alice"},
			Human: true,
		})))
		for _, read := range []func(*http.Request) (string, bool, error){api.ServerCallerProjectFuncForTest(served), api.ServerCallerSessionFuncForTest(served), api.ServerSignInRequiredFuncForTest(served)} {
			if value, found, err := read(request); value != "" || found || err != nil {
				t.Errorf("an admitted non-broker caller answered %q, %t, %v; want empty, false, nil", value, found, err)
			}
		}
		if principal, err := api.ServerCallerPrincipalForTest(served, request); principal != "" || err != nil {
			t.Errorf("an admitted non-broker caller's principal is %q, %v; want empty, nil", principal, err)
		}
	})
	t.Run("the as_of gate of a row that admits no credential, for a read-only token that carries a cut", func(t *testing.T) {
		t.Parallel()
		ran, atCut := 0, false
		gate := api.ServerAsOfGateForTest(served, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v1/widgets", Caller: core.CallerRuleForTest{Kind: core.CallerNoneForTest}, Read: read}}),
			func(_ http.ResponseWriter, r *http.Request) {
				ran++
				_, atCut = asof.CutFrom(r.Context())
			})
		response := httptest.NewRecorder()
		gate(response, decided(readOnlyAtCut, http.MethodGet, "/api/v1/widgets"))
		if ran != 1 || !atCut {
			t.Fatalf("ran the row %d times, at a cut %t (%d %s), want once at the token's cut", ran, atCut, response.Code, response.Body.String())
		}
	})
}

// TestACallersGateReadsTheActorThatTheHandlerGets: the gate of a caller's rule reads the body's actor as
// the handler does. Where Huma reads the request, that is the member of the exact name, and where the
// decoder does, the last one of the name in any letter case.
func TestACallersGateReadsTheActorThatTheHandlerGets(t *testing.T) {
	t.Parallel()
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Logger: slog.New(slog.DiscardHandler)}})
	const body = `{"actor":{"kind":"session","id":"s-other"},"Actor":{"kind":"session","id":"s-path"}}`
	for _, humaReads := range []bool{true, false} {
		route := core.ApiRouteForTest{
			Method: http.MethodPost, Pattern: "/api/v2/agents/{session_id}/walks", HumaReads: humaReads,
			Caller: core.CallerRuleForTest{Kind: core.CallerNamedSessionForTest},
		}
		request := httptest.NewRequest(http.MethodPost, "/api/v2/agents/s-path/walks", nil)
		request.SetPathValue("session_id", "s-path")
		request = request.WithContext(context.WithValue(request.Context(), core.AdmittedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{
			Actor: model.Actor{Kind: "service", ID: "shared-agent"},
		})))
		request = requestkit.WithDecodedV2ForTest(request, core.NewV2RequestForTest(core.V2RequestFieldsForTest{BodyRead: true, Raw: []byte(body)}))
		passed := false
		response := httptest.NewRecorder()
		api.ServerGateCallerRuleLateForTest(served, route, func(http.ResponseWriter, *http.Request) { passed = true })(response, request)
		if passed == humaReads {
			t.Errorf("read by Huma %t: the gate of the session s-path passed the body %s: %t, answering %d %s, want it to judge the actor that the handler gets",
				humaReads, body, passed, response.Code, response.Body)
		}
	}
}

// TestAServerWithNoDatabaseRefusesWithoutReading: where a server holds no store, or a store with no
// pool, the rules that read through Database() answer each refusal that rests on the request alone,
// refuse with 503 DATABASE_UNAVAILABLE where they must read, and pass what needs no read.
func TestAServerWithNoDatabaseRefusesWithoutReading(t *testing.T) {
	t.Parallel()
	delegated := model.Actor{Kind: "session", ID: "s-delegated", Proven: true, Credential: &model.Credential{Delegated: true}}
	proven := model.Actor{Kind: "session", ID: "s-controller", Proven: true, Credential: &model.Credential{}}
	person, named := "grace@example.test", &model.Actor{Kind: "session", ID: "s-named"}
	ofProject := model.Actor{Kind: "session", ID: "s-project", Proven: true, Project: new("ACME"), Credential: &model.Credential{Session: "s-project"}}
	shared := model.Actor{Kind: "service", ID: "shared-agent"}
	personsAgent := model.Actor{Kind: "service", ID: "person-agent", Owner: &person}
	const (
		held  = "0195d1a0-5491-7000-8000-00000000c0de"
		short = "0195d1a0"
	)
	type layer = func(*api.ServerForTest, core.ApiRouteForTest, http.HandlerFunc) http.HandlerFunc
	answering := func(call func(*api.ServerForTest, *http.Request) error) layer {
		return func(served *api.ServerForTest, _ core.ApiRouteForTest, next http.HandlerFunc) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if err := call(served, r); err != nil {
					served.WriteHandlerError(w, r, err)
					return
				}
				next(w, r)
			}
		}
	}
	naming := func(caller model.Actor, supplied *model.Actor) layer {
		return answering(func(served *api.ServerForTest, r *http.Request) error {
			_, err := served.BearerSessionActor(r, caller, supplied)
			return err
		})
	}
	writing := func(fields core.UpdateIssueInput) layer {
		return answering(func(served *api.ServerForTest, r *http.Request) error {
			_, err := issuekit.Of(served.Server).WriteIssue(r.Context(), core.IssueWriteCall{Key: "ACME-1", Fields: fields, Outliving: r.Context()})
			return err
		})
	}
	reading := func(id string) layer {
		return func(served *api.ServerForTest, _ core.ApiRouteForTest, next http.HandlerFunc) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if (&conversations.Server{Server: served.Server}).RequireCommentV2(w, r, id) {
					next(w, r)
				}
			}
		}
	}
	ofPost := func(gate layer) layer {
		return func(served *api.ServerForTest, route core.ApiRouteForTest, next http.HandlerFunc) http.HandlerFunc {
			gated := gate(served, route, next)
			return func(w http.ResponseWriter, r *http.Request) {
				r.SetPathValue("id", held)
				gated(w, r)
			}
		}
	}
	delegatedV1 := func(served *api.ServerForTest, route core.ApiRouteForTest, next http.HandlerFunc) http.HandlerFunc {
		return api.ServerGateDelegatedWriteForTest(served, route, nil, next)
	}
	delegatedV2 := func(served *api.ServerForTest, route core.ApiRouteForTest, next http.HandlerFunc) http.HandlerFunc {
		return api.ServerGateDelegatedWriteForTest(served, route, usecases.MustV2DecoderForTest(route), next)
	}
	keyed := func(served *api.ServerForTest, route core.ApiRouteForTest, next http.HandlerFunc) http.HandlerFunc {
		keyed := api.ServerKeyedWritesForTest(served, route, next)
		return func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set(contracts.IdempotencyKeyHeader, held)
			keyed(w, r)
		}
	}
	routes := apptest.ReadOnlyTable()
	for _, row := range []struct {
		name, method, pattern, body string
		caller                      model.Actor
		layer                       layer
		status                      int
		code                        string
	}{
		{"a delegated write that sends a member it may not", http.MethodPost, "/api/v2/issues/{key}/comments", `{"body":"Please look.","title":"A title"}`, delegated,
			delegatedV2, http.StatusForbidden, "DELEGATION_ONLY_TOKEN"},
		{"a delegated write that replies to a comment", http.MethodPost, "/api/v2/issues/{key}/comments", `{"body":"Please look.","reply_to":"` + held + `"}`, delegated,
			delegatedV2, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE"},
		{"a delegated /api/v1 write whose body names a role", http.MethodPost, "/api/v1/issues/{key}/comments", `{"body":"[reviewers](dispatch://role/acme-reviewer) please look."}`, delegated,
			delegatedV1, http.StatusForbidden, "DELEGATION_ONLY_TOKEN"},
		{"a delegated /api/v1 write that replies to a comment", http.MethodPost, "/api/v1/issues/{key}/comments", `{"body":"Please look.","reply_to":"` + held + `"}`, delegated,
			delegatedV1, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE"},
		{"a settings write that only the project's controller may make without the scope", http.MethodPut, "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}", `{}`, proven,
			api.ServerGateControllerRuleForTest, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE"},
		{"a write in a project by a broker token that names one", http.MethodPut, "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}", `{}`, ofProject,
			api.ServerWithinProjectScopeForTest, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE"},
		{"a read of a comment by what is no id", http.MethodGet, "/api/v2/comments/{id}", "", proven, reading("no-comment"), http.StatusNotFound, "COMMENT_NOT_FOUND"},
		{"a read of a comment by an id", http.MethodGet, "/api/v2/comments/{id}", "", proven, reading(held), http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE"},
		{"a read of an ask by a short id", http.MethodGet, "/api/v2/asks/{id}", "", proven,
			api.ServerResolveIDPrefixesForTest, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE"},
		{"a read of a post whose conversation decides", http.MethodGet, "/api/v2/comments/{id}", "", proven,
			ofPost(func(served *api.ServerForTest, _ core.ApiRouteForTest, next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if api.ServerAdmitsDirectPostReadForTest(served, w, r) {
						next(w, r)
					}
				}
			}),
			http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE"},
		{"an answer to a post whose conversation decides", http.MethodPost, "/api/v2/comments/{id}/direct-replies", `{}`, proven,
			ofPost(api.ServerGateDeliveryAnswerForTest),
			http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE"},
		{"a session that a person's credential names and does not prove", http.MethodPost, "/api/v2/issues/{key}/comments", "", personsAgent,
			naming(personsAgent, named), http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE"},
		{"a session that a credential of no person names", http.MethodPost, "/api/v2/issues/{key}/comments", "", shared,
			naming(shared, named), 0, ""},
		{"the session that its credential proves", http.MethodPost, "/api/v2/issues/{key}/comments", "", proven,
			naming(proven, &model.Actor{Kind: "session", ID: proven.ID}), 0, ""},
		{"a write of an issue's status that is none", http.MethodPatch, "/api/v2/issues/{key}", "", proven,
			writing(core.UpdateIssueInput{Status: new("no-status")}), http.StatusBadRequest, "INVALID_STATUS"},
		{"a write with a request key", http.MethodPost, "/api/v2/issues/{key}/comments", `{"body":"Please look."}`, proven,
			keyed, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE"},
		{"a write of an issue's assignee", http.MethodPatch, "/api/v2/issues/{key}", "", proven,
			writing(core.UpdateIssueInput{Assignee: json.RawMessage(`"` + person + `"`)}), http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE"},
	} {
		for named, database := range map[string]*store.Store{"no store": nil, "a store with no pool": {}} {
			t.Run(row.name+" on "+named, func(t *testing.T) {
				served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Logger: slog.New(slog.DiscardHandler), Store: database}})
				route := *api.RouteMountedAtForTest(routes, row.method, row.pattern)
				request := apitest.RawJSONRequest(row.method, "/requested", row.body)
				request.Header.Set("Authorization", "DPoP presented")
				request.SetPathValue("key", "ACME")
				request.SetPathValue("id", short)
				response, passed := httptest.NewRecorder(), false
				api.WithAPIVersionForTest(route.Version, row.layer(served, route, func(http.ResponseWriter, *http.Request) { passed = true }))(
					response, core.AdmitCallerForTest(request, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: row.caller})))
				if passed != (row.code == "") {
					t.Errorf("the handler ran: %t, and it answered %d %s, want the refusal %q", passed, response.Code, response.Body, row.code)
				}
				if passed {
					return
				}
				if code := apitest.GateRefusalOf(response).Code; response.Code != row.status || code != row.code {
					t.Errorf("answered %d %s, want %d %s", response.Code, response.Body, row.status, row.code)
				}
			})
		}
	}
}
