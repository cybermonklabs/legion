package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_literal_main": {{Method: http.MethodPost, Pattern: "/api/v2/literal/main"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
