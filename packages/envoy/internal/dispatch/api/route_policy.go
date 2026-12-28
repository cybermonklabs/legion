package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func handlerRefusalCodes(p Policy, facts RouteFacts) []apicode.Code {
	codes := []apicode.Code{apicode.InternalError}
	for _, refusal := range p.Refusals {
		codes = append(codes, refusal.Code)
	}
	if !p.Caller.Kind.facts().noCredential || len(p.Caller.scopes()) > 0 || len(p.Authorities) > 0 {
		codes = append(codes, CallerCodes()...)
	}
	if facts.BodyNamesWriter || facts.ActsAsPerson {
		codes = append(codes, apicode.ActorSessionMismatch)
	}
	if facts.BodyNamesWriter && !facts.ActsAsPerson {
		codes = append(codes, apicode.ActorKind)
	}
	if p.ApproveApprovalAsks {
		codes = append(codes, apicode.ApproveOnlyToken)
	}
	if facts.Keyed {
		codes = append(codes, apicode.KeyInFlight)
	}
	if namesControllerRule(p) {
		codes = append(codes, apicode.OAuthScopeRequired)
	}
	return codes
}

func (route apiRoute) refusalPolicy() *apirefusal.RoutePolicy {
	if route.Version != apiV2 || !route.columns {
		return nil
	}
	p, facts := mountedPolicy(route), routeFactsOf(route, false)
	policy := &apirefusal.RoutePolicy{
		Route:        route.Method + " " + route.Pattern,
		HandlerCodes: apicode.NewSet(append(handlerRefusalCodes(p, facts), apicode.DatabaseUnavailable)...),
		CheckLayer:   route.v2Bound(),
		Report:       routePolicyReport,
	}
	if policy.CheckLayer {
		policy.LayerCodes = apicode.NewSet(slices.Concat(operationCodes(p, facts), []apicode.Code{
			apicode.OriginRefused, apicode.HostMismatch, apicode.ForwardedForInvalid, apicode.SlowWriteCutOff,
			apicode.DatabaseUnavailable,
		})...)
	}
	return policy
}

func (route apiRoute) planWritePolicy(policy *apirefusal.RoutePolicy) *apirefusal.RoutePolicy {
	if policy == nil || !goingWriteRoute(route.Method, route.Pattern) {
		return policy
	}
	planned := *policy
	planned.HandlerCodes = policy.HandlerCodes.With(apicode.GoingPlanChanged)
	return &planned
}

func withinHandlerScope(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(apirefusal.WithHandlerScope(r.Context())))
	}
}

var routePolicyReport func(apirefusal.Violation)
