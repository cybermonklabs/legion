package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_a": {{Method: http.MethodPost, Pattern: "/api/v2/stops/a"}},
	"dispatch_b": {{Method: http.MethodPost, Pattern: "/api/v2/stops/b"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
