package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_nostop_inline": {{Method: http.MethodPost, Pattern: "/api/v2/nostop/inline"}},
	"dispatch_nostop_named":  {{Method: http.MethodPost, Pattern: "/api/v2/nostop/named"}},
	"dispatch_nostop_ow00":   {{Method: http.MethodPost, Pattern: "/api/v2/nostop/ow00"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
