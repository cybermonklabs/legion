package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_judgestep_step": {{Method: http.MethodPost, Pattern: "/api/v2/judgestep/step"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
