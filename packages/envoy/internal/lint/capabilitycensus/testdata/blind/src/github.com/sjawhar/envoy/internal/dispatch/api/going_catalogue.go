package api

import "net/http"

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_a": {{Method: http.MethodPost, Pattern: "/api/v2/plant/a"}},
	"dispatch_b": {{Method: http.MethodPost, Pattern: "/api/v2/plant/b"}},
	"dispatch_c": nil,
}
