package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_sinkfall_fallback": {{Method: http.MethodPost, Pattern: "/api/v2/sinkfall/fallback"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
