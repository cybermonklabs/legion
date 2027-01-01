package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type layerFacts struct {
	FollowsTheCases, NamesTheInput bool
}

func (s *server) refuseAsOf(w http.ResponseWriter, r *http.Request, format string, args ...any) {
	refusal := core.InputErrorf(core.AsOfParameter, apicode.InvalidAsOf, format, args...)
	s.WriteHandlerError(w, r, core.SharedLayerRefusal(core.CalledRoute(r.Context()), refusal))
}

func operationCodes(p routing.Policy, facts RouteFacts) []apicode.Code {
	return append(sharedLayerCodes(p, facts), routeOwnRefusalCodes(p, facts)...)
}

func sharedLayerCodes(p routing.Policy, facts RouteFacts) []apicode.Code {
	return atTheAddressCalled(layerCodes(p, facts), facts.FollowsTheCases)
}

func atTheAddressCalled(codes []apicode.Code, followsTheCases bool) []apicode.Code {
	if !followsTheCases {
		return codes
	}
	followed := make([]apicode.Code, len(codes))
	for index, code := range codes {
		followed[index] = apicode.SharedLayerCode(code)
	}
	return followed
}
