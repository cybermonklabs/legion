package api

import (
	"maps"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (route apiRoute) handlerRefusalCodes() []apicode.Code {
	codes := []apicode.Code{apicode.InternalError}
	for _, refusal := range route.Refusals {
		codes = append(codes, refusal.Code)
	}
	if !route.Caller.Kind.facts().noCredential || len(route.Caller.scopes()) > 0 || len(route.Authorities) > 0 {
		codes = append(codes, callerCodes...)
	}
	actsAsPerson, namesWriter := slices.Contains(route.Caller.scopes(), model.ScopePerson), bodyNamesWriter(route.Body)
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

// layerRefusalCodes admits five codes the published document leaves out: the router's guards in
// front of the mount write ORIGIN_REFUSED, HOST_MISMATCH and FORWARDED_FOR_INVALID, the slow-write
// test hook SLOW_WRITE_CUT_OFF, and a gate that reads the store DATABASE_UNAVAILABLE on a server
// built with no store.
func (route apiRoute) layerRefusalCodes() []apicode.Code {
	return slices.Concat(route.operationCodes(), []apicode.Code{
		apicode.OriginRefused, apicode.HostMismatch, apicode.ForwardedForInvalid, apicode.SlowWriteCutOff,
		apicode.DatabaseUnavailable,
	})
}

// A write the route's handler makes is held to handlerRefusalCodes on every /api/v2 row mount,
// the rows OfINFRA979 marks included, whose handlers decode their own request and so declare
// every refusal they write. A write a layer makes is held to layerRefusalCodes on a mount the
// rules of /api/v2 bind (v2Bound) alone, since the layers of a row OfINFRA979 marks keep the
// /api/v1 answers its clients read.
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

// planWritePolicy is the policy of a command plan's review or reversal that writes through the
// route (serveGoingWrite): the plan's mutation rides on that request alone, and its checks answer
// GOING_PLAN_CHANGED, which the plan's own route declares and relays, so the route's document
// leaves it out.
func (route apiRoute) planWritePolicy(policy *apirefusal.RoutePolicy) *apirefusal.RoutePolicy {
	if policy == nil || !goingWriteRoute(route.Method, route.Pattern) {
		return policy
	}
	planned := *policy
	planned.HandlerCodes = maps.Clone(policy.HandlerCodes)
	planned.HandlerCodes[apicode.GoingPlanChanged] = true
	return &planned
}

func codeSet(codes []apicode.Code) map[apicode.Code]bool {
	set := make(map[apicode.Code]bool, len(codes))
	for _, code := range codes {
		set[code] = true
	}
	return set
}

func withinHandlerScope(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(apirefusal.WithHandlerScope(r.Context())))
	}
}

var routePolicyReport func(apirefusal.Violation)
