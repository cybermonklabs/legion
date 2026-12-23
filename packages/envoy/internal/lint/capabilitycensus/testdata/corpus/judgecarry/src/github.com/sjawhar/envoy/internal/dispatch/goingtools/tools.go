package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_judgecarry_forms":          {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/forms"}},
	"dispatch_judgecarry_callbacks":      {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/callbacks"}},
	"dispatch_judgecarry_results":        {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/results"}},
	"dispatch_judgecarry_helpers":        {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/helpers"}},
	"dispatch_judgecarry_held_atcall":    {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/held-atcall"}},
	"dispatch_judgecarry_dropped_atcall": {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/dropped-atcall"}},
	"dispatch_judgecarry_defers":         {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/defers"}},
	"dispatch_judgecarry_contexts":       {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/contexts"}},
	"dispatch_judgecarry_shared":         {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/shared"}},
	"dispatch_judgecarry_flows":          {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/flows"}},
	"dispatch_judgecarry_notice":         {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/notice"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
