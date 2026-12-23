package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Every row's caller rule is checked against what the server does to an anonymous request, a
// person's sign-in cookie, the deployment's shared bearer token and a person's own tokens, so
// neither the declaration nor GET /api/v1 can describe a route the server refuses (or admits)
// differently. Every rule but callerNone refuses the anonymous request, and each kind is held to
// what its caller gate does (gateCallerScopes, gateCallerRule, gateCallerRuleLate), each refusal
// of a caller of a kind the rule does not admit under the rule's own code (callerRule.refusalCode):
//
//   - callerNone admits the anonymous request.
//   - callerSignedIn and callerOwnSession admit the cookie, the shared token and a token holding
//     person, approve and p0. No probe's credential proves a session, so none meets the
//     callerOwnSession gate's refusal of a session other than the path's (403 SESSION_SCOPE,
//     refusesSessionOtherThanProved). A row whose authority rule holds on the probe itself - one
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
//     tokens with their code, since each holds person, and admit the shared token, which acts for
//     no person, naming in its body the daemon of the path's project. They refuse the shared token
//     naming another session with their code, on TEST-1, a key of no issue, before any handler
//     reads the issue.
//   - callerStepWriter admits the cookie and each of the person's tokens, whose write the
//     transaction holds to the issue's assignee once it reads the issue, which no probe reaches:
//     the walk's TEST-1 is no issue. It admits the shared token naming the daemon of the path's
//     project and refuses the shared token naming another session with its code.
//   - callerProjectDaemon refuses the cookie with its code. The person's tokens and the shared
//     token, also where its body names the daemon of the path's project, prove no session, and the
//     route's body names no writer, so each is answered 400 ACTOR_KIND before the rule judges it,
//     as the handler did: none is that daemon's own broker token, which the router test admits.
//   - callerResultsToken refuses the cookie, the shared token and the person's tokens with its
//     code: none is a CI job's results token.
//   - callerAuthor refuses the shared token, which names nobody, with its code, and admits the
//     cookie and the person's tokens.
//   - callerFollower admits the cookie and the person's tokens, and the shared token naming the
//     path's session in its body; it refuses the shared token naming another session with its
//     code.
//   - callerSubscriptionRemover admits the cookie and the person's tokens, and the shared token
//     naming the path's session in its body. It refuses the shared token naming another session
//     with its code on a document's removal; an issue's removal holds that caller to the issue it
//     sees first, and the walk's TEST-1 is no issue, so the probe meets that issue's 404 there.
//   - callerBrowser refuses the shared token and the person's tokens with its code. Its admission
//     of the cookie is the router test's to show (TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit):
//     this walk's sign-in verifies no principal, and the one handler behind the rule refuses such a
//     deployment with the rule's own code.
//   - callerProjectRepositoryReader, callerAccessAccount, callerServiceAlone and
//     callerExclusionRosterReader refuse the cookie, the shared token and the person's tokens with
//     their code: none is a listed service account's token, none is the service-account token or
//     the account entry's broker token the covered repositories admit, and the walk's server lists
//     no reader of an exclusion roster.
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
// If this test fails because it is brittle, delete it.
func TestRoutesTableAuthCellsMatchHandlers(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	anonymous := authProbe{name: "anonymous caller"}
	cookie := authProbe{name: "cookie caller", header: "X-Dispatch-User", value: "alice"}
	bearer := authProbe{name: "shared bearer", header: "Authorization", value: "Bearer agent-token", personless: true}
	// The daemon of the project of TEST-1, the issue routeProbePath puts in every /issues/{key}.
	daemon := bearer
	daemon.name, daemon.session = "shared bearer naming the daemon of the path's project", legionDaemonSessionOf("TEST-1")
	// s1 is the session routeProbePath puts in every {session_id}.
	another := bearer
	another.name, another.session = "shared bearer naming a session other than the path's", "s2"
	token := func(name string, scopes ...string) authProbe {
		return authProbe{name: name, header: "Authorization", value: "Bearer " + personalTokenHolding(t, database, scopes...)}
	}
	personal := token("token holding person and approve", model.ScopePerson, model.ScopeApprove)
	personOnly := token("token holding person alone", model.ScopePerson)
	withP0 := token("token holding person, approve and p0", model.ScopePerson, model.ScopeApprove, model.ScopeP0)
	withSettings := token("token holding person, approve and settings", model.ScopePerson, model.ScopeApprove, model.ScopeSettings)
	// A probe ends on its route's answer, waited for through the shared wait, whose one bound is
	// the test binary's deadline: a fixed deadline on the request ended a probe whose token read a
	// loaded machine held past it, and the route then answered 5xx where it would have refused.
	probe := func(t *testing.T, route apiRoute, caller authProbe) *httptest.ResponseRecorder {
		t.Helper()
		body := routeProbeBody(route)
		if caller.session != "" {
			body = routeProbeBodyAs(route, caller.session)
		}
		request := httptest.NewRequest(route.Method, routeProbePath(route.Pattern), strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if caller.header != "" {
			request.Header.Set(caller.header, caller.value)
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answered <- response
		}()
		return testwait.Receive(t, fmt.Sprintf("the %s's probe of %s %s to answer", caller.name, route.Method, route.Pattern), answered)
	}
	// expectAdmitted holds the caller admitted. A caller whose credential holds no person scope (the
	// shared bearer) is held to no 500 either: a handler that reads a person the route's rule does
	// not promise (actingPerson behind a rule that implies no scope) answers it 500, which no refusal
	// code names. A caller that holds person is not, since a probe's placeholder issue answers 500 on
	// a route that writes the caller's own state of it.
	expectAdmitted := func(t *testing.T, route apiRoute, caller authProbe) {
		t.Helper()
		response := probe(t, route, caller)
		if refused, why := authRefusal(response, route.Caller); refused {
			t.Fatalf("%s %s states %s but refuses the %s with %s: %s", route.Method, route.Pattern, route.Caller.Kind, caller.name, why, response.Body.String())
		}
		if caller.personless && response.Code == http.StatusInternalServerError {
			t.Fatalf("%s %s states %s and answers the %s 500: %s", route.Method, route.Pattern, route.Caller.Kind, caller.name, response.Body.String())
		}
	}
	expectRefused := func(t *testing.T, route apiRoute, caller authProbe) {
		t.Helper()
		response := probe(t, route, caller)
		if refused, _ := authRefusal(response, route.Caller); !refused {
			t.Fatalf("%s %s states %s but admits the %s: %d %s", route.Method, route.Pattern, route.Caller.Kind, caller.name, response.Code, response.Body.String())
		}
	}
	// expectRefusedWith holds the probe to the one refusal the route's caller gate answers it, its
	// status and its code: 403 with the rule's own code or OAUTH_SCOPE_REQUIRED, or 400 ACTOR_KIND,
	// which a bearer that proves no session gets before the rule judges it on a route whose body
	// names no writer.
	expectRefusedWith := func(t *testing.T, route apiRoute, caller authProbe, status int, code apicode.Code) {
		t.Helper()
		response := probe(t, route, caller)
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		if response.Code != status || !answersCode(body.Code, code) {
			t.Fatalf("%s %s states %s but answers the %s %d %s, want %d %s", route.Method, route.Pattern, route.Caller.Kind, caller.name,
				response.Code, response.Body.String(), status, code)
		}
	}
	for _, route := range (&server{}).routes() {
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			rule := route.Caller
			if rule.Kind == callerNone {
				expectAdmitted(t, route, anonymous)
				return
			}
			expectRefused(t, route, anonymous)
			switch rule.Kind {
			case callerSignedIn, callerOwnSession:
				expectAdmitted(t, route, cookie)
				if slices.ContainsFunc(route.Authorities, func(rule authorityRule) bool { return rule.Absent }) {
					expectRefusedWith(t, route, bearer, http.StatusForbidden, apicode.OAuthScopeRequired)
					expectAdmitted(t, route, personal)
					expectAdmitted(t, route, withP0)
					return
				}
				expectAdmitted(t, route, bearer)
				expectAdmitted(t, route, withP0)
			case callerPerson, callerPersonApprove, callerThePerson:
				expectAdmitted(t, route, cookie)
				expectRefusedWith(t, route, bearer, http.StatusForbidden, apicode.OAuthScopeRequired)
				if rule.Kind == callerPersonApprove {
					expectRefusedWith(t, route, personOnly, http.StatusForbidden, apicode.OAuthScopeRequired)
				}
				expectAdmitted(t, route, personal)
				expectAdmitted(t, route, withP0)
			case callerBearer:
				expectRefusedWith(t, route, cookie, http.StatusForbidden, rule.refusalCode())
				expectAdmitted(t, route, bearer)
			case callerLegionDaemon, callerRoleHolderDaemon:
				for _, caller := range []authProbe{cookie, personal, personOnly, withP0, bearer} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, rule.refusalCode())
				}
				expectAdmitted(t, route, daemon)
			case callerStepWriter:
				for _, caller := range []authProbe{cookie, personal, personOnly, withP0, daemon} {
					expectAdmitted(t, route, caller)
				}
				expectRefusedWith(t, route, bearer, http.StatusForbidden, rule.refusalCode())
			case callerProjectDaemon:
				expectRefusedWith(t, route, cookie, http.StatusForbidden, rule.refusalCode())
				for _, caller := range []authProbe{bearer, daemon, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusBadRequest, apicode.ActorKind)
				}
			case callerResultsToken:
				for _, caller := range []authProbe{cookie, bearer, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, rule.refusalCode())
				}
			case callerAuthor:
				expectRefusedWith(t, route, bearer, http.StatusForbidden, rule.refusalCode())
				expectAdmitted(t, route, cookie)
				expectAdmitted(t, route, personal)
				expectAdmitted(t, route, withP0)
			case callerFollower, callerSubscriptionRemover:
				expectAdmitted(t, route, cookie)
				expectAdmitted(t, route, personal)
				expectAdmitted(t, route, withP0)
				expectAdmitted(t, route, bearer)
				if rule.Kind == callerFollower || !patternNames(route.Pattern, "key") {
					expectRefusedWith(t, route, another, http.StatusForbidden, rule.refusalCode())
				}
			case callerPersonalCredential:
				expectRefusedWith(t, route, bearer, http.StatusForbidden, rule.refusalCode())
				expectAdmitted(t, route, cookie)
				expectAdmitted(t, route, personal)
				expectAdmitted(t, route, withP0)
			case callerBrowser:
				for _, caller := range []authProbe{bearer, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, rule.refusalCode())
				}
			case callerProjectRepositoryReader, callerAccessAccount, callerServiceAlone, callerExclusionRosterReader:
				for _, caller := range []authProbe{cookie, bearer, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, rule.refusalCode())
				}
			case callerUnscoped:
				for _, caller := range []authProbe{cookie, bearer, personal, withP0} {
					expectAdmitted(t, route, caller)
				}
			case callerProjectController:
				for _, caller := range []authProbe{cookie, personal, withP0} {
					expectAdmitted(t, route, caller)
				}
				for _, caller := range []authProbe{bearer, daemon} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, rule.refusalCode())
				}
			case callerIssueCreator:
				for _, caller := range []authProbe{cookie, bearer, personal, withP0} {
					expectAdmitted(t, route, caller)
				}
			case callerSettings, callerSettingsOrController:
				expectAdmitted(t, route, cookie)
				for _, caller := range []authProbe{bearer, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, apicode.OAuthScopeRequired)
				}
				expectAdmitted(t, route, withSettings)
			case callerAdmin, callerAdminApprove:
				expectRefusedWith(t, route, bearer, http.StatusForbidden, apicode.OAuthScopeRequired)
				if rule.Kind == callerAdminApprove {
					expectRefusedWith(t, route, personOnly, http.StatusForbidden, apicode.OAuthScopeRequired)
				}
				for _, caller := range []authProbe{cookie, personal, withP0} {
					expectRefusedWith(t, route, caller, http.StatusForbidden, rule.refusalCode())
				}
			default:
				t.Fatalf("%s %s states the caller rule %s, which this walk holds to nothing", route.Method, route.Pattern, rule.Kind)
			}
		})
	}
}

// authProbe is one caller TestRoutesTableAuthCellsMatchHandlers probes a route as: the header
// that carries its credential, none for an anonymous caller, the session its body names as its
// actor, s1 where it names none (routeProbeBody), and whether its credential holds no person scope.
type authProbe struct {
	name, header, value, session string
	personless                   bool
}
