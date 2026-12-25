package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_drops_main": {{Method: http.MethodPost, Pattern: "/api/v2/drops/main"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
