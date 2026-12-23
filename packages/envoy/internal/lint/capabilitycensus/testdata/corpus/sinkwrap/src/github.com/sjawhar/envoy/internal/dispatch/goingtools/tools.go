package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_sinkwrap_buffered": {{Method: http.MethodPost, Pattern: "/api/v2/sinkwrap/buffered"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
