package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_holds_main":   {{Method: http.MethodPost, Pattern: "/api/v2/holds/main"}},
	"dispatch_holds_shared": {{Method: http.MethodPost, Pattern: "/api/v2/holds/shared"}},
	"dispatch_holds_other":  {{Method: http.MethodPost, Pattern: "/api/v2/holds/other"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
