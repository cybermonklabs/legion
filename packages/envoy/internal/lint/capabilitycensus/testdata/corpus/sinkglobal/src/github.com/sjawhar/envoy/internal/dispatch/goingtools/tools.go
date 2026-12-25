package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_sinkglobal_global": {{Method: http.MethodPost, Pattern: "/api/v2/sinkglobal/global"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
