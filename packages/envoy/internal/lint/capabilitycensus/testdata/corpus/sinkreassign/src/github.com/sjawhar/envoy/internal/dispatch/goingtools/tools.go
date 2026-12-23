package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_sinkreassign_reassign": {{Method: http.MethodPost, Pattern: "/api/v2/sinkreassign/reassign"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
