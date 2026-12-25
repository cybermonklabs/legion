package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_writes_handed": {{Method: http.MethodPost, Pattern: "/api/v2/writes/handed"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
