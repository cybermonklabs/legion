package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_sinkserved_context_err": {{Method: http.MethodPost, Pattern: "/api/v2/sinkserved/context-err"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
