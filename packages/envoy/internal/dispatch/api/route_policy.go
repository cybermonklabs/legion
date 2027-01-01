package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func routeOwnRefusalCodes(p routing.Policy, facts RouteFacts) []apicode.Code {
	codes := []apicode.Code{apicode.InternalError}
	for _, refusal := range p.Refusals {
		codes = append(codes, refusal.Code)
	}
	if !core.CallerKindFactsOf(p.Caller.Kind).NoCredential || len(requestkit.CallerRuleScopes(p.Caller)) > 0 || len(p.Authorities) > 0 {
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

func handlerOnlyRefusalCodes(p routing.Policy, facts RouteFacts) []apicode.Code {
	var codes []apicode.Code
	if p.ApproveApprovalAsks {
		codes = append(codes, apicode.ApproveOnlyToken)
	}
	if facts.Keyed {
		codes = append(codes, apicode.KeyInFlight)
	}
	if facts.Method != http.MethodGet && !requestkit.CallerRuleRaisesFence(p.Caller) {
		codes = append(codes, apicode.StaleEpoch)
	}
	if requestkit.NamesControllerRule(p) {
		codes = append(codes, apicode.OAuthScopeRequired)
	}
	return codes
}

func routeRefusalPolicy(route core.ApiRoute) *apirefusal.RoutePolicy {
	if route.RefusalFormForAPI() != refusalform.V2Problem {
		return nil
	}
	handlerCodes := append(codesOf(route, routeOwnRefusalCodes), codesOf(route, handlerOnlyRefusalCodes)...)
	layerCodes := codesOf(route, operationCodes)
	if route.Ref.Entry {
		layerCodes = append(layerCodes, apicode.InvalidBody)
	}
	return &apirefusal.RoutePolicy{
		Route:        route.Method + " " + route.Pattern,
		HandlerCodes: apicode.NewSet(append(handlerCodes, apicode.DatabaseUnavailable, apicode.ShuttingDown)...),
		LayerCodes: apicode.NewSet(slices.Concat(layerCodes, []apicode.Code{
			apicode.OriginRefused, apicode.HostMismatch, apicode.ForwardedForInvalid, apicode.DatabaseUnavailable,
			apicode.ShuttingDown,
		}, platform.SlowWriteLayerCodes())...),
		CheckLayer: true,
		Hooks:      routePolicyHooks(),
	}
}

func planWritePolicy(route core.ApiRoute, policy *apirefusal.RoutePolicy) *apirefusal.RoutePolicy {
	if policy == nil || !apigoing.GoingWriteRoute(route.Method, route.Pattern) {
		return policy
	}
	planned := *policy
	planned.HandlerCodes = policy.HandlerCodes.With(apicode.GoingPlanChanged, apicode.IssueChanged, apicode.NotFound)
	return &planned
}

func withinHandlerScope(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(apirefusal.WithHandlerScope(r.Context())))
	}
}
