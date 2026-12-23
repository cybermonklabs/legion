package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_maps_main":    {{Method: http.MethodPost, Pattern: "/api/v2/maps/main"}},
	"dispatch_maps_unique":  {{Method: http.MethodPost, Pattern: "/api/v2/maps/unique"}},
	"dispatch_maps_guarded": {{Method: http.MethodPost, Pattern: "/api/v2/maps/guarded"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
