package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_layers_layered": {{Method: http.MethodPost, Pattern: "/api/v2/layers/layered"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
