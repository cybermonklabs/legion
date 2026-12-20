package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row PATCH "/me/marks/{kind}/{id}" (*api.server).patchMarkV2 979 body=bodyKindUnion arms=agent:api.agentMark,issue:api.issueMark in route_api_v2_me_marks_{kind}_{id}+patch.go | PATCH /api/v1/me/marks/{kind}/{id} keyed, PATCH /api/v2/me/marks/{kind}/{id} keyed\E$`
	return routeRow{
		Method:     http.MethodPatch,
		Pattern:    "/me/marks/{kind}/{id}",
		OfINFRA979: true,
		Handler:    s.patchMarkV2,
		Body:       requestBody{Kind: bodyKindUnion, Arms: markArms},
	}
})
