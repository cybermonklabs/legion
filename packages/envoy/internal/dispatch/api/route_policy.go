package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func routeOwnRefusalCodes(p routing.Policy, facts RouteFacts) []apicode.Code {
	codes := []apicode.Code{apicode.InternalError}
	for _, refusal := range p.Refusals {
		codes = append(codes, refusal.Code)
	}
	if !core.CallerKindFactsOf(p.Caller.Kind).NoCredential || len(callerRuleScopes(p.Caller)) > 0 || len(p.Authorities) > 0 {
		codes = append(codes, CallerCodes()...)
	}
	if facts.BodyNamesWriter || facts.ActsAsPerson {
		codes = append(codes, apicode.ActorSessionMismatch)
	}
	if facts.BodyNamesWriter && !facts.ActsAsPerson {
		codes = append(codes, apicode.ActorKind)
	}
	return codes
}

func handlerRefusalCodes(p routing.Policy, facts RouteFacts) []apicode.Code {
	return append(routeOwnRefusalCodes(p, facts), handlerOnlyRefusalCodes(p, facts)...)
}

func handlerOnlyRefusalCodes(p routing.Policy, facts RouteFacts) []apicode.Code {
	var codes []apicode.Code
	if p.ApproveApprovalAsks {
		codes = append(codes, apicode.ApproveOnlyToken)
	}
	if facts.Keyed {
		codes = append(codes, apicode.KeyInFlight)
	}
	if facts.Method != http.MethodGet && !callerRuleRaisesFence(p.Caller) {
		codes = append(codes, apicode.StaleEpoch)
	}
	if namesControllerRule(p) {
		codes = append(codes, apicode.OAuthScopeRequired)
	}
	return codes
}

func routeRefusalPolicy(route core.ApiRoute) *apirefusal.RoutePolicy {
	if route.RefusalFormForAPI() != refusalform.V2Problem {
		return nil
	}
	p, facts := mountedPolicy(route), routeFactsOf(route)
	return &apirefusal.RoutePolicy{
		Route:        route.Method + " " + route.Pattern,
		HandlerCodes: apicode.NewSet(append(handlerRefusalCodes(p, facts), apicode.DatabaseUnavailable)...),
		LayerCodes: apicode.NewSet(slices.Concat(operationCodes(p, facts), []apicode.Code{
			apicode.OriginRefused, apicode.HostMismatch, apicode.ForwardedForInvalid, apicode.DatabaseUnavailable,
		}, slowWriteLayerCodes())...),
		CheckLayer: true,
		Report:     routePolicyReport,
	}
}

func planWritePolicy(route core.ApiRoute, policy *apirefusal.RoutePolicy) *apirefusal.RoutePolicy {
	if policy == nil || !apigoing.GoingWriteRoute(route.Method, route.Pattern) {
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
