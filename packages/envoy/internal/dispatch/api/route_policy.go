package api

import (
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

func (route apiRoute) layerRefusalCodes() []apicode.Code {
	return slices.Concat(route.operationCodes(), []apicode.Code{
		apicode.OriginRefused, apicode.HostMismatch, apicode.ForwardedForInvalid, apicode.SlowWriteCutOff,
		apicode.DatabaseUnavailable,
	})
}

func (route apiRoute) refusalPolicy() *apirefusal.RoutePolicy {
	if route.Version != apiV2 || !route.columns {
		return nil
	}
	policy := &apirefusal.RoutePolicy{
		Route:        route.Method + " " + route.Pattern,
		HandlerCodes: codeSet(append(route.handlerRefusalCodes(), apicode.DatabaseUnavailable)),
		CheckLayer:   route.v2Bound(),
		Report:       routePolicyReport,
	}
	if policy.CheckLayer {
		policy.LayerCodes = codeSet(route.layerRefusalCodes())
	}
	return policy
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
