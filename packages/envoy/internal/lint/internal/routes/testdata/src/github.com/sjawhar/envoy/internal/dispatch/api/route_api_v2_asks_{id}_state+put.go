package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row PUT "/asks/{id}/state" (*api.server).putAskStateV2 onlyV2 body=bodyStateUnion arms=answered:api.answerInput,resolved:api.resolveInput in route_api_v2_asks_{id}_state+put.go | PUT /api/v2/asks/{id}/state keyed v2bound\E$`
	return routeRow{
		Method:   http.MethodPut,
		Pattern:  "/asks/{id}/state",
		Versions: onlyV2,
		Handler:  s.putAskStateV2,
		Body: requestBody{Kind: bodyStateUnion, Arms: map[string]any{
			"answered": answerInput{},
			"resolved": resolveInput{},
		}},
	}
})
