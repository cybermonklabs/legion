package api

import (
	"net/http"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func routeOwnRefusalCodes(p core.Policy, facts RouteFacts) []apicode.Code {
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

func handlerOnlyRefusalCodes(p core.Policy, facts RouteFacts) []apicode.Code {
	var codes []apicode.Code
	if p.Sight == routing.SightUntilPrivate || p.Sight == routing.SightOpenOnly {
		codes = append(codes, apicode.RestrictedMember)
	}
	if p.ApproveApprovalAsks {
		codes = append(codes, apicode.ApproveOnlyToken)
	}
	if facts.Keyed {
		codes = append(codes, apicode.KeyInFlight)
	}
	if fenceRefuses(p, facts) {
		codes = append(codes, apicode.StaleEpoch)
	}
	if requestkit.NamesControllerRule(p) {
		codes = append(codes, apicode.OAuthScopeRequired)
	}
	return codes
}

func fenceRefuses(p core.Policy, facts RouteFacts) bool {
	return facts.Method != http.MethodGet && !requestkit.CallerRuleRaisesFence(p.Caller)
}

func heldToRefusals(route core.ApiRoute) bool {
	return route.RefusalFormForAPI() == apirefusal.V2Problem
}

func routeRefusalPolicy(route core.ApiRoute) *apirefusal.RoutePolicy {
	if !heldToRefusals(route) {
		return nil
	}
	handlerCodes := append(codesOf(route, routeOwnRefusalCodes), codesOf(route, handlerOnlyRefusalCodes)...)
	layerCodes := slices.Concat(codesOf(route, operationCodes), []apicode.Code{
		apicode.OriginRefused, apicode.HostMismatch, apicode.ForwardedForInvalid, apicode.DatabaseUnavailable,
		apicode.ShuttingDown,
	}, platform.SlowWriteLayerCodes())
	if route.Ref.Entry {
		layerCodes = append(layerCodes, apicode.InvalidBody)
	}
	return &apirefusal.RoutePolicy{
		Route:        route.Method + " " + route.Pattern,
		HandlerCodes: apicode.NewSet(append(handlerCodes, apicode.DatabaseUnavailable, apicode.ShuttingDown, apicode.DocSchemaInternal)...),
		LayerCodes:   apicode.NewSet(layerCodes...),
		CheckLayer:   true,
		Hooks:        routePolicyHooks(),
	}
}

// declaredPolicies holds the refusal policy of each route that a server's registries declare. A policy
// follows from the declaration alone and nothing writes one, so the servers of a process over the same
// registries share it: a test package starts hundreds of servers.
var declaredPolicies sync.Map

type declaredRoute struct {
	registries      core.RouteRegistries
	ref             core.RouteRef
	version         core.ApiVersion
	method, pattern string
}

func (s *server) refusalPolicy(route core.ApiRoute) *apirefusal.RoutePolicy {
	if route.Ref.NamesOperation() {
		return routeRefusalPolicy(route)
	}
	name := declaredRoute{s.Registries(), route.Ref, route.Version, route.Method, route.Pattern}
	if policy, held := declaredPolicies.Load(name); held {
		return policy.(*apirefusal.RoutePolicy)
	}
	policy, _ := declaredPolicies.LoadOrStore(name, routeRefusalPolicy(route))
	return policy.(*apirefusal.RoutePolicy)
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
