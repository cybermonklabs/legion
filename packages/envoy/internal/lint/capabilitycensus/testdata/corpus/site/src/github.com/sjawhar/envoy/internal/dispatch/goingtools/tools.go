package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_site_main": {{Method: http.MethodPost, Pattern: "/api/v2/site/main"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
