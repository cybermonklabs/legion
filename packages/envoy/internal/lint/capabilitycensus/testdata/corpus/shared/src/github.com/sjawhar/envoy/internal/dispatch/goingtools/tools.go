package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_shared_frame": {{Method: http.MethodPost, Pattern: "/api/v2/shared/frame"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
