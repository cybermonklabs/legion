package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_inert_forms": {{Method: http.MethodPost, Pattern: "/api/v2/inert/forms"}},
	"dispatch_inert_late":  {{Method: http.MethodPost, Pattern: "/api/v2/inert/late"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
