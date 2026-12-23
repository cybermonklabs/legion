package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// handlerRefusalCodes are the codes the handler of a /api/v2 row may write, the one list the row
// type builds them in, which the published OpenAPI document reads (openAPIOperationCodes) and the
// row's policy holds the handler to, with DATABASE_UNAVAILABLE beside them (refusalPolicy):
//
//   - the refusals the row declares (Refusals);
//   - INTERNAL, the server's own fault, which writeHandlerError answers for any error that is
//     none of the refusals;
//   - the codes of the caller's resolution, for a route that is not public and for one whose scope
//     or authority gate resolves the caller (callerCodes), since a handler resolves it again
//     (requireAuthenticated, requireActor, actingPerson, optionalActor);
//   - ACTOR_SESSION_MISMATCH, for a body that names its writer in an actor member
//     (bodyNamesWriter) and for a route that acts as the person on every request (its OAuthScopes
//     hold person, actingPerson);
//   - ACTOR_KIND, for a body that names its writer where the route does not act as the person
//     (bearerSessionActor);
//   - APPROVE_ONLY_TOKEN, for a route that answers asks of every kind and that an approve-only
//     token may call for an approval request alone (ApproveApprovalAsks), since the write holds
//     the token to that rule itself where no key brought it to the gate (approveOnlyAnswerRefusal);
//   - KEY_IN_FLIGHT, for a keyed write (keyedMethod), since its transaction refuses to commit once a
//     repeat past the lease took its key over (errRequestKeyTakenOver), and its handler answers that;
//   - OAUTH_SCOPE_REQUIRED, for a row that names the controller rule, itself or in an authority
//     rule (namesControllerRule), since the write of a controller it admitted refuses to commit
//     once that project's controller changed (recheckAdmittedController).
//
// A code a handler writes that is none of these is a layer's, written outside the handler, or the
// row declares it. The codes of a layer are not here (layerRefusalCodes).
func (route apiRoute) handlerRefusalCodes() []apicode.Code {
	codes := []apicode.Code{apicode.InternalError}
	for _, refusal := range route.Refusals {
		codes = append(codes, refusal.Code)
	}
	if route.Auth != authPublic || len(route.OAuthScopes) > 0 || len(route.Authorities) > 0 {
		codes = append(codes, callerCodes...)
	}
	actsAsPerson, namesWriter := slices.Contains(route.OAuthScopes, model.ScopePerson), bodyNamesWriter(route.Body)
	if namesWriter || actsAsPerson {
		codes = append(codes, apicode.ActorSessionMismatch)
	}
	if namesWriter && !actsAsPerson {
		codes = append(codes, apicode.ActorKind)
	}
	if route.ApproveApprovalAsks {
		codes = append(codes, apicode.ApproveOnlyToken)
	}
	if keyedMethod(route) {
		codes = append(codes, apicode.KeyInFlight)
	}
	if namesControllerRule(route) {
		codes = append(codes, apicode.OAuthScopeRequired)
	}
	return codes
}

// namesControllerRule reports whether route admits a project's controller without its scopes,
// as the row's alternative (OAuthAlternative) or as an authority rule's.
func namesControllerRule(route apiRoute) bool {
	return route.OAuthAlternative == controllerRule ||
		slices.ContainsFunc(route.Authorities, func(rule authorityRule) bool { return rule.Alternative == controllerRule })
}

// layerRefusalCodes are the codes a layer the mount runs a /api/v2 row behind may write (the
// decoder, the gates, the keyed layer and the drain): every code the published OpenAPI document
// names for the row (openAPIOperationCodes), and the five it leaves out because no layer writes
// them for a request a deployment serves: the router's guards in front of the mount
// (ORIGIN_REFUSED, HOST_MISMATCH, FORWARDED_FOR_INVALID), the slow-write test hook's
// SLOW_WRITE_CUT_OFF, and DATABASE_UNAVAILABLE, which a gate that reads the store answers on a
// server built with no store (refuseUploadToAClosedIssue, gateApproveOnlyAskAnswer).
func (route apiRoute) layerRefusalCodes() []apicode.Code {
	return slices.Concat(route.operationCodes(), []apicode.Code{
		apicode.OriginRefused, apicode.HostMismatch, apicode.ForwardedForInvalid, apicode.SlowWriteCutOff,
		apicode.DatabaseUnavailable,
	})
}

// refusalPolicy is the policy that holds the refusals written for a request of route to the codes
// the route declares, put on the request by withMountedRoute (apirefusal.WithRoutePolicy), and nil
// for a mount no policy holds: a /api/v1 mount, which keeps the answers it has, and a test hook,
// which has no row.
//
// A write the route's handler makes is held to handlerRefusalCodes on every /api/v2 row mount,
// the rows OfINFRA979 marks included, whose handlers decode their own request and so declare
// every refusal they write. A write a layer makes is held to layerRefusalCodes on a mount the
// rules of /api/v2 bind (v2Bound) alone, since the layers of a row OfINFRA979 marks keep the
// /api/v1 answers its clients read.
//
// A violation is reported to routePolicyReport, which this package's test binary sets so that
// TestMain fails the binary on it. Where it is nil, in a server and in every other package's test
// binary, the writer answers the violation unchanged and logs one ERROR line naming the route, the
// scope and the code (apirefusal.RoutePolicy).
func (route apiRoute) refusalPolicy() *apirefusal.RoutePolicy {
	if route.Version != apiV2 || !route.columns {
		return nil
	}
	policy := &apirefusal.RoutePolicy{
		Route: route.Method + " " + route.Pattern,
		// A server built with no store answers DATABASE_UNAVAILABLE from any handler
		// (writeHandlerError), so every handler is held to it, though no row declares it and the
		// published document leaves it out: no deployment builds such a server.
		HandlerCodes: codeSet(append(route.handlerRefusalCodes(), apicode.DatabaseUnavailable)),
		CheckLayer:   route.v2Bound(),
		Report:       routePolicyReport,
	}
	if policy.CheckLayer {
		policy.LayerCodes = codeSet(route.layerRefusalCodes())
	}
	return policy
}

// codeSet is codes as the set a policy holds a write to, by typed code, not by wire name.
func codeSet(codes []apicode.Code) map[apicode.Code]bool {
	set := make(map[apicode.Code]bool, len(codes))
	for _, code := range codes {
		set[code] = true
	}
	return set
}

// withinHandlerScope runs handler, a route's own, in its handler scope
// (apirefusal.WithHandlerScope), so the route's policy holds each refusal written inside it to the
// handler's codes, and each one a layer outside it writes to the layer's (refusalPolicy).
func withinHandlerScope(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(apirefusal.WithHandlerScope(r.Context())))
	}
}

// routePolicyReport is the Report of every route's policy: nil, so a violation is logged, except in
// this package's test binary, whose TestMain sets it before any test runs to the recorder the binary
// fails on (recordRoutePolicyViolation).
var routePolicyReport func(apirefusal.Violation)
