//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// daemonRecordProofMounts are the daemon record writes whose handlers take the record only from a
// credential that proves the daemon's session (requireDaemonRecordProof), so the shared token naming
// the daemon, which the routes' rules admit, is refused 403 STEP_WRITER there.
var daemonRecordProofMounts = []string{"PUT /api/v1/issues/{key}/steps/{id}", "PUT /api/v2/issues/{key}/steps/{id}",
	"PUT /api/v1/issues/{key}/steps/{id}/commit-set", "PUT /api/v2/issues/{key}/steps/{id}/commit-set",
	"PUT /api/v1/issues/{key}/steps/{id}/experiment", "PUT /api/v2/issues/{key}/steps/{id}/experiment",
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v2/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
	"PUT /api/v1/issues/{key}/plans/{id}", "PUT /api/v2/issues/{key}/plans/{id}"}

// Every row's caller rule is checked against what the server does to an anonymous request, a
// person's sign-in cookie, the deployment's shared bearer token and a person's own tokens, so
// neither the declaration nor GET /api/v1 can describe a route the server refuses (or admits)
// differently. Every rule but callerNone refuses the anonymous request, and each kind is held to
// what its caller gate does (GateCallerScopes, GateCallerRule, GateCallerRuleLate and, for
// callerFenceRaiser, FenceDaemonWrites), each refusal of a caller of a kind the rule does not admit
// under the rule's own code (CallerRuleRefusalCode):
//
//   - callerNone admits the anonymous request.
//   - callerSignedIn and callerOwnSession admit the cookie, the shared token and a token holding
//     person, approve and p0. No probe's credential proves a session, so none meets the
//     callerOwnSession gate's refusal of a session other than the path's (403 SESSION_SCOPE,
//     RefusesSessionOtherThanProved). A row whose authority rule holds on the probe itself - one
//     that holds where a query key names no value, which the probe never sends (GET
//     /api/v2/agents/{session_id}/artifacts's list form) - refuses the shared token 403
//     OAUTH_SCOPE_REQUIRED and admits a person's token holding person and approve.
//   - callerPerson and callerPersonApprove admit the cookie and a person's token holding person
//     and approve, and refuse the shared token, which holds no scope, 403 OAUTH_SCOPE_REQUIRED.
//     callerPersonApprove refuses a token of that person holding person alone the same. That
//     last probe is what holds the gate to the table: without it a row whose rule implies approve
//     and whose gate asked only for person would pass every test here. callerThePerson is held as
//     callerPerson is: no probe is a person's pod's token, which the caller gate test and the
//     router test hold it to refuse.
//   - callerBearer refuses the cookie with its route's code and admits the shared token.
//   - callerLegionDaemon and callerRoleHolderDaemon refuse the cookie and each of the person's
//     tokens with their code, since each holds person. They admit the shared token, which acts for
//     no person, naming in its body the daemon of the path's project, except on a route whose
//     handler takes a daemon record only from a credential that proves the daemon's session
//     (daemonRecordProofMounts, whose refusal callerHandlerChecks holds): there they admit a broker
//     token that proves the daemon of the path's project, which its body names. They refuse the
//     shared token naming another session with their code, on TEST-1, a key of no issue, before
//     any handler reads the issue.
//   - callerStepWriter admits the cookie and each of the person's tokens, whose write the
//     transaction holds to the issue's assignee once it reads the issue, which no probe reaches:
//     the walk's TEST-1 is no issue. It admits a broker token that proves the daemon of the path's
//     project, which its body names, and refuses the shared token naming another session with its
//     code.
//   - callerIssuePlan answers a plan of the path's issue: the shared token naming the issue's
//     daemon is refused 403 STEP_WRITER, since it proves no session, and a broker token that
//     proves that daemon writes it.
//   - callerProjectDaemon refuses the cookie with its code. The person's tokens and the shared
//     token, also where its body names the daemon of the path's project, prove no session, and the
//     route's body names no writer, so each is answered 400 ACTOR_KIND before the rule judges it,
//     as the handler did: none is that daemon's own broker token, which the router test admits.
//     callerReportSession and callerReportDaemon answer each of them the same way: none is a
//     broker token that proves a session.
//   - callerFenceRaiser refuses the cookie, the shared token, also where its body names the daemon of
//     the path's project, and the person's tokens with its code, before the body is read: none
//     proves that daemon's session.
//   - callerResultsToken refuses the cookie, the shared token and the person's tokens with its
//     code: none is a CI job's results token.
//   - callerAuthor refuses the shared token, which names nobody, with its code, and admits the
//     cookie and the person's tokens.
//   - callerFollower admits the cookie and the person's tokens, and the shared token naming the
//     path's session in its body; it refuses the shared token naming another session with its
//     code.
//   - callerSubscriptionRemover admits the cookie and the person's tokens. It refuses the shared
//     token, which proves no session, with its code on a document's removal, whichever session its
//     body names; an issue's removal holds that caller to the issue it sees first, and the walk's
//     TEST-1 is no issue, so the probe meets that issue's 404 there.
//   - callerNamedSession refuses the cookie with its code, and admits the shared token and the
//     person's tokens naming the path's session. It refuses the shared token whose body names
//     another session with its code; a read takes no body, so there the probe names none.
//   - callerBrowser refuses the shared token and the person's tokens with its code. Its admission
//     of the cookie is the router test's to show (TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit):
//     this walk's sign-in verifies no principal, and the one handler behind the rule refuses such a
//     deployment with the rule's own code.
//   - callerBrowserSignIn admits the cookie, a header sign-in at a browser, and refuses the shared
//     token and the person's tokens with its code.
//   - callerProvenSession, callerProjectRepositoryReader, callerAccessAccount, callerServiceAlone,
//     callerExclusionRosterReader, callerSessionMoveConsumer, callerBoxSession, callerPrivacyStore
//     and callerNoticeDaemon refuse the cookie, the shared token and the person's tokens with their
//     code: none is a proven session's broker token, none is a listed service account's token,
//     none is the service-account token or the account entry's broker token the covered
//     repositories admit, none is a session's own box sign-in token, and the walk's server lists
//     no reader of an exclusion roster and no privacy store.
//   - callerUnscoped admits the cookie, the shared token and the person's tokens: none names one
//     project.
//   - callerProjectController admits the cookie and the person's tokens, each holding person, and
//     refuses the shared token with its code, also where its body names the daemon of the path's
//     project: no shared token proves that daemon's session.
//   - callerIssueCreator admits the cookie, the shared token and the person's tokens: the walk's
//     server has Deps.IssueCreateScope off, under which it admits every signed-in caller. The
//     router test holds it with the setting on too.
//   - callerPersonalCredential admits the cookie, a header sign-in that a run's grant names, and
//     the person's tokens, and refuses the shared token with its code: no run's grant names it.
//   - callerAdmin and callerAdminApprove refuse the shared token 403 OAUTH_SCOPE_REQUIRED, as
//     callerPerson and callerPersonApprove do, and the cookie and the person's tokens with their
//     code: the walk's server lists no administrator. The admission of an administrator's own
//     sign-in is the router test's to show, whose worlds list alice.
//   - callerSettings and callerSettingsOrController admit the cookie and a token holding person,
//     approve and settings, and refuse 403 OAUTH_SCOPE_REQUIRED the shared token and the tokens
//     that hold person, approve and p0 but not settings: no probe proves a session, so none is a
//     project's controller, whose admission the settings-scope tests show.
//
// A token holding `person`, `approve` and `p0`, the widest set a person's token may hold, keeps
// every route the others reach but a setting's write, which needs `settings`: it is admitted on
// every row that admits the token holding `person` and `approve`, and on every callerSignedIn row
// that names no scope, where the shared token is admitted. No probe body names a priority
// (routeProbeBody), so no probe meets the check a priority of 0 makes.
//
// A case is served by its row alone, whose handler reads the store of the server that made the row.
// So the rows are those of the server that answers, and the made-up read of an issue, which reads the
// store, is among them.
// If this test fails because it is brittle, delete it.
func TestRoutesTableAuthCellsMatchHandlers(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{BrokerTokens: apitest.StubBrokerTokens(t, broker), Register: apptest.RegisterModules})
	anonymous := authProbe{name: "anonymous caller"}
	cookie := authProbe{name: "cookie caller", header: "X-Dispatch-User", value: "alice"}
	bearer := authProbe{name: "shared bearer", header: "Authorization", value: "Bearer agent-token", personless: true}
	daemon := bearer
	daemon.name, daemon.session = "shared bearer naming the daemon of the path's project", core.LegionDaemonSessionOfForTest("TEST-1")
	another := bearer
	another.name, another.session = "shared bearer naming a session other than the path's", "s2"
	token := func(name string, scopes ...string) authProbe {
		return authProbe{name: name, header: "Authorization", value: "Bearer " + testserver.PersonalTokenHolding(t, database, scopes...)}
	}
	personal := token("token holding person and approve", model.ScopePerson, model.ScopeApprove)
	personOnly := token("token holding person alone", model.ScopePerson)
	withP0 := token("token holding person, approve and p0", model.ScopePerson, model.ScopeApprove, model.ScopeP0)
	withSettings := token("token holding person, approve and settings", model.ScopePerson, model.ScopeApprove, model.ScopeSettings)
	apitest.CreateTestProject(t, handler, "TEST")
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Subscriber caller rule", "# Subscribers\n")
	issue := testserver.CreateTestIssue(t, handler, "AUTH", "Route caller policy")
	signed := testserver.NewBrokerCaller(t)
	provenDaemon := authProbe{name: "broker-proven daemon of AUTH", brokerToken: "route-auth-daemon"}
	broker.Says(provenDaemon.brokerToken, testserver.LiveDaemonTokenOf(signed.Jkt, "AUTH"))
	provenPathDaemon := authProbe{name: "broker-proven daemon of the path's project", brokerToken: "route-auth-path-daemon", session: core.LegionDaemonSessionOfForTest("TEST-1")}
	broker.Says(provenPathDaemon.brokerToken, testserver.LiveDaemonTokenOf(signed.Jkt, "TEST"))
	issueDaemon := func(route core.ApiRouteForTest) authProbe {
		if slices.Contains(daemonRecordProofMounts, route.Method+" "+route.Pattern) {
			return provenPathDaemon
		}
		return daemon
	}
	provenWorker := authProbe{name: "broker-proven worker of AUTH", brokerToken: "route-auth-worker"}
	worker := apitest.LiveNamedToken(signed.Jkt)
	worker.Session, worker.Projects = "ses_route_auth_work01", []string{"AUTH"}
	broker.Says(provenWorker.brokerToken, worker)
	policyPath := strings.NewReplacer("{key}", issue, "{run}", "00000000-0000-0000-0000-000000000002", "{task}", "missing-task")
	sendProbe := func(t *testing.T, route core.ApiRouteForTest, caller authProbe, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(route.Method, target, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if caller.header != "" {
			request.Header.Set(caller.header, caller.value)
		}
		if caller.brokerToken != "" {
			request = signed.Presenting(t, route.Method, target, caller.brokerToken, json.RawMessage(body))
		}
		serving := handler
		if route.Ref.Entry {
			alone := http.NewServeMux()
			alone.Handle(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, route))
			serving = alone
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			serving.ServeHTTP(response, request)
			answered <- response
		}()
		return testwait.Receive(t, fmt.Sprintf("the %s's probe of %s %s to answer", caller.name, route.Method, route.Pattern), answered)
	}
	probe := func(t *testing.T, route core.ApiRouteForTest, caller authProbe) *httptest.ResponseRecorder {
		t.Helper()
		body := testserver.RouteProbeBody(route)
		if caller.session != "" {
			body = testserver.RouteProbeBodyAs(route, caller.session)
		}
		target := apitest.RouteProbePath(route.Pattern)
		if route.Caller.Kind == core.CallerSubscriptionRemoverForTest && core.PatternNames(route.Pattern, "id") {
			target = strings.Replace(target, "00000000-0000-0000-0000-000000000001", document.ID, 1)
		}
		return sendProbe(t, route, caller, target, body)
	}
	expectAdmitted := func(t *testing.T, route core.ApiRouteForTest, caller authProbe) {
		t.Helper()
		response := probe(t, route, caller)
		if refused, why := testserver.AuthRefusal(response, route.Caller); refused {
			t.Fatalf("%s %s states %s but refuses the %s with %s: %s", route.Method, route.Pattern, requestkit.CallerKindNameForTest(route.Caller.Kind), caller.name, why, response.Body.String())
		}
		if caller.personless && response.Code == http.StatusInternalServerError {
			t.Fatalf("%s %s states %s and answers the %s 500: %s", route.Method, route.Pattern, requestkit.CallerKindNameForTest(route.Caller.Kind), caller.name, response.Body.String())
		}
	}
	expectRefused := func(t *testing.T, route core.ApiRouteForTest, caller authProbe) {
		t.Helper()
		response := probe(t, route, caller)
		if refused, _ := testserver.AuthRefusal(response, route.Caller); !refused {
			t.Fatalf("%s %s states %s but admits the %s: %d %s", route.Method, route.Pattern, requestkit.CallerKindNameForTest(route.Caller.Kind), caller.name, response.Code, response.Body.String())
		}
	}
	expectAnswer := func(t *testing.T, route core.ApiRouteForTest, caller authProbe, response *httptest.ResponseRecorder, status int, code apicode.Code) {
		t.Helper()
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		if response.Code != status || !code.IsZero() && !apitest.AnswersCode(body.Code, code) {
			t.Fatalf("%s %s states %s but answers the %s %d %s, want %d %s", route.Method, route.Pattern, requestkit.CallerKindNameForTest(route.Caller.Kind), caller.name,
				response.Code, response.Body.String(), status, code)
		}
	}
	expectRefusedWith := func(t *testing.T, route core.ApiRouteForTest, caller authProbe, status int, code apicode.Code) {
		t.Helper()
		expectAnswer(t, route, caller, probe(t, route, caller), status, code)
	}
	expectPolicyAnswer := func(t *testing.T, route core.ApiRouteForTest, caller authProbe, body string, status int, code apicode.Code) {
		t.Helper()
		target := apitest.RouteProbePath(policyPath.Replace(route.Pattern))
		expectAnswer(t, route, caller, sendProbe(t, route, caller, target, body), status, code)
	}
	table := testserver.ServedRoutes(served)
	for _, row := range testserver.MadeUpRows(served) {
		table = append(table, requestkit.MountRowForTest(row)...)
	}
	visits := apptest.VisitsOfEntries(t, false, apptest.EveryRoute)
	for _, route := range core.RoutesAndEntries(table) {
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			if !testserver.MadeUp(route) {
				defer visits.Add(route)
			}
			rule := route.Caller
			if rule.Kind == core.CallerNoneForTest {
				expectAdmitted(t, route, anonymous)
				return
			}
			expectRefused(t, route, anonymous)
			switch rule.Kind {
			case core.CallerSignedInForTest, core.CallerOwnSessionForTest:
				expectAdmitted(t, route, cookie)
				if slices.ContainsFunc(route.Authorities, func(rule core.AuthorityRuleForTest) bool { return rule.Absent }) {
					expectRefusedWith(t, route, bearer, http.StatusForbidden, apicode.OAuthScopeRequired)
					expectAdmitted(t, route, personal)
					expectAdmitted(t, route, withP0)
					return
				}
				expectAdmitted(t, route, bearer)
				expectAdmitted(t, route, withP0)
			case core.CallerPersonForTest, core.CallerPersonApproveForTest, core.CallerThePersonForTest:
				expectAdmitted(t, route, cookie)
				expectRefusedWith(t, route, bearer, http.StatusForbidden, apicode.OAuthScopeRequired)
				if rule.Kind == core.CallerPersonApproveForTest {
					expectRefusedWith(t, route, personOnly, http.StatusForbidden, apicode.OAuthScopeRequired)
				}
				expectAdmitted(t, route, personal)
				expectAdmitted(t, route, withP0)
			case core.CallerBearerForTest:
				expectRefusedWith(t, route, cookie, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				expectAdmitted(t, route, bearer)
			case core.CallerLegionDaemonForTest, core.CallerRoleHolderDaemonForTest:
				for _, caller := range []authProbe{cookie, personal, personOnly, withP0, bearer} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				}
				expectAdmitted(t, route, issueDaemon(route))
			case core.CallerStepWriterForTest:
				for _, caller := range []authProbe{cookie, personal, personOnly, withP0, issueDaemon(route)} {
					expectAdmitted(t, route, caller)
				}
				expectRefusedWith(t, route, bearer, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
			case core.CallerProjectDaemonForTest, core.CallerReportSessionForTest, core.CallerReportDaemonForTest:
				expectRefusedWith(t, route, cookie, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				for _, caller := range []authProbe{bearer, daemon, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusBadRequest, apicode.ActorKind)
				}
			case core.CallerFenceRaiserForTest:
				for _, caller := range []authProbe{cookie, bearer, daemon, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				}
			case core.CallerIssuePlanForTest:
				const positional = `{"actor":{"kind":"session","id":"legion-daemon:AUTH"},"generation":1,"source":"default","tasks":[{"id":"legacy","steps":["tester"]}]}`
				const task = `{"actor":{"kind":"session","id":"legion-daemon:AUTH"},"generation":2,"source":"default","tasks":[{"id":"review","role":"reviewer"}]}`
				const taskWithoutRole = `{"actor":{"kind":"session","id":"legion-daemon:AUTH"},"generation":2,"source":"default","tasks":[{"id":"review","attests":[]}]}`
				for _, body := range []string{positional, task, taskWithoutRole} {
					expectPolicyAnswer(t, route, anonymous, body, http.StatusUnauthorized, apicode.NoIdentity)
					for _, caller := range []authProbe{cookie, personal, personOnly, withP0} {
						expectPolicyAnswer(t, route, caller, body, http.StatusForbidden, apicode.StepWriter)
					}
				}
				wrongActor := strings.Replace(positional, "legion-daemon:AUTH", "s2", 1)
				expectPolicyAnswer(t, route, bearer, wrongActor, http.StatusForbidden, apicode.StepWriter)
				expectPolicyAnswer(t, route, bearer, positional, http.StatusForbidden, apicode.StepWriter)
				expectPolicyAnswer(t, route, provenDaemon, positional, http.StatusOK, apicode.Code{})
				expectPolicyAnswer(t, route, bearer, task, http.StatusForbidden, apicode.StepWriter)
				expectPolicyAnswer(t, route, bearer, taskWithoutRole, http.StatusForbidden, apicode.StepWriter)
				expectPolicyAnswer(t, route, provenDaemon, taskWithoutRole, http.StatusBadRequest, apicode.PlanInput)
				for _, caller := range []authProbe{cookie, personal, personOnly, withP0, bearer} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				}
				expectAdmitted(t, route, issueDaemon(route))
			case core.CallerTaskExecutionDaemonForTest:
				const body = `{"binding_id":"00000000-0000-0000-0000-000000000003","team_run":"00000000-0000-0000-0000-000000000004","execution_model":"probe"}`
				expectPolicyAnswer(t, route, anonymous, body, http.StatusUnauthorized, apicode.NoIdentity)
				for _, caller := range []authProbe{cookie, personal, personOnly, withP0, bearer, provenWorker} {
					expectPolicyAnswer(t, route, caller, body, http.StatusForbidden, apicode.RunReportForbidden)
				}
				expectPolicyAnswer(t, route, provenDaemon, body, http.StatusNotFound, apicode.RunReportMissing)
				for _, caller := range []authProbe{cookie, bearer, daemon, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				}
			case core.CallerIssueCloserForTest:
				for _, caller := range []authProbe{cookie, personal, personOnly, withP0} {
					expectAdmitted(t, route, caller)
				}
				const verified = `{"request_id":"00000000-0000-4000-8000-000000000003","expected_revision":0}`
				for _, caller := range []authProbe{bearer, provenWorker} {
					expectPolicyAnswer(t, route, caller, verified, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				}
				const reasoned = `{"request_id":"00000000-0000-4000-8000-000000000003","expected_revision":0,"reason":"Cancel the unfinished work."}`
				expectPolicyAnswer(t, route, provenWorker, reasoned, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				otherDaemon := authProbe{name: "broker-proven daemon of TEST", brokerToken: "route-auth-close-other-daemon"}
				broker.Says(otherDaemon.brokerToken, testserver.LiveDaemonTokenOf(signed.Jkt, "TEST"))
				expectPolicyAnswer(t, route, otherDaemon, reasoned, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				const malformed = `{"request_id":"not-a-uuid","expected_revision":0}`
				expectPolicyAnswer(t, route, provenDaemon, malformed, http.StatusBadRequest, apicode.CloseInput)
			case core.CallerTaskReleaseForTest:
				var body string
				switch route.Pattern {
				case "/api/v2/issues/{key}/tasks/{task}/release/close":
					body = `{"team_run":"00000000-0000-0000-0000-000000000004","attempt":"00000000-0000-0000-0000-000000000005"}`
				case "/api/v2/issues/{key}/tasks/{task}/release/open":
					body = `{"team_run":"00000000-0000-0000-0000-000000000004","release_id":"00000000-0000-0000-0000-000000000005","ended":[]}`
				default:
					t.Fatalf("no release request fixture for %s %s", route.Method, route.Pattern)
				}
				expectPolicyAnswer(t, route, anonymous, body, http.StatusUnauthorized, apicode.NoIdentity)
				for _, caller := range []authProbe{personal, personOnly, withP0, bearer, provenWorker} {
					expectPolicyAnswer(t, route, caller, body, http.StatusForbidden, apicode.RunReportForbidden)
				}
				expectPolicyAnswer(t, route, cookie, body, http.StatusNotFound, apicode.RunReportMissing)
				expectPolicyAnswer(t, route, provenDaemon, body, http.StatusNotFound, apicode.RunReportMissing)
				expectAdmitted(t, route, cookie)
				for _, caller := range []authProbe{bearer, daemon, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				}
			case core.CallerResultsTokenForTest:
				for _, caller := range []authProbe{cookie, bearer, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				}
			case core.CallerResultSupersession:
				const check = "route-auth-result"
				apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.CiCheckBlock(check, ""))
				recorded := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the result whose annotation gate is under test",
					apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results",
						map[string]string{"check": check, "verdict": "pass", "commit": apitest.HeadCommit, "observed": "The check passed.",
							"negative_control": "The check failed when the build target was removed."},
						"alice"), http.StatusCreated))
				target := strings.Replace(route.Pattern, "{id}", recorded.Result.ID, 1)
				const body = `"supersedes":"invalid","reason":"The repeated measurement used a fixed fixture.",` +
					`"earlier_context":{"branch":"main","environment":"Original"},` +
					`"later_context":{"branch":"main","environment":"Repaired"}`
				const ordinary = `{` + body + `}`
				const legacy = `{` + body + `,"attest_legacy_branches":true}`
				for _, caller := range []authProbe{bearer, personal, personOnly, withP0} {
					expectAnswer(t, route, caller, sendProbe(t, route, caller, target, ordinary),
						http.StatusForbidden, apicode.ResultSupersessionForbidden)
				}
				expectAnswer(t, route, provenWorker, sendProbe(t, route, provenWorker, target, legacy),
					http.StatusForbidden, apicode.ResultSupersessionForbidden)
				expectAnswer(t, route, cookie, sendProbe(t, route, cookie, target, ordinary),
					http.StatusBadRequest, apicode.ResultSupersessionInput)
				workerBody := `{` + body + `,"actor":{"kind":"session","id":"` + worker.Session + `"}}`
				expectAnswer(t, route, provenWorker, sendProbe(t, route, provenWorker, target, workerBody),
					http.StatusBadRequest, apicode.ResultSupersessionInput)
				expectAnswer(t, route, cookie, sendProbe(t, route, cookie, target, legacy),
					http.StatusBadRequest, apicode.ResultSupersessionInput)
			case core.CallerAuthorForTest:
				expectRefusedWith(t, route, bearer, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				expectAdmitted(t, route, cookie)
				expectAdmitted(t, route, personal)
				expectAdmitted(t, route, withP0)
			case core.CallerFollowerForTest:
				expectAdmitted(t, route, cookie)
				expectAdmitted(t, route, personal)
				expectAdmitted(t, route, withP0)
				expectAdmitted(t, route, bearer)
				expectRefusedWith(t, route, another, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
			case core.CallerSubscriptionRemoverForTest:
				expectAdmitted(t, route, cookie)
				expectAdmitted(t, route, personal)
				expectAdmitted(t, route, withP0)
				if !core.PatternNames(route.Pattern, "key") {
					expectRefusedWith(t, route, bearer, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
					expectRefusedWith(t, route, another, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				}
			case core.CallerNamedSessionForTest:
				expectRefusedWith(t, route, cookie, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				for _, caller := range []authProbe{bearer, personal, withP0} {
					expectAdmitted(t, route, caller)
				}
				if route.Method != http.MethodGet {
					expectRefusedWith(t, route, another, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				}
			case core.CallerPersonalCredentialForTest:
				expectRefusedWith(t, route, bearer, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				expectAdmitted(t, route, cookie)
				expectAdmitted(t, route, personal)
				expectAdmitted(t, route, withP0)
			case core.CallerSignInPersonForTest, core.CallerSignInApproveForTest:
				expectAdmitted(t, route, cookie)
				for _, caller := range []authProbe{bearer, personOnly, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, apicode.OAuthScopeRequired)
				}
			case core.CallerBrowserForTest:
				for _, caller := range []authProbe{bearer, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				}
			case core.CallerBrowserSignInForTest:
				expectAdmitted(t, route, cookie)
				for _, caller := range []authProbe{bearer, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				}
			case core.CallerProvenSessionForTest, core.CallerProjectRepositoryReaderForTest, core.CallerAccessAccountForTest, core.CallerServiceAloneForTest, core.CallerExclusionRosterReaderForTest,
				core.CallerSessionMoveConsumerForTest, core.CallerBoxSessionForTest, core.CallerPrivacyStoreForTest, core.CallerWorkflowWaitSessionForTest, core.CallerNoticeDaemonForTest:
				for _, caller := range []authProbe{cookie, bearer, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				}
			case core.CallerUnscopedForTest:
				for _, caller := range []authProbe{cookie, bearer, personal, withP0} {
					expectAdmitted(t, route, caller)
				}
			case core.CallerProjectControllerForTest:
				for _, caller := range []authProbe{cookie, personal, withP0} {
					expectAdmitted(t, route, caller)
				}
				for _, caller := range []authProbe{bearer, daemon} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				}
			case core.CallerIssueCreatorForTest:
				for _, caller := range []authProbe{cookie, bearer, personal, withP0} {
					expectAdmitted(t, route, caller)
				}
			case core.CallerSettingsForTest, core.CallerSettingsOrControllerForTest:
				expectAdmitted(t, route, cookie)
				for _, caller := range []authProbe{bearer, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, apicode.OAuthScopeRequired)
				}
				expectAdmitted(t, route, withSettings)
			case core.CallerAdminForTest, core.CallerAdminApproveForTest:
				expectRefusedWith(t, route, bearer, http.StatusForbidden, apicode.OAuthScopeRequired)
				if rule.Kind == core.CallerAdminApproveForTest {
					expectRefusedWith(t, route, personOnly, http.StatusForbidden, apicode.OAuthScopeRequired)
				}
				for _, caller := range []authProbe{cookie, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, core.CallerRuleRefusalCodeForTest(rule))
				}
			default:
				t.Fatalf("%s %s states the caller rule %s, which this walk holds to nothing", route.Method, route.Pattern, requestkit.CallerKindNameForTest(rule.Kind))
			}
		})
	}
}

