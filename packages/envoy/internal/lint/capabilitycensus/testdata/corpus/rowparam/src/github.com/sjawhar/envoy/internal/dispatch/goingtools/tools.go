package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_rowparam_locked_row": {{Method: http.MethodPost, Pattern: "/api/v2/rowparam/locked-row"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
