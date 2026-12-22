// unreadable_rows_requests_test.go is what unreadable_rows_test.go sends and reads back: each
// route's valid request with the row it writes to, each credential a request carries, the answer
// a request is held to for an id no row holds, and the code and message of a refusal's body.
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// unreadableRowSession is the session the unlisted person's personal token names in actor on a
// route that resolves its writer through requireActor, which takes a bearer that proves no session
// as the session its body names.
const unreadableRowSession = "session-fedcba9876543210"

// unreadableRowRestricted is a restricted member whom no project's access list names, so the
// public project is one they may not read (accessrule.PersonSeesProjectSQL).
const unreadableRowRestricted = "restricted-member@example.com"

// unreadableRowPlace is where a write's row is seeded: threads, an issue of project with a
// Verification document and a spec that holds each suggestion's word, and child, an issue of the
// public project under threads with no Verification document of its own, which so records its
// results against threads' check.
type unreadableRowPlace struct {
	project, threads, child string
}

// unreadableRowWrite is one valid request of one route, with the row it writes to.
type unreadableRowWrite struct {
	// route is the route, "<method> <pattern>", and the state its body sends where one route takes
	// several.
	route        string
	method, path string
	// body is a body the route's handler takes for a row its caller may write; nil sends none.
	body map[string]any
	// refusedBody is a body the route's body decoder refuses, a member of the wrong JSON type: on
	// /api/v2 the decoder's (readV2Body), on /api/v1 the handler's own decode.
	refusedBody map[string]any
	// namesSession is whether the route resolves its writer through requireActor, so a bearer that
	// proves no session names one in actor.
	namesSession bool
	// personScope is whether the route's declaration holds it to the person scope
	// (routeDecl.OAuthScopes).
	personScope bool
	// bodyPersonScope is whether the /api/v2 authority gate holds the value the body sends to the
	// person scope (routeDecl.Authorities: askAskedOfAuthority, askAnsweredAuthority,
	// askDeclinedAuthority), after the project gate and the decoder and before the handler.
	bodyPersonScope bool
	// delegation is whether the delegation admits a delegated token to the route
	// (routeDecl.Delegation, delegationAdmits).
	delegation bool
	// approveOnly is whether the approve list admits an approve-only token to the request: an
	// approval request's answer (routeDecl.ApproveOnly and ApproveState, approveList).
	approveOnly bool
	// podDecision is whether the route refuses a person's pod's token its person's decision before
	// it reads the row: the /api/v1 answer, decline and hand-on, whose workers start with
	// personPodDecisionRefusal (recordAnswer, recordDecline, handAskOn).
	podDecision bool
	// missing is the code the route answers a caller whose credential names no project for an id
	// no row holds: its version's own not-found.
	missing apicode.Code
	// seed writes the row in place, as the private project's owner while that project is still
	// public, and answers its id and the If-Match the request carries, empty for none.
	seed func(t *testing.T, place unreadableRowPlace) (id, ifMatch string)
}

// v1 is whether the write is a /api/v1 route.
func (write unreadableRowWrite) v1() bool {
	return strings.HasPrefix(write.path, "/api/v1/")
}

// codeName is code as write's version names it.
func (write unreadableRowWrite) codeName(code apicode.Code) string {
	if write.v1() {
		return code.V1Name()
	}
	return code.Name()
}

// missingAnswer is the status, the code as write's version names it and the message write answers
// caller for an id no row holds. The message is "" where only the status and the code are held.
func (write unreadableRowWrite) missingAnswer(caller unreadableRowCaller) (status int, code, message string) {
	switch {
	case caller.delegated && !write.delegation:
		// refuseLimitedToken, outside every other check of the route (server.go, routeLayers),
		// refuses a delegated token each route the delegation does not admit (limitedTokenRefusal),
		// whatever row the path names.
		refusal := delegationRefusal("this route is not a session read or a permitted text answer operation")
		return http.StatusForbidden, write.codeName(refusal.code), refusal.message
	case caller.delegated:
		// The project gate refuses a delegated write whose target resolves to nothing as the
		// delegation refuses it (projectScopeRefusal, outsideScopeRefusal).
		refusal := outsideScopeRefusal(caller.names, true)
		return http.StatusForbidden, write.codeName(refusal.code), refusal.message
	case caller.names != "" && write.personScope:
		// gateRouteScopes runs before withinProjectScope (server.go, routeLayers), and a broker
		// token that names one project holds no person scope (brokerTokenActor), so the route's
		// person scope refuses the token before the project check can.
		return http.StatusForbidden, write.codeName(apicode.OAuthScopeRequired), ""
	case caller.names != "":
		refusal := outsideScopeRefusal(caller.names, false)
		return http.StatusForbidden, write.codeName(refusal.code), refusal.message
	case caller.approveOnly && !write.approveOnly:
		// The approve list admits an approve-only token to an approval request's answer alone:
		// refuseLimitedToken refuses it every other route (limitedTokenRefusal), and on /api/v2
		// gateApproveOnlyStates every other state (approveOnlyStateRefusal), before anything reads
		// the path's row.
		return http.StatusForbidden, write.codeName(apicode.ApproveOnlyToken), ""
	case caller.personPod && write.podDecision:
		// recordAnswer, recordDecline and handAskOn refuse a person's pod's token its person's
		// decision before they read the ask (personPodDecisionRefusal).
		return http.StatusForbidden, write.codeName(apicode.PersonPodToken), ""
	case caller.scopeless && (write.personScope || write.bodyPersonScope):
		// A credential that holds no scope is refused a route held to the person scope by the
		// route's scope gate (gateRouteScopes, routeScopeRefusal), and a body value held to it by
		// the authority gate (gateV2Authorities, authorityRefusal), whatever row the path names.
		return http.StatusForbidden, write.codeName(apicode.OAuthScopeRequired), ""
	}
	return http.StatusNotFound, write.codeName(write.missing), ""
}

// unreadableRowCaller is one credential a request carries.
type unreadableRowCaller struct {
	name string
	// names is the one project the credential names, which withinProjectScope holds it to: a
	// broker token's of the project scope named, or a delegated token's; "" for a credential that
	// names none.
	names string
	// delegated is whether the credential is a delegated token, which the delegation holds to its
	// text answers.
	delegated bool
	// approveOnly is whether the credential is an approve-only token, which reads as its person and
	// writes an approval request's answer alone.
	approveOnly bool
	// personPod is whether the credential is a person's pod's token, which acts for its person but
	// makes none of the person's decisions.
	personPod bool
	// namesSession is whether the credential proves no session and holds the person scope, so it
	// names its session in actor on a route that resolves its writer through requireActor.
	namesSession bool
	// scopeless is whether the credential holds no scope and acts as no person: the deployment's
	// shared agent token and a service-account token. It names its session in actor on every
	// write, as an agent's credential of no person does (requireActor, correctionActor).
	scopeless bool
	// public is whether the rows the caller may not read are the public project's, which a
	// restricted member whom its access list does not name may not read, rather than the private
	// project's.
	public  bool
	request func(t *testing.T, method, path string, body any) *http.Request
}

// unreadableRowRefusal is the code and the message a refusal's body names, each "" for a body that
// names none.
func unreadableRowRefusal(response *httptest.ResponseRecorder) (code, message string) {
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	return refusal.Code, refusal.Error
}
