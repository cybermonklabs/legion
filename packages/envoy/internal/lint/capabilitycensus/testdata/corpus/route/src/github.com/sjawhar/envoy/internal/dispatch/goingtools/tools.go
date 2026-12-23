package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_route_plain":   {{Method: http.MethodPost, Pattern: "/api/v2/route/plain"}},
	"dispatch_route_unnamed": {{Method: http.MethodPost, Pattern: "/api/v2/route/unnamed"}},
	"dispatch_route_named":   {{Method: http.MethodPost, Pattern: "/api/v2/route/named"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
