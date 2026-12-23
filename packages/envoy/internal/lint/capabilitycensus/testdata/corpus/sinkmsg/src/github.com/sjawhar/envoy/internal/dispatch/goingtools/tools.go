package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_sinkmsg_by_message": {{Method: http.MethodPost, Pattern: "/api/v2/sinkmsg/by-message"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
