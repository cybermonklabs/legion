package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_origins_conversion":      {{Method: http.MethodPost, Pattern: "/api/v2/origins/conversion"}},
	"dispatch_origins_spread":          {{Method: http.MethodPost, Pattern: "/api/v2/origins/spread"}},
	"dispatch_origins_spread_summary":  {{Method: http.MethodPost, Pattern: "/api/v2/origins/spread-summary"}},
	"dispatch_origins_as_local":        {{Method: http.MethodPost, Pattern: "/api/v2/origins/as-local"}},
	"dispatch_origins_literal":         {{Method: http.MethodPost, Pattern: "/api/v2/origins/literal"}},
	"dispatch_origins_literal_summary": {{Method: http.MethodPost, Pattern: "/api/v2/origins/literal-summary"}},
	"dispatch_origins_too_large":       {{Method: http.MethodPost, Pattern: "/api/v2/origins/too-large"}},
	"dispatch_origins_conflict":        {{Method: http.MethodPost, Pattern: "/api/v2/origins/conflict"}},
	"dispatch_origins_reply":           {{Method: http.MethodPost, Pattern: "/api/v2/origins/reply"}},
	"dispatch_origins_open_field":      {{Method: http.MethodPost, Pattern: "/api/v2/origins/open-field"}},
	"dispatch_origins_closed_field":    {{Method: http.MethodPost, Pattern: "/api/v2/origins/closed-field"}},
	"dispatch_origins_shared_field":    {{Method: http.MethodPost, Pattern: "/api/v2/origins/shared-field"}},
	"dispatch_origins_sealed_field":    {{Method: http.MethodPost, Pattern: "/api/v2/origins/sealed-field"}},
	"dispatch_origins_named_field":     {{Method: http.MethodPost, Pattern: "/api/v2/origins/named-field"}},
	"dispatch_origins_param_field":     {{Method: http.MethodPost, Pattern: "/api/v2/origins/param-field"}},
	"dispatch_origins_call_field":      {{Method: http.MethodPost, Pattern: "/api/v2/origins/call-field"}},
	"dispatch_origins_held_field":      {{Method: http.MethodPost, Pattern: "/api/v2/origins/held-field"}},
	"dispatch_origins_free_field":      {{Method: http.MethodPost, Pattern: "/api/v2/origins/free-field"}},
	"dispatch_origins_mixed_field":     {{Method: http.MethodPost, Pattern: "/api/v2/origins/mixed-field"}},
	"dispatch_origins_literal_local":   {{Method: http.MethodPost, Pattern: "/api/v2/origins/literal-local"}},
	"dispatch_origins_folded":          {{Method: http.MethodPost, Pattern: "/api/v2/origins/folded"}},
	"dispatch_origins_transacted":      {{Method: http.MethodPost, Pattern: "/api/v2/origins/transacted"}},
	"dispatch_origins_gated":           {{Method: http.MethodPost, Pattern: "/api/v2/origins/gated"}},
	"dispatch_origins_hooked":          {{Method: http.MethodPost, Pattern: "/api/v2/origins/hooked"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