func TestPlanPutsKeepCallerAndVisibilityPrecedence(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	public := rig.Issue(t, apitest.BrokerTestProject, "Public plan issue", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private plan issue", nil)
	rig.MakePrivate(t)
	apitest.WantStatus(t, "read the private issue as its owner", rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+hidden, nil), http.StatusOK)

	const workerSession = "ses_route_plan_worker"
	worker := apitest.LiveNamedToken(rig.Caller.Jkt)
	worker.Session = workerSession
	rig.Broker.Says("plan-worker", worker)
	elsewhere := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	elsewhere.Session, elsewhere.Projects = "ses_route_plan_else", []string{apitest.PrivateTestProject}
	rig.Broker.Says("plan-person-elsewhere", elsewhere)
	rig.Broker.Says("plan-daemon", testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))

	cases := []struct {
		name, issue, token, actor string
		status                    int
		code                      string
	}{
		{"ordinary proven session", public, "plan-worker", workerSession, http.StatusForbidden, "STEP_WRITER"},
		{"person named for another project", public, "plan-person-elsewhere", "legion-daemon:BRK", http.StatusForbidden, "STEP_WRITER"},
		{"hidden private issue", hidden, "", "legion-daemon:" + apitest.PrivateTestProject, http.StatusNotFound, "ISSUE_NOT_FOUND"},
		{"proven daemon with a different body actor", public, "plan-daemon", workerSession, http.StatusForbidden, "ACTOR_SESSION_MISMATCH"},
	}
	forms := []struct {
		name string
		task map[string]any
	}{
		{"positional", map[string]any{"id": "review", "steps": []string{"reviewer"}}},
		{"task", map[string]any{"id": "review", "role": "reviewer"}},
	}
	for _, version := range []string{"v1", "v2"} {
		for _, tc := range cases {
			for _, form := range forms {
				t.Run(version+"/"+tc.name+"/"+form.name, func(t *testing.T) {
					path := "/api/" + version + "/issues/" + tc.issue + "/plans/00000000-0000-0000-0000-000000000001"
					body := map[string]any{
						"actor":      map[string]string{"kind": "session", "id": tc.actor},
						"generation": 1, "source": "default", "tasks": []map[string]any{form.task},
					}
					var response *httptest.ResponseRecorder
					if tc.token == "" {
						response = apitest.SessionRequest(t, rig.Handler, http.MethodPut, path, body)
					} else {
						response = rig.Send(t, tc.token, http.MethodPut, path, body)
					}
					apitest.RequireRefused(t, response, tc.status, tc.code)
				})
			}
		}
	}
}

type authProbe struct {
	name, header, value, session, brokerToken string
	personless                                bool
}
