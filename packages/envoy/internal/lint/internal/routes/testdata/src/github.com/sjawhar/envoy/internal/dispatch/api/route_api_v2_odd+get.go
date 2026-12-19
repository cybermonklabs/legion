package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row GET "/odd"  unread=Handler unread=Writing unread=Versions unread=OfINFRA979 unread=Query unread=Body in route_api_v2_odd+get.go | GET /api/v1/odd, GET /api/v2/odd v2bound\E$`
	return routeRow{
		Method:     http.MethodGet,
		Pattern:    "/odd",
		Handler:    handlerOf(),                                        // want `^\Qprobe: unknown Handler: a Handler that is no method of package api\E`
		Writing:    heldWriting,                                        // want `^\Qprobe: unknown Writing: a Writing that is no writingRoute literal\E`
		Versions:   versionsVar,                                        // want `^\Qprobe: unknown Versions: Versions that are no constant, or a package api that declares no constant onlyV2 to compare them with\E$`
		OfINFRA979: markedVar,                                          // want `^\Qprobe: unknown OfINFRA979: an OfINFRA979 that is no constant\E$`
		Query:      anyQuery,                                           // want `^\Qprobe: unknown Query: a Query holding a value of an interface type\E`
		Body:       requestBody{Kind: bodyStateUnion, Arms: armsFor()}, // want `^\Qprobe: unknown Body: a Body that is no requestBody literal\E`
	}
})
